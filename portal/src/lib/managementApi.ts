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
// Everything here is read-only.

import { MANAGEMENT_API } from './constants'

const TENANCY_VERSION = 'tenants.railgrid.ai/v1alpha1'
const EXTENSIONS_VERSION = 'extensions.railgrid.ai/v1alpha1'

// The management service annotates each add-on with where it lives and how
// many workspaces bind it. A missing organization means a platform add-on; a
// missing bindings count means the hub did not count them.
export const ORGANIZATION_ANNOTATION = 'management.railgrid.ai/organization'
export const WORKSPACE_ANNOTATION = 'management.railgrid.ai/workspace'
export const BINDINGS_ANNOTATION = 'management.railgrid.ai/bindings'

interface Condition {
  type?: string
  status?: string
  reason?: string
  message?: string
}

// The parts of the objects the pages read. The hub omits whatever it has no
// value for, so every field is optional.
export interface ManagementObject {
  metadata?: {
    name?: string
    creationTimestamp?: string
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
  // The owning organization's UUID; '' for a platform add-on.
  organization: string
  workspace: string
  // Workspaces that bind the add-on; null when the hub did not count them.
  bindings: number | null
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

export function usersURL(): string {
  return `${MANAGEMENT_API}/apis/${TENANCY_VERSION}/users`
}

export function addonsURL(): string {
  return `${MANAGEMENT_API}/apis/${EXTENSIONS_VERSION}/addons`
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
    lastLogin: object.status?.lastLogin ?? '',
    organizationQuota: typeof quota === 'number' && Number.isFinite(quota) ? quota : null,
    personalOrg: object.status?.personalOrg ?? '',
    createdAt: object.metadata?.creationTimestamp ?? '',
  }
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
