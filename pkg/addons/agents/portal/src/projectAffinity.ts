// Server-persisted and MCP-tool-derived Thread <-> Project affinity for the
// consolidated Studio experience. No client-side intent regexes or localStorage
// source of truth: project binding comes from Session.settings.project and
// live apps__* MCP tool calls / page-context metadata.

import { ref } from 'vue'
import type { Item, Session } from './types'

// Reactive tick bumped whenever any in-memory session-project cache changes so
// computed bindings across AgentDetail, AgentChat, and ProjectsList update immediately.
export const affinityRevision = ref(0)

// In-memory cache keyed by `${cluster}\0${agentName}\0${sessionID}` holds optimistic
// updates and hydrated affinities until the sessions list reflects edit-session.
const sessionProjectCache = new Map<string, string>()

function cacheKey(cluster: string, agentName: string, sessionID: string): string {
  return `${cluster}\0${agentName}\0${sessionID}`
}

export function setSessionProjectCache(cluster: string, agentName: string, sessionID: string, projectName: string | null): void {
  if (!cluster || !agentName || !sessionID) return
  const key = cacheKey(cluster, agentName, sessionID)
  const clean = projectName?.trim() || ''
  if (sessionProjectCache.get(key) === clean) return
  sessionProjectCache.set(key, clean)
  affinityRevision.value++
}

export function clearSessionProjectCache(cluster: string, agentName: string, sessionID: string): void {
  if (!cluster || !agentName || !sessionID) return
  const key = cacheKey(cluster, agentName, sessionID)
  if (!sessionProjectCache.delete(key)) return
  affinityRevision.value++
}

export function getSessionProjectCache(cluster: string, agentName: string, sessionID: string): string | null {
  affinityRevision.value
  if (!cluster || !agentName || !sessionID) return null
  return sessionProjectCache.get(cacheKey(cluster, agentName, sessionID)) || null
}

export function projectFromSession(session?: Pick<Session, 'settings'> | null): string | null {
  if (session?.settings?.projectUnlinked === true) return null
  const raw = session?.settings?.project
  return typeof raw === 'string' && raw.trim() ? raw.trim() : null
}

export function isSessionProjectUnlinked(
  cluster: string,
  agentName: string,
  session?: Pick<Session, 'id' | 'settings'> | null,
): boolean {
  affinityRevision.value
  if (session?.settings?.projectUnlinked === true) return true
  if (!cluster || !agentName || !session?.id) return false
  return sessionProjectCache.get(cacheKey(cluster, agentName, session.id)) === ''
}

export function syncSessionProjectFromServer(
  cluster: string,
  agentName: string,
  session?: Pick<Session, 'id' | 'settings'> | null,
): void {
  if (!cluster || !agentName || !session?.id) return
  if (session.settings?.projectUnlinked === true) {
    setSessionProjectCache(cluster, agentName, session.id, null)
    return
  }
  const proj = projectFromSession(session)
  if (proj && sessionProjectCache.get(cacheKey(cluster, agentName, session.id)) !== '') {
    setSessionProjectCache(cluster, agentName, session.id, proj)
  }
}

export function resolveSessionProject(
  cluster: string,
  agentName: string,
  session: Pick<Session, 'id' | 'settings'> | null | undefined,
): string | null {
  affinityRevision.value
  if (!session?.id) return null
  const cached = sessionProjectCache.get(cacheKey(cluster, agentName, session.id))
  if (cached !== undefined) return cached || null
  return projectFromSession(session)
}

export function listAffinityEntries(cluster: string, agentName: string): Record<string, string> {
  affinityRevision.value
  const out: Record<string, string> = {}
  const prefix = `${cluster}\0${agentName}\0`
  for (const [key, value] of sessionProjectCache.entries()) {
    if (key.startsWith(prefix) && value) {
      out[key.slice(prefix.length)] = value
    }
  }
  return out
}

