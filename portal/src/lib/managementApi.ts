// The management service serves every organization, workspace, user and
// add-on on the platform to the hub's platform managers, as Kubernetes-style
// lists. This module is the one place that knows its paths, annotation keys
// and object shapes: the store and the pages get plain rows.
//
//   organizations: /services/management/apis/tenants.railgrid.ai/v1alpha1/organizations
//   workspaces:    /services/management/clusters/<org>/apis/tenants.railgrid.ai/v1alpha1/workspaces
//   users:         /services/management/apis/tenants.railgrid.ai/v1alpha1/users
//   add-ons:       /services/management/apis/extensions.railgrid.ai/v1alpha1/addons
//
// Organizations, workspaces and add-ons are read-only; users may also be
// deleted (with server-side guards). What managers decide is written here too:
// the platform services that are not add-ons, each in a workspace of its own,
// and what every team workspace gets from them.
//
//   services:      /services/management/apis/management.railgrid.ai/v1alpha1/systemworkspaces
//   seeds:         /services/management/apis/management.railgrid.ai/v1alpha1/workspaceseeds
//   a service's kubeconfig:  /services/management/services/<name>/kubeconfig
//   a service's workspace:   /services/management/services/<name>/proxy/<its API>

import { MANAGEMENT_API } from './constants'

const TENANCY_VERSION = 'tenants.railgrid.ai/v1alpha1'
const EXTENSIONS_VERSION = 'extensions.railgrid.ai/v1alpha1'
const MANAGEMENT_VERSION = 'management.railgrid.ai/v1alpha1'

// Where the hub puts the workspace of the platform service of a name.
export const SERVICE_WORKSPACE_PREFIX = 'root:railgrid:system:services:'

// The management service annotates each add-on with where it lives and how
// many workspaces bind it. A missing organization means a platform add-on; a
// missing bindings count means the hub did not count them.
export const ORGANIZATION_ANNOTATION = 'management.railgrid.ai/organization'
export const WORKSPACE_ANNOTATION = 'management.railgrid.ai/workspace'
export const BINDINGS_ANNOTATION = 'management.railgrid.ai/bindings'
// Set to "true" on a served User that is a platform manager.
export const MANAGER_ANNOTATION = 'management.railgrid.ai/manager'

interface Condition {
  type?: string
  status?: string
  reason?: string
  message?: string
  observedGeneration?: number
}

interface ExportReference {
  path?: string
  name?: string
}

// The parts of the objects the pages read. The hub omits whatever it has no
// value for, so every field is optional.
export interface ManagementObject {
  metadata?: {
    name?: string
    creationTimestamp?: string
    generation?: number
    deletionTimestamp?: string
    annotations?: Record<string, string>
  }
  spec?: {
    displayName?: string
    description?: string
    personal?: boolean
    workspaceCreation?: string
    type?: string
    email?: string
    name?: string
    rbacIdentity?: string
    quota?: { organizations?: number | null } | null
    export?: { name?: string } | null
    release?: string
    initialWorkspacesOnly?: boolean
    addons?: string[] | null
    bindings?: Array<{
      name?: string
      export?: ExportReference
      tenantAccess?: string
      permissionClaims?: unknown[] | null
    }> | null
    objects?: Array<{
      resource?: string
      whenBound?: ExportReference[] | null
      manifest?: { apiVersion?: string; kind?: string; metadata?: { name?: string; namespace?: string } } | null
    }> | null
  }
  status?: {
    defaultWorkspace?: string
    workspacePath?: string
    conditions?: Condition[] | null
    phase?: string
    clusterName?: string
    active?: boolean
    lastLogin?: string | null
    personalOrg?: string
  }
}

export type Readiness = 'Ready' | 'Not ready' | 'Unknown'

export interface ManagementOrganizationRow {
  uuid: string
  displayName: string
  personal: boolean
  // members or admin; the API defaults an unset policy to members.
  workspaceCreation: 'members' | 'admin'
  readiness: Readiness
  // Why the organization is not ready, when the hub says.
  readinessMessage: string
  defaultWorkspace: string
  workspacePath: string
  createdAt: string
}

