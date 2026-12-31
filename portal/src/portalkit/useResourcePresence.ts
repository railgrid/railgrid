// Shared live resource presence core and Vue composable.
// Uses only relative imports so hack/compose-addon-portal.sh bundles it cleanly.

import { computed, onBeforeUnmount, ref, watch, type ComputedRef, type Ref, type WatchSource } from 'vue'
import type { PresenceState, PresenceViewer } from './PresenceStack.vue'
import { pickPeerColor, sanitizePeerColor } from './presenceColor.ts'
import { openSSEStream, type SSEFetch, type SSEStreamHandle } from './sseStream.ts'

export type { PresenceState, PresenceViewer }

export interface RawPresencePeer {
  peerId: string
  actor: string
  displayName?: string
  color?: string
  focus?: unknown
  updatedAt?: string
}

export interface ResolvedRemotePeer<TFocus> {
  peerId: string
  actor: string
  displayName: string
  color: string
  focus: TFocus | null
  updatedAt: string
  /** True when this peer's latest state arrived on a live delta frame rather than an initial snapshot. */
  isLive?: boolean
}

export interface ResourcePresenceOptions<TFocus> {
  fetch: SSEFetch
  resourceKey: WatchSource<string | null | undefined>
  getStreamUrl: () => string | null
  getUpdateUrl: () => string | null
  getSelfUser?: () => { id?: string; email?: string; name?: string; rbacIdentity?: string } | null
  getInitialFocus?: () => TFocus | null
  parseFocus?: (raw: unknown) => TFocus | null
  formatLocation?: (focus: TFocus | null, peer: ResolvedRemotePeer<TFocus>) => string | undefined
  isJumpable?: (focus: TFocus | null, peer: ResolvedRemotePeer<TFocus>) => boolean
  /** Optional display-name resolver (e.g. backed by useWorkspaceDirectory) applied reactively when building viewers. */
  resolveDisplayName?: (actor: string, fallback: string) => string
  /** Extra fields merged into `input` for stream, focus update, and leave/remove POST payloads (e.g. `{ sessionID }`). */
  extraPayload?: () => Record<string, unknown>
  debounceMs?: number
  onError?: (message: string) => void
  /** Receives non-presence SSE frames (e.g. `comment`, `agent_run`) carried on the same stream. */
  onEvent?: (eventName: string, rawData: string) => void
  /** Called whenever a `snapshot` frame arrives; `reconnected` is true after initial connect. */
  onSnapshot?: (reconnected: boolean) => void
}

export interface ResourcePresenceState<TFocus> {
  localPeerId: string
  selfActor: Ref<string>
  serverClockOffsetMs: Ref<number>
  state: Ref<PresenceState>
  remotePeers: ComputedRef<ResolvedRemotePeer<TFocus>[]>
  remoteViewers: ComputedRef<PresenceViewer[]>
  viewers: ComputedRef<PresenceViewer[]>
  pushFocus: (focus: TFocus | null) => void
  leave: (keepalive?: boolean) => void
  close: () => void
}

export interface ResourcePresenceCore<TFocus> {
  localPeerId: string
  getSelfActor(): string
  getSelfSeed(): string
  getServerClockOffsetMs(): number
  getState(): PresenceState
  getRemotePeers(): ResolvedRemotePeer<TFocus>[]
  getRemoteViewers(): PresenceViewer[]
  getViewers(): PresenceViewer[]
  connect(streamUrl: string, updateUrl: string | null): void
  pushFocus(focus: TFocus | null): void
  setVisible(visible: boolean): void
  setOnline(online: boolean): void
  leave(keepalive?: boolean): void
  close(): void
}

/** Normalize an actor identifier (trim, lowercase, strip `railgrid:` prefix) for stable comparison and hashing. */
export function normalizeActorKey(raw: string | undefined | null): string {
  const trimmed = typeof raw === 'string' ? raw.trim().toLowerCase() : ''
  if (!trimmed) return ''
  if (trimmed.startsWith('railgrid:')) {
    return trimmed.slice('railgrid:'.length).trim()
  }
  return trimmed
}

function makePeerId(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return `peer-${crypto.randomUUID()}`
  }
  return `peer-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`
}

export function formatPeerDisplayName(displayName: string | undefined, actor: string, peerId: string): string {
  let candidate = (displayName ?? '').trim()
  if (candidate.startsWith('railgrid:')) {
    candidate = candidate.slice('railgrid:'.length).trim()
  }
  const cleanActor = actor.startsWith('railgrid:') ? actor.slice('railgrid:'.length).trim() : actor.trim()
  if (!candidate || candidate === cleanActor || candidate === actor.trim()) {
    const fallback = candidate || cleanActor
    if (fallback.includes('@')) {
      const local = fallback.split('@')[0]?.trim()
      if (local) return local
    }
    if (fallback) return fallback
  }
  if (candidate) return candidate
  return peerId
}

