// Live collections of workspace objects: a Kubernetes list + watch through
// the console's fetch (railgridContext.fetch, or the console's own), so a
// page shows changes as kcp makes them instead of reading again on a timer.
//
//   GET <collection>?labelSelector=…&fieldSelector=…              the list
//   GET <collection>?watch=1&resourceVersion=<rv>&allowWatchBookmarks=true
//                                                                  the changes since
//
// One stream per (fetch, collection, selectors) is shared by everyone who
// subscribes to it. A stream
//   - applies ADDED / MODIFIED / DELETED in the order they arrive, and drops
//     one that changes nothing (same object at the same resourceVersion, or a
//     delete of an object it does not have);
//   - keeps the last resourceVersion it saw (bookmarks included) and, when
//     the server or the network ends the watch, watches again from there, so
//     a cut stream is invisible to the page;
//   - lists again when the server says that version is gone (410 / Expired);
//   - retries a failure with backoff (1s doubling to 30s, jittered), telling
//     subscribers about the failure and about the recovery;
//   - stops watching when the tab is hidden and, back on screen, watches
//     again from where it was (or lists again, when that is too old);
//   - ends for good when the fetch refuses because its context ended (the
//     host's AbortError), and when its last subscriber leaves.
//
// Plain TS; useWatch.ts is the Vue composable on top.

import { kubeResourcePath, type KubeObject, type KubeResourceRef, type ProviderFetch } from './kube'

export type WatchEventType = 'ADDED' | 'MODIFIED' | 'DELETED'

export interface WatchEvent<T extends KubeObject = KubeObject> {
  type: WatchEventType
  object: T
}

// WatchTarget is one collection: a resource in one workspace, optionally one
// namespace of it and the objects matching selectors. A single object is
// fieldSelector "metadata.name=<name>".
export interface WatchTarget {
  cluster: string
  ref: KubeResourceRef
  namespace?: string
  labelSelector?: string
  fieldSelector?: string
}

// connecting: no list yet. live: listed and watching. reconnecting: the
// watch failed or ended and is being opened again. paused: the tab is
// hidden. stopped: the context ended; nothing more will arrive.
export type WatchPhase = 'connecting' | 'live' | 'reconnecting' | 'paused' | 'stopped'

export interface WatchListener<T extends KubeObject = KubeObject> {
  // onSync is the whole collection after a list: the first one, and again
  // after a relist that changed something.
  onSync?: (items: T[]) => void
  // onEvent is one change, already applied: items is the collection after it.
  onEvent?: (event: WatchEvent<T>, items: T[]) => void
  // onError is the failure the stream is retrying past, and null once a list
  // or watch succeeds again.
  onError?: (error: Error | null) => void
  onPhase?: (phase: WatchPhase) => void
}

export class WatchError extends Error {
  readonly name = 'WatchError'
  readonly status: number
  readonly reason: string

  constructor(status: number, reason: string, message: string) {
    super(message || `watch failed with HTTP ${status}`)
    this.status = status
    this.reason = reason
  }
}

// VisibilitySource is the document's visibility, injectable for tests.
export interface VisibilitySource {
  hidden(): boolean
  subscribe(onChange: () => void): () => void
}

export interface WatchHubOptions {
  // Delays of the retry backoff: initial, doubled per failure up to max.
  backoffInitialMs?: number
  backoffMaxMs?: number
  // pauseAfterMs is how long the tab stays hidden before the watch closes.
  pauseAfterMs?: number
  visibility?: VisibilitySource | null
  random?: () => number
  setTimer?: (callback: () => void, ms: number) => unknown
  clearTimer?: (handle: unknown) => void
}

export interface WatchHub {
  subscribe<T extends KubeObject = KubeObject>(target: WatchTarget, listener: WatchListener<T>): () => void
  // streams is how many streams are open (for tests and diagnostics).
  streams(): number
}

const documentVisibility: VisibilitySource | null = typeof document === 'undefined' ? null : {
  hidden: () => document.visibilityState === 'hidden',
  subscribe(onChange) {
    document.addEventListener('visibilitychange', onChange)
    return () => document.removeEventListener('visibilitychange', onChange)
  },
}

// watchKey names a stream: equal targets share one.
export function watchKey(target: WatchTarget): string {
  const { group, version, resource } = target.ref
  return JSON.stringify([target.cluster, group, version, resource, target.namespace ?? '', target.labelSelector ?? '', target.fieldSelector ?? ''])
}

