// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// A server-sent-event reader over fetch. EventSource cannot carry the bearer
// the console's fetch adds, so the session's `events` verb is read as a
// streaming body and cut into frames here.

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
    sawField = true
    if (field === 'id') id = value
    else if (field === 'event') event = value
    else if (field === 'data') data.push(value)
  }
  if (!sawField) return null
  return { id, event, data: data.join('\n') }
}

// readSSE yields the frames of a text/event-stream body until it ends.
export async function* readSSE(body: ReadableStream<Uint8Array>, signal?: AbortSignal): AsyncGenerator<SSEFrame> {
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
        const frame = parseSSEFrame(raw)
        if (signal?.aborted) return
        if (frame) yield frame
      }
    }
    if (signal?.aborted) return
    buffer += decoder.decode()
    const last = parseSSEFrame(buffer)
    if (last) yield last
  } finally {
    signal?.removeEventListener('abort', onAbort)
    if (!finished) {
      void reader.cancel().catch(() => {})
    }
    try { reader.releaseLock() } catch { /* already released */ }
  }
}
