// The tenancy service is a Kubernetes-style resource API
// (tenants.railgrid.ai/v1alpha1). This module is the one place that knows its
// paths, annotation keys and object shapes: callers pass plain arguments and
// get back the row shapes the stores and components already use.
//
// Scope is part of the URL, never a header:
//   - none:         organizations, users
//   - organization: /clusters/<org>/…        workspaces, organization members
//   - workspace:    /clusters/<org>:<ws>/…   workspace members

import { TENANCY_API } from './constants'
import type { WorkspaceNavigation } from '@/lib/shellNavigation'
import type { SelfIdentity } from '@/stores/auth'
import type { MemberRow, OrgRow, WorkspaceRow } from '@/stores/tenant'
import type { UserSuggestion } from '@/composables/useUserSuggestions'

const GROUP = 'tenants.railgrid.ai'
const API_VERSION = `${GROUP}/v1alpha1`
const ROLE_ANNOTATION = `${GROUP}/role`
const INVITE_ANNOTATION = `${GROUP}/invite`
const NOTIFY_ANNOTATION = `${GROUP}/notify`
const INVITED_LABEL = `${GROUP}/invited`
const INITIAL_WORKSPACE_PENDING_ANNOTATION = `${GROUP}/initial-workspace-pending`
const REQUEST_ID_ANNOTATION = `${GROUP}/request-id`

type Role = 'admin' | 'member'

// The parts of a tenancy object the portal reads. Every kind shares the
// envelope; the hub omits whatever it has no value for.
export interface TenancyObject {
  metadata?: {
    name?: string
    creationTimestamp?: string
    labels?: Record<string, string>
    annotations?: Record<string, string>
  }
  spec?: {
    displayName?: string
    type?: string
    personal?: boolean
    workspaceCreation?: string
    navigation?: {
      sections?: { id?: string; label?: string; items?: string[] }[] | null
      overflow?: string[] | null
    } | null
    role?: string
    email?: string
    name?: string
    rbacIdentity?: string
  }
  status?: {
    clusterName?: string
    email?: string
    displayName?: string
    rbacIdentity?: string
  }
}

// ===== paths =====

function collection(resource: string, cluster?: string): string {
  return `${TENANCY_API}${cluster ? `/clusters/${cluster}` : ''}/apis/${API_VERSION}/${resource}`
}

function named(base: string, name?: string): string {
  return name ? `${base}/${encodeURIComponent(name)}` : base
}

// organizationsURL is the caller's organization list, or one organization.
export function organizationsURL(orgUUID?: string): string {
  return named(collection('organizations'), orgUUID)
}

// workspacesURL is an organization's workspace list, or one workspace.
export function workspacesURL(orgUUID: string, workspaceUUID?: string): string {
  return named(collection('workspaces', encodeURIComponent(orgUUID)), workspaceUUID)
}

// kubeconfigURL serves a kubeconfig for one workspace, as a YAML file.
export function kubeconfigURL(orgUUID: string, workspaceUUID: string): string {
  return `${workspacesURL(orgUUID, workspaceUUID)}/kubeconfig`
}

// KUBECONFIG_TOKEN_PLACEHOLDER is what the hub writes where a bearer token
// goes. The hub never sees the caller's token, so a kubeconfig for a
// deployment without an identity provider arrives without one.
export const KUBECONFIG_TOKEN_PLACEHOLDER = 'REPLACE_WITH_YOUR_TOKEN'

// withKubeconfigToken puts the caller's own token where the placeholder is. A
// kubeconfig that signs in through an identity provider has no placeholder
// and comes back unchanged.
export function withKubeconfigToken(kubeconfig: string, token: string): string {
  return kubeconfig.split(KUBECONFIG_TOKEN_PLACEHOLDER).join(JSON.stringify(token))
}

// kubeconfigFilename is the name the hub suggests for the download.
export function kubeconfigFilename(resp: Response, fallback: string): string {
  const match = /filename="([^"/\\]+)"/.exec(resp.headers.get('Content-Disposition') ?? '')
  return match ? match[1] : `${fallback}.kubeconfig`
}

// membershipsURL is the member list of an organization, or of one of its
// workspaces when workspaceUUID is given; with user, that member's entry.
export function membershipsURL(orgUUID: string, workspaceUUID?: string, user?: string): string {
  const cluster = workspaceUUID
    ? `${encodeURIComponent(orgUUID)}:${encodeURIComponent(workspaceUUID)}`
    : encodeURIComponent(orgUUID)
  return named(collection('memberships', cluster), user)
}

