// Server-persisted and MCP-tool-derived Thread <-> Project affinity for the
// consolidated Studio experience. No client-side intent regexes or localStorage
// source of truth: project binding comes from Session.settings.project and
// live apps__* MCP tool calls / page-context metadata.

import { ref } from 'vue'
import { compareTimestampsDesc } from '@portal/agentkit/thread/sessionFreshness'
import { isHiddenSession } from './sessionPagination'
import type { Item, Session } from './types'

// Reactive tick bumped whenever any in-memory session-project cache changes so
// computed bindings across AgentDetail, AgentChat, and ProjectsList update immediately.
export const affinityRevision = ref(0)

// In-memory cache keyed by `${cluster}\0${agentName}\0${sessionID}` holds optimistic
// updates and hydrated affinities until the sessions list reflects edit-session.
// An empty array [] is an explicit unlink tombstone.
const sessionProjectsCache = new Map<string, string[]>()
// Tracks unlinks whose edit-session write has not yet been confirmed by the server
// so stale listSessions poll responses cannot restore the just-unlinked project.
const pendingLocalUnlinks = new Set<string>()

function cacheKey(cluster: string, agentName: string, sessionID: string): string {
  return `${cluster}\0${agentName}\0${sessionID}`
}

export function normalizeProjectList(projects: readonly unknown[]): string[] {
  const out: string[] = []
  const seen = new Set<string>()
  for (const raw of projects) {
    if (typeof raw !== 'string') continue
    const clean = raw.trim()
    if (!clean || seen.has(clean)) continue
    seen.add(clean)
    out.push(clean)
  }
  return out
}

export function sameProjectList(a: readonly string[] | undefined, b: readonly string[]): boolean {
  if (!a || a.length !== b.length) return false
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false
  }
  return true
}

function writeSessionProjectsCache(key: string, next: string[]): void {
  const prev = sessionProjectsCache.get(key)
  if (sameProjectList(prev, next)) return
  sessionProjectsCache.set(key, next)
  affinityRevision.value++
}

export function setSessionProjectsCache(
  cluster: string,
  agentName: string,
  sessionID: string,
  projects: readonly string[] | null,
): void {
  if (!cluster || !agentName || !sessionID) return
  const key = cacheKey(cluster, agentName, sessionID)
  const next = projects ? normalizeProjectList(projects) : []
  if (next.length === 0) pendingLocalUnlinks.add(key)
  else pendingLocalUnlinks.delete(key)
  writeSessionProjectsCache(key, next)
}

export function settleSessionUnlinkCache(cluster: string, agentName: string, sessionID: string): void {
  if (!cluster || !agentName || !sessionID) return
  pendingLocalUnlinks.delete(cacheKey(cluster, agentName, sessionID))
}

export function addSessionProjectCache(
  cluster: string,
  agentName: string,
  sessionID: string,
  projectName: string,
  baseProjects: readonly string[] = [],
): string[] {
  const clean = projectName.trim()
  if (!cluster || !agentName || !sessionID || !clean) {
    return normalizeProjectList(baseProjects)
  }
  const current = sessionProjectsCache.get(cacheKey(cluster, agentName, sessionID)) ?? baseProjects
  const next = normalizeProjectList([clean, ...current])
  setSessionProjectsCache(cluster, agentName, sessionID, next)
  return next
}

export function setSessionProjectCache(cluster: string, agentName: string, sessionID: string, projectName: string | null): void {
  if (!cluster || !agentName || !sessionID) return
  const clean = projectName?.trim() || ''
  if (!clean) {
    setSessionProjectsCache(cluster, agentName, sessionID, null)
    return
  }
  const existing = sessionProjectsCache.get(cacheKey(cluster, agentName, sessionID)) ?? []
  setSessionProjectsCache(cluster, agentName, sessionID, [clean, ...existing])
}

export function clearSessionProjectCache(cluster: string, agentName: string, sessionID: string): void {
  if (!cluster || !agentName || !sessionID) return
  const key = cacheKey(cluster, agentName, sessionID)
  pendingLocalUnlinks.delete(key)
  if (!sessionProjectsCache.delete(key)) return
  affinityRevision.value++
}

export function getSessionProjectsCache(cluster: string, agentName: string, sessionID: string): string[] {
  affinityRevision.value
  if (!cluster || !agentName || !sessionID) return []
  return [...(sessionProjectsCache.get(cacheKey(cluster, agentName, sessionID)) ?? [])]
}

