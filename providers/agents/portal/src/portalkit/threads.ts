/**
 * Canonical thread entry envelope and host normalizer for Threads.
 *
 * Every field is bounded and validated as plain text before rendering.
 */
export interface ThreadQuickAction {
  id: string
  label: string
  tone: 'primary' | 'danger' | 'neutral'
  body: Record<string, string>
}

export interface ThreadDecision {
  summary: string
  quick?: ThreadQuickAction[]
}

export interface ThreadEntry {
  version: 1
  id: string
  kind: 'decision' | 'conversation'
  title: string
  agent: { name: string; displayName?: string }
  origin: string
  lastActivityAt: string
  openSubPath: string
  decision?: ThreadDecision
  unread?: boolean
  preview?: string
}

const CONTROL_CHARS = /[\u0000-\u001f\u007f-\u009f]/u

function plainObject(value: unknown): value is Record<string, unknown> {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return false
  const proto = Object.getPrototypeOf(value)
  return proto === Object.prototype || proto === null
}

function cleanText(value: unknown, maxLen: number): string | null {
  if (typeof value !== 'string') return null
  const trimmed = value.replace(/[\r\n\t]+/g, ' ').trim()
  if (!trimmed || CONTROL_CHARS.test(trimmed)) return null
  return trimmed.slice(0, maxLen)
}

function validSubPath(value: unknown): string | null {
  if (typeof value !== 'string') return null
  const trimmed = value.trim()
  if (!trimmed || trimmed.length > 512 || CONTROL_CHARS.test(trimmed)) return null
  if (trimmed.startsWith('//') || /^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(trimmed)) return null
  const withoutHash = trimmed.replace(/^#\/?/, '')
  const segments = withoutHash.split('?')[0]!.split('/')
  if (segments.some(seg => seg === '..')) return null
  return trimmed
}

function validQuickAction(value: unknown): ThreadQuickAction | null {
  if (!plainObject(value)) return null
  const id = cleanText(value.id, 64)
  const label = cleanText(value.label, 48)
  const tone = value.tone
  if (!id || !label) return null
  if (tone !== 'primary' && tone !== 'danger' && tone !== 'neutral') return null
  if (!plainObject(value.body)) return null
  const body: Record<string, string> = {}
  const keys = Object.keys(value.body)
  if (keys.length > 16) return null
  for (const key of keys) {
    if (!key || key.length > 64 || CONTROL_CHARS.test(key)) return null
    const val = value.body[key]
    if (typeof val !== 'string' || val.length > 256 || CONTROL_CHARS.test(val)) return null
    body[key] = val
  }
  return { id, label, tone, body }
}

export function normalizeThreadEntry(value: unknown): ThreadEntry | null {
  try {
    if (!plainObject(value)) return null
    if (value.version !== 1) return null
    const id = cleanText(value.id, 256)
    const kind = value.kind
    const title = cleanText(value.title, 160)
    const origin = typeof value.origin === 'string'
      ? (value.origin.replace(/[\r\n\t]+/g, ' ').trim().slice(0, 80))
      : null
    const openSubPath = validSubPath(value.openSubPath)
    if (!id || (kind !== 'decision' && kind !== 'conversation') || !title || origin === null || !openSubPath) {
      return null
    }
    if (CONTROL_CHARS.test(origin)) return null
    if (typeof value.lastActivityAt !== 'string' || Number.isNaN(Date.parse(value.lastActivityAt))) {
      return null
    }
    if (!plainObject(value.agent)) return null
    const agentName = cleanText(value.agent.name, 253)
    if (!agentName) return null
    const agentDisplayName = value.agent.displayName !== undefined
      ? cleanText(value.agent.displayName, 128) ?? undefined
      : undefined

    const entry: ThreadEntry = {
      version: 1,
      id,
      kind,
      title,
      agent: { name: agentName, ...(agentDisplayName ? { displayName: agentDisplayName } : {}) },
      origin,
      lastActivityAt: value.lastActivityAt,
      openSubPath,
    }

    if (kind === 'decision') {
      if (!plainObject(value.decision)) return null
      const summary = cleanText(value.decision.summary, 160)
      if (!summary) return null
      const quick: ThreadQuickAction[] = []
      if (value.decision.quick !== undefined) {
        if (!Array.isArray(value.decision.quick) || value.decision.quick.length > 3) return null
        for (const item of value.decision.quick) {
          const valid = validQuickAction(item)
          if (!valid) return null
          quick.push(valid)
        }
      }
      entry.decision = { summary, ...(quick.length ? { quick } : {}) }
    } else {
      if (typeof value.unread === 'boolean') entry.unread = value.unread
      if (value.preview !== undefined && value.preview !== null) {
        const preview = cleanText(value.preview, 160)
        if (preview) entry.preview = preview
      }
    }

    return entry
  } catch {
    return null
  }
}

export function normalizeThreadsResponse(payload: unknown): { items: ThreadEntry[]; dropped: number } {
  if (!plainObject(payload) || !Array.isArray(payload.items)) {
    return { items: [], dropped: 0 }
  }
  const items: ThreadEntry[] = []
  let dropped = 0
  for (const raw of payload.items) {
    const normalized = normalizeThreadEntry(raw)
    if (normalized) items.push(normalized)
    else dropped++
  }
  return { items, dropped }
}