export function latestSessionForProject(
  cluster: string,
  agentName: string,
  projectName: string,
  sessions: readonly Pick<Session, 'id' | 'updatedAt' | 'settings'>[],
): string | null {
  const ordered = [...sessions].sort((a, b) => (b.updatedAt || '').localeCompare(a.updatedAt || ''))
  for (const session of ordered) {
    if (session.settings?.kind === 'side-question') continue
    if (resolveSessionProject(cluster, agentName, session) === projectName) return session.id
  }
  return null
}

// latestThreadForProject is the most recently updated thread of a project
// among entries (side questions excluded), or null when it has none.
export function latestThreadForProject<T extends { agentName: string; session: Pick<Session, 'id' | 'updatedAt' | 'settings'> }>(
  projectName: string,
  entries: readonly T[],
  projectOf: (entry: T) => string | null,
): T | null {
  const ordered = [...entries].sort((a, b) => (b.session.updatedAt || '').localeCompare(a.session.updatedAt || ''))
  for (const entry of ordered) {
    if (entry.session.settings?.kind === 'side-question') continue
    if (projectOf(entry) === projectName) return entry
  }
  return null
}

const projectPromptHandoffs = new Map<string, { prompt: string; expiresAt: number }>()

export function offerProjectPromptHandoff(cluster: string, projectName: string, prompt: string): void {
  const clean = prompt.trim()
  if (!cluster || !projectName || !clean) return
  projectPromptHandoffs.set(`${cluster}:${projectName}`, { prompt: clean, expiresAt: Date.now() + 30_000 })
}

export function takeProjectPromptHandoff(cluster: string, projectName?: string): string | undefined {
  if (!cluster || !projectName) return undefined
  const key = `${cluster}:${projectName}`
  const entry = projectPromptHandoffs.get(key)
  projectPromptHandoffs.delete(key)
  if (!entry || Date.now() > entry.expiresAt) return undefined
  return entry.prompt
}

export const NEW_PROJECT_PRIMED_DRAFT = 'Create a new project '

const newProjectDraftHandoffs = new Map<string, { draft: string; expiresAt: number }>()

/** Leave a one-shot primed draft when opening Threads from New Project without auto-sending. */
export function offerNewProjectDraftHandoff(cluster: string, draft = NEW_PROJECT_PRIMED_DRAFT): void {
  if (!cluster || !draft.trim()) return
  newProjectDraftHandoffs.set(cluster, { draft, expiresAt: Date.now() + 30_000 })
}

/** Check whether a non-expired New Project draft handoff is waiting for this cluster. */
export function hasNewProjectDraftHandoff(cluster: string): boolean {
  if (!cluster) return false
  const entry = newProjectDraftHandoffs.get(cluster)
  if (!entry) return false
  if (Date.now() > entry.expiresAt) {
    newProjectDraftHandoffs.delete(cluster)
    return false
  }
  return true
}

export function takeNewProjectDraftHandoff(cluster: string): string | undefined {
  if (!cluster) return undefined
  const entry = newProjectDraftHandoffs.get(cluster)
  newProjectDraftHandoffs.delete(cluster)
  if (!entry || Date.now() > entry.expiresAt) return undefined
  return entry.draft
}

const pendingProjectHandoffs = new Map<string, { projectName: string; expiresAt: number }>()

/** Preserve target project binding when redirecting a legacy create-in-project link to Threads. */
export function offerPendingProjectHandoff(cluster: string, projectName: string): void {
  const clean = projectName.trim()
  if (!cluster || !clean) return
  pendingProjectHandoffs.set(cluster, { projectName: clean, expiresAt: Date.now() + 30_000 })
}

export function takePendingProjectHandoff(cluster: string): string | undefined {
  if (!cluster) return undefined
  const entry = pendingProjectHandoffs.get(cluster)
  pendingProjectHandoffs.delete(cluster)
  if (!entry || Date.now() > entry.expiresAt) return undefined
  return entry.projectName
}

export interface ToolProjectSignal {
  project: string
  mutated: boolean
  created: boolean
}

const APPS_MUTATING_TOOLS = new Set([
  'write_file',
  'edit_file',
  'delete_file',
  'sync_development',
  'restart_development',
  'promote_project',
])

const APPS_READ_PROJECT_TOOLS = new Set([
  'get_project',
  'list_files',
  'read_file',
  'development_status',
  'development_logs',
  'list_checkpoints',
])

