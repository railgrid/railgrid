// What the Preview tab makes of the development runtime: its Instance's
// status (development-status answers the infrastructure Instance's status as
// it is) and the log stream's text.

export type StatusTone = 'success' | 'warning' | 'danger' | 'muted' | null

export interface DevelopmentStatusSummary {
  phase: string
  label: string
  tone: StatusTone
  messages: string[]
  components: string[]
}

interface InstanceCondition {
  type?: unknown
  status?: unknown
  reason?: unknown
  message?: unknown
}

function str(value: unknown): string {
  return typeof value === 'string' ? value.trim() : ''
}

function toneFor(phase: string): StatusTone {
  const p = phase.toLowerCase()
  if (['ready', 'running', 'active', 'healthy', 'succeeded'].includes(p)) return 'success'
  if (['failed', 'error', 'degraded', 'invalid'].includes(p)) return 'danger'
  if (!p || p === 'unknown') return 'muted'
  return 'warning'
}

// developmentStatusSummary reads the Instance status the verb answers: its
// phase, its message, the conditions that are not True, and the development
// component names (developmentComponents, and status.components when the
// Template reports them).
export function developmentStatusSummary(status: Record<string, unknown> | null | undefined): DevelopmentStatusSummary {
  if (!status || typeof status !== 'object') {
    return { phase: 'Unknown', label: 'Status not read yet', tone: 'muted', messages: [], components: [] }
  }
  const phase = str(status.phase) || 'Pending'
  const messages: string[] = []
  const message = str(status.message)
  if (message) messages.push(message)
  const conditions = Array.isArray(status.conditions) ? status.conditions as InstanceCondition[] : []
  for (const condition of conditions) {
    if (str(condition.status) === 'True') continue
    const text = str(condition.message) || str(condition.reason)
    const type = str(condition.type)
    if (text && !messages.includes(text)) messages.push(type ? `${type}: ${text}` : text)
  }
  const network = str(status.railgridNetworkPhase)
  // developmentComponents is the add-on's own list: the components the
  // logs and restart verbs take. An Instance status that lists its own
  // components adds to it.
  const named = Array.isArray(status.developmentComponents)
    ? status.developmentComponents.filter((name): name is string => typeof name === 'string' && name !== '')
    : []
  const listed = status.components && typeof status.components === 'object' && !Array.isArray(status.components)
    ? Object.keys(status.components as Record<string, unknown>)
    : []
  const components = [...new Set([...named, ...listed])].sort()
  const label = network && network !== phase ? `${phase} · network ${network}` : phase
  return { phase, label, tone: toneFor(phase), messages: messages.slice(0, 4), components }
}

// The log panel keeps the most recent output only.
export const MAX_LOG_CHARS = 200_000

export interface LogBuffer {
  text: string
  truncated: boolean
}

export function emptyLogBuffer(): LogBuffer {
  return { text: '', truncated: false }
}

// appendLogText adds a chunk of the stream, dropping the oldest whole lines
// once the buffer is over its bound.
export function appendLogText(buffer: LogBuffer, chunk: string, max = MAX_LOG_CHARS): LogBuffer {
  if (!chunk) return buffer
  let text = buffer.text + chunk
  let truncated = buffer.truncated
  if (text.length > max) {
    const cut = text.length - max
    const newline = text.indexOf('\n', cut)
    text = newline >= 0 && newline < text.length - 1 ? text.slice(newline + 1) : text.slice(cut)
    truncated = true
  }
  return { text, truncated }
}