export function watchCollectionPath(target: WatchTarget, query: Record<string, string> = {}): string {
  const path = kubeResourcePath(target.cluster, target.ref, { namespace: target.namespace })
  const params = new URLSearchParams()
  if (target.labelSelector) params.set('labelSelector', target.labelSelector)
  if (target.fieldSelector) params.set('fieldSelector', target.fieldSelector)
  for (const [key, value] of Object.entries(query)) params.set(key, value)
  const text = params.toString()
  return text ? `${path}?${text}` : path
}

function objectKey(object: KubeObject): string {
  return `${object.metadata?.namespace ?? ''}/${object.metadata?.name ?? ''}`
}

function isAbortError(error: unknown): boolean {
  return !!error && typeof error === 'object' && (error as { name?: string }).name === 'AbortError'
}

interface StatusBody { kind?: string; code?: number; reason?: string; message?: string }

async function errorFromResponse(response: Response): Promise<WatchError> {
  let body: StatusBody | null = null
  try {
    body = (await response.json()) as StatusBody
  } catch {
    body = null
  }
  return new WatchError(response.status, body?.reason ?? '', body?.message ?? '')
}

function isGone(error: unknown): boolean {
  return error instanceof WatchError && (error.status === 410 || error.reason === 'Expired' || error.reason === 'Gone')
}

class Stream {
  readonly listeners = new Set<WatchListener>()
  private readonly items = new Map<string, KubeObject>()
  private snapshot: KubeObject[] | null = null
  private resourceVersion = ''
  private synced = false
  private phase: WatchPhase = 'connecting'
  private error: Error | null = null
  private stopped = false
  private paused = false
  private request: AbortController | null = null
  private wake: (() => void) | null = null
  private unsubscribeVisibility: (() => void) | null = null
  private pauseTimer: unknown = null
  private attempt = 0

  constructor(
    private readonly fetch: ProviderFetch,
    private readonly target: WatchTarget,
    private readonly options: Required<Omit<WatchHubOptions, 'visibility'>> & { visibility: VisibilitySource | null },
    private readonly onEnd: () => void,
  ) {}

  start() {
    const visibility = this.options.visibility
    if (visibility) {
      this.unsubscribeVisibility = visibility.subscribe(() => this.visibilityChanged())
      this.paused = visibility.hidden()
    }
    void this.run()
  }

  add(listener: WatchListener) {
    this.listeners.add(listener)
    // A late subscriber starts from what the stream already has.
    queueMicrotask(() => {
      if (!this.listeners.has(listener)) return
      listener.onPhase?.(this.phase)
      if (this.synced) listener.onSync?.(this.list())
      if (this.error) listener.onError?.(this.error)
    })
  }

  remove(listener: WatchListener) {
    this.listeners.delete(listener)
    if (!this.listeners.size) this.stop()
  }

  stop() {
    if (this.stopped) return
    this.stopped = true
    this.unsubscribeVisibility?.()
    if (this.pauseTimer !== null) this.options.clearTimer(this.pauseTimer)
    this.request?.abort()
    this.wake?.()
    this.setPhase('stopped')
    this.onEnd()
  }

  private list(): KubeObject[] {
    this.snapshot ??= [...this.items.values()]
    return this.snapshot
  }

  private setPhase(phase: WatchPhase) {
    if (this.phase === phase) return
    this.phase = phase
    for (const listener of [...this.listeners]) listener.onPhase?.(phase)
  }

  private setError(error: Error | null) {
    if (this.error === error || (!this.error && !error)) return
    this.error = error
    for (const listener of [...this.listeners]) listener.onError?.(error)
  }

  private visibilityChanged() {
    if (this.stopped || !this.options.visibility) return
    if (this.options.visibility.hidden()) {
      if (this.pauseTimer !== null) return
      this.pauseTimer = this.options.setTimer(() => {
        this.pauseTimer = null
        if (this.stopped || !this.options.visibility?.hidden()) return
        this.paused = true
        this.request?.abort()
      }, this.options.pauseAfterMs)
      return
    }
    if (this.pauseTimer !== null) {
      this.options.clearTimer(this.pauseTimer)
      this.pauseTimer = null
    }
    if (this.paused) {
      this.paused = false
      this.attempt = 0
      this.wake?.()
    }
  }

  // sleep waits ms, or until woken by a visibility change or stop.
  private sleep(ms: number): Promise<void> {
    return new Promise(resolve => {
      const handle = this.options.setTimer(() => { this.wake = null; resolve() }, ms)
      this.wake = () => {
        this.options.clearTimer(handle)
        this.wake = null
        resolve()
      }
    })
  }