export interface ManagementWorkspaceRow {
  uuid: string
  orgUUID: string
  displayName: string
  type: string
  phase: string
  clusterName: string
}

export interface ManagementUserRow {
  name: string
  email: string
  displayName: string
  rbacIdentity: string
  active: boolean
  deleting: boolean
  manager: boolean
  lastLogin: string
  // The user's own organization limit; null means the platform default.
  organizationQuota: number | null
  personalOrg: string
  createdAt: string
}

export interface ManagementAddonRow {
  // Names repeat across workspaces; key is unique across the platform.
  key: string
  name: string
  displayName: string
  description: string
  exportName: string
  // The version of the build the add-on runs (spec.release); '' when the
  // build carries none.
  release: string
  // The owning organization's UUID; '' for a platform add-on.
  organization: string
  workspace: string
  // Workspaces that bind the add-on; null when the hub did not count them.
  bindings: number | null
}

// A platform service that is not an add-on: a SystemWorkspace.
export interface ManagementServiceRow {
  name: string
  displayName: string
  // The service's workspace; '' until the hub provisioned it.
  workspacePath: string
  readiness: Readiness
  readinessMessage: string
  deleting: boolean
  createdAt: string
}

export interface ManagementSeedBinding {
  name: string
  exportPath: string
  exportName: string
  tenantAccess: string
  claims: number
}

export interface ManagementSeedObject {
  resource: string
  kind: string
  name: string
  namespace: string
  // The object waits for an add-on or service to be bound in the workspace.
  gated: boolean
}

export type SeedStatus = 'Accepted' | 'Refused' | 'Pending'

// What team workspaces get: a WorkspaceSeed.
export interface ManagementSeedRow {
  name: string
  initialWorkspacesOnly: boolean
  addons: string[]
  bindings: ManagementSeedBinding[]
  objects: ManagementSeedObject[]
  status: SeedStatus
  // Why the hub refuses the seed, when it does.
  statusMessage: string
  // The workspaces the seed binds exports from or waits on.
  exportPaths: string[]
  createdAt: string
}

// ===== paths =====

function encoded(value: string): string {
  return encodeURIComponent(value)
}

export function organizationsURL(): string {
  return `${MANAGEMENT_API}/apis/${TENANCY_VERSION}/organizations`
}

export function workspacesURL(orgUUID: string): string {
  return `${MANAGEMENT_API}/clusters/${encoded(orgUUID)}/apis/${TENANCY_VERSION}/workspaces`
}

export function usersURL(name = ''): string {
  return `${MANAGEMENT_API}/apis/${TENANCY_VERSION}/users${name ? `/${encoded(name)}` : ''}`
}

export function addonsURL(): string {
  return `${MANAGEMENT_API}/apis/${EXTENSIONS_VERSION}/addons`
}

export function systemWorkspacesURL(name = ''): string {
  return `${MANAGEMENT_API}/apis/${MANAGEMENT_VERSION}/systemworkspaces${name ? `/${encoded(name)}` : ''}`
}

export function workspaceSeedsURL(name = ''): string {
  return `${MANAGEMENT_API}/apis/${MANAGEMENT_VERSION}/workspaceseeds${name ? `/${encoded(name)}` : ''}`
}

export function serviceKubeconfigURL(name: string): string {
  return `${MANAGEMENT_API}/services/${encoded(name)}/kubeconfig`
}

// serviceProxyURL addresses apiPath (/api/v1/…, /apis/…) of the workspace of
// the platform service name. The hub forwards nothing else.
export function serviceProxyURL(name: string, apiPath: string): string {
  return `${MANAGEMENT_API}/services/${encoded(name)}/proxy${apiPath}`
}

// serviceExportsURL lists the APIExports of the workspace of the platform
// service name, each with how many virtual workspace endpoints (shards) it has.
export function serviceExportsURL(name: string): string {
  return `${MANAGEMENT_API}/services/${encoded(name)}/exports`
}

