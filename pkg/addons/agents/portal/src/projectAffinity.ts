// Server-persisted Thread <-> Project affinity for the consolidated Studio
// experience. The server is the single source of truth:
//   - Home project (0..1): `Session.settings.project` (sidebar containment,
//     page context, `latestSessionForProject`).
//   - Touched projects (0..N): `Session.settings.touchedProjects` (secondary
//     list of created/mutated projects shown only in Overview / Workbench).
// Legacy `Session.settings.projects` is intentionally ignored.

import { ref } from 'vue'
import { compareTimestampsDesc } from '@portal/agentkit/thread/sessionFreshness'
import { isHiddenSession } from './sessionPagination'
import type { Item, Session } from './types'

// Reactive tick bumped whenever any in-memory session-project cache changes so
// computed bindings across AgentDetail, AgentChat, and ProjectsList update immediately.
export const affinityRevision = ref(0)

// In-memory cache keyed by `${cluster}\0${agentName}\0${sessionID}` holds optimistic
// updates and server-synced home project bindings until the sessions list catches up.
// `null` is an explicit unlink tombstone.
const sessionProjectCache = new Map<string, string | null>()
// Tracks unlinks whose edit-session write has not yet been confirmed by the server
// so stale listSessions poll responses cannot restore the just-unlinked project.
const pendingLocalUnlinks = new Set<string>()
// Tracks optimistic project binds whose edit-session write has not yet been
// confirmed by the server so stale poll responses cannot clear them early.
const pendingLocalBinds = new Map<string, string>()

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

function writeSessionProjectCache(key: string, next: string | null): void {
  if (sessionProjectCache.has(key) && sessionProjectCache.get(key) === next) return
  sessionProjectCache.set(key, next)
  affinityRevision.value++
}

export function setSessionProjectCache(
  cluster: string,
  agentName: string,
  sessionID: string,
  projectName: string | null,
): void {
  if (!cluster || !agentName || !sessionID) return
  const key = cacheKey(cluster, agentName, sessionID)
  const clean = projectName?.trim() || null
  if (clean === null) {
    pendingLocalBinds.delete(key)
    pendingLocalUnlinks.add(key)
  } else {
    pendingLocalUnlinks.delete(key)
    pendingLocalBinds.set(key, clean)
  }
  writeSessionProjectCache(key, clean)
}

export function settleSessionUnlinkCache(cluster: string, agentName: string, sessionID: string): void {
  if (!cluster || !agentName || !sessionID) return
  pendingLocalUnlinks.delete(cacheKey(cluster, agentName, sessionID))
}

export function clearSessionProjectCache(cluster: string, agentName: string, sessionID: string): void {
  if (!cluster || !agentName || !sessionID) return
  const key = cacheKey(cluster, agentName, sessionID)
  pendingLocalUnlinks.delete(key)
  pendingLocalBinds.delete(key)
  if (!sessionProjectCache.delete(key)) return
  affinityRevision.value++
}

export function getSessionProjectCache(cluster: string, agentName: string, sessionID: string): string | null {
  affinityRevision.value
  if (!cluster || !agentName || !sessionID) return null
  return sessionProjectCache.get(cacheKey(cluster, agentName, sessionID)) ?? null
}

/** Strict 0..1 home project from `Session.settings.project` (never falls back to `projects` or `touchedProjects`). */
export function projectFromSession(session?: Pick<Session, 'settings'> | null): string | null {
  if (session?.settings?.projectUnlinked === true) return null
  const primary = typeof session?.settings?.project === 'string' ? session.settings.project.trim() : ''
  return primary || null
}

/** Secondary list of created/mutated projects from `Session.settings.touchedProjects` (never reads legacy `projects`). */
export function touchedProjectsFromSession(session?: { id?: string; settings?: Session['settings'] } | null): string[] {
  const list = session?.settings?.touchedProjects
  return Array.isArray(list) ? normalizeProjectList(list) : []
}

export function isSessionProjectUnlinked(
  cluster: string,
  agentName: string,
  session?: Pick<Session, 'id' | 'settings'> | null,
): boolean {
  affinityRevision.value
  if (session?.settings?.projectUnlinked === true) return true
  if (!cluster || !agentName || !session?.id) return false
  const key = cacheKey(cluster, agentName, session.id)
  return sessionProjectCache.has(key) && sessionProjectCache.get(key) === null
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
    pendingLocalBinds.delete(key)
    writeSessionProjectCache(key, null)
    return
  }
  const serverProject = projectFromSession(session)
  if (serverProject) {
    if (pendingLocalBinds.get(key) === serverProject) pendingLocalBinds.delete(key)
    if (!pendingLocalUnlinks.has(key)) {
      writeSessionProjectCache(key, serverProject)
    }
    return
  }
  if (pendingLocalUnlinks.has(key)) return
  const hasFolder = typeof session.settings?.folder === 'string' && session.settings.folder.trim() !== ''
  if (hasFolder || (session.settings !== undefined && !pendingLocalBinds.has(key))) {
    pendingLocalBinds.delete(key)
    if (sessionProjectCache.delete(key)) {
      affinityRevision.value++
    }
  }
}

export function resolveSessionProject(
  cluster: string,
  agentName: string,
  session: Pick<Session, 'id' | 'settings'> | null | undefined,
): string | null {
  affinityRevision.value
  if (!session?.id) return null
  const key = cacheKey(cluster, agentName, session.id)
  if (sessionProjectCache.has(key)) return sessionProjectCache.get(key) ?? null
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
  const ordered = [...sessions].sort((a, b) => compareTimestampsDesc(a.updatedAt, b.updatedAt))
  for (const session of ordered) {
    if (session.settings?.kind === 'side-question' || session.settings?.kind === 'subagent' || isHiddenSession(session)) continue
    if (resolveSessionProject(cluster, agentName, session) === projectName) return session.id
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

const APPS_MUTATING_TOOLS = new Set([
  'create_project',
  'select_project_template',
  'write_file',
  'edit_file',
  'delete_file',
  'sync_development',
  'restart_development',
  'promote_project',
  'exec_development',
])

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

/**
 * UI-refresh-only predicate indicating a completed tool call mutated or created
 * a Railgrid Project. Never inspects arguments/results and never updates affinity.
 */
export function isProjectMutationToolItem(item: Pick<Item, 'type' | 'status' | 'data'>): boolean {
  if (item.type !== 'tool_call' || item.status !== 'completed') return false
  const data = item.data && typeof item.data === 'object' ? (item.data as Record<string, unknown>) : null
  if (data?.error === true || (typeof data?.error === 'string' && data.error.trim() !== '')) return false
  const rawName = typeof data?.name === 'string' ? data.name : ''
  const shortName = appsToolShortName(rawName)
  return Boolean(shortName && APPS_MUTATING_TOOLS.has(shortName))
}