export function normalizeRawPeer<TFocus>(
  raw: RawPresencePeer,
  parseFocus?: (value: unknown) => TFocus | null,
): ResolvedRemotePeer<TFocus> | null {
  const peerId = typeof raw.peerId === 'string' ? raw.peerId.trim() : ''
  if (!peerId) return null
  const actor = typeof raw.actor === 'string' ? raw.actor.trim() : ''
  const color = sanitizePeerColor(raw.color, actor || peerId)
  const focus = parseFocus ? parseFocus(raw.focus) : ((raw.focus as TFocus | undefined) ?? null)
  return {
    peerId,
    actor,
    displayName: formatPeerDisplayName(raw.displayName, actor, peerId),
    color,
    focus,
    updatedAt: typeof raw.updatedAt === 'string' ? raw.updatedAt : '',
  }
}

function isNewerTimestamp(next: string, prev: string): boolean {
  const nextMs = next ? Date.parse(next) : Number.NaN
  const prevMs = prev ? Date.parse(prev) : Number.NaN
  if (Number.isFinite(nextMs) && Number.isFinite(prevMs)) {
    return nextMs > prevMs
  }
  return next > prev
}

export function dedupeRemotePeersByActor<TFocus>(
  peers: readonly ResolvedRemotePeer<TFocus>[],
): ResolvedRemotePeer<TFocus>[] {
  const byActor = new Map<string, ResolvedRemotePeer<TFocus>>()
  for (const peer of peers) {
    const key = normalizeActorKey(peer.actor) || peer.peerId
    const prev = byActor.get(key)
    if (!prev) {
      byActor.set(key, peer)
      continue
    }
    const prevHasFocus = prev.focus !== null
    const nextHasFocus = peer.focus !== null
    if ((!prevHasFocus && nextHasFocus) || (prevHasFocus === nextHasFocus && isNewerTimestamp(peer.updatedAt, prev.updatedAt))) {
      byActor.set(key, peer)
    }
  }
  return Array.from(byActor.values()).sort((a, b) => a.displayName.localeCompare(b.displayName))
}

export function buildRemoteViewers<TFocus>(
  peers: readonly ResolvedRemotePeer<TFocus>[],
  formatLocation?: (focus: TFocus | null, peer: ResolvedRemotePeer<TFocus>) => string | undefined,
  isJumpable?: (focus: TFocus | null, peer: ResolvedRemotePeer<TFocus>) => boolean,
  resolveDisplayName?: (actor: string, fallback: string) => string,
): PresenceViewer[] {
  const enriched = resolveDisplayName
    ? peers.map((peer) => {
        const resolved = resolveDisplayName(peer.actor || peer.peerId, peer.displayName).trim()
        return resolved && resolved !== peer.displayName ? { ...peer, displayName: resolved } : peer
      })
    : peers
  const deduped = dedupeRemotePeersByActor(enriched)
  return deduped.map((peer) => ({
    id: peer.actor || peer.peerId,
    actor: peer.actor || peer.peerId,
    name: peer.displayName,
    color: peer.color,
    location: formatLocation ? formatLocation(peer.focus, peer) : undefined,
    jumpable: isJumpable ? isJumpable(peer.focus, peer) : peer.focus !== null,
  }))
}

export function buildPresenceViewers(
  remotes: readonly PresenceViewer[],
  selfActor: string,
  selfSeed: string,
  selfUser?: { id?: string; email?: string; name?: string; rbacIdentity?: string } | null,
): PresenceViewer[] {
  if (remotes.length === 0) return []
  const actor = selfActor || selfUser?.rbacIdentity || selfUser?.email || selfUser?.id || 'self'
  const selfViewer: PresenceViewer = {
    id: `self:${actor}`,
    actor,
    name: 'You',
    isSelf: true,
    color: pickPeerColor(selfSeed),
    jumpable: false,
  }
  return [selfViewer, ...remotes]
}