function tryParseJSON(value: unknown): Record<string, unknown> | null {
  if (value && typeof value === 'object' && !Array.isArray(value)) {
    return value as Record<string, unknown>
  }
  if (typeof value !== 'string') return null
  const trimmed = value.trim()
  if (!trimmed.startsWith('{') && !trimmed.startsWith('[')) return null
  try {
    const parsed = JSON.parse(trimmed) as unknown
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      return parsed as Record<string, unknown>
    }
    if (Array.isArray(parsed)) {
      for (const entry of parsed) {
        if (entry && typeof entry === 'object' && 'text' in entry && typeof (entry as { text?: unknown }).text === 'string') {
          const nested = tryParseJSON((entry as { text: string }).text)
          if (nested) return nested
        }
      }
    }
  } catch {
    return null
  }
  return null
}

function projectNameFromRecord(obj: Record<string, unknown> | null): string {
  if (!obj) return ''
  for (const key of ['project', 'name']) {
    const val = obj[key]
    if (typeof val === 'string' && val.trim()) return val.trim()
    if (val && typeof val === 'object' && !Array.isArray(val)) {
      const nestedName = (val as Record<string, unknown>).name
      if (typeof nestedName === 'string' && nestedName.trim()) return nestedName.trim()
    }
  }
  return ''
}

export function extractProjectFromToolItem(item: Pick<Item, 'type' | 'status' | 'content' | 'data'>): ToolProjectSignal | null {
  if (item.type !== 'tool_call' || item.status !== 'completed') return null
  const data = item.data && typeof item.data === 'object' ? (item.data as Record<string, unknown>) : null
  const rawName = typeof data?.name === 'string' ? data.name.trim() : ''
  if (!rawName.startsWith('apps__')) return null
  const shortName = rawName.slice('apps__'.length)

  if (shortName === 'create_project') {
    const parsedResult = tryParseJSON(item.content)
    const parsedArgs = tryParseJSON(data?.arguments)
    const project = projectNameFromRecord(parsedResult) || projectNameFromRecord(parsedArgs)
    if (!project) return null
    return { project, mutated: true, created: true }
  }

  if (APPS_MUTATING_TOOLS.has(shortName)) {
    const parsedArgs = tryParseJSON(data?.arguments)
    const parsedResult = tryParseJSON(item.content)
    const project = projectNameFromRecord(parsedArgs) || projectNameFromRecord(parsedResult)
    if (!project) return null
    return { project, mutated: true, created: false }
  }

  if (APPS_READ_PROJECT_TOOLS.has(shortName)) {
    const parsedArgs = tryParseJSON(data?.arguments)
    const parsedResult = tryParseJSON(item.content)
    const project = projectNameFromRecord(parsedArgs) || projectNameFromRecord(parsedResult)
    if (!project) return null
    return { project, mutated: false, created: false }
  }

  return null
}

// Fallback scanner for legacy transcripts or sessions whose pageContext chip
// carries an apps.ai.railgrid.ai project reference before edit-session landed.
const PAGE_CONTEXT_RE = /<railgrid-page-context\b[^>]*>([\s\S]*?)<\/railgrid-page-context>/gi

export function extractProjectFromPageContext(items: readonly Pick<Item, 'type' | 'content'>[]): string | null {
  let lastProject: string | null = null
  for (const item of items) {
    if (item.type !== 'user_message' || !item.content) continue
    PAGE_CONTEXT_RE.lastIndex = 0
    let match: RegExpExecArray | null
    while ((match = PAGE_CONTEXT_RE.exec(item.content)) !== null) {
      const parsed = tryParseJSON(match[1])
      const res = parsed?.resource && typeof parsed.resource === 'object' ? (parsed.resource as Record<string, unknown>) : null
      if (
        res &&
        res.group === 'apps.ai.railgrid.ai' &&
        res.resource === 'projects' &&
        typeof res.name === 'string' &&
        res.name.trim()
      ) {
        lastProject = res.name.trim()
      }
    }
  }
  return lastProject
}