export function getSessionProjectCache(cluster: string, agentName: string, sessionID: string): string | null {
  return getSessionProjectsCache(cluster, agentName, sessionID)[0] ?? null
}

export function projectsFromSession(session?: Pick<Session, 'settings'> | null): string[] {
  if (session?.settings?.projectUnlinked === true) return []
  const primary = typeof session?.settings?.project === 'string' ? [session.settings.project] : []
  const list = Array.isArray(session?.settings?.projects) ? session.settings.projects : []
  return normalizeProjectList([...primary, ...list])
}

export function projectFromSession(session?: Pick<Session, 'settings'> | null): string | null {
  return projectsFromSession(session)[0] ?? null
}

export function isSessionProjectUnlinked(
  cluster: string,
  agentName: string,
  session?: Pick<Session, 'id' | 'settings'> | null,
): boolean {
  affinityRevision.value
  if (session?.settings?.projectUnlinked === true) return true
  if (!cluster || !agentName || !session?.id) return false
  const cached = sessionProjectsCache.get(cacheKey(cluster, agentName, session.id))
  return cached !== undefined && cached.length === 0
}

export function syncSessionProjectFromServer(
  cluster: string,
  agentName: string,
  session?: Pick<Session, 'id' | 'settings'> | null,
): void {
  if (!cluster || !agentName || !session?.id) return
  const key = cacheKey(cluster, agentName, session.id)
  if (session.settings?.projectUnlinked === true) {
    pendingLocalUnlinks.delete(key)
    writeSessionProjectsCache(key, [])
    return
  }
  const serverProjects = projectsFromSession(session)
  if (serverProjects.length > 0 && !pendingLocalUnlinks.has(key)) {
    writeSessionProjectsCache(key, serverProjects)
  }
}

export function resolveSessionProjects(
  cluster: string,
  agentName: string,
  session: Pick<Session, 'id' | 'settings'> | null | undefined,
): string[] {
  affinityRevision.value
  if (!session?.id) return []
  const cached = sessionProjectsCache.get(cacheKey(cluster, agentName, session.id))
  if (cached !== undefined) return [...cached]
  return projectsFromSession(session)
}

export function resolveSessionProject(
  cluster: string,
  agentName: string,
  session: Pick<Session, 'id' | 'settings'> | null | undefined,
): string | null {
  return resolveSessionProjects(cluster, agentName, session)[0] ?? null
}

