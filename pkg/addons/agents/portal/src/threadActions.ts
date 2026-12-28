import { sessionLabel, type Item, type RailgridContext, type Session } from './types'

export type MoveThreadTarget =
  | { kind: 'project'; name: string }
  | { kind: 'folder'; name: string }
  | { kind: 'none' }

export function threadKey(agentName: string, sessionID: string): string {
  return `${agentName}:${sessionID}`
}

export function isSessionCreator(
  createdBy: string | undefined,
  user: { id?: string; email?: string } | null | undefined,
): boolean {
  const owner = (createdBy ?? '').trim()
  if (!owner) return false
  const id = (user?.id ?? '').trim()
  const email = (user?.email ?? '').trim()
  if (!id && !email) return false
  if (id && (owner === id || owner.endsWith(`:${id}`))) return true
  if (email && (owner === email || owner.endsWith(`:${email}`))) return true
  return false
}

export function formatHoverUpdatedTime(iso?: string, now = new Date()): string {
  if (!iso) return ''
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return ''
  const sameYear = date.getFullYear() === now.getFullYear()
  const formatted = new Intl.DateTimeFormat('en-US', {
    month: 'short',
    day: 'numeric',
    ...(sameYear ? {} : { year: 'numeric' }),
    hour: 'numeric',
    minute: '2-digit',
  }).format(date)
  return `Updated ${formatted}`
}

export function buildThreadHref(
  ctx: Pick<RailgridContext, 'basePath' | 'hrefFor'>,
  agentName: string,
  sessionID: string,
): string {
  const rel = `threads/${encodeURIComponent(agentName)}/${encodeURIComponent(sessionID)}`
  const href = ctx.hrefFor?.({ addon: 'agents', path: rel })
    || `${(ctx.basePath || '').replace(/\/+$/, '')}/${rel}`
  if (/^https?:\/\//.test(href)) return href
  if (typeof window !== 'undefined' && window.location?.origin) {
    return `${window.location.origin}${href.startsWith('/') ? '' : '/'}${href}`
  }
  return href
}

export function formatTranscriptMarkdown(
  session: Pick<Session, 'id' | 'title'>,
  items: readonly Item[],
): string {
  const heading = `# ${sessionLabel(session)}`
  const blocks: string[] = []
  for (const item of items) {
    const text = (item.content ?? '').trim()
    if (!text) continue
    if (item.type === 'user_message' || item.role === 'user') {
      blocks.push(`## User\n\n${text}`)
    } else if ((item.type === 'agent_message' || item.role === 'assistant') && item.phase !== 'commentary') {
      blocks.push(`## Assistant\n\n${text}`)
    }
  }
  return blocks.length ? `${heading}\n\n${blocks.join('\n\n')}` : heading
}

export async function copyTextToClipboard(text: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text)
      return true
    } catch {
      // Fall through to execCommand fallback in case clipboard permission or secure context blocks it.
    }
  }
  if (typeof document === 'undefined' || !document.body) return false
  try {
    const area = document.createElement('textarea')
    area.value = text
    area.setAttribute('readonly', '')
    area.style.position = 'fixed'
    area.style.opacity = '0'
    area.style.pointerEvents = 'none'
    document.body.appendChild(area)
    area.select()
    const ok = document.execCommand('copy')
    document.body.removeChild(area)
    return ok
  } catch {
    return false
  }
}

export function buildMoveSessionSettings(
  session: Pick<Session, 'settings'>,
  resolvedProject: string | null,
  target: MoveThreadTarget,
): Record<string, unknown> {
  const next: Record<string, unknown> = { ...(session.settings ?? {}) }
  if (target.kind === 'project') {
    next.project = target.name
    next.projects = [target.name]
    delete next.projectUnlinked
    delete next.folder
    delete next.hidden
    return next
  }
  if (target.kind === 'folder') {
    next.folder = target.name
    delete next.hidden
    if (resolvedProject || next.project || (Array.isArray(next.projects) && next.projects.length)) {
      delete next.project
      delete next.projects
      next.projectUnlinked = true
    }
    return next
  }
  delete next.folder
  if (resolvedProject || next.project || (Array.isArray(next.projects) && next.projects.length)) {
    delete next.project
    delete next.projects
    next.projectUnlinked = true
  }
  return next
}
