/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Tenant store: tracks the active Organization + Workspace for the
// portal switcher, persists the selection to localStorage, and lazily
// loads the caller's organizations, workspaces and members.
//
// The store does NOT make any choices on the user's behalf — it just
// reflects what's selected. Bootstrap on first login picks the
// personal Org + default Workspace as a sensible default; the user
// can switch at any time.

import { defineStore } from 'pinia'
import { ref, computed, watch } from 'vue'
import { authFetch } from '@/auth/session'
import {
  addMemberRequest,
  billingPortalRequest,
  checkoutRequest,
  createOrganizationRequest,
  createWorkspaceRequest,
  listRows,
  memberRow,
  membershipInviteRequest,
  membershipInviteURL,
  membershipsURL,
  type MembershipInviteResult,
  organizationBillingURL,
  organizationRow,
  organizationsURL,
  patchSpecRequest,
  planLimitMeter,
  PlanLimitError,
  statusMessage,
  workspaceRow,
  workspacesURL,
} from '@/lib/tenancyApi'
import { authSessionRevision } from '@/auth/token'
import type { WorkspaceNavigation } from '@/lib/shellNavigation'

const STORAGE_KEY = 'railgrid:portal:tenant'

interface PersistedTenant {
  orgUUID: string | null
  workspaceUUID: string | null
  // `organization` is an intentional org-only selection. It must be kept
  // separate from the first-login "nothing has been selected yet" state so a
  // reload never silently picks a workspace the user did not choose.
  workspaceMode?: 'workspace' | 'organization'
}

// Billing, as the organizations/<org>/billing subresource projects it: the
// organization's plan and what it buys, usage against it, the subscription
// behind it, and the plans on offer. installed is false without metering;
// enabled is false when the deployment sells nothing (no checkout, no
// customer portal).
export interface OrgBillingLimit {
  meter: string
  shape?: string
  enforce: string
  max?: string
}
export interface OrgBillingPrice {
  id: string
  /** Decimal amount in major currency units, preserving the provider's precision. */
  amount: string
  currency: string
  interval: 'day' | 'week' | 'month' | 'year'
  intervalCount: number
  taxBehavior?: 'inclusive' | 'exclusive' | 'unspecified'
}
export interface OrgBillingPlan {
  name: string
  displayName?: string
  sellable: boolean
  current: boolean
  limits: OrgBillingLimit[]
  /** Authoritative recurring price supplied by the billing provider. */
  price?: OrgBillingPrice
}
export interface OrgBillingSubscription {
  entitledPlan?: string
  status?: string
  currentPeriodEnd?: string
  cancelAtPeriodEnd: boolean
  syncedAt?: string
}
export interface OrgBilling {
  installed: boolean
  enabled: boolean
  livemode: boolean
  defaultPlan?: string
  plan?: string
  planDisplayName?: string
  limits: OrgBillingLimit[]
  /** Entitlement overrides; they persist across plan changes. */
  overrides: OrgBillingLimit[]
  usage: Record<string, string>
  window?: { start: string; end: string }
  overSoftLimit: boolean
  overHardLimit: boolean
  subscription?: OrgBillingSubscription
  plans: OrgBillingPlan[]
}

export interface OrgRow {
  uuid: string
  displayName: string
  personal: boolean
  workspaceCreation?: string
  initialWorkspacePending?: boolean
  createdAt?: string
  // The CALLER's org-scope role. The tenant settings page hides
  // admin-only controls (member management, rename, delete) when this
  // isn't 'admin', instead of rendering buttons that only 403.
  role?: 'admin' | 'member'
}

export interface WorkspaceRow {
  uuid: string
  orgUUID: string
  // Optional: the hub omits the field for a workspace without a display
  // name. Callers must guard with
  // `?? ''` or `w.displayName || w.uuid` before reading.
  displayName?: string
  // 'Addon' for an add-on's own workspace, which holds its APIExport and its
  // contract; 'Team' for a workspace where tenant work lives.
  type?: 'Team' | 'Addon'
  // kcp logical-cluster short hash backing the workspace. Used to
  // retarget `/clusters/{clusterName}` when the user switches workspace
  // in the sidebar; omitted by the hub until the workspace reports Ready.
  clusterName?: string
  // The CALLER's workspace-scope role. Org admins are implicitly admin in
  // every child workspace, so the hub projects 'admin' for workspaces they
  // hold no explicit row in; an explicit row (admin or member) wins when
  // present. Gates the workspace-admin controls in tenant settings.
  role?: 'admin' | 'member'
  // Optional shared sidebar section layout configured by workspace admins.
  navigation?: WorkspaceNavigation
}

// A workspace can be selected while its cluster is still provisioning. It is
// not an operating target until the hub supplies a clusterName.
export function isWorkspaceUsable(workspace: WorkspaceRow | null | undefined): boolean {
  return !!workspace?.clusterName
}

export interface MemberRow {
  user: string
  role: 'admin' | 'member'
  // Human labels for the member — `user` is the CR name
  // ("static-user-47b9dce0…"), which is meaningless in a roster. Either
  // may be absent (pending invites, token users without profile data).
  email?: string
  userDisplayName?: string
  // What the roster search also matches for accounts without an email.
  rbacIdentity?: string
  // True when an email invitation has not been adopted by a first SSO sign-in yet.
  pending?: boolean
  orgUUID: string
  workspaceUUID?: string
}

export interface AddMemberOptions {
  // When true, an email without an existing account creates a pending invite.
  invite?: boolean
  // When false, suppresses automatic member.invited webhook dispatch.
  notify?: boolean
}

export interface ListReadStatus {
  sequence: number
  status: number | null
  denied: boolean
}

export interface CreateWorkspaceOptions {
  // Settings surfaces can create a workspace without changing the portal's
  // current operating target. The first-workspace flow keeps the default
  // selecting behavior by omitting this option.
  selectCreated?: boolean
  // Let a caller-owned form display the failure from its own request.
  throwOnError?: boolean
  // A version 7 UUID (requestIdV7) the caller keeps for one attempt: the hub
  // answers a retry of it with the workspace the first try made.
  requestId?: string
}

export interface WorkspaceDeleteResult {
  uuid: string
  ok: boolean
  error?: string
}

export interface DeleteWorkspacesOptions {
  // Lets the settings page stop queued sends when its route or scope changes.
  // The store also checks its own tenant, identity, and auth revisions.
  shouldContinue?: () => boolean
  // Called once for every unique requested workspace after it reaches a
  // terminal result, including validation failures and unsent cancellations.
  onProgress?: (result: WorkspaceDeleteResult, completed: number, total: number) => void
}

function loadPersisted(): PersistedTenant {
  try {
    const raw = localStorage.getItem(STORAGE_KEY)
    if (!raw) return { orgUUID: null, workspaceUUID: null, workspaceMode: 'workspace' }
    const parsed = JSON.parse(raw) as PersistedTenant
    const orgUUID = parsed.orgUUID ?? null
    const storedWorkspaceUUID = parsed.workspaceUUID ?? null
    const workspaceMode: 'workspace' | 'organization' = parsed.workspaceMode === 'organization' ||
      (orgUUID !== null && storedWorkspaceUUID === null)
      ? 'organization'
      : 'workspace'
    const normalized = {
      orgUUID,
      workspaceUUID: workspaceMode === 'organization' ? null : storedWorkspaceUUID,
      workspaceMode,
    }
    // Normalize the persisted boundary before any other store can read the
    // old workspace UUID on this tick.
    if (normalized.workspaceUUID !== storedWorkspaceUUID || normalized.workspaceMode !== parsed.workspaceMode) {
      savePersisted(normalized)
    }
    return normalized
  } catch {
    return { orgUUID: null, workspaceUUID: null, workspaceMode: 'workspace' }
  }
}