// workspaceDirectoryURL is the read-only effective member directory for one
// workspace addressed by its kcp logical cluster ID.
export function workspaceDirectoryURL(cluster: string): string {
  return `${collection('workspaces')}/${encodeURIComponent(cluster)}/directory`
}

// The organizations subresources that serve billing. They answer in JSON, not
// with a Kubernetes object: billing reads the plan, limits and usage; checkout
// and billingportal answer {url}, the address of a page the payment provider
// hosts.
export function organizationBillingURL(orgUUID: string, subresource: 'billing' | 'checkout' | 'billingportal' = 'billing'): string {
  return `${organizationsURL(orgUUID)}/${subresource}`
}

export function selfURL(): string {
  return named(collection('users'), 'me')
}

export function userSearchURL(query: string): string {
  return `${collection('users')}?fieldSelector=${encodeURIComponent(`search=${query}`)}`
}

// ===== requests =====

function createRequest(kind: string, spec: Record<string, unknown>, annotations?: Record<string, string>): RequestInit {
  return {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ apiVersion: API_VERSION, kind, metadata: annotations ? { annotations } : {}, spec }),
  }
}

// createOrganizationRequest never names the organization: the hub picks the
// UUID. requestId makes a retry of the same attempt return the same one.
export function createOrganizationRequest(displayName: string, requestId?: string): RequestInit {
  return createRequest('Organization', { displayName }, requestId ? { [REQUEST_ID_ANNOTATION]: requestId } : undefined)
}

// createWorkspaceRequest never names the workspace: the hub picks the UUID.
// requestId makes a retry of the same attempt return the same one.
export function createWorkspaceRequest(displayName: string, requestId?: string): RequestInit {
  return createRequest('Workspace', { displayName }, requestId ? { [REQUEST_ID_ANNOTATION]: requestId } : undefined)
}

// user is a User name, an email or an RBAC identity; the hub resolves it.
// Pass { invite: true } to pre-provision an email without an account yet.
// Pass { notify: false } to suppress automatic member.invited webhook dispatch.
export function addMemberRequest(user: string, role: Role, options?: { invite?: boolean; notify?: boolean }): RequestInit {
  const annotations: Record<string, string> = {}
  if (options?.invite) annotations[INVITE_ANNOTATION] = 'true'
  if (options?.notify === false) annotations[NOTIFY_ANNOTATION] = 'false'
  return createRequest('Membership', { user, role }, Object.keys(annotations).length ? annotations : undefined)
}

export interface MembershipInviteResult {
  joinUrl: string
  expiresAt: string
  emailQueued: boolean
}

export function membershipInviteURL(orgUUID: string, user: string, wsUUID?: string): string {
  return `${membershipsURL(orgUUID, wsUUID, user)}/invite`
}

export function membershipInviteRequest(options?: { notify?: boolean; resend?: boolean; workspace?: string }): RequestInit {
  const body: Record<string, unknown> = {}
  if (options?.notify) body.notify = true
  if (options?.resend) body.resend = true
  if (options?.workspace) body.workspace = options.workspace
  return {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  }
}

// checkoutRequest names the plan to subscribe to and the price the caller was
// shown for it; the hub refuses the checkout if that price has changed since.
export function checkoutRequest(plan: string, priceID?: string): RequestInit {
  return { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ plan, priceID }) }
}