// serviceExportURL addresses apiPath (/api/v1/…, /apis/…) of one endpoint of
// an export's virtual workspace, in the logical cluster named, or in every
// one with '*'. The hub forwards reads, updates and deletes, not creates.
export function serviceExportURL(name: string, exportName: string, endpoint: number, cluster: string, apiPath: string): string {
  return `${MANAGEMENT_API}/services/${encoded(name)}/exports/${encoded(exportName)}/endpoints/${endpoint}/clusters/${cluster === '*' ? '*' : encoded(cluster)}${apiPath}`
}

// ===== objects → rows =====

// readiness reads the Ready condition. An organization without one has not
// been reconciled yet, which is not the same as failing.
export function readiness(conditions: Condition[] | null | undefined): { readiness: Readiness; message: string } {
  const ready = (conditions ?? []).find(condition => condition?.type === 'Ready')
  if (!ready) return { readiness: 'Unknown', message: '' }
  if (ready.status === 'True') return { readiness: 'Ready', message: '' }
  return { readiness: ready.status === 'False' ? 'Not ready' : 'Unknown', message: ready.message || ready.reason || '' }
}

export function organizationRow(object: ManagementObject): ManagementOrganizationRow {
  const ready = readiness(object.status?.conditions)
  return {
    uuid: object.metadata?.name ?? '',
    displayName: object.spec?.displayName ?? '',
    personal: object.spec?.personal === true,
    workspaceCreation: object.spec?.workspaceCreation === 'admin' ? 'admin' : 'members',
    readiness: ready.readiness,
    readinessMessage: ready.message,
    defaultWorkspace: object.status?.defaultWorkspace ?? '',
    workspacePath: object.status?.workspacePath ?? '',
    createdAt: object.metadata?.creationTimestamp ?? '',
  }
}

// workspaceRow takes the organization from the URL that was called.
export function workspaceRow(object: ManagementObject, orgUUID: string): ManagementWorkspaceRow {
  return {
    uuid: object.metadata?.name ?? '',
    orgUUID,
    displayName: object.spec?.displayName ?? '',
    type: object.spec?.type || 'Team',
    phase: object.status?.phase ?? '',
    clusterName: object.status?.clusterName ?? '',
  }
}

export function userRow(object: ManagementObject): ManagementUserRow {
  const quota = object.spec?.quota?.organizations
  return {
    name: object.metadata?.name ?? '',
    email: object.spec?.email ?? '',
    displayName: object.spec?.name ?? '',
    rbacIdentity: object.spec?.rbacIdentity ?? '',
    active: object.status?.active === true,
    deleting: !!object.metadata?.deletionTimestamp,
    manager: object.metadata?.annotations?.[MANAGER_ANNOTATION] === 'true',
    lastLogin: object.status?.lastLogin ?? '',
    organizationQuota: typeof quota === 'number' && Number.isFinite(quota) ? quota : null,
    personalOrg: object.status?.personalOrg ?? '',
    createdAt: object.metadata?.creationTimestamp ?? '',
  }
}

export function serviceRow(object: ManagementObject): ManagementServiceRow {
  const ready = readiness(object.status?.conditions)
  return {
    name: object.metadata?.name ?? '',
    displayName: object.spec?.displayName ?? '',
    workspacePath: object.status?.workspacePath ?? '',
    readiness: ready.readiness,
    readinessMessage: ready.message,
    deleting: !!object.metadata?.deletionTimestamp,
    createdAt: object.metadata?.creationTimestamp ?? '',
  }
}

// seedStatus reads the Accepted condition. One the hub wrote for an earlier
// spec says nothing about this one.
export function seedStatus(object: ManagementObject): { status: SeedStatus; message: string } {
  const accepted = (object.status?.conditions ?? []).find(condition => condition?.type === 'Accepted')
  const generation = object.metadata?.generation
  if (!accepted || (generation !== undefined && accepted.observedGeneration !== undefined && accepted.observedGeneration !== generation)) {
    return { status: 'Pending', message: '' }
  }
  if (accepted.status === 'True') return { status: 'Accepted', message: '' }
  return { status: 'Refused', message: accepted.message || accepted.reason || '' }
}