export function listAffinityEntries(cluster: string, agentName: string): Record<string, string> {
  affinityRevision.value
  const out: Record<string, string> = {}
  const prefix = `${cluster}\0${agentName}\0`
  for (const [key, value] of sessionProjectsCache.entries()) {
    if (key.startsWith(prefix) && value.length > 0) {
      out[key.slice(prefix.length)] = value[0]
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
  const ordered = [...sessions].sort((a, b) => compareTimestampsDesc(a.updatedAt, b.updatedAt))
  for (const session of ordered) {
    if (session.settings?.kind === 'side-question' || session.settings?.kind === 'subagent' || isHiddenSession(session)) continue
    if (resolveSessionProjects(cluster, agentName, session).includes(projectName)) return session.id
  }
  return null
}

// latestThreadForProject is the most recently updated thread of a project
// among entries (side questions and hidden sessions excluded), or null when it has none.
export function latestThreadForProject<T extends { agentName: string; session: Pick<Session, 'id' | 'updatedAt' | 'settings'> }>(
  projectName: string,
  entries: readonly T[],
  projectOf: (entry: T) => string | null,
): T | null {
  const ordered = [...entries].sort((a, b) => compareTimestampsDesc(a.session.updatedAt, b.session.updatedAt))
  for (const entry of ordered) {
    if (entry.session.settings?.kind === 'side-question' || entry.session.settings?.kind === 'subagent' || isHiddenSession(entry.session)) continue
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

export const BUILD_SKILL_PRIMED_DRAFT = 'Use the system:build-skill skill to help me design and create a new workspace skill.'

const agentDraftHandoffs = new Map<string, { draft: string; expiresAt: number }>()

/** Leave a one-shot primed draft for a specific agent's new chat composer without auto-sending. */
export function offerAgentDraftHandoff(cluster: string, agentName: string, draft: string): void {
  const cleanAgent = agentName.trim()
  if (!cluster || !cleanAgent || !draft.trim()) return
  agentDraftHandoffs.set(`${cluster}:${cleanAgent}`, { draft, expiresAt: Date.now() + 30_000 })
}

export function takeAgentDraftHandoff(cluster: string, agentName: string): string | undefined {
  const cleanAgent = agentName.trim()
  if (!cluster || !cleanAgent) return undefined
  const key = `${cluster}:${cleanAgent}`
  const entry = agentDraftHandoffs.get(key)
  agentDraftHandoffs.delete(key)
  if (!entry || Date.now() > entry.expiresAt) return undefined
  return entry.draft
}

const pendingProjectHandoffs = new Map<string, { projectName: string; expiresAt: number }>()
const pendingProjectTabHandoffs = new Map<string, { tab: 'code' | 'preview'; expiresAt: number }>()

/** Preserve target project binding when redirecting a legacy create-in-project or import link to Threads. */
export function offerPendingProjectHandoff(
  cluster: string,
  projectName: string,
  opts?: { initialTab?: 'code' | 'preview' },
): void {
  const clean = projectName.trim()
  if (!cluster || !clean) return
  const expiresAt = Date.now() + 30_000
  pendingProjectHandoffs.set(cluster, { projectName: clean, expiresAt })
  if (opts?.initialTab) {
    pendingProjectTabHandoffs.set(cluster, { tab: opts.initialTab, expiresAt })
  } else {
    pendingProjectTabHandoffs.delete(cluster)
  }
}

export function takePendingProjectHandoff(cluster: string): string | undefined {
  if (!cluster) return undefined
  const entry = pendingProjectHandoffs.get(cluster)
  pendingProjectHandoffs.delete(cluster)
  if (!entry || Date.now() > entry.expiresAt) return undefined
  return entry.projectName
}

export function takePendingProjectTabHandoff(cluster: string): 'code' | 'preview' | undefined {
  if (!cluster) return undefined
  const entry = pendingProjectTabHandoffs.get(cluster)
  pendingProjectTabHandoffs.delete(cluster)
  if (!entry || Date.now() > entry.expiresAt) return undefined
  return entry.tab
}

export interface ToolProjectSignal {
  project: string
  mutated: boolean
  created: boolean
}

const APPS_MUTATING_TOOLS = new Set([
  'select_project_template',
  'write_file',
  'edit_file',
  'delete_file',
  'sync_development',
  'restart_development',
  'promote_project',
  'exec_development',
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

function appsToolShortName(rawName: string): string | null {
  const name = rawName.trim()
  const lower = name.toLowerCase()
  for (const prefix of [
    'apps__',
    'platform: apps__',
    'platform:apps__',
    'mcp__platform__apps__',
    'mcp tool apps__',
  ]) {
    if (lower.startsWith(prefix)) {
      const short = name.slice(prefix.length).trim()
      return short || null
    }
  }
  return null
}

function unwrapToolArguments(obj: Record<string, unknown> | null): Record<string, unknown> | null {
  if (!obj) return null
  for (const key of ['arguments', 'Arguments']) {
    const nested = tryParseJSON(obj[key])
    if (nested) return nested
  }
  return obj
}

export function extractProjectFromToolItem(item: Pick<Item, 'type' | 'status' | 'content' | 'data'>): ToolProjectSignal | null {
  if (item.type !== 'tool_call' || item.status !== 'completed') return null
  const data = item.data && typeof item.data === 'object' ? (item.data as Record<string, unknown>) : null
  const rawName = typeof data?.name === 'string' ? data.name : ''
  const shortName = appsToolShortName(rawName)
  if (!shortName) return null

  if (shortName === 'create_project') {
    const parsedResult = tryParseJSON(item.content)
    const parsedArgs = unwrapToolArguments(tryParseJSON(data?.arguments))
    const project = projectNameFromRecord(parsedResult) || projectNameFromRecord(parsedArgs)
    if (!project) return null
    return { project, mutated: true, created: true }
  }

  if (APPS_MUTATING_TOOLS.has(shortName)) {
    const parsedArgs = unwrapToolArguments(tryParseJSON(data?.arguments))
    const parsedResult = tryParseJSON(item.content)
    const project = projectNameFromRecord(parsedArgs) || projectNameFromRecord(parsedResult)
    if (!project) return null
    return { project, mutated: true, created: false }
  }

  if (APPS_READ_PROJECT_TOOLS.has(shortName)) {
    const parsedArgs = unwrapToolArguments(tryParseJSON(data?.arguments))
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