export function billingPortalRequest(): RequestInit {
  return { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' }
}

// patchSpecRequest changes only the given spec fields.
export function patchSpecRequest(spec: Record<string, unknown>): RequestInit {
  return {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/merge-patch+json' },
    body: JSON.stringify({ spec }),
  }
}

// ===== objects → rows =====

function role(value: string | undefined): Role | undefined {
  return value === 'admin' || value === 'member' ? value : undefined
}

export function organizationRow(object: TenancyObject): OrgRow {
  const annotations = object.metadata?.annotations ?? {}
  return {
    uuid: object.metadata?.name ?? '',
    displayName: object.spec?.displayName ?? '',
    personal: object.spec?.personal === true,
    workspaceCreation: object.spec?.workspaceCreation,
    initialWorkspacePending: annotations[INITIAL_WORKSPACE_PENDING_ANNOTATION] === 'true',
    createdAt: object.metadata?.creationTimestamp,
    role: role(annotations[ROLE_ANNOTATION]),
  }
}

function parseWorkspaceNavigation(raw: NonNullable<TenancyObject['spec']>['navigation']): WorkspaceNavigation | undefined {
  if (!raw || typeof raw !== 'object') return undefined
  const sections = Array.isArray(raw.sections)
    ? raw.sections
        .filter((sec): sec is { id?: string; label?: string; items?: string[] } => !!sec && typeof sec === 'object')
        .map(sec => ({
          id: typeof sec.id === 'string' ? sec.id : '',
          label: typeof sec.label === 'string' ? sec.label : '',
          items: Array.isArray(sec.items) ? sec.items.filter((item): item is string => typeof item === 'string') : [],
        }))
        .filter(sec => sec.id && sec.label)
    : []
  const overflow = Array.isArray(raw.overflow)
    ? raw.overflow.filter((item): item is string => typeof item === 'string' && item.length > 0)
    : []
  return { sections, overflow }
}

// workspaceRow takes the organization from the URL that was called; the
// object does not repeat it. A provisioning workspace has no clusterName yet.
export function workspaceRow(object: TenancyObject, orgUUID: string): WorkspaceRow {
  const navigation = parseWorkspaceNavigation(object.spec?.navigation)
  return {
    uuid: object.metadata?.name ?? '',
    orgUUID,
    displayName: object.spec?.displayName,
    type: object.spec?.type === 'Addon' ? 'Addon' : 'Team',
    clusterName: object.status?.clusterName || undefined,
    role: role(object.metadata?.annotations?.[ROLE_ANNOTATION]),
    ...(navigation ? { navigation } : {}),
  }
}

// memberRow takes its scope from the URL that was called. The profile fields
// are absent for accounts the hub has no profile data for.
export function memberRow(object: TenancyObject, orgUUID: string, workspaceUUID?: string): MemberRow {
  const pending = object.metadata?.labels?.[INVITED_LABEL] === 'true'
  return {
    user: object.metadata?.name ?? '',
    role: object.spec?.role === 'admin' ? 'admin' : 'member',
    email: object.status?.email,
    userDisplayName: object.status?.displayName,
    rbacIdentity: object.status?.rbacIdentity,
    ...(pending ? { pending: true } : {}),
    orgUUID,
    workspaceUUID,
  }
}

export function selfIdentity(object: TenancyObject): SelfIdentity {
  return {
    user: object.metadata?.name ?? '',
    email: object.spec?.email,
    displayName: object.spec?.name,
    rbacIdentity: object.spec?.rbacIdentity ?? '',
  }
}

export function userSuggestion(object: TenancyObject): UserSuggestion {
  const pending = object.metadata?.labels?.[INVITED_LABEL] === 'true'
  return {
    user: object.metadata?.name ?? '',
    memberId: object.spec?.email || object.spec?.rbacIdentity || '',
    email: object.spec?.email,
    displayName: object.spec?.name,
    ...(pending ? { pending: true } : {}),
  }
}

// ===== responses =====

// listRows reads a <Kind>List response into rows.
export async function listRows<T>(resp: Response, row: (object: TenancyObject) => T): Promise<T[]> {
  const list = (await resp.json()) as { items?: TenancyObject[] }
  return (list.items ?? []).map(row)
}

// statusMessage is the hub's own sentence from a failed response (a
// Kubernetes Status object), or '' when the body carries none. It reads a
// copy, so the caller can still consume the response.
export async function statusMessage(resp: Response): Promise<string> {
  try {
    const status = (await resp.clone().json()) as { message?: string } | null
    return status?.message ?? ''
  } catch {
    return ''
  }
}

// planLimitMeter names the meter of the plan limit a refused create ran into
// (409 QuotaExceeded with the meter as the details' kind, e.g. "workspaces"),
// or '' for any other failure. It reads a copy of the response.
export async function planLimitMeter(resp: Response): Promise<string> {
  if (resp.status !== 409) return ''
  try {
    const status = (await resp.clone().json()) as { reason?: string; details?: { kind?: string } | null } | null
    return status?.reason === 'QuotaExceeded' ? status.details?.kind ?? '' : ''
  } catch {
    return ''
  }
}

// PlanLimitError is a refused create with the meter whose limit was reached.
export class PlanLimitError extends Error {
  readonly meter: string
  constructor(message: string, meter: string) {
    super(message)
    this.name = 'PlanLimitError'
    this.meter = meter
  }
}