function savePersisted(value: PersistedTenant) {
  try {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(value))
  } catch {
    /* ignore quota / private-mode errors */
  }
}

export const useTenantStore = defineStore('tenant', () => {
  const routeManaged = ref(false)
  const persisted = loadPersisted()
  const orgUUID = ref<string | null>(persisted.orgUUID)
  const workspaceUUID = ref<string | null>(persisted.workspaceUUID)
  // Any persisted org without a workspace is an established organization-only
  // context, regardless of which store version wrote the record. A record with
  // no org remains first-login state and may choose the bootstrap default.
  const workspaceMode = ref<'workspace' | 'organization'>(
    persisted.workspaceMode
      ?? (persisted.orgUUID && !persisted.workspaceUUID ? 'organization' : 'workspace'),
  )
  // A persisted org-only mode is authoritative even if an older or manually
  // edited record still carries a workspace UUID. Do not let that stale UUID
  // rehydrate a usable cluster target during bootstrap.
  if (workspaceMode.value === 'organization') {
    workspaceUUID.value = null
    if (persisted.workspaceUUID !== null) {
      savePersisted({ orgUUID: orgUUID.value, workspaceUUID: null, workspaceMode: 'organization' })
    }
  }

  const orgs = ref<OrgRow[]>([])
  type OrgLoadState = 'idle' | 'loading' | 'ready' | 'error'
  const orgLoadState = ref<OrgLoadState>('idle')
  const orgError = ref<string | null>(null)
  const orgListLoaded = ref(false)
  const workspacesByOrg = ref<Record<string, WorkspaceRow[]>>({})
  const workspaceListLoadedByOrg = ref<Record<string, boolean>>({})
  type WorkspaceLoadState = 'idle' | 'loading' | 'ready' | 'error'
  const workspaceLoadStateByOrg = ref<Record<string, WorkspaceLoadState>>({})
  const workspaceErrorByOrg = ref<Record<string, string | null>>({})
  // Workspace reads are independent per organization. A refresh for org A
  // must not invalidate (or finish) an in-flight read for org B, while two
  // reads for the same org still use latest-result-wins semantics.
  const workspacePendingByOrg = ref<Record<string, number>>({})
  const workspaceRequestEpochByOrg = new Map<string, number>()
  // A delete is final, but a list read that raced the DELETE can still carry
  // the row. Keep deleted IDs until a list omits them or the identity resets,
  // so a lagging list cannot bring a deleted workspace back.
  const deletedWorkspacesByOrg = new Map<string, Set<string>>()
  const loading = ref(false)
  const error = ref<string | null>(null)
  const lastPlanLimitMeter = ref('')
  let orgRequestEpoch = 0
  let orgPending = 0
  let identityRevision = 0
  // The organization list is independent of the selected tenant, but
  // its result still belongs to the selection authority that started it. Keep
  // one request per selection revision so App bootstrap, the shell, and a
  // mounted settings page can share the same read. A later selection gets a
  // new key and therefore a fresh request whose epoch/revision fences this
  // older one.
  const orgRequestsBySelectionRevision = new Map<number, Promise<void>>()

  function updateLoading(): void {
    const workspacePending = Object.values(workspacePendingByOrg.value)
      .some((pending) => pending > 0)
    loading.value = orgPending > 0 || workspacePending
  }

  function dropDeletedWorkspace(targetOrgUUID: string, wsUUID: string): void {
    const deleted = deletedWorkspacesByOrg.get(targetOrgUUID) ?? new Set<string>()
    deleted.add(wsUUID)
    deletedWorkspacesByOrg.set(targetOrgUUID, deleted)
    const cached = workspacesByOrg.value[targetOrgUUID]
    if (!cached) return
    workspacesByOrg.value = {
      ...workspacesByOrg.value,
      [targetOrgUUID]: cached.filter((workspace) => workspace.uuid !== wsUUID),
    }
  }

  function beginWorkspaceRequest(targetOrgUUID: string): { epoch: number; selectionRevisionAtStart: number } {
    const epoch = (workspaceRequestEpochByOrg.get(targetOrgUUID) ?? 0) + 1
    workspaceRequestEpochByOrg.set(targetOrgUUID, epoch)
    workspacePendingByOrg.value = {
      ...workspacePendingByOrg.value,
      [targetOrgUUID]: (workspacePendingByOrg.value[targetOrgUUID] ?? 0) + 1,
    }
    workspaceLoadStateByOrg.value = {
      ...workspaceLoadStateByOrg.value,
      [targetOrgUUID]: 'loading',
    }
    workspaceErrorByOrg.value = {
      ...workspaceErrorByOrg.value,
      [targetOrgUUID]: null,
    }
    updateLoading()
    return { epoch, selectionRevisionAtStart: selectionRevision }
  }

  function finishWorkspaceRequest(targetOrgUUID: string): void {
    const pending = workspacePendingByOrg.value[targetOrgUUID] ?? 0
    const nextPending = Math.max(0, pending - 1)
    const next = { ...workspacePendingByOrg.value }
    if (nextPending === 0) delete next[targetOrgUUID]
    else next[targetOrgUUID] = nextPending
    workspacePendingByOrg.value = next
    updateLoading()
  }

  // List endpoints used by Settings intentionally keep their read failures
  // separate from the store-wide mutation error. The page loads the three
  // workspace access sections concurrently, so one shared `error` value would
  // let a slower read overwrite another section's explanation. Keys include
  // the exact org/workspace target so a locally inspected workspace never
  // inherits a different target's failure.
  type ListReadKind = 'org-members' | 'workspace-members'
  const listReadErrors = ref<Record<string, string | null>>({})
  const listReadStatuses = ref<Record<string, ListReadStatus>>({})
  const listReadSequences = new Map<string, number>()
  const listReadContexts = new Map<string, { targetOrgUUID: string; selectionRevisionAtStart: number }>()
  let listReadSequence = 0

  function listReadKey(kind: ListReadKind, targetOrgUUID: string, wsUUID?: string): string {
    return `${kind}:${targetOrgUUID}:${wsUUID ?? ''}`
  }

  function beginListRead(kind: ListReadKind, targetOrgUUID: string, wsUUID?: string): { key: string; sequence: number } {
    const key = listReadKey(kind, targetOrgUUID, wsUUID)
    const sequence = ++listReadSequence
    listReadSequences.set(key, sequence)
    listReadContexts.set(key, { targetOrgUUID, selectionRevisionAtStart: selectionRevision })
    listReadErrors.value = { ...listReadErrors.value, [key]: null }
    listReadStatuses.value = {
      ...listReadStatuses.value,
      [key]: { sequence, status: null, denied: false },
    }
    return { key, sequence }
  }

  function finishListRead(
    read: { key: string; sequence: number },
    message: string | null,
    status: number | null = null,
  ): void {
    if (listReadSequences.get(read.key) !== read.sequence) return
    listReadErrors.value = { ...listReadErrors.value, [read.key]: message }
    listReadStatuses.value = {
      ...listReadStatuses.value,
      [read.key]: { sequence: read.sequence, status, denied: status === 401 || status === 403 },
    }
  }

  function listReadError(kind: ListReadKind, targetOrgUUID: string, wsUUID?: string): string | null {
    return listReadErrors.value[listReadKey(kind, targetOrgUUID, wsUUID)] ?? null
  }

  /**
   * Return the latest status for this exact list target. The sequence check
   * prevents a late response from an older same-target read from looking like
   * the result of the current request; callers still apply their own page
   * generation/scope guard before consuming it.
   */
  function listReadStatus(
    kind: ListReadKind,
    targetOrgUUID: string,
    wsUUID?: string,
    expectedSequence?: number,
  ): ListReadStatus | null {
    const key = listReadKey(kind, targetOrgUUID, wsUUID)
    const latestSequence = listReadSequences.get(key)
    const status = listReadStatuses.value[key]
    const context = listReadContexts.get(key)
    if (
      latestSequence === undefined ||
      !status ||
      !context ||
      status.sequence !== latestSequence ||
      context.selectionRevisionAtStart !== selectionRevision ||
      (expectedSequence !== undefined && expectedSequence !== latestSequence)
    ) return null
    return { ...status }
  }

  function listReadDenied(
    kind: ListReadKind,
    targetOrgUUID: string,
    wsUUID?: string,
    expectedSequence?: number,
  ): boolean {
    return listReadStatus(kind, targetOrgUUID, wsUUID, expectedSequence)?.denied === true
  }

  // Targeted operations may finish after the user changes organizations. Keep
  // the legacy store-wide error for the active settings surface, but never let
  // an old organization's failure become the current organization's error.
  // The revision check also suppresses a late response after a switch away and
  // back to the same organization.
  function publishTargetError(
    targetOrgUUID: string,
    message: string,
    selectionRevisionAtStart?: number,
    planLimitMeterName = '',
  ): void {
    if (targetOrgUUID !== orgUUID.value) return
    if (selectionRevisionAtStart !== undefined && selectionRevisionAtStart !== selectionRevision) return
    error.value = message
    lastPlanLimitMeter.value = planLimitMeterName
  }

  function publishListReadError(
    read: { key: string; sequence: number },
    message: string,
    status: number | null = null,
  ): void {
    if (listReadSequences.get(read.key) !== read.sequence) return
    const context = listReadContexts.get(read.key)
    if (context) publishTargetError(context.targetOrgUUID, message, context.selectionRevisionAtStart)
    finishListRead(read, message, status)
  }

  function readException(prefix: string, errorValue: unknown): string {
    const detail = errorValue instanceof Error ? errorValue.message : String(errorValue ?? '')
    return detail ? `${prefix}: ${detail}` : prefix
  }

  // First-login provisioning state. On a brand-new account the hub's
  // org-bootstrap controller is still creating the personal org, the org
  // workspace, and the default child workspace (~10-25s cold start; the
  // REST list omits a workspace's clusterName until it reports Ready).
  // bootstrap() polls until the org + a ready workspace land and flips
  // this to 'ready'; App.vue shows the "creating control plane" takeover
  // while it is 'provisioning'. 'empty' means we gave up polling and the
  // org genuinely has no workspace — AppLayout's create-workspace wizard
  // takes over.
  //   idle         — not started
  //   provisioning — polling, no usable workspace yet (show takeover)
  //   ready        — org + workspace-with-clusterName available
  //   empty        — polled past budget, org has no workspace
  const bootstrapState = ref<'idle' | 'provisioning' | 'ready' | 'empty'>('idle')
  // Poll counter, surfaced to the provisioning screen so it can advance
  // its cosmetic step list and warn once we pass the cold-start budget.
  const bootstrapAttempts = ref(0)
  let bootstrapRunning = false
  // Every explicit org/workspace selection advances this revision. A
  // workspace create can outlive a chooser switch; the completion may select
  // its new row only when the selection context that started the request is
  // still current.
  let selectionRevision = 0
  let workspaceCreationSequence = 0

  function isCurrentWorkspaceCreate(
    targetOrgUUID: string,
    creationSequence: number,
    selectionRevisionAtStart: number,
  ): boolean {
    return targetOrgUUID === orgUUID.value &&
      creationSequence === workspaceCreationSequence &&
      selectionRevision === selectionRevisionAtStart
  }

  function delay(ms: number): Promise<void> {
    return new Promise((resolve) => setTimeout(resolve, ms))
  }

  const activeOrg = computed<OrgRow | null>(() =>
    orgUUID.value ? orgs.value.find((o) => o.uuid === orgUUID.value) ?? null : null,
  )
  const activeWorkspace = computed<WorkspaceRow | null>(() => {
    if (!orgUUID.value || !workspaceUUID.value) return null
    const wss = workspacesByOrg.value[orgUUID.value] ?? []
    return wss.find((w) => w.uuid === workspaceUUID.value) ?? null
  })
  const activeWorkspaceUsable = computed(() => isWorkspaceUsable(activeWorkspace.value))
  const workspaceLoadState = computed<WorkspaceLoadState>(() =>
    orgUUID.value ? workspaceLoadStateByOrg.value[orgUUID.value] ?? 'idle' : 'idle',
  )
  const workspaceSelectionHydrated = computed(() => workspaceLoadState.value === 'ready')

  // Whenever the selection changes, mirror to localStorage so a
  // refresh keeps the same active context.
  watch(
    [orgUUID, workspaceUUID, workspaceMode],
    ([o, w, mode]) => savePersisted({ orgUUID: o, workspaceUUID: w, workspaceMode: mode }),
  )

  // Called only after the URL's exact context was authorized. Metadata reads
  // and creation completions cannot substitute an operating target afterward.
  function activateRouteContext(org: OrgRow, workspace: WorkspaceRow | null): void {
    routeManaged.value = true
    selectionRevision++
    orgRequestEpoch++
    orgs.value = [...orgs.value.filter((item) => item.uuid !== org.uuid), org]
    orgLoadState.value = 'ready'
    orgError.value = null
    orgUUID.value = org.uuid
    workspaceUUID.value = workspace?.uuid ?? null
    workspaceMode.value = workspace ? 'workspace' : 'organization'
    if (workspace) {
      // Invalidate list reads started before this authoritative detail read.
      workspaceRequestEpochByOrg.set(org.uuid, (workspaceRequestEpochByOrg.get(org.uuid) ?? 0) + 1)
      workspacesByOrg.value = { ...workspacesByOrg.value, [org.uuid]: [
        ...(workspacesByOrg.value[org.uuid] ?? []).filter((item) => item.uuid !== workspace.uuid), workspace,
      ] }
      workspaceLoadStateByOrg.value = { ...workspaceLoadStateByOrg.value, [org.uuid]: 'ready' }
      workspaceErrorByOrg.value = { ...workspaceErrorByOrg.value, [org.uuid]: null }
    }
    bootstrapState.value = 'ready'
    clearError()
  }

  function resetForIdentity(): void {
    identityRevision++
    selectionRevision++
    orgRequestEpoch++
    workspaceCreationSequence++
    // Keep epochs monotonic so a new read cannot reuse an old request's ID.
    for (const [org, epoch] of workspaceRequestEpochByOrg) workspaceRequestEpochByOrg.set(org, epoch + 1)
    orgRequestsBySelectionRevision.clear()
    deletedWorkspacesByOrg.clear()
    listReadSequences.clear()
    listReadContexts.clear()
    orgPending = 0
    workspacePendingByOrg.value = {}
    orgs.value = []
    orgListLoaded.value = false
    orgLoadState.value = 'idle'
    orgError.value = null
    workspacesByOrg.value = {}
    workspaceListLoadedByOrg.value = {}
    workspaceLoadStateByOrg.value = {}
    workspaceErrorByOrg.value = {}
    listReadErrors.value = {}
    listReadStatuses.value = {}
    orgUUID.value = null
    workspaceUUID.value = null
    workspaceMode.value = 'workspace'
    bootstrapState.value = 'idle'
    bootstrapAttempts.value = 0
    clearError()
    updateLoading()
  }

  function clearError() {
    error.value = null
    lastPlanLimitMeter.value = ''
  }

  function fetchOrgs(): Promise<void> {
    const requestIdentity = identityRevision
    const selectionRevisionAtStart = selectionRevision
    const inFlight = orgRequestsBySelectionRevision.get(selectionRevisionAtStart)
    if (inFlight) return inFlight

    const requestEpoch = ++orgRequestEpoch
    orgPending++
    updateLoading()
    clearError()
    orgLoadState.value = 'loading'
    orgError.value = null

    const resetStaleLoadState = (): void => {
      if (
        requestEpoch === orgRequestEpoch &&
        selectionRevision !== selectionRevisionAtStart &&
        orgLoadState.value === 'loading'
      ) {
        orgLoadState.value = 'idle'
        orgError.value = null
      }
    }

    let request!: Promise<void>
    request = (async (): Promise<void> => {
      try {
        const resp = await authFetch(organizationsURL())
        if (requestEpoch !== orgRequestEpoch || selectionRevision !== selectionRevisionAtStart) {
          resetStaleLoadState()
          return
        }
        if (!resp.ok) {
          const message = `Unable to load organizations (HTTP ${resp.status}). Try again.`
          error.value = `failed to list orgs: ${resp.status}`
          orgLoadState.value = 'error'
          orgError.value = message
          return
        }
        const data = await listRows(resp, organizationRow)
        if (requestEpoch !== orgRequestEpoch || selectionRevision !== selectionRevisionAtStart) {
          resetStaleLoadState()
          return
        }
        orgListLoaded.value = true
        orgs.value = data
        orgLoadState.value = 'ready'
        orgError.value = null
        // A user selection made while this request was in flight is the
        // authority. Do not let a late org list response reset it; a later
        // refresh can validate the selection against fresh data.
        if (selectionRevision !== selectionRevisionAtStart) return
        // Default selection: prefer the personal org; else first row.
        if (!routeManaged.value && !orgUUID.value && orgs.value.length > 0) {
          const personal = orgs.value.find((o) => o.personal)
          selectionRevision++
          orgUUID.value = (personal ?? orgs.value[0]).uuid
          // No persisted authority exists here, so this is the first-login
          // bootstrap path and may choose a default workspace below.
          workspaceMode.value = 'workspace'
        }
        // Validate the persisted selection still exists; otherwise reset.
        if (!routeManaged.value && orgUUID.value && !orgs.value.find((o) => o.uuid === orgUUID.value)) {
          selectionRevision++
          orgUUID.value = orgs.value[0]?.uuid ?? null
          workspaceUUID.value = null
          workspaceMode.value = 'workspace'
        }
      } catch (e: unknown) {
        if (requestEpoch === orgRequestEpoch && selectionRevision === selectionRevisionAtStart) {
          const message = readException('Unable to load organizations. Try again', e)
          orgLoadState.value = 'error'
          orgError.value = message
          error.value = e instanceof Error ? e.message : String(e ?? 'Failed to list organizations.')
        } else {
          resetStaleLoadState()
        }
      } finally {
        if (requestIdentity === identityRevision) {
          orgPending = Math.max(0, orgPending - 1)
          updateLoading()
        }
        // Only the request that installed this entry may remove it. This
        // keeps an older fenced request from deleting a newer same-key entry
        // and makes the next call retry after either success or failure.
        if (orgRequestsBySelectionRevision.get(selectionRevisionAtStart) === request) {
          orgRequestsBySelectionRevision.delete(selectionRevisionAtStart)
        }
      }
    })()
    orgRequestsBySelectionRevision.set(selectionRevisionAtStart, request)
    return request
  }

  async function fetchWorkspaces(
    targetOrgUUID: string,
    options: { selectDefault?: boolean } = {},
  ): Promise<void> {
    if (!targetOrgUUID) return
    const requestIdentity = identityRevision
    const { epoch, selectionRevisionAtStart } = beginWorkspaceRequest(targetOrgUUID)
    if (targetOrgUUID === orgUUID.value) clearError()
    try {
      const resp = await authFetch(workspacesURL(targetOrgUUID))
      if (epoch !== workspaceRequestEpochByOrg.get(targetOrgUUID)) return
      if (!resp.ok) {
        const message = `failed to list workspaces: ${resp.status}`
        if (targetOrgUUID === orgUUID.value) {
          error.value = `failed to list workspaces: ${resp.status}`
        }
        workspaceLoadStateByOrg.value = {
          ...workspaceLoadStateByOrg.value,
          [targetOrgUUID]: 'error',
        }
        workspaceErrorByOrg.value = {
          ...workspaceErrorByOrg.value,
          [targetOrgUUID]: message,
        }
        return
      }
      const items = await listRows(resp, (object) => workspaceRow(object, targetOrgUUID))
      if (epoch !== workspaceRequestEpochByOrg.get(targetOrgUUID)) return
      // Team workspaces first: the default workspace is the first usable one,
      // and that should be a place to work, not an add-on's own workspace.
      items.sort((a, b) => Number(a.type === 'Addon') - Number(b.type === 'Addon'))
      const deleted = deletedWorkspacesByOrg.get(targetOrgUUID)
      if (deleted) {
        for (const uuid of [...deleted]) {
          if (!items.some((workspace) => workspace.uuid === uuid)) deleted.delete(uuid)
        }
        if (deleted.size === 0) deletedWorkspacesByOrg.delete(targetOrgUUID)
      }
      const list = deleted?.size ? items.filter((workspace) => !deleted.has(workspace.uuid)) : items
      workspacesByOrg.value = { ...workspacesByOrg.value, [targetOrgUUID]: list }
      workspaceListLoadedByOrg.value = { ...workspaceListLoadedByOrg.value, [targetOrgUUID]: true }
      workspaceLoadStateByOrg.value = {
        ...workspaceLoadStateByOrg.value,
        [targetOrgUUID]: 'ready',
      }
      workspaceErrorByOrg.value = {
        ...workspaceErrorByOrg.value,
        [targetOrgUUID]: null,
      }
      // Bootstrap and the legacy settings tree select a sensible default.
      // Explicit organization switching opts out so choosing an authority
      // boundary never silently chooses an operating workspace as well.
      const allowDefault = options.selectDefault !== false && workspaceMode.value !== 'organization'
      if (!routeManaged.value && targetOrgUUID === orgUUID.value && selectionRevision === selectionRevisionAtStart) {
        const selected = workspaceUUID.value
          ? list.find((w) => w.uuid === workspaceUUID.value)
          : null
        if (!selected || !isWorkspaceUsable(selected)) {
          // Still-provisioning rows are not operating targets.
          // Clear a stale persisted UUID, then choose only a ready row for
          // automatic defaults; the user can explicitly retry once the row
          // reports a clusterName.
          const nextWorkspaceUUID = allowDefault
            ? list.find((w) => isWorkspaceUsable(w))?.uuid ?? null
            : null
          if (workspaceUUID.value !== nextWorkspaceUUID) {
            selectionRevision++
            workspaceUUID.value = nextWorkspaceUUID
          }
        }
        clearError()
      }
    } catch (e: unknown) {
      if (epoch !== workspaceRequestEpochByOrg.get(targetOrgUUID)) return
      const message = e instanceof Error ? e.message : String(e ?? 'Failed to list workspaces.')
      if (targetOrgUUID === orgUUID.value) error.value = (e as Error).message
      workspaceLoadStateByOrg.value = {
        ...workspaceLoadStateByOrg.value,
        [targetOrgUUID]: 'error',
      }
      workspaceErrorByOrg.value = {
        ...workspaceErrorByOrg.value,
        [targetOrgUUID]: message,
      }
    } finally {
      if (requestIdentity === identityRevision) finishWorkspaceRequest(targetOrgUUID)
    }
  }

  function selectOrg(uuid: string) {
    if (orgUUID.value === uuid) return
    clearError()
    selectionRevision++
    orgUUID.value = uuid
    workspaceMode.value = 'workspace'
    // Clear workspace selection on org switch so we don't carry stale
    // state from the previous org.
    workspaceUUID.value = null
    savePersisted({ orgUUID: uuid, workspaceUUID: null, workspaceMode: 'workspace' })
    // Lazy-load workspaces if we haven't seen them for this org.
    if (!workspacesByOrg.value[uuid] || workspaceLoadStateByOrg.value[uuid] !== 'ready') {
      void fetchWorkspaces(uuid)
    } else {
      const list = workspacesByOrg.value[uuid] ?? []
      workspaceUUID.value = list.find((w) => isWorkspaceUsable(w))?.uuid ?? null
    }
  }

  // Organization switching is a governance-context action, not a shortcut to
  // an arbitrary workspace. Keep selectOrg() for bootstrap/settings flows that
  // intentionally enter the first workspace; the shell org switcher uses this
  // action and leaves workspace selection to the separate workspace control.
  async function selectOrganization(uuid: string): Promise<void> {
    if (
      orgUUID.value === uuid &&
      workspaceMode.value === 'organization' &&
      workspaceUUID.value === null
    ) return
    clearError()
    selectionRevision++
    orgUUID.value = uuid
    workspaceMode.value = 'organization'
    workspaceUUID.value = null
    // Persist this authority boundary synchronously. The App watchers may
    // run before Vue's persistence watcher flushes, and must not observe the
    // previous workspace while loading the new org.
    savePersisted({ orgUUID: uuid, workspaceUUID: null, workspaceMode: 'organization' })
    if (!workspacesByOrg.value[uuid] || workspaceLoadStateByOrg.value[uuid] !== 'ready') {
      await fetchWorkspaces(uuid, { selectDefault: false })
    }
  }

  function selectWorkspace(uuid: string): boolean {
    const selected = orgUUID.value
      ? workspacesByOrg.value[orgUUID.value]?.find((workspace) => workspace.uuid === uuid)
      : undefined
    if (!selected || !isWorkspaceUsable(selected)) return false
    if (workspaceUUID.value === uuid && workspaceMode.value === 'workspace') return false
    clearError()
    selectionRevision++
    workspaceMode.value = 'workspace'
    workspaceUUID.value = uuid
    // Persist the boundary synchronously. Requests can complete before Vue
    // flushes the persistence watcher; they must observe this workspace
    // rather than the one that was selected previously.
    savePersisted({ orgUUID: orgUUID.value, workspaceUUID: uuid, workspaceMode: 'workspace' })
    return true
  }

  async function createOrg(displayName: string, requestId?: string): Promise<OrgRow | null> {
    const resp = await authFetch(organizationsURL(), createOrganizationRequest(displayName, requestId))
    if (!resp.ok) {
      // A 409 QuotaExceeded carries the hub's own sentence (how many of how
      // many); show that rather than a bare status.
      error.value = (await statusMessage(resp)) || `failed to create org: ${resp.status}`
      return null
    }
    const created = organizationRow(await resp.json())
    await fetchOrgs()
    if (!routeManaged.value) await selectOrganization(created.uuid)
    return created
  }

  async function createWorkspace(
    targetOrgUUID: string,
    displayName: string,
    options: CreateWorkspaceOptions = {},
  ): Promise<WorkspaceRow | null> {
    const creationSequence = ++workspaceCreationSequence
    const selectionRevisionAtStart = selectionRevision
    const workspaceAtStart = workspaceUUID.value
    const resp = await authFetch(workspacesURL(targetOrgUUID), createWorkspaceRequest(displayName, options.requestId))
    if (!resp.ok) {
      const message = await hubMessage(resp, 'Unable to create workspace', 'Try again.')
      const limit = await planLimitMeter(resp)
      // The POST may resolve after the caller switched organizations. Do not
      // publish an old target's failure through the shared store error, where
      // the newly active organization would render it as its own problem.
      if (isCurrentWorkspaceCreate(targetOrgUUID, creationSequence, selectionRevisionAtStart)) {
        error.value = message
      }
      // A create refused by the organization's plan names the meter, so the
      // caller can offer the way to a larger plan.
      if (options.throwOnError) throw limit ? new PlanLimitError(message, limit) : new Error(message)
      return null
    }
    const created = workspaceRow(await resp.json(), targetOrgUUID)
    const selectCreated = options.selectCreated !== false
    // Refresh the target list without selecting a default. Per-org epochs keep
    // this late refresh from superseding another organization's request, and
    // the selection fence below keeps it from changing the active context.
    await fetchWorkspaces(targetOrgUUID, { selectDefault: false })
    if (!isCurrentWorkspaceCreate(targetOrgUUID, creationSequence, selectionRevisionAtStart)) return created
    if (
      isCurrentWorkspaceCreate(targetOrgUUID, creationSequence, selectionRevisionAtStart) &&
      selectCreated && !routeManaged.value &&
      workspaceUUID.value === workspaceAtStart &&
      workspacesByOrg.value[targetOrgUUID]?.some((workspace) => workspace.uuid === created.uuid)
    ) {
      // The first-workspace flow intentionally transitions from org-only
      // governance context into an operating context. Keep the mode aligned
      // with the selected (possibly still-provisioning) workspace so reloads
      // do not silently return to organization-only state. Settings callers
      // pass selectCreated:false and leave the current operating target alone.
      workspaceMode.value = 'workspace'
      selectionRevision++
      workspaceUUID.value = created.uuid
    }
    return created
  }

  // bootstrap drives the first-login experience. It polls the organization
  // list and the active org's workspaces until the hub's org-bootstrap controller
  // has produced a personal org and a workspace that reports a clusterName
  // (i.e. its kcp cluster is Ready and /clusters/{cluster} will resolve).
  // While it waits, bootstrapState stays 'provisioning' and App.vue shows
  // the "creating control plane" takeover.
  //
  // Returning users — anyone with a persisted selection — skip the takeover
  // entirely. An explicit org-only selection is a real mode, not a missing
  // workspace: refresh its org/workspace metadata without selecting a default
  // and keep the settings/organization surfaces available during the read.
  // Idempotent: a second call while one is in flight is a no-op.
  async function bootstrap(): Promise<void> {
    if (routeManaged.value) return
    if (bootstrapRunning) return
    bootstrapRunning = true
    try {
      if (orgUUID.value && workspaceMode.value === 'organization') {
        bootstrapState.value = 'ready'
        await fetchOrgs()
        if (orgUUID.value) {
          await fetchWorkspaces(orgUUID.value, {
            selectDefault: workspaceMode.value !== 'organization',
          })
        }
        return
      }

      // Optimistic path: a cached selection means the control plane already
      // existed last session. Don't block the UI; just refresh quietly.
      if (orgUUID.value && workspaceUUID.value) {
        bootstrapState.value = 'ready'
        try {
          await fetchOrgs()
          if (orgUUID.value) await fetchWorkspaces(orgUUID.value, { selectDefault: true })
        } catch {
          /* best-effort refresh; the cached selection still drives the UI */
        }
        return
      }

      bootstrapState.value = 'provisioning'
      // ~90s budget at 2s spacing, matching the hub login handler's own
      // wait for the default cluster. Past it we fall back to the manual
      // create-workspace wizard rather than spin forever.
      const MAX_ATTEMPTS = 45
      const DELAY_MS = 2000
      for (bootstrapAttempts.value = 0; bootstrapAttempts.value < MAX_ATTEMPTS; bootstrapAttempts.value++) {
        await fetchOrgs()
        if (orgUUID.value) {
          await fetchWorkspaces(orgUUID.value)
          const list = workspacesByOrg.value[orgUUID.value] ?? []
          // Ready == a workspace whose kcp cluster is up (clusterName set).
          // The list can briefly carry the default workspace without a
          // clusterName; keep polling so the app doesn't target a cluster
          // that isn't serving yet.
          const ready = list.find((w) => isWorkspaceUsable(w))
          if (ready) {
            const selected = workspaceUUID.value
              ? list.find((w) => w.uuid === workspaceUUID.value)
              : null
            if (!isWorkspaceUsable(selected)) {
              workspaceUUID.value = ready.uuid
            }
            bootstrapState.value = 'ready'
            return
          }
        }
        // Org or its default workspace not up yet — keep the takeover and
        // poll again.
        bootstrapState.value = 'provisioning'
        await delay(DELAY_MS)
      }
      // Budget exhausted. If we have an org but no workspace, hand off to
      // the manual wizard; otherwise leave it as best-effort and let the
      // chip's own fetches surface whatever exists.
      bootstrapState.value = 'empty'
    } finally {
      bootstrapRunning = false
    }
  }

  // ===== org-level CRUD =====

  async function patchOrgDisplayName(targetOrgUUID: string, displayName: string): Promise<boolean> {
    const selectionRevisionAtStart = selectionRevision
    const resp = await authFetch(organizationsURL(targetOrgUUID), patchSpecRequest({ displayName }))
    if (!resp.ok) {
      publishTargetError(targetOrgUUID, `failed to patch org: ${resp.status}`, selectionRevisionAtStart)
      return false
    }
    await fetchOrgs()
    return true
  }

  // hubMessage is the hub's own sentence from a failed response, else the
  // fallback with the status.
  async function hubMessage(resp: Response, fallback: string, recovery?: string): Promise<string> {
    const message = await statusMessage(resp)
    if (!message && recovery) return `${fallback} (HTTP ${resp.status}). ${recovery}`
    return message || `${fallback}: ${resp.status}`
  }

  // fetchOrgBilling reads the organization's plan, limits and usage. Any
  // member may; without metering the hub answers installed: false.
  async function fetchOrgBilling(targetOrgUUID: string, signal?: AbortSignal): Promise<OrgBilling> {
    const resp = await authFetch(organizationBillingURL(targetOrgUUID), { signal })
    if (!resp.ok) throw new Error(await hubMessage(resp, 'failed to load billing'))
    return (await resp.json()) as OrgBilling
  }

  // startOrgCheckout and openOrgBillingPortal return the address of a page
  // the payment provider hosts; the caller sends the browser there. Only an
  // organization admin may ask.
  async function hostedBillingPage(url: string, init: RequestInit, fallback: string): Promise<string> {
    const resp = await authFetch(url, init)
    if (!resp.ok) throw new Error(await hubMessage(resp, fallback))
    const session = (await resp.json()) as { url?: string } | null
    if (!session?.url) throw new Error(`${fallback}: the hub answered without an address`)
    return session.url
  }

  function startOrgCheckout(targetOrgUUID: string, plan: string, priceID?: string): Promise<string> {
    return hostedBillingPage(organizationBillingURL(targetOrgUUID, 'checkout'), checkoutRequest(plan, priceID), 'failed to start checkout')
  }

  function openOrgBillingPortal(targetOrgUUID: string): Promise<string> {
    return hostedBillingPage(organizationBillingURL(targetOrgUUID, 'billingportal'), billingPortalRequest(), 'failed to open the billing portal')
  }

  // Deleting an organization is final. The hub hides an organization while its
  // cleanup runs, so the refreshed list no longer carries it.
  async function deleteOrg(targetOrgUUID: string): Promise<boolean> {
    const selectionRevisionAtStart = selectionRevision
    const identityRevisionAtStart = identityRevision
    const resp = await authFetch(organizationsURL(targetOrgUUID), { method: 'DELETE' })
    if (!resp.ok) {
      const msg = await statusMessage(resp)
      publishTargetError(
        targetOrgUUID,
        msg ? `failed to delete org: ${msg}` : `failed to delete org: ${resp.status}`,
        selectionRevisionAtStart,
      )
      return false
    }
    if (identityRevision === identityRevisionAtStart) {
      orgs.value = orgs.value.filter((org) => org.uuid !== targetOrgUUID)
    }
    await fetchOrgs()
    return true
  }

  // ===== workspace CRUD =====

  async function patchWorkspaceDisplayName(targetOrgUUID: string, wsUUID: string, displayName: string): Promise<boolean> {
    const selectionRevisionAtStart = selectionRevision
    const resp = await authFetch(workspacesURL(targetOrgUUID, wsUUID), patchSpecRequest({ displayName }))
    if (!resp.ok) {
      publishTargetError(targetOrgUUID, `failed to patch workspace: ${resp.status}`, selectionRevisionAtStart)
      return false
    }
    await fetchWorkspaces(targetOrgUUID, { selectDefault: false })
    return true
  }

  async function patchWorkspaceNavigation(
    targetOrgUUID: string,
    wsUUID: string,
    navigation: WorkspaceNavigation | null,
  ): Promise<{ ok: boolean; error?: string }> {
    const identityRevisionAtStart = identityRevision
    const authRevisionAtStart = authSessionRevision()
    const resp = await authFetch(workspacesURL(targetOrgUUID, wsUUID), patchSpecRequest({ navigation }))
    if (!resp.ok) {
      return { ok: false, error: await hubMessage(resp, 'Unable to save workspace navigation') }
    }
    const updated = workspaceRow(await resp.json(), targetOrgUUID)
    if (identityRevision === identityRevisionAtStart && authSessionRevision() === authRevisionAtStart) {
      const existing = workspacesByOrg.value[targetOrgUUID]
      if (existing) {
        const idx = existing.findIndex((workspace) => workspace.uuid === wsUUID)
        if (idx >= 0) {
          const next = [...existing]
          next[idx] = updated
          workspacesByOrg.value = { ...workspacesByOrg.value, [targetOrgUUID]: next }
        }
      }
    }
    return { ok: true }
  }

  // Deleting a workspace is immediate and final.
  async function deleteWorkspace(targetOrgUUID: string, wsUUID: string): Promise<boolean> {
    const selectionRevisionAtStart = selectionRevision
    const identityRevisionAtStart = identityRevision
    const authRevisionAtStart = authSessionRevision()
    const resp = await authFetch(workspacesURL(targetOrgUUID, wsUUID), { method: 'DELETE' })
    if (!resp.ok) {
      const msg = await statusMessage(resp)
      publishTargetError(
        targetOrgUUID,
        msg ? `failed to delete workspace: ${msg}` : `failed to delete workspace: ${resp.status}`,
        selectionRevisionAtStart,
      )
      return false
    }
    // Drop the row locally only while the initiating scope still owns this
    // cache; the follow-up list adopts the hub's inventory.
    if (
      identityRevision === identityRevisionAtStart &&
      authSessionRevision() === authRevisionAtStart &&
      orgUUID.value === targetOrgUUID &&
      selectionRevision === selectionRevisionAtStart
    ) {
      dropDeletedWorkspace(targetOrgUUID, wsUUID)
    }
    await fetchWorkspaces(targetOrgUUID, { selectDefault: false })
    return true
  }

  /**
   * Delete multiple workspaces with bounded concurrency and per-item
   * outcomes. This intentionally does not reload the workspace list; callers
   * should perform one final `fetchWorkspaces(targetOrgUUID, { selectDefault:
   * false })` after the batch settles.
   */
  async function deleteWorkspaces(
    targetOrgUUID: string,
    workspaceUUIDs: string[],
    options: DeleteWorkspacesOptions = {},
  ): Promise<WorkspaceDeleteResult[]> {
    const uuids = [...new Set(workspaceUUIDs)]
    if (uuids.length === 0) return []

    const selectionRevisionAtStart = selectionRevision
    const identityRevisionAtStart = identityRevision
    const authRevisionAtStart = authSessionRevision()
    const total = uuids.length
    const results: WorkspaceDeleteResult[] = new Array(total)
    let completed = 0

    const report = (index: number, result: WorkspaceDeleteResult): void => {
      results[index] = result
      completed++
      try {
        options.onProgress?.(result, completed, total)
      } catch {
        // A progress display must not interrupt requests already in progress.
      }
    }

    const contextStopReason = (): string | null => {
      if (authSessionRevision() !== authRevisionAtStart) {
        return 'Not sent: the authentication context changed before this request was sent.'
      }
      if (identityRevision !== identityRevisionAtStart) {
        return 'Not sent: the tenant identity changed before this request was sent.'
      }
      if (
        selectionRevision !== selectionRevisionAtStart ||
        orgUUID.value !== targetOrgUUID
      ) {
        return 'Not sent: the tenant selection changed before this request was sent.'
      }
      if (options.shouldContinue) {
        try {
          if (!options.shouldContinue()) {
            return 'Not sent: the batch was canceled before this request was sent.'
          }
        } catch {
          return 'Not sent: the batch was canceled before this request was sent.'
        }
      }
      return null
    }

    const workspaceForDelete = (uuid: string): { workspace?: WorkspaceRow; error?: string } => {
      const workspace = (workspacesByOrg.value[targetOrgUUID] ?? [])
        .find((row) => row.uuid === uuid)
      if (!workspace) {
        const foreign = Object.values(workspacesByOrg.value)
          .flat()
          .find((row) => row.uuid === uuid)
        return foreign
          ? { error: 'Workspace belongs to another organization.' }
          : { error: 'Workspace is not present in the selected organization.' }
      }
      if (workspace.orgUUID !== targetOrgUUID) {
        return { error: 'Workspace belongs to another organization.' }
      }
      if (workspace.role !== 'admin') {
        return { error: 'Workspace administration is required.' }
      }
      if (orgUUID.value === targetOrgUUID && workspaceUUID.value === uuid) {
        return { error: 'Cannot delete the current workspace.' }
      }
      return { workspace }
    }

    const queuedIndexes: number[] = []
    for (let index = 0; index < uuids.length; index++) {
      const validation = workspaceForDelete(uuids[index])
      if (validation.error) {
        report(index, { uuid: uuids[index], ok: false, error: validation.error })
      } else {
        queuedIndexes.push(index)
      }
    }

    let nextQueuedIndex = 0
    const worker = async (): Promise<void> => {
      while (nextQueuedIndex < queuedIndexes.length) {
        const index = queuedIndexes[nextQueuedIndex++]
        const uuid = uuids[index]
        const stopReason = contextStopReason()
        if (stopReason) {
          report(index, { uuid, ok: false, error: stopReason })
          continue
        }

        // Re-read the cached row immediately before every send. The page may
        // have refreshed it while earlier requests were still in flight.
        const validation = workspaceForDelete(uuid)
        if (validation.error) {
          report(index, { uuid, ok: false, error: validation.error })
          continue
        }

        try {
          const resp = await authFetch(workspacesURL(targetOrgUUID, uuid), { method: 'DELETE' })
          if (!resp.ok) {
            const detail = await statusMessage(resp)
            report(index, {
              uuid,
              ok: false,
              error: detail || `Failed to delete workspace (HTTP ${resp.status}).`,
            })
            continue
          }

          // Drop the deleted row locally only while the initiating scope
          // still owns this cache. The result itself remains truthful even if
          // the user changed account, route, or tenant during the request.
          if (
            identityRevision === identityRevisionAtStart &&
            authSessionRevision() === authRevisionAtStart &&
            selectionRevision === selectionRevisionAtStart &&
            orgUUID.value === targetOrgUUID
          ) {
            dropDeletedWorkspace(targetOrgUUID, uuid)
          }
          report(index, { uuid, ok: true })
        } catch (errorValue: unknown) {
          const error = authSessionRevision() !== authRevisionAtStart
            ? 'Request outcome unavailable: the authentication context changed while this request was in flight.'
            : readException('Failed to delete workspace', errorValue)
          report(index, { uuid, ok: false, error })
        }
      }
    }

    await Promise.all(Array.from({ length: Math.min(3, queuedIndexes.length) }, () => worker()))
    return results
  }

  // ===== Org membership =====

  async function listOrgMembers(targetOrgUUID: string): Promise<MemberRow[]> {
    const read = beginListRead('org-members', targetOrgUUID)
    try {
      const resp = await authFetch(membershipsURL(targetOrgUUID))
      if (!resp.ok) {
        const message = `failed to list org members: ${resp.status}`
        publishListReadError(read, message, resp.status)
        return []
      }
      const members = await listRows(resp, (object) => memberRow(object, targetOrgUUID))
      finishListRead(read, null, resp.status)
      return members
    } catch (errorValue: unknown) {
      const message = readException('failed to list org members', errorValue)
      publishListReadError(read, message)
      return []
    }
  }

  async function addMember(
    targetOrgUUID: string,
    wsUUID: string | undefined,
    user: string,
    role: 'admin' | 'member',
    options?: AddMemberOptions,
  ): Promise<MemberRow | null> {
    const selectionRevisionAtStart = selectionRevision
    if (targetOrgUUID === orgUUID.value) lastPlanLimitMeter.value = ''
    let resp: Response
    try {
      resp = await authFetch(membershipsURL(targetOrgUUID, wsUUID), addMemberRequest(user, role, options))
    } catch (error) {
      publishTargetError(
        targetOrgUUID,
        `failed to add member: ${error instanceof Error ? error.message : 'network error'}`,
        selectionRevisionAtStart,
      )
      return null
    }
    if (!resp.ok) {
      const limit = await planLimitMeter(resp)
      const msg = await statusMessage(resp)
      const message = limit && msg
        ? msg
        : (msg ? `failed to add member: ${msg}` : `failed to add member: ${resp.status}`)
      publishTargetError(targetOrgUUID, message, selectionRevisionAtStart, limit)
      return null
    }
    const body = await resp.json().catch(() => ({}))
    return memberRow(body, targetOrgUUID, wsUUID)
  }

  async function addOrgMember(
    targetOrgUUID: string,
    user: string,
    role: 'admin' | 'member',
    options?: AddMemberOptions,
  ): Promise<MemberRow | null> {
    return addMember(targetOrgUUID, undefined, user, role, options)
  }

  async function patchOrgMemberRole(targetOrgUUID: string, user: string, role: 'admin' | 'member'): Promise<boolean> {
    const selectionRevisionAtStart = selectionRevision
    const resp = await authFetch(membershipsURL(targetOrgUUID, undefined, user), patchSpecRequest({ role }))
    if (!resp.ok) {
      publishTargetError(targetOrgUUID, `failed to patch member role: ${resp.status}`, selectionRevisionAtStart)
      return false
    }
    return true
  }

  // Removing someone from an organization also removes them from its
  // workspaces.
  async function removeOrgMember(targetOrgUUID: string, user: string): Promise<boolean> {
    const selectionRevisionAtStart = selectionRevision
    const resp = await authFetch(membershipsURL(targetOrgUUID, undefined, user), { method: 'DELETE' })
    if (!resp.ok) {
      publishTargetError(targetOrgUUID, `failed to remove member: ${resp.status}`, selectionRevisionAtStart)
      return false
    }
    return true
  }

  // ===== Workspace membership =====
  // Org membership only grants the org context; a member sees a
  // workspace only once they have a workspace-scope row here (the
  // backend also grants the matching kcp RBAC so the kcp proxy
  // lets them in). This is how you grant access to an *existing*
  // workspace — creating one grants the creator automatically.

  async function listWorkspaceMembers(targetOrgUUID: string, wsUUID: string): Promise<MemberRow[]> {
    const read = beginListRead('workspace-members', targetOrgUUID, wsUUID)
    try {
      const resp = await authFetch(membershipsURL(targetOrgUUID, wsUUID))
      if (!resp.ok) {
        const message = `failed to list workspace members: ${resp.status}`
        publishListReadError(read, message, resp.status)
        return []
      }
      const members = await listRows(resp, (object) => memberRow(object, targetOrgUUID, wsUUID))
      finishListRead(read, null, resp.status)
      return members
    } catch (errorValue: unknown) {
      const message = readException('failed to list workspace members', errorValue)
      publishListReadError(read, message)
      return []
    }
  }

  async function addWorkspaceMember(
    targetOrgUUID: string,
    wsUUID: string,
    user: string,
    role: 'admin' | 'member',
    options?: AddMemberOptions,
  ): Promise<MemberRow | null> {
    return addMember(targetOrgUUID, wsUUID, user, role, options)
  }

  async function mintInvite(
    targetOrgUUID: string,
    wsUUID: string | undefined,
    user: string,
    options?: { notify?: boolean; resend?: boolean; workspace?: string },
  ): Promise<MembershipInviteResult | null> {
    const selectionRevisionAtStart = selectionRevision
    let resp: Response
    try {
      resp = await authFetch(membershipInviteURL(targetOrgUUID, user, wsUUID), membershipInviteRequest(options))
    } catch (error) {
      publishTargetError(
        targetOrgUUID,
        `failed to manage invite: ${error instanceof Error ? error.message : 'network error'}`,
        selectionRevisionAtStart,
      )
      return null
    }
    if (!resp.ok) {
      const msg = resp.status === 429
        ? (options?.resend
          ? 'Please wait a minute before resending this invite.'
          : ((await statusMessage(resp)) || 'Too many invite requests. Please wait a moment and try again.'))
        : ((await statusMessage(resp)) || `failed to manage invite: ${resp.status}`)
      publishTargetError(targetOrgUUID, msg, selectionRevisionAtStart)
      return null
    }
    try {
      return (await resp.json()) as MembershipInviteResult
    } catch {
      publishTargetError(targetOrgUUID, 'failed to read invite response', selectionRevisionAtStart)
      return null
    }
  }

  async function mintOrgInviteLink(
    targetOrgUUID: string,
    user: string,
    options?: { notify?: boolean; resend?: boolean; workspace?: string },
  ): Promise<MembershipInviteResult | null> {
    return mintInvite(targetOrgUUID, undefined, user, options)
  }

  async function mintWorkspaceInviteLink(
    targetOrgUUID: string,
    wsUUID: string,
    user: string,
    options?: { notify?: boolean; resend?: boolean },
  ): Promise<MembershipInviteResult | null> {
    return mintInvite(targetOrgUUID, wsUUID, user, options)
  }

  async function patchWorkspaceMemberRole(
    targetOrgUUID: string,
    wsUUID: string,
    user: string,
    role: 'admin' | 'member',
  ): Promise<boolean> {
    const selectionRevisionAtStart = selectionRevision
    const resp = await authFetch(membershipsURL(targetOrgUUID, wsUUID, user), patchSpecRequest({ role }))
    if (!resp.ok) {
      publishTargetError(targetOrgUUID, `failed to patch member role: ${resp.status}`, selectionRevisionAtStart)
      return false
    }
    return true
  }

  async function removeWorkspaceMember(targetOrgUUID: string, wsUUID: string, user: string): Promise<boolean> {
    const selectionRevisionAtStart = selectionRevision
    const resp = await authFetch(membershipsURL(targetOrgUUID, wsUUID, user), { method: 'DELETE' })
    if (!resp.ok) {
      publishTargetError(targetOrgUUID, `failed to remove member: ${resp.status}`, selectionRevisionAtStart)
      return false
    }
    return true
  }

  return {
    // state
    routeManaged,
    activateRouteContext,
    resetForIdentity,
    orgUUID,
    workspaceUUID,
    workspaceMode,
    orgs,
    orgLoadState,
    orgError,
    orgListLoaded,
    workspacesByOrg,
    workspaceListLoadedByOrg,
    workspaceLoadStateByOrg,
    workspaceErrorByOrg,
    workspacePendingByOrg,
    loading,
    error,
    lastPlanLimitMeter,
    clearError,
    listReadError,
    listReadStatus,
    listReadDenied,
    bootstrapState,
    bootstrapAttempts,
    // computed
    activeOrg,
    activeWorkspace,
    activeWorkspaceUsable,
    workspaceLoadState,
    workspaceSelectionHydrated,
    // actions: selection
    fetchOrgs,
    fetchWorkspaces,
    selectOrg,
    selectOrganization,
    selectWorkspace,
    bootstrap,
    // actions: org
    createOrg,
    patchOrgDisplayName,
    deleteOrg,
    // actions: billing
    fetchOrgBilling,
    startOrgCheckout,
    openOrgBillingPortal,
    // actions: workspace
    createWorkspace,
    patchWorkspaceDisplayName,
    patchWorkspaceNavigation,
    deleteWorkspace,
    deleteWorkspaces,
    // actions: membership
    listOrgMembers,
    addOrgMember,
    mintOrgInviteLink,
    patchOrgMemberRole,
    removeOrgMember,
    listWorkspaceMembers,
    addWorkspaceMember,
    mintWorkspaceInviteLink,
    patchWorkspaceMemberRole,
    removeWorkspaceMember,
  }
})
