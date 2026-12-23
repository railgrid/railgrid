import { isWorkspaceUsable, type OrgRow, type WorkspaceRow } from '@/stores/tenant'

export const WORKSPACE_PROVISIONING_POLL_MS = 2500
export const WORKSPACE_PROVISIONING_TIMEOUT_MS = 60_000

// Pick the remembered usable workspace, or default to the first ready Team
// workspace (falling back to any ready workspace). Never select a workspace
// that is still provisioning.
export function preferredWorkspace(rows: WorkspaceRow[], remembered: string | null): WorkspaceRow | null {
  const previous = remembered ? rows.find(row => row.uuid === remembered) : undefined
  if (previous && isWorkspaceUsable(previous)) return previous
  return rows.find(row => row.type !== 'Addon' && isWorkspaceUsable(row))
    ?? rows.find(isWorkspaceUsable)
    ?? null
}

// Resolve which workspace to open on org entry. When an explicit retryWorkspace
// was requested (after a failed workspace load reload), never silently fall
// back to a different workspace if the requested target is missing or not ready.
export function selectWorkspaceEntry(
  rows: WorkspaceRow[],
  remembered: string | null,
  retryWorkspace: string | null,
): WorkspaceRow | null {
  if (retryWorkspace !== null) {
    return rows.find(row => row.uuid === retryWorkspace && isWorkspaceUsable(row)) ?? null
  }
  return preferredWorkspace(rows, remembered)
}

export function isOrgProvisioning(org: OrgRow | null | undefined, rows: WorkspaceRow[]): boolean {
  return rows.some(row => !isWorkspaceUsable(row)) || org?.initialWorkspacePending === true
}
