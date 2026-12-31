import type { AddonContext, AddonTarget } from '../addons/addonContext'

export type WorkspaceActionIconKey =
  | 'projects'
  | 'agents'
  | 'worksuite'
  | 'documents'
  | 'slides'
  | 'sheets'
  | 'edges'
  | 'code'
  | 'infrastructure'
  | 'mcp'

export interface WorkspaceActionDefinition {
  key: string
  addon?: string
  label: string
  path: string
  target: AddonTarget
  iconKey: WorkspaceActionIconKey
  priority: 'core' | 'platform'
  expandOverlay?: boolean
}

export const WORKSPACE_ACTION_MAX = 4

export const WORKSPACE_ACTION_DEFINITIONS: readonly WorkspaceActionDefinition[] = [
  { key: 'apps', addon: 'agents', label: 'Browse app projects', path: '/addons/agents/projects', target: { addon: 'agents', path: 'projects' }, iconKey: 'projects', priority: 'core' },
  { key: 'agents', addon: 'agents', label: 'Manage agents and automations', path: '/addons/agents', target: { addon: 'agents' }, iconKey: 'agents', priority: 'core' },
  { key: 'worksuite', addon: 'worksuite', label: 'Open Worksuite docs, sheets & slides', path: '/addons/worksuite', target: { addon: 'worksuite' }, iconKey: 'worksuite', priority: 'core', expandOverlay: true },
  { key: 'documents', addon: 'documents', label: 'Draft a collaborative document or spec', path: '/addons/documents', target: { addon: 'documents' }, iconKey: 'documents', priority: 'core', expandOverlay: true },
  { key: 'slides', addon: 'slides', label: 'Create a slide deck', path: '/addons/slides', target: { addon: 'slides' }, iconKey: 'slides', priority: 'core', expandOverlay: true },
  { key: 'sheets', addon: 'sheets', label: 'Start a live data sheet or tracker', path: '/addons/sheets', target: { addon: 'sheets' }, iconKey: 'sheets', priority: 'core', expandOverlay: true },
  { key: 'edges', addon: 'edges', label: 'Connect a cluster, Linux server, Mac, or Windows host', path: '/addons/edges/connect', target: { addon: 'edges', path: 'connect' }, iconKey: 'edges', priority: 'platform', expandOverlay: true },
  { key: 'code', addon: 'code', label: 'Browse code repositories', path: '/addons/code/repositories', target: { addon: 'code', path: 'repositories' }, iconKey: 'code', priority: 'platform', expandOverlay: true },
  { key: 'infrastructure', addon: 'infrastructure', label: 'Browse application templates', path: '/addons/infrastructure/templates', target: { addon: 'infrastructure', path: 'templates' }, iconKey: 'infrastructure', priority: 'platform', expandOverlay: true },
  { key: 'mcp', label: 'Connect Claude Code or Codex via MCP', path: '/settings/workspaces/mcp', target: { console: 'mcp' }, iconKey: 'mcp', priority: 'platform' },
]

/**
 * Selects up to `maxActions` bound workspace actions, prioritizing core
 * creation experiences and filling remaining slots with platform actions.
 */
export function selectWorkspaceActions(
  isAddonBound: (addon: string) => boolean,
  maxActions = WORKSPACE_ACTION_MAX,
): WorkspaceActionDefinition[] {
  const available = WORKSPACE_ACTION_DEFINITIONS.filter(item => !item.addon || isAddonBound(item.addon))
  const core = available.filter(item => item.priority === 'core')
  const platform = available.filter(item => item.priority === 'platform')
  return core.length >= maxActions
    ? core.slice(0, maxActions)
    : [...core, ...platform.slice(0, maxActions - core.length)]
}

/**
 * Infers whether an add-on is bound with UI pages from an AddonContext's `hrefFor`
 * (unbound add-ons resolve to `/addons?addon=<name>`).
 */
export function isAddonTargetBound(
  ctx: Pick<AddonContext, 'addon' | 'hrefFor'> | null | undefined,
  addonName: string,
): boolean {
  if (!addonName || !ctx) return false
  if (addonName === ctx.addon) return true
  const href = ctx.hrefFor?.({ addon: addonName })
  if (!href) return false
  try {
    const parsed = new URL(href, 'https://railgrid.local')
    if (parsed.searchParams.has('addon')) return false
  } catch {
    if (href.includes('?addon=') || href.includes('&addon=')) return false
  }
  return true
}
