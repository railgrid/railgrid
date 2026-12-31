// Shared POST SSE streaming client with exponential backoff and clean abort.
// Uses no external imports so hack/compose-addon-portal.sh bundles it cleanly.

export interface SSEFrame {
  id?: string
  event?: string
  data: string
}

// parseSSEFrame reads one frame (the text between two blank lines). A frame
// of comments only (the server's keepalive) is null.
export function parseSSEFrame(raw: string): SSEFrame | null {
  let id: string | undefined
  let event: string | undefined
  const data: string[] = []
  let sawField = false
  for (const line of raw.split(/\r?\n/)) {
    if (line === '' || line.startsWith(':')) continue
    const colon = line.indexOf(':')
    const field = colon < 0 ? line : line.slice(0, colon)
    let value = colon < 0 ? '' : line.slice(colon + 1)
    if (value.startsWith(' ')) value = value.slice(1)
    if (field === 'id') {
      id = value
      sawField = true
    } else if (field === 'event') {
      event = value
      sawField = true
    } else if (field === 'data') {
      data.push(value)
      sawField = true
    }
  }
  if (!sawField) return null
  return { id, event, data: data.join('\n') }
}

// readSSE yields the frames of a text/event-stream body until it ends.
export async function* readSSE(
  body: ReadableStream<Uint8Array>,
  signal?: AbortSignal,
  onActivity?: () => void,
): AsyncGenerator<SSEFrame> {
  const reader = body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''
  let finished = false
  const onAbort = () => { void reader.cancel().catch(() => {}) }
  signal?.addEventListener('abort', onAbort, { once: true })
  try {
    if (signal?.aborted) return
    for (;;) {
      if (signal?.aborted) return
      const { value, done } = await reader.read()
      if (done) {
        finished = true
        break
      }
      if (signal?.aborted) return
      buffer += decoder.decode(value, { stream: true })
      for (;;) {
        const match = /\r?\n\r?\n/.exec(buffer)
        if (!match) break
        const raw = buffer.slice(0, match.index)
        buffer = buffer.slice(match.index + match[0].length)
        if (signal?.aborted) return
        const frame = parseSSEFrame(raw)
        if (frame !== null || raw.split(/\r?\n/).some((line) => line.startsWith(':'))) {
          onActivity?.()
        }
        if (frame) yield frame
      }
    }
    if (signal?.aborted) return
    buffer += decoder.decode()
    const last = parseSSEFrame(buffer)
    if (last) {
      onActivity?.()
      yield last
    }
  } finally {
    signal?.removeEventListener('abort', onAbort)
    if (!finished) {
      void reader.cancel().catch(() => {})
    }
    try { reader.releaseLock() } catch { /* already released */ }
  }
}

export interface SSEStreamError {
  status: number
  code: string
  message: string
  retryable: boolean
}

export type SSEStreamState = 'connecting' | 'connected' | 'reconnecting'

export type SSEFetch = (input: string, init?: RequestInit) => Promise<Response>

export interface SSEStreamOptions {
  fetch: SSEFetch
  url: string
  body: () => unknown
  headers?: Record<string, string>
  errorLabel?: string
  onEvent: (eventName: string, data: string) => void
  onStateChange?: (state: SSEStreamState) => void
  onError?: (err: SSEStreamError) => void
}

export interface SSEStreamHandle {
  reconnectNow(): void
  close(): void
}

export function openSSEStream(options: SSEStreamOptions): SSEStreamHandle {
  let closed = false
  let retryAttempt = 0
  let currentAbort: AbortController | null = null
  let retryTimer: ReturnType<typeof setTimeout> | null = null

  function clearTimer() {
    if (retryTimer !== null) {
      clearTimeout(retryTimer)
      retryTimer = null
    }
  }

  function scheduleReconnect() {
    if (closed) return
    clearTimer()
    options.onStateChange?.('reconnecting')
    const baseMs = Math.min(15000, 400 * Math.pow(2, Math.min(retryAttempt, 6)))
    const jitterMs = Math.floor(Math.random() * 250)
    retryAttempt = Math.min(retryAttempt + 1, 6)
    retryTimer = setTimeout(() => {
      void connect()
    }, baseMs + jitterMs)
  }

  async function connect() {
    if (closed) return
    clearTimer()
    currentAbort?.abort()
    const abort = new AbortController()
    currentAbort = abort
    options.onStateChange?.(retryAttempt === 0 ? 'connecting' : 'reconnecting')

    try {
      const res = await options.fetch(options.url, {
        method: 'POST',
        cache: 'no-store',
        headers: {
          'Content-Type': 'application/json',
          Accept: 'text/event-stream',
          ...(options.headers ?? {}),
        },
        body: JSON.stringify(options.body()),
        signal: abort.signal,
      })
      if (closed || abort.signal.aborted) return

      if (!res.ok || !res.body) {
        let code = `http_${res.status}`
        let message = `${options.errorLabel || 'Stream'} error (${res.status})`
        let retryable = res.status >= 500 || res.status === 429 || res.status === 408
        try {
          const text = await res.text()
          if (closed || abort.signal.aborted) return
          if (text.trim()) {
            const parsed = JSON.parse(text) as { error?: { code?: string; message?: string; retryable?: boolean } }
            if (parsed.error?.code) code = parsed.error.code
            if (parsed.error?.message) message = parsed.error.message
            if (typeof parsed.error?.retryable === 'boolean') retryable = parsed.error.retryable
          }
        } catch {
          if (closed || abort.signal.aborted) return
        }
        if (res.status >= 400 && res.status < 500 && !retryable) {
          closed = true
          options.onError?.({ status: res.status, code, message, retryable: false })
          return
        }
        scheduleReconnect()
        return
      }

      const contentType = res.headers.get('content-type')?.toLowerCase() ?? ''
      if (!contentType.includes('text/event-stream')) {
        void res.body.cancel().catch(() => {})
        scheduleReconnect()
        return
      }

      options.onStateChange?.('connected')

      let receivedActivity = false
      const markActivity = () => {
        if (!receivedActivity) {
          receivedActivity = true
          retryAttempt = 0
        }
      }
      for await (const frame of readSSE(res.body, abort.signal, markActivity)) {
        if (closed || abort.signal.aborted) break
        markActivity()
        if (frame.data.length > 0) {
          options.onEvent(frame.event ?? 'message', frame.data)
        }
      }
      if (!closed && !abort.signal.aborted) {
        scheduleReconnect()
      }
    } catch {
      if (!closed && !abort.signal.aborted) {
        scheduleReconnect()
      }
    }
  }

  void connect()

  return {
    reconnectNow() {
      if (closed) return
      retryAttempt = 0
      void connect()
    },
    close() {
      closed = true
      clearTimer()
      currentAbort?.abort()
      currentAbort = null
    },
  }
}
