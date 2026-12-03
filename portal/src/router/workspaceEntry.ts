import { isWorkspaceUsable, type WorkspaceRow } from '@/stores/tenant'

// Never guess between multiple workspaces, including ones still provisioning.
export function preferredWorkspace(rows: WorkspaceRow[], remembered: string | null): WorkspaceRow | null {
  const previous = rows.find(row => row.uuid === remembered)
  if (previous) return isWorkspaceUsable(previous) ? previous : null
  return rows.length === 1 && isWorkspaceUsable(rows[0]) ? rows[0]! : null
}