  private waitForVisible(): Promise<void> {
    return new Promise(resolve => { this.wake = () => { this.wake = null; resolve() } })
  }

  private backoff(): number {
    const base = Math.min(this.options.backoffMaxMs, this.options.backoffInitialMs * 2 ** this.attempt)
    this.attempt++
    // ±20%, so streams that failed together do not retry together.
    return Math.round(base * (0.8 + 0.4 * this.options.random()))
  }

  private async run() {
    while (!this.stopped) {
      // The first list happens even in a hidden tab: a page needs something
      // to show when it is brought back.
      if (this.paused && this.synced) {
        this.setPhase('paused')
        await this.waitForVisible()
        continue
      }
      try {
        if (!this.resourceVersion) await this.relist()
        if (this.stopped) return
        if (this.paused) continue
        this.setPhase('live')
        const outcome = await this.watch()
        if (this.stopped) return
        if (outcome === 'quick') await this.sleep(this.backoff())
        else this.attempt = 0
        if (!this.stopped && !this.paused) this.setPhase('reconnecting')
      } catch (error) {
        if (this.stopped) return
        if (isAbortError(error)) {
          // Our own abort is a pause; anyone else's is the context ending.
          if (this.paused) continue
          this.stop()
          return
        }
        if (isGone(error)) {
          this.resourceVersion = ''
          continue
        }
        this.setError(error instanceof Error ? error : new Error(String(error)))
        this.setPhase(this.synced ? 'reconnecting' : 'connecting')
        await this.sleep(this.backoff())
      }
    }
  }

  private async relist() {
    const controller = new AbortController()
    this.request = controller
    const response = await this.fetch(watchCollectionPath(this.target), {
      headers: { Accept: 'application/json' },
      signal: controller.signal,
    })
    if (!response.ok) throw await errorFromResponse(response)
    const list = (await response.json()) as { items?: KubeObject[]; metadata?: { resourceVersion?: string } }
    if (this.stopped) return
    const next = new Map<string, KubeObject>()
    for (const item of list.items ?? []) next.set(objectKey(item), item)
    let changed = !this.synced || next.size !== this.items.size
    if (!changed) {
      for (const [key, item] of next) {
        if (this.items.get(key)?.metadata?.resourceVersion !== item.metadata?.resourceVersion) {
          changed = true
          break
        }
      }
    }
    this.items.clear()
    for (const [key, item] of next) this.items.set(key, item)
    this.resourceVersion = list.metadata?.resourceVersion ?? ''
    this.synced = true
    this.setError(null)
    if (!changed) return
    this.snapshot = null
    const items = this.list()
    for (const listener of [...this.listeners]) listener.onSync?.(items)
  }

  // watch reads one watch request to its end. It resolves 'quick' when the
  // server ended it at once with nothing in it (to back off instead of
  // spinning), 'done' otherwise.
  private async watch(): Promise<'quick' | 'done'> {
    const controller = new AbortController()
    this.request = controller
    const response = await this.fetch(watchCollectionPath(this.target, {
      watch: '1',
      resourceVersion: this.resourceVersion,
      allowWatchBookmarks: 'true',
    }), { headers: { Accept: 'application/json' }, signal: controller.signal })
    if (!response.ok) throw await errorFromResponse(response)
    if (!response.body) throw new WatchError(response.status, '', 'the watch response has no body')
    this.setError(null)
    const reader = response.body.getReader()
    const decoder = new TextDecoder()
    let buffer = ''
    let lines = 0
    let ended = false
    try {
      for (;;) {
        const { value, done } = await reader.read()
        if (done) break
        buffer += decoder.decode(value, { stream: true })
        let newline: number
        while ((newline = buffer.indexOf('\n')) >= 0) {
          const line = buffer.slice(0, newline).trim()
          buffer = buffer.slice(newline + 1)
          if (!line) continue
          if (this.line(line)) lines++
          if (this.stopped) return 'done'
        }
      }
      const rest = (buffer + decoder.decode()).trim()
      if (rest) {
        if (this.line(rest)) lines++
      }
      ended = true
    } finally {
      // Leaving early (an ERROR event, a line that is not JSON) closes the
      // request rather than leaving it open unread.
      if (!ended) controller.abort()
    }
    return lines ? 'done' : 'quick'
  }

