import { isWorkspaceUsable, type WorkspaceRow } from '@/stores/tenant'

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