export function createResourcePresenceCore<TFocus>(
  options: Omit<ResourcePresenceOptions<TFocus>, 'resourceKey'>,
  onChange: () => void,
): ResourcePresenceCore<TFocus> {
  const localPeerId = makePeerId()
  const debounceMs = options.debounceMs ?? 150

  let selfActor = ''
  let serverClockOffsetMs = 0
  let state: PresenceState = 'connecting'
  let peersById = new Map<string, ResolvedRemotePeer<TFocus>>()
  let desiredFocus: TFocus | null = options.getInitialFocus?.() ?? null
  let lastSentStateJson = ''
  let activeStreamUrl: string | null = null
  let activeUpdateUrl: string | null = null
  let activeExtra: Record<string, unknown> = {}
  let activeExtraJson = '{}'
  let streamHandle: SSEStreamHandle | null = null
  let focusTimer: ReturnType<typeof setTimeout> | null = null
  let visible = typeof document === 'undefined' ? true : document.visibilityState === 'visible'
  let online = typeof navigator === 'undefined' ? true : navigator.onLine !== false
  let suspended = false
  let hasSeenSnapshot = false

  function selfSeed(): string {
    const u = options.getSelfUser?.()
    return (
      normalizeActorKey(selfActor)
      || normalizeActorKey(u?.rbacIdentity)
      || normalizeActorKey(u?.email)
      || normalizeActorKey(u?.id)
      || u?.name?.trim().toLowerCase()
      || localPeerId
    )
  }

  function stateJson(focus: TFocus | null, color = pickPeerColor(selfSeed())): string {
    return JSON.stringify({ color, focus: focus ?? null })
  }

  function isSelfPeer(peer: RawPresencePeer | ResolvedRemotePeer<TFocus>): boolean {
    if (peer.peerId === localPeerId) return true
    const peerKey = normalizeActorKey(peer.actor)
    if (!peerKey) return false
    const selfKey = normalizeActorKey(selfActor)
    if (selfKey && peerKey === selfKey) return true
    const u = options.getSelfUser?.()
    if (u) {
      if (u.rbacIdentity && peerKey === normalizeActorKey(u.rbacIdentity)) return true
      if (u.email && peerKey === normalizeActorKey(u.email)) return true
      if (u.id && peerKey === normalizeActorKey(u.id)) return true
    }
    return false
  }

  function clearFocusTimer() {
    if (focusTimer !== null) {
      clearTimeout(focusTimer)
      focusTimer = null
    }
  }

  function snapshotExtra(): { value: Record<string, unknown>; json: string } {
    const raw = options.extraPayload?.()
    if (!raw || typeof raw !== 'object') return { value: {}, json: '{}' }
    const copy = { ...raw }
    const sorted = Object.keys(copy).sort().reduce<Record<string, unknown>>((acc, k) => {
      acc[k] = copy[k]
      return acc
    }, {})
    return { value: copy, json: JSON.stringify(sorted) }
  }

  function sendPost(
    url: string,
    baseInput: Record<string, unknown>,
    keepalive = false,
    extraOverride: Record<string, unknown> = activeExtra,
  ) {
    const input: Record<string, unknown> = { ...extraOverride, ...baseInput }
    void options.fetch(url, {
      method: 'POST',
      keepalive,
      cache: 'no-store',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ input }),
    }).catch(() => undefined)
  }

  function openStream() {
    if (!activeStreamUrl || !visible || !online) return
    streamHandle?.close()
    suspended = false
    state = 'connecting'
    onChange()
    streamHandle = openSSEStream({
      fetch: options.fetch,
      url: activeStreamUrl,
      errorLabel: 'Presence stream',
      body: () => ({
        input: {
          ...activeExtra,
          peerId: localPeerId,
          color: pickPeerColor(selfSeed()),
          ...(desiredFocus != null ? { focus: desiredFocus } : {}),
        },
      }),
      onStateChange(next) {
        if (next === 'connected') {
          state = 'ready'
        } else if (next === 'connecting') {
          state = 'connecting'
        } else {
          state = 'unavailable'
          if (peersById.size > 0) {
            peersById = new Map()
          }
          lastSentStateJson = ''
        }
        onChange()
      },
      onError(err) {
        clearFocusTimer()
        streamHandle = null
        state = 'unavailable'
        if (peersById.size > 0) {
          peersById = new Map()
        }
        lastSentStateJson = ''
        options.onError?.(err.message)
        onChange()
      },
      onEvent(eventName, rawData) {
        if (!rawData) return
        let parsed: Record<string, unknown>
        try {
          parsed = JSON.parse(rawData) as Record<string, unknown>
        } catch {
          return
        }
        if (eventName === 'snapshot') {
          if (typeof parsed.selfActor === 'string' && parsed.selfActor.trim()) {
            selfActor = parsed.selfActor.trim()
          }
          let foundSelf = false
          let selfServerFocus: TFocus | null = null
          let selfServerColor = ''
          let selfServerUpdatedAt = ''
          const rawPeers = Array.isArray(parsed.peers) ? (parsed.peers as RawPresencePeer[]) : []
          const next = new Map<string, ResolvedRemotePeer<TFocus>>()
          for (const raw of rawPeers) {
            const norm = normalizeRawPeer(raw, options.parseFocus)
            if (!norm) continue
            if (norm.peerId === localPeerId) {
              foundSelf = true
              selfServerFocus = norm.focus
              selfServerColor = norm.color
              selfServerUpdatedAt = norm.updatedAt
            }
            if (!isSelfPeer(norm)) {
              norm.isLive = false
              next.set(norm.peerId, norm)
            }
          }
          const serverTimeStr = typeof parsed.serverTime === 'string' && parsed.serverTime.trim()
            ? parsed.serverTime.trim()
            : selfServerUpdatedAt
          if (serverTimeStr) {
            const parsedServerMs = Date.parse(serverTimeStr)
            if (Number.isFinite(parsedServerMs)) {
              serverClockOffsetMs = parsedServerMs - Date.now()
            }
          }
          peersById = next
          state = 'ready'
          lastSentStateJson = foundSelf ? stateJson(selfServerFocus, selfServerColor) : stateJson(null)
          onChange()
          const normalizedDesired = options.parseFocus ? options.parseFocus(desiredFocus) : desiredFocus
          if (stateJson(normalizedDesired) !== lastSentStateJson) {
            syncFocusNow()
          } else {
            lastSentStateJson = stateJson(desiredFocus)
          }
          const isReconnect = hasSeenSnapshot
          hasSeenSnapshot = true
          options.onSnapshot?.(isReconnect)
          return
        }
        if (eventName === 'presence') {
          const action = parsed.action === 'remove' ? 'remove' : 'upsert'
          const peerId = typeof parsed.peerId === 'string' ? parsed.peerId : ''
          if (!peerId) return
          if (action === 'remove') {
            if (peersById.has(peerId)) {
              const next = new Map(peersById)
              next.delete(peerId)
              peersById = next
              onChange()
            }
            return
          }
          const rawPeer = parsed.peer as RawPresencePeer | undefined
          if (!rawPeer) return
          const norm = normalizeRawPeer(rawPeer, options.parseFocus)
          if (!norm || isSelfPeer(norm)) return
          norm.isLive = true
          const next = new Map(peersById)
          next.set(norm.peerId, norm)
          peersById = next
          onChange()
          return
        }
        options.onEvent?.(eventName, rawData)
      },
    })
  }

  function suspend(keepalive = false) {
    clearFocusTimer()
    const hadStream = streamHandle !== null
    streamHandle?.close()
    streamHandle = null
    if (hadStream && activeUpdateUrl) {
      sendPost(activeUpdateUrl, { peerId: localPeerId, remove: true }, keepalive)
    }
    suspended = true
    lastSentStateJson = ''
    if (peersById.size > 0) {
      peersById = new Map()
    }
    onChange()
  }

  function syncFocusNow() {
    clearFocusTimer()
    if (!activeUpdateUrl || suspended || !visible || !online || !streamHandle || lastSentStateJson === '') return
    const color = pickPeerColor(selfSeed())
    const nextJson = stateJson(desiredFocus, color)
    if (nextJson === lastSentStateJson) return
    lastSentStateJson = nextJson
    sendPost(activeUpdateUrl, {
      peerId: localPeerId,
      color,
      focus: desiredFocus ?? {},
    })
  }

  function getRemotePeers(): ResolvedRemotePeer<TFocus>[] {
    return Array.from(peersById.values()).filter((peer) => !isSelfPeer(peer))
  }

  function getRemoteViewers(): PresenceViewer[] {
    return buildRemoteViewers(
      getRemotePeers(),
      options.formatLocation,
      options.isJumpable,
      options.resolveDisplayName,
    )
  }

  function getViewers(): PresenceViewer[] {
    return buildPresenceViewers(getRemoteViewers(), selfActor, selfSeed(), options.getSelfUser?.())
  }

  return {
    localPeerId,
    getSelfActor: () => selfActor,
    getSelfSeed: selfSeed,
    getServerClockOffsetMs: () => serverClockOffsetMs,
    getState: () => state,
    getRemotePeers,
    getRemoteViewers,
    getViewers,
    connect(streamUrl: string, updateUrl: string | null) {
      const nextExtra = snapshotExtra()
      const isResourceSwitch =
        activeStreamUrl !== null &&
        (activeStreamUrl !== streamUrl || activeExtraJson !== nextExtra.json)
      if (
        activeUpdateUrl &&
        streamHandle &&
        (activeUpdateUrl !== updateUrl || activeExtraJson !== nextExtra.json)
      ) {
        sendPost(activeUpdateUrl, { peerId: localPeerId, remove: true }, false, activeExtra)
      }
      clearFocusTimer()
      streamHandle?.close()
      streamHandle = null
      activeStreamUrl = streamUrl
      activeUpdateUrl = updateUrl
      activeExtra = nextExtra.value
      activeExtraJson = nextExtra.json
      selfActor = ''
      serverClockOffsetMs = 0
      hasSeenSnapshot = false
      lastSentStateJson = ''
      desiredFocus = isResourceSwitch ? (options.getInitialFocus?.() ?? null) : (options.getInitialFocus?.() ?? desiredFocus)
      peersById = new Map()
      if (visible && online) {
        openStream()
      } else {
        suspended = true
        onChange()
      }
    },
    pushFocus(focus: TFocus | null) {
      desiredFocus = focus
      if (!activeUpdateUrl || suspended || !visible || !online || !streamHandle || lastSentStateJson === '') return
      const nextJson = stateJson(focus)
      if (nextJson === lastSentStateJson) return
      clearFocusTimer()
      focusTimer = setTimeout(syncFocusNow, debounceMs)
    },
    setVisible(nextVisible: boolean) {
      if (visible === nextVisible && (!nextVisible || !suspended)) return
      visible = nextVisible
      if (!visible) {
        suspend(true)
      } else if (online && activeStreamUrl) {
        openStream()
      }
    },
    setOnline(nextOnline: boolean) {
      if (online === nextOnline) return
      online = nextOnline
      if (!online) {
        suspend(false)
      } else if (visible && activeStreamUrl) {
        openStream()
      }
    },
    leave(keepalive = false) {
      suspend(keepalive)
    },
    close() {
      suspend(false)
      activeStreamUrl = null
      activeUpdateUrl = null
      activeExtra = {}
      activeExtraJson = '{}'
      selfActor = ''
      serverClockOffsetMs = 0
      hasSeenSnapshot = false
      desiredFocus = null
      lastSentStateJson = ''
    },
  }
}