export function seedRow(object: ManagementObject): ManagementSeedRow {
  const initialWorkspacesOnly = object.spec?.initialWorkspacesOnly === true
  const addons = (object.spec?.addons ?? []).filter((name): name is string => typeof name === 'string' && name.length > 0)
  const bindings = (object.spec?.bindings ?? []).map(binding => ({
    name: binding?.name ?? '',
    exportPath: binding?.export?.path ?? '',
    exportName: binding?.export?.name ?? '',
    tenantAccess: binding?.tenantAccess || 'ReadWrite',
    claims: binding?.permissionClaims?.length ?? 0,
  }))
  const exportPaths: string[] = []
  const reference = (path: string | undefined) => {
    if (path && !exportPaths.includes(path)) exportPaths.push(path)
  }
  bindings.forEach(binding => reference(binding.exportPath))
  const objects = (object.spec?.objects ?? []).map(entry => {
    ;(entry?.whenBound ?? []).forEach(ref => reference(ref?.path))
    return {
      resource: entry?.resource ?? '',
      kind: entry?.manifest?.kind ?? '',
      name: entry?.manifest?.metadata?.name ?? '',
      namespace: entry?.manifest?.metadata?.namespace ?? '',
      gated: (entry?.whenBound?.length ?? 0) > 0,
    }
  })
  const status = seedStatus(object)
  return {
    name: object.metadata?.name ?? '',
    initialWorkspacesOnly,
    addons,
    bindings,
    objects,
    status: status.status,
    statusMessage: status.message,
    exportPaths,
    createdAt: object.metadata?.creationTimestamp ?? '',
  }
}

// seedsOfService names the seeds that reference the workspace of a service:
// the ones that stop it from being deleted.
export function seedsOfService(service: Pick<ManagementServiceRow, 'name' | 'workspacePath'>, seeds: readonly ManagementSeedRow[]): string[] {
  const path = service.workspacePath || SERVICE_WORKSPACE_PREFIX + service.name
  return seeds.filter(seed => seed.exportPaths.includes(path)).map(seed => seed.name)
}

// bindingsCount reads the bindings annotation: a decimal count, or null when
// it is absent or not a count.
export function bindingsCount(value: string | undefined): number | null {
  if (value === undefined || !/^\d+$/.test(value.trim())) return null
  return Number(value.trim())
}

export function addonRow(object: ManagementObject): ManagementAddonRow {
  const annotations = object.metadata?.annotations ?? {}
  const name = object.metadata?.name ?? ''
  const organization = annotations[ORGANIZATION_ANNOTATION] ?? ''
  const workspace = annotations[WORKSPACE_ANNOTATION] ?? ''
  return {
    key: `${organization}/${workspace}/${name}`,
    name,
    displayName: object.spec?.displayName || name,
    description: object.spec?.description ?? '',
    exportName: object.spec?.export?.name ?? '',
    release: (object.spec?.release ?? '').trim(),
    organization,
    workspace,
    bindings: bindingsCount(annotations[BINDINGS_ANNOTATION]),
  }
}

// addonOwner names who owns an add-on: the platform, the organization's
// display name when the organizations are known, or else its UUID.
export function addonOwner(row: Pick<ManagementAddonRow, 'organization'>, organizationNames: ReadonlyMap<string, string>): string {
  if (!row.organization) return 'Platform'
  return organizationNames.get(row.organization) || row.organization
}

// ===== responses =====

export async function listItems<T>(resp: Response, row: (object: ManagementObject) => T): Promise<T[]> {
  const list = (await resp.json()) as { items?: ManagementObject[] | null } | null
  return (list?.items ?? []).map(row)
}

// failureMessage is the sentence a page shows for a failed list: the hub's
// own Status message when it sent one.
export async function failureMessage(resp: Response, what: string): Promise<string> {
  if (resp.status === 403) return `You do not have access to ${what}. Only platform managers can see this page.`
  let message = ''
  try {
    const status = (await resp.clone().json()) as { message?: string } | null
    message = status?.message ?? ''
  } catch {
    message = ''
  }
  return message || `Failed to load ${what} (HTTP ${resp.status}).`
}
