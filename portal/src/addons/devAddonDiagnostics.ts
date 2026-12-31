// Optional diagnostics for a development add-on whose UI is temporarily
// unavailable. Both calls run as the signed-in user via authFetch and fail
// silently to empty/null when the project is in another workspace, agents is
// unbound, or the caller lacks access — AddonPage falls back cleanly to the
// timer-based warning state.

import { PROJECT_CLAIM_LABEL } from '@/agentkit/projectImport'
import { authFetch } from '@/auth/session'

const ADDON_REQUESTS_PATH = '/apis/extensions.railgrid.ai/v1alpha1/addonrequests'
const APPS_PROJECTS_PATH = '/apis/apps.ai.railgrid.ai/v1alpha1/projects'
const STAGE_LABEL = 'apps.ai.railgrid.ai/addon-stage'
const STAGE_DEVELOPMENT = 'development'

export interface DevAddonProcess {
  configured: boolean
  running: boolean
  portReachable: boolean
  attempt?: number
  logTail?: string
  error?: string
}

export type Fetcher = (input: string, init?: RequestInit) => Promise<Response>

interface AddonRequestItem {
  metadata?: {
    deletionTimestamp?: string
    labels?: Record<string, string>
  }
  status?: {
    addon?: string
  }
}

export function addonRequestsListURL(cluster: string): string {
  return `/clusters/${encodeURIComponent(cluster)}${ADDON_REQUESTS_PATH}`
}

export function developmentStatusURL(cluster: string, project: string): string {
  return `/clusters/${encodeURIComponent(cluster)}${APPS_PROJECTS_PATH}/${encodeURIComponent(project)}/development-status`
}

// pickDevServerProcess selects the sandbox process that serves the add-on:
// the "addon" component (used by all add-on templates), else the first sorted key.
export function pickDevServerProcess(processes: Record<string, DevAddonProcess> | null | undefined): DevAddonProcess | null {
  if (!processes || typeof processes !== 'object') return null
  if (processes.addon) return processes.addon
  const names = Object.keys(processes).sort()
  return names.length ? processes[names[0]] : null
}

export function isDevServerStopped(process: DevAddonProcess | null | undefined): boolean {
  return Boolean(process?.configured && !process.running)
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === 'object' && !Array.isArray(value)
}

function normalizeProcessMap(value: unknown): Record<string, DevAddonProcess> | null {
  if (!isRecord(value)) return null
  return value as Record<string, DevAddonProcess>
}

// findDevAddonProject looks up the App Studio project name backing a
// development add-on in the current workspace. Returns '' if not found or inaccessible.
export async function findDevAddonProject(
  cluster: string,
  addonName: string,
  fetcher: Fetcher = authFetch,
  signal?: AbortSignal,
): Promise<string> {
  if (!cluster || !addonName) return ''
  try {
    const response = await fetcher(addonRequestsListURL(cluster), {
      headers: { Accept: 'application/json' },
      cache: 'no-store',
      signal,
    })
    if (!response.ok) return ''
    const body = (await response.json()) as { items?: AddonRequestItem[] }
    const items = Array.isArray(body?.items) ? body.items : []
    const match = items.find(item => {
      if (item?.metadata?.deletionTimestamp) return false
      if (item?.status?.addon !== addonName) return false
      const labels = item.metadata?.labels
      if (!labels) return false
      return labels[STAGE_LABEL] === STAGE_DEVELOPMENT
    })
    return (match?.metadata?.labels?.[PROJECT_CLAIM_LABEL] ?? '').trim()
  } catch {
    return ''
  }
}

// fetchDevServerProcess queries projects/<project>/development-status and
// unwraps the { result: { developmentProcesses } } verb envelope.
export async function fetchDevServerProcess(
  cluster: string,
  project: string,
  fetcher: Fetcher = authFetch,
  signal?: AbortSignal,
): Promise<DevAddonProcess | null> {
  if (!cluster || !project) return null
  try {
    const response = await fetcher(developmentStatusURL(cluster, project), {
      headers: { Accept: 'application/json' },
      cache: 'no-store',
      signal,
    })
    if (!response.ok) return null
    const body = (await response.json()) as unknown
    if (!isRecord(body)) return null
    const payload = isRecord(body.result) ? body.result : body
    return pickDevServerProcess(normalizeProcessMap(payload.developmentProcesses))
  } catch {
    return null
  }
}

// buildDevServerFixDraft formats a concise Workspace Assistant prompt with the
// server's last log lines, cleanly capped at maxLength.
export function buildDevServerFixDraft(
  displayName: string,
  project: string,
  logTail: string,
  maxLength = 8000,
): string {
  const label = (displayName || project || 'the development add-on').trim()
  const projectNote = project ? ` (project ${project})` : ''
  const header = `The development add-on server for ${label}${projectNote} stopped while rebuilding. Please diagnose and fix the error.`
  const trimmedLog = (logTail || '').trim()
  if (!trimmedLog) return header.slice(0, maxLength)
  const prefix = `${header}\n\nServer log (last lines):\n\`\`\`\n`
  const suffix = '\n```'
  const available = maxLength - prefix.length - suffix.length
  if (available <= 0) return header.slice(0, maxLength)
  const clipped = trimmedLog.length > available
    ? trimmedLog.slice(trimmedLog.length - available)
    : trimmedLog
  return `${prefix}${clipped}${suffix}`
}