export function useResourcePresence<TFocus>(options: ResourcePresenceOptions<TFocus>): ResourcePresenceState<TFocus> {
  const version = ref(0)
  const state = ref<PresenceState>('connecting')
  const selfActor = ref('')
  const serverClockOffsetMs = ref(0)

  const core = createResourcePresenceCore<TFocus>(options, () => {
    version.value += 1
    state.value = core.getState()
    selfActor.value = core.getSelfActor()
    serverClockOffsetMs.value = core.getServerClockOffsetMs()
  })

  const remotePeers = computed(() => {
    void version.value
    return core.getRemotePeers()
  })
  const remoteViewers = computed(() => {
    void version.value
    return core.getRemoteViewers()
  })
  const viewers = computed(() => {
    void version.value
    return core.getViewers()
  })

  function onVisibilityChange() {
    if (typeof document === 'undefined') return
    core.setVisible(document.visibilityState === 'visible')
  }

  function onPageHide() {
    core.leave(true)
  }

  function onPageShow(event: { persisted?: boolean }) {
    if (!event.persisted || typeof document === 'undefined') return
    core.setVisible(document.visibilityState === 'visible')
  }

  function onOnline() {
    core.setOnline(true)
  }

  function onOffline() {
    core.setOnline(false)
  }

  if (typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', onVisibilityChange)
  }
  if (typeof window !== 'undefined') {
    window.addEventListener('pagehide', onPageHide)
    window.addEventListener('pageshow', onPageShow)
    window.addEventListener('online', onOnline)
    window.addEventListener('offline', onOffline)
  }

  const stopWatch = watch(
    options.resourceKey,
    (key) => {
      if (!key) {
        core.close()
        return
      }
      const streamUrl = options.getStreamUrl()
      if (!streamUrl) {
        core.close()
        return
      }
      core.connect(streamUrl, options.getUpdateUrl())
    },
    { immediate: true },
  )

  onBeforeUnmount(() => {
    stopWatch()
    core.close()
    if (typeof document !== 'undefined') {
      document.removeEventListener('visibilitychange', onVisibilityChange)
    }
    if (typeof window !== 'undefined') {
      window.removeEventListener('pagehide', onPageHide)
      window.removeEventListener('pageshow', onPageShow)
      window.removeEventListener('online', onOnline)
      window.removeEventListener('offline', onOffline)
    }
  })

  return {
    localPeerId: core.localPeerId,
    selfActor,
    serverClockOffsetMs,
    state,
    remotePeers,
    remoteViewers,
    viewers,
    pushFocus: core.pushFocus,
    leave: core.leave,
    close: core.close,
  }
}