  private line(text: string): boolean {
    let event: { type?: string; object?: KubeObject & StatusBody }
    try {
      event = JSON.parse(text)
    } catch {
      throw new WatchError(200, '', 'the watch sent a line that is not JSON')
    }
    const object = event && typeof event === 'object' ? event.object : undefined
    if (!object) return false
    if (event.type === 'ERROR') {
      throw new WatchError(object.code ?? 500, object.reason ?? '', object.message ?? '')
    }
    const version = object.metadata?.resourceVersion
    if (event.type === 'BOOKMARK') {
      if (version) this.resourceVersion = version
      return true
    }
    if (event.type !== 'ADDED' && event.type !== 'MODIFIED' && event.type !== 'DELETED') return false
    if (version) this.resourceVersion = version
    const key = objectKey(object)
    const current = this.items.get(key)
    if (event.type === 'DELETED') {
      if (!current) return true
      this.items.delete(key)
    } else {
      if (current && version && current.metadata?.resourceVersion === version) return true
      this.items.set(key, object)
    }
    this.snapshot = null
    const items = this.list()
    const applied: WatchEvent = { type: event.type, object }
    for (const listener of [...this.listeners]) listener.onEvent?.(applied, items)
    return true
  }
}

export function createWatchHub(fetch: ProviderFetch, options: WatchHubOptions = {}): WatchHub {
  const resolved = {
    backoffInitialMs: options.backoffInitialMs ?? 1_000,
    backoffMaxMs: options.backoffMaxMs ?? 30_000,
    pauseAfterMs: options.pauseAfterMs ?? 10_000,
    visibility: options.visibility === undefined ? documentVisibility : options.visibility,
    random: options.random ?? Math.random,
    setTimer: options.setTimer ?? ((callback: () => void, ms: number) => setTimeout(callback, ms)),
    clearTimer: options.clearTimer ?? ((handle: unknown) => clearTimeout(handle as ReturnType<typeof setTimeout>)),
  }
  const streams = new Map<string, Stream>()
  return {
    subscribe<T extends KubeObject>(target: WatchTarget, listener: WatchListener<T>) {
      const key = watchKey(target)
      let stream = streams.get(key)
      if (!stream) {
        const created: Stream = new Stream(fetch, target, resolved, () => {
          if (streams.get(key) === created) streams.delete(key)
        })
        stream = created
        streams.set(key, created)
        created.start()
      }
      const own = stream
      const erased = listener as WatchListener
      own.add(erased)
      let done = false
      return () => {
        if (done) return
        done = true
        own.remove(erased)
      }
    },
    streams: () => streams.size,
  }
}

// One hub per fetch: a context's fetch is the unit streams are shared in,
// and ends with it.
const hubs = new WeakMap<ProviderFetch, WatchHub>()

export function watchHubFor(fetch: ProviderFetch): WatchHub {
  let hub = hubs.get(fetch)
  if (!hub) {
    hub = createWatchHub(fetch)
    hubs.set(fetch, hub)
  }
  return hub
}

// watchCollection subscribes listener to target through fetch's shared hub.
// It returns the unsubscribe.
export function watchCollection<T extends KubeObject = KubeObject>(fetch: ProviderFetch, target: WatchTarget, listener: WatchListener<T>): () => void {
  return watchHubFor(fetch).subscribe(target, listener)
}

export interface WatchChangesOptions {
  debounceMs?: number
  // onError hears whether any of the streams is failing (true) or all are
  // well again (false): a page may fall back to reading on a timer meanwhile.
  onError?: (failing: boolean) => void
}

// watchChanges calls onChange, at most once per debounceMs, after any change
// to any of targets once each has listed: for a page that reads its data its
// own way and only needs to know when to read again. It returns the stop.
export function watchChanges(
  fetch: ProviderFetch,
  targets: WatchTarget[],
  onChange: () => void,
  options: WatchChangesOptions = {},
): () => void {
  const debounceMs = options.debounceMs ?? 250
  let timer: ReturnType<typeof setTimeout> | undefined
  let stopped = false
  const fire = () => {
    if (stopped || timer !== undefined) return
    timer = setTimeout(() => {
      timer = undefined
      if (!stopped) onChange()
    }, debounceMs)
  }
  const failing = new Set<number>()
  const stops = targets.map((target, index) => {
    let first = true
    return watchCollection(fetch, target, {
      // The first list is what the page has already read.
      onSync: () => { if (first) first = false; else fire() },
      onEvent: fire,
      onError: error => {
        const before = failing.size > 0
        if (error) failing.add(index)
        else failing.delete(index)
        if (!stopped && before !== failing.size > 0) options.onError?.(failing.size > 0)
      },
    })
  })
  return () => {
    stopped = true
    if (timer !== undefined) clearTimeout(timer)
    for (const stop of stops) stop()
  }
}
