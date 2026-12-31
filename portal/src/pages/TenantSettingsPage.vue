<!--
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
-->

<!--
Settings page — organization governance and workspace access for the active
organization. The organization section is deliberately scoped to the current
organization selected by the shell/chooser; it is not another organization
picker or creation flow. Action feedback goes through the portalkit toast bus,
matching the rest of the portal.
-->

<script setup lang="ts">
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AppLayout from '@/components/AppLayout.vue'
import MemberList from '@/components/MemberList.vue'
import AddMemberDialog from '@/components/AddMemberDialog.vue'
import OrgBillingCard from '@/components/OrgBillingCard.vue'
import WorkspaceControlHeader from '@/components/WorkspaceControlHeader.vue'
import WorkspaceDeletionProgress from '@/components/WorkspaceDeletionProgress.vue'
import WorkspaceMCPSettings from '@/components/settings/WorkspaceMCPSettings.vue'
import type { SettingsNavGroup } from '@/components/settings/settingsNavigation'
import { useTenantStore, type MemberRow, type WorkspaceRow } from '@/stores/tenant'
import { useAuthStore } from '@/stores/auth'
import { useSettingsBulkAction, type SettingsBulkItem } from '@/composables/useSettingsBulkAction'
import { confirmDialog } from '@/portalkit/confirm'
import ResourcePage from '@/portalkit/ResourcePage.vue'
import ResourceSectionCard from '@/portalkit/ResourceSectionCard.vue'
import ResourceTable from '@/portalkit/ResourceTable.vue'
import ResourceTimestamp from '@/portalkit/ResourceTimestamp.vue'
import ResourceTableActionButton from '@/portalkit/ResourceTableActionButton.vue'
import CopyValue from '@/portalkit/CopyValue.vue'
import StatusBadge from '@/portalkit/StatusBadge.vue'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import type { TableFilterDefinition } from '@/portalkit/table'
import { toast } from '@/portalkit/toast'
import { useClipboardFeedback } from '@/portalkit/useClipboardFeedback'
import { authFetch } from '@/auth/session'
import { authSessionRevision, loadAuth } from '@/auth/token'
import { useWorkspaceMcpHealth } from '@/composables/useWorkspaceMcpHealth'
import { invalidateUserSuggestionsCache } from '@/composables/useUserSuggestions'
import { kubeconfigFilename, kubeconfigURL, statusMessage, withKubeconfigToken, type MembershipInviteResult } from '@/lib/tenancyApi'
import { scopedBillingSettingsLocation } from '@/lib/billing-flow'
import { scopedPath } from '@/portalkit/navigation'
import {
  ArrowRightLeft,
  Building2,
  Check,
  Download,
  Loader2,
  Pencil,
  Plus,
  RotateCcw,
  Trash2,
} from 'lucide-vue-next'

const { scopePath, routePath } = useScopedNavigation()

const tenant = useTenantStore()
const auth = useAuthStore()
const route = useRoute()
const router = useRouter()

type SettingsSection =
  | 'ws-general'
  | 'ws-members'
  | 'ws-mcp'
  | 'org-general'
  | 'org-workspaces'
  | 'org-members'
  | 'org-billing'

const hasWorkspaceContext = computed(() => tenant.workspaceMode === 'workspace' && !!tenant.workspaceUUID)

const activeSection = computed<SettingsSection>(() => {
  const name = typeof route.name === 'string' ? route.name : ''
  const path = routePath.value.replace(/\/+$/, '')

  if (name === 'settings-workspace-mcp' || path === '/settings/workspaces/mcp') return 'ws-mcp'
  if (name === 'settings-workspace-members' || path === '/settings/workspaces/members') return 'ws-members'
  if (
    name === 'settings-organization-billing' ||
    name === 'settings-organization-billing-org' ||
    path === '/settings/organizations/billing'
  ) return 'org-billing'
  if (
    name === 'settings-organization-members' ||
    name === 'settings-organization-members-org' ||
    path === '/settings/organizations/members'
  ) return 'org-members'
  if (
    name === 'settings-organization-workspaces' ||
    name === 'settings-organization-workspaces-org' ||
    path === '/settings/organizations/workspaces'
  ) return 'org-workspaces'
  if (
    name === 'settings-organizations' ||
    name === 'settings-organization-overview' ||
    path === '/settings/organizations'
  ) {
    if ((billingProbing.value || billingInstalled.value || !!billingProbeError.value) && (route.query.panel === 'billing' || typeof route.query.billing === 'string')) {
      return 'org-billing'
    }
    return 'org-general'
  }
  if (!hasWorkspaceContext.value) return 'org-general'
  return 'ws-general'
})

const isWorkspaceSection = computed(() => activeSection.value.startsWith('ws-'))
const currentSectionPath = computed(() => {
  switch (activeSection.value) {
    case 'ws-members': return scopePath('/settings/workspaces/members')
    case 'ws-mcp': return scopePath('/settings/workspaces/mcp')
    case 'ws-general': return scopePath('/settings/workspaces')
    case 'org-workspaces': return scopePath('/settings/organizations/workspaces')
    case 'org-members': return scopePath('/settings/organizations/members')
    case 'org-billing': return scopePath('/settings/organizations/billing')
    default: return scopePath('/settings/organizations')
  }
})

const settingsBackTo = computed(() => {
  if (hasWorkspaceContext.value) return scopePath('/')
  return tenant.orgUUID ? `/${encodeURIComponent(tenant.orgUUID)}/workspaces` : '/organizations'
})

const settingsBackLabel = computed(() => {
  if (hasWorkspaceContext.value) {
    const wsName = selWs.value?.displayName || tenant.activeWorkspace?.displayName || tenant.workspaceUUID
    return wsName ? `Back to ${wsName}` : 'Back to workspace'
  }
  return 'Back to workspaces'
})

const settingsNavGroups = computed<SettingsNavGroup[]>(() => {
  const groups: SettingsNavGroup[] = []
  if (hasWorkspaceContext.value) {
    const wsName = selWs.value?.displayName || tenant.activeWorkspace?.displayName || tenant.workspaceUUID || ''
    const wsType = selWs.value?.type ?? tenant.activeWorkspace?.type
    const wsItems: SettingsNavGroup['items'] = [
      {
        id: 'ws-general',
        label: 'General',
        to: scopePath('/settings/workspaces'),
        icon: 'general',
        active: activeSection.value === 'ws-general',
      },
      {
        id: 'ws-members',
        label: 'Members',
        to: scopePath('/settings/workspaces/members'),
        icon: 'members',
        active: activeSection.value === 'ws-members',
      },
    ]
    if (wsType !== 'Addon') {
      wsItems.push({
        id: 'ws-mcp',
        label: 'MCP & tokens',
        to: scopePath('/settings/workspaces/mcp'),
        icon: 'mcp',
        active: activeSection.value === 'ws-mcp',
        alert: mcpUnreachableCount.value > 0,
      })
    }
    groups.push({
      key: 'workspace',
      heading: 'Workspace',
      scopeLabel: wsName,
      items: wsItems,
    })
  }
  const orgName = activeOrg.value?.displayName || tenant.activeOrg?.displayName || ''
  const orgItems: SettingsNavGroup['items'] = [
    {
      id: 'org-general',
      label: 'General',
      to: scopePath('/settings/organizations'),
      icon: 'organization',
      active: activeSection.value === 'org-general',
    },
    {
      id: 'org-members',
      label: 'Members',
      to: scopePath('/settings/organizations/members'),
      icon: 'members',
      active: activeSection.value === 'org-members',
    },
    {
      id: 'org-workspaces',
      label: 'Workspaces',
      to: scopePath('/settings/organizations/workspaces'),
      icon: 'workspaces',
      active: activeSection.value === 'org-workspaces',
    },
  ]
  if (billingInstalled.value) {
    orgItems.push({
      id: 'org-billing',
      label: 'Plan & billing',
      to: scopePath('/settings/organizations/billing'),
      icon: 'billing',
      active: activeSection.value === 'org-billing',
    })
  }
  groups.push({
    key: 'organization',
    heading: 'Organization',
    scopeLabel: orgName,
    items: orgItems,
  })
  return groups
})

const pageTitle = computed(() => {
  switch (activeSection.value) {
    case 'ws-members': return 'Members'
    case 'ws-mcp': return 'MCP & tokens'
    case 'ws-general': return 'General'
    case 'org-workspaces': return 'Workspaces'
    case 'org-members': return 'Organization members'
    case 'org-billing': return 'Plan & billing'
    default: return 'Organization general'
  }
})

const pageSubtitle = computed(() => {
  const wsName = selWs.value?.displayName || selWs.value?.uuid || 'this workspace'
  const orgName = activeOrg.value?.displayName || 'this organization'
  switch (activeSection.value) {
    case 'ws-members':
      return isPersonalOrg.value
        ? 'Workspaces in your personal organization are private to you.'
        : `Manage who can open ${wsName}. Only workspace admins can add, remove, or change members.`
    case 'ws-mcp':
      return `Connect AI clients to ${wsName} and manage workspace tokens.`
    case 'ws-general':
      return `Identity, cluster access, and lifecycle for ${wsName}.`
    case 'org-workspaces':
      return `All workspaces you can access in ${orgName}.`
    case 'org-members':
      return isPersonalOrg.value
        ? 'Personal organizations are just for you.'
        : `Members can use ${orgName} and its workspaces. Only organization admins can add, remove, or change roles.`
    case 'org-billing':
      return `Subscription and usage for ${orgName}.`
    default:
      return isPersonalOrg.value
        ? 'Manage your personal organization.'
        : `Metadata and lifecycle for ${orgName}.`
  }
})

// ===== Active organization and workspace selection =========================

const activeOrg = computed(() => tenant.activeOrg)
const isPersonalOrg = computed(() => !!activeOrg.value?.personal)
const hasSharedOrgs = computed(() => tenant.orgs.some((org) => !org.personal))
let creationFeedbackGeneration = 0
let pageDisposed = false

function isCurrentCreationFeedback(generation: number): boolean {
  return !pageDisposed && generation === creationFeedbackGeneration
}

const organizationTargetUUID = computed(() => activeOrg.value?.uuid ?? null)

const canManageOrg = computed(() => activeOrg.value?.role === 'admin')
const reviewPlansLocation = computed(() => scopedBillingSettingsLocation(scopePath, { review: true }))

// ===== Plan & billing section ==============================================
// Whether the platform meters usage is the hub's answer for this organization;
// until it says so, and whenever it cannot, the sidebar omits Plan & billing.
const billingInstalled = ref(false)
const billingProbing = ref(false)
const billingProbeError = ref('')
let billingProbe = 0
let billingAbort: AbortController | undefined
let lastBillingProbeKey = ''

async function probeOrgBilling(org = organizationTargetUUID.value, options?: { force?: boolean }): Promise<void> {
  const session = authSessionRevision()
  const probeKey = org ? `${session}:${org}` : ''
  if (!options?.force && probeKey === lastBillingProbeKey && !billingProbeError.value) return
  lastBillingProbeKey = probeKey
  const probe = ++billingProbe
  billingAbort?.abort()
  billingAbort = undefined
  billingInstalled.value = false
  billingProbeError.value = ''
  if (!org) {
    billingProbing.value = false
    return
  }
  const controller = new AbortController()
  billingAbort = controller
  billingProbing.value = true
  try {
    const result = await tenant.fetchOrgBilling(org, AbortSignal.any([controller.signal, AbortSignal.timeout(10_000)]))
    if (probe === billingProbe && !controller.signal.aborted && !pageDisposed && session === authSessionRevision()) {
      billingInstalled.value = result.installed
    }
  } catch (err) {
    if (probe === billingProbe && !controller.signal.aborted && !pageDisposed && session === authSessionRevision()) {
      billingInstalled.value = false
      billingProbeError.value = err instanceof Error && err.name === 'TimeoutError'
        ? 'Checking billing status timed out. Try again.'
        : (err instanceof Error ? err.message : 'Could not check billing status.')
    }
  } finally {
    if (probe === billingProbe && !pageDisposed) {
      billingProbing.value = false
      if (billingAbort === controller) billingAbort = undefined
    }
  }
}

watch(
  [organizationTargetUUID, () => auth.token],
  ([org]) => { void probeOrgBilling(org) },
  { immediate: true },
)
const canDeleteOrg = computed(() => canManageOrg.value && !isPersonalOrg.value)

// A settings mutation failure is contextual to the route and selected
// authority that initiated it. Clear the shared fallback on navigation so an
// old organization/workspace failure is never announced after moving to a
// different settings surface or destination.
watch(
  () => route.fullPath,
  (path, previousPath) => {
    if (path !== previousPath) tenant.clearError()
  },
)

const editingOrgName = ref(false)
const orgNameDraft = ref('')
const orgBusy = ref(false)
const orgRenameGeneration = ref(0)
const orgRenamePending = ref(false)
const orgNameInput = ref<HTMLInputElement | null>(null)
const orgRenameButton = ref<HTMLButtonElement | null>(null)
const orgRenameEditor = ref<HTMLElement | null>(null)

function trackRenameFocus(editor: HTMLElement | null): () => boolean {
  if (!editor?.contains(document.activeElement)) return () => false
  let movedOutside = false
  const handleFocus = (event: FocusEvent) => {
    if (event.target instanceof Node && event.target !== document.body && !editor.contains(event.target)) {
      movedOutside = true
    }
  }
  document.addEventListener('focusin', handleFocus)
  return () => {
    document.removeEventListener('focusin', handleFocus)
    return !movedOutside && (document.activeElement === document.body || editor.contains(document.activeElement))
  }
}

function cancelEditOrgName(): void {
  if (orgBusy.value) return
  orgRenameGeneration.value++
  editingOrgName.value = false
  nextTick(() => orgRenameButton.value?.focus())
}

function startEditOrgName(): void {
  const org = activeOrg.value
  if (!org || !canManageOrg.value || orgMemberBulkLocked.value) return
  orgRenameGeneration.value++
  orgNameDraft.value = org.displayName
  editingOrgName.value = true
  nextTick(() => { orgNameInput.value?.focus(); orgNameInput.value?.select() })
}

watch([activeSection, () => tenant.orgUUID, () => tenant.workspaceMode, organizationTargetUUID], () => {
  orgRenameGeneration.value++
  editingOrgName.value = false
  if (orgRenamePending.value) orgBusy.value = false
  orgRenamePending.value = false
}, { flush: 'sync' })

async function saveOrgName(): Promise<void> {
  const target = organizationTargetUUID.value
  if (!target || !canManageOrg.value || !orgNameDraft.value.trim() || orgMemberBulkLocked.value || orgBusy.value) return
  const generation = orgRenameGeneration.value
  const editor = orgRenameEditor.value
  const finishTrackingFocus = trackRenameFocus(editor)
  orgRenamePending.value = true
  orgBusy.value = true
  try {
    const ok = await tenant.patchOrgDisplayName(target, orgNameDraft.value.trim())
    if (generation !== orgRenameGeneration.value || target !== organizationTargetUUID.value) return
    if (ok) {
      toast('ok', 'Organization renamed.')
      editingOrgName.value = false
    }
  } finally {
    const restoreFocus = finishTrackingFocus()
    if (generation === orgRenameGeneration.value && target === organizationTargetUUID.value) {
      orgRenamePending.value = false
      orgBusy.value = false
      if (restoreFocus) void nextTick(() => {
        if (generation === orgRenameGeneration.value && (document.activeElement === document.body || editor?.contains(document.activeElement))) {
          (editingOrgName.value ? orgNameInput.value : orgRenameButton.value)?.focus()
        }
      })
    }
  }
}

async function onDeleteOrg(): Promise<void> {
  const org = activeOrg.value
  if (!org || !canManageOrg.value || orgMemberBulkLocked.value) return
  if (org.personal) {
    toast('error', 'Personal organizations cannot be deleted.')
    return
  }
  const requestRoute = route.fullPath
  if (!(await confirmDialog({
    title: `Delete organization "${org.displayName}"?`,
    message: 'The organization, its workspaces and everything in them are deleted permanently. This cannot be undone.',
    danger: true,
    confirmLabel: 'Delete',
  }))) return

  if (route.fullPath !== requestRoute || organizationTargetUUID.value !== org.uuid || !canManageOrg.value || orgMemberBulkLocked.value) return
  const target = org.uuid
  orgBusy.value = true
  try {
    const ok = await tenant.deleteOrg(target)
    if (ok) {
      toast('ok', 'Organization deleted.')
      // The deleted organization is no longer a valid scope: leave it unless
      // the user already moved to another one.
      if (!pageDisposed && tenant.orgUUID === target) await router.push({ name: 'organizations' })
    }
  } finally {
    orgBusy.value = false
  }
}

const orgMembers = ref<MemberRow[]>([])
const orgMembersLoading = ref(false)
const orgMembersError = ref<string | null>(null)
const orgMembersHasSnapshot = ref(false)
const orgMembersReadDenied = ref(false)
const orgMemberBusy = ref<Record<string, boolean>>({})
const failedOrgMemberRemovals = ref<OrgMemberRetryTarget[]>([])
let orgMembersRequest = 0
let orgMemberContextGeneration = 0

type OrgMemberContext = { target: string; generation: number }

function currentOrgMemberContext(context: OrgMemberContext): boolean {
  return context.generation === orgMemberContextGeneration &&
    activeSection.value === 'org-members' &&
    tenant.orgUUID === context.target &&
    organizationTargetUUID.value === context.target
}

function currentOrganizationTarget(targetOrgUUID: string, generation = orgMemberContextGeneration): boolean {
  return generation === orgMemberContextGeneration &&
    activeSection.value === 'org-members' &&
    tenant.orgUUID === targetOrgUUID &&
    organizationTargetUUID.value === targetOrgUUID
}

async function reloadOrgMembers(targetOrgUUID = organizationTargetUUID.value): Promise<void> {
  const contextGeneration = orgMemberContextGeneration
  const request = ++orgMembersRequest
  if (!targetOrgUUID || isPersonalOrg.value) {
    if (contextGeneration !== orgMemberContextGeneration || request !== orgMembersRequest) return
    orgMembers.value = []
    orgMembersHasSnapshot.value = false
    orgMembersLoading.value = false
    orgMembersError.value = null
    orgMembersReadDenied.value = false
    return
  }
  // A completion from a previous organization must not even begin a reload:
  // clearing rows and setting loading=true here would repaint the active
  // organization's form before the request guards below can run.
  if (!currentOrganizationTarget(targetOrgUUID, contextGeneration)) return
  orgMembersLoading.value = true
  orgMembersError.value = null
  try {
    const members = await tenant.listOrgMembers(targetOrgUUID)
    if (request === orgMembersRequest && currentOrganizationTarget(targetOrgUUID, contextGeneration)) {
      const readError = tenant.listReadError('org-members', targetOrgUUID)
      const readDenied = tenant.listReadDenied('org-members', targetOrgUUID)
      if (readDenied) {
        orgMembersReadDenied.value = true
        // A same-scope 401/403 is an authoritative loss of access. Do not
        // leave a sensitive roster visible while the cached role catches up.
        orgMembers.value = []
        orgMembersHasSnapshot.value = false
        orgMembersError.value = readError ?? 'You no longer have access to organization members.'
      } else if (readError) {
        // List methods return [] on transport failure. Keep the last
        // successful rows and let the page identify this as stale data.
        orgMembersError.value = readError
      } else {
        orgMembersReadDenied.value = false
        orgMembers.value = members
        orgMembersHasSnapshot.value = true
        orgMembersError.value = null
      }
    }
  } catch (error: unknown) {
    if (request === orgMembersRequest && currentOrganizationTarget(targetOrgUUID, contextGeneration)) {
      orgMembersError.value = error instanceof Error ? error.message : 'Failed to load organization members.'
    }
  } finally {
    if (request === orgMembersRequest && currentOrganizationTarget(targetOrgUUID, contextGeneration)) {
      orgMembersLoading.value = false
    }
  }
}

function buildSignInLink(orgUUID: string, wsUUID?: string): string {
  const origin = typeof window !== 'undefined' && window.location?.origin ? window.location.origin : ''
  return `${origin}${scopedPath('/', { orgUUID, workspaceUUID: wsUUID ?? null })}`
}

interface RecentInvite {
  orgUUID: string
  wsUUID?: string
  user: string
  email: string
  signInUrl: string
  emailQueued?: boolean
  failedWorkspaceNames?: string[]
}

const recentOrgInvite = ref<RecentInvite | null>(null)
const recentWsInvite = ref<RecentInvite | null>(null)
const orgResendBusy = ref<Record<string, boolean>>({})
const wsResendBusy = ref<Record<string, boolean>>({})
const { copiedField: inviteCopiedField, errors: inviteCopyErrors, copy: copyInviteUrl } = useClipboardFeedback(
  () => `${recentOrgInvite.value?.signInUrl ?? ''}|${recentWsInvite.value?.signInUrl ?? ''}`,
)
async function handleCopyInviteLink(url: string, field: 'org' | 'ws'): Promise<void> {
  const ok = await copyInviteUrl(url, field, 'Could not copy invite link.')
  if (!ok && inviteCopyErrors.value[field]) toast('error', inviteCopyErrors.value[field])
}
const orgInviteWorkspaces = computed(() => {
  const org = organizationTargetUUID.value
  if (!org) return []
  return (tenant.workspacesByOrg[org] ?? []).filter((ws) => ws.orgUUID === org)
})

function inviteHandoffMessage(
  email: string,
  failedWorkspaceNames: string[] = [],
  emailQueued = false,
  emailDeliveryEnabled = false,
): string {
  const base = emailQueued
    ? `Invite email queued for ${email}. Use Copy link to share it directly too.`
    : emailDeliveryEnabled
      ? `Invite email was not queued for ${email} right now. Use Copy link to share it directly.`
      : `Railgrid doesn't send email automatically. Use Copy link to share the invite with ${email}.`
  return failedWorkspaceNames.length
    ? `${base} (Couldn't grant workspace access for: ${failedWorkspaceNames.join(', ')}.)`
    : base
}

async function mintCopyInviteLink(
  isCurrent: () => boolean,
  mint: () => Promise<MembershipInviteResult | null>,
): Promise<string | null> {
  tenant.clearError()
  const minted = await mint()
  if (!isCurrent()) return null
  return minted?.joinUrl ?? null
}

async function copyOrgInviteLink(user: string): Promise<string | null> {
  const target = organizationTargetUUID.value
  if (!target || !canManageOrg.value) return null
  const context: OrgMemberContext = { target, generation: orgMemberContextGeneration }
  return mintCopyInviteLink(
    () => currentOrgMemberContext(context),
    () => tenant.mintOrgInviteLink(target, user, { notify: false }),
  )
}

async function copyWsInviteLink(user: string): Promise<string | null> {
  const target = selectedTarget()
  if (!target || !canManageWs.value) return null
  const context: WorkspaceAccessContext = { target, generation: wsMembersScopeGeneration }
  return mintCopyInviteLink(
    () => isCurrentWsMembersScope(context),
    () => tenant.mintWorkspaceInviteLink(target.org, target.ws, user, { notify: false }),
  )
}

async function resendInvite(
  user: string,
  label: string,
  busyMap: { value: Record<string, boolean> },
  isCurrent: () => boolean,
  mint: () => Promise<MembershipInviteResult | null>,
): Promise<void> {
  tenant.clearError()
  busyMap.value = { ...busyMap.value, [user]: true }
  try {
    const minted = await mint()
    if (!isCurrent()) return
    if (minted?.emailQueued) {
      toast('ok', `Invite resent to ${label}.`)
    } else if (minted) {
      toast('warning', `Invite link refreshed, but the email queue is busy. Copy the link to share with ${label}.`)
    }
  } finally {
    if (isCurrent()) {
      const next = { ...busyMap.value }
      delete next[user]
      busyMap.value = next
    }
  }
}

async function onResendOrgInvite(user: string): Promise<void> {
  const target = organizationTargetUUID.value
  if (!target || !canManageOrg.value || orgMemberBulkLocked.value || orgBusy.value || orgResendBusy.value[user]) return
  const context: OrgMemberContext = { target, generation: orgMemberContextGeneration }
  const member = orgMembers.value.find((candidate) => candidate.user === user)
  return resendInvite(
    user,
    member?.email || user,
    orgResendBusy,
    () => currentOrgMemberContext(context),
    () => tenant.mintOrgInviteLink(target, user, { resend: true }),
  )
}

async function onResendWsInvite(user: string): Promise<void> {
  const target = selectedTarget()
  if (!target || !canManageWs.value || anySettingsAccessMutationBusy.value || wsResendBusy.value[user]) return
  const context: WorkspaceAccessContext = { target, generation: wsMembersScopeGeneration }
  const member = wsMembers.value.find((candidate) => candidate.user === user)
  return resendInvite(
    user,
    member?.email || user,
    wsResendBusy,
    () => isCurrentWsMembersScope(context),
    () => tenant.mintWorkspaceInviteLink(target.org, target.ws, user, { resend: true }),
  )
}

async function onAddOrgMember(
  user: string,
  role: 'admin' | 'member',
  options?: { invite?: boolean; workspaces?: string[] },
): Promise<boolean> {
  const target = organizationTargetUUID.value
  if (!target || !canAddOrgMembers.value || orgMemberBulkLocked.value || orgBusy.value) return false
  const context: OrgMemberContext = { target, generation: orgMemberContextGeneration }
  const feedbackGeneration = creationFeedbackGeneration
  orgMemberBusy.value = { ...orgMemberBusy.value, __new__: true }
  try {
    const created = await tenant.addOrgMember(target, user, role, { invite: options?.invite, notify: false })
    // A request may succeed after the user has switched organizations. Return
    // false in that case so the obsolete dialog cannot complete in a new scope.
    if (!currentOrgMemberContext(context)) return false
    if (!created) return false

    const targetMember = created.pending ? (created.email || user) : (created.user || user)
    const wsInvite = created.pending ? true : options?.invite
    const workspaceIDs = role === 'member' ? (options?.workspaces ?? []) : []
    const grantedWorkspaceIDs: string[] = []
    const failedWorkspaceNames: string[] = []
    for (const wsUUID of workspaceIDs) {
      if (!currentOrgMemberContext(context)) return false
      const ws = (tenant.workspacesByOrg[target] ?? []).find((item) => item.uuid === wsUUID)
      const wsCreated = await tenant.addWorkspaceMember(target, wsUUID, targetMember, 'member', { invite: wsInvite, notify: false })
      if (wsCreated) grantedWorkspaceIDs.push(wsUUID)
      else failedWorkspaceNames.push(ws?.displayName || wsUUID)
    }
    if (!currentOrgMemberContext(context)) return false

    if (created.pending) {
      invalidateUserSuggestionsCache()
      const email = created.email || user
      const landingWs = grantedWorkspaceIDs.length === 1 ? grantedWorkspaceIDs[0] : undefined
      const minted = await tenant.mintOrgInviteLink(target, created.user || user, { notify: true, workspace: landingWs })
      if (!currentOrgMemberContext(context)) return false
      const signInUrl = minted?.joinUrl || buildSignInLink(target, landingWs)
      const emailQueued = minted?.emailQueued === true
      recentOrgInvite.value = { orgUUID: target, user: created.user || user, email, signInUrl, emailQueued, failedWorkspaceNames }
      if (failedWorkspaceNames.length) {
        toast('warning', `Invited ${email}, but couldn't grant access to ${failedWorkspaceNames.join(', ')}.`)
      } else {
        toast('ok', emailQueued ? `Invite queued for ${email}.` : `Invited ${email}.`)
      }
    } else if (failedWorkspaceNames.length) {
      recentOrgInvite.value = null
      toast('warning', `Added ${user}, but couldn't grant access to ${failedWorkspaceNames.join(', ')}.`)
    } else {
      recentOrgInvite.value = null
      toast('ok', `Added ${user} to the organization as ${role}.`, {
        action: { label: 'Show in list', run: () => {
          if (isCurrentCreationFeedback(feedbackGeneration) && canAddOrgMembers.value) orgMemberList.value?.reveal(user)
        } },
      })
    }
    void reloadOrgMembers(target)
    return true
  } finally {
    if (currentOrgMemberContext(context)) {
      const next = { ...orgMemberBusy.value }
      delete next.__new__
      orgMemberBusy.value = next
    }
  }
}

async function onChangeOrgMemberRole(user: string, role: 'admin' | 'member'): Promise<void> {
  const target = organizationTargetUUID.value
  if (!target || !canManageOrg.value || orgMemberBulkLocked.value || orgBusy.value) return
  const context: OrgMemberContext = { target, generation: orgMemberContextGeneration }
  const member = orgMembers.value.find((candidate) => candidate.user === user)
  const label = member?.pending ? (member.email || user) : user
  orgMemberBusy.value = { ...orgMemberBusy.value, [user]: true }
  try {
    const ok = await tenant.patchOrgMemberRole(target, user, role)
    if (!currentOrgMemberContext(context)) return
    if (ok) {
      toast('ok', `Updated ${label}'s organization role to ${role}.`)
      await reloadOrgMembers(target)
    }
  } finally {
    if (currentOrgMemberContext(context)) {
      const next = { ...orgMemberBusy.value }
      delete next[user]
      orgMemberBusy.value = next
    }
  }
}

async function onRemoveOrgMember(user: string): Promise<void> {
  const target = organizationTargetUUID.value
  if (!target || !canManageOrg.value || orgMemberBulkLocked.value || orgBusy.value) return
  const context: OrgMemberContext = { target, generation: orgMemberContextGeneration }
  const member = orgMembers.value.find((candidate) => candidate.user === user)
  const label = member?.pending ? (member.email || user) : user
  if (!(await confirmDialog(member?.pending
    ? {
      title: `Revoke invite for ${label}?`,
      message: 'They will no longer be able to join this organization or any of its workspaces with this invitation.',
      danger: true,
      confirmLabel: 'Revoke invite',
    }
    : {
      title: `Remove ${user} from this organization?`,
      message: 'They will lose organization-level access and membership in all child workspaces in this organization.',
      danger: true,
      confirmLabel: 'Remove',
    }))) return
  if (!currentOrgMemberContext(context) || orgMemberBulkLocked.value || orgBusy.value) return
  orgMemberBusy.value = { ...orgMemberBusy.value, [user]: true }
  try {
    const ok = await tenant.removeOrgMember(target, user)
    if (!currentOrgMemberContext(context)) return
    if (ok) {
      clearFailedOrgMemberRemoval(target, user)
      if (recentOrgInvite.value?.orgUUID === target && recentOrgInvite.value.user === user) {
        recentOrgInvite.value = null
      }
      toast('ok', member?.pending ? `Revoked invite for ${label}.` : `Removed ${user} from the organization.`)
      await reloadOrgMembers(target)
    }
  } finally {
    if (currentOrgMemberContext(context)) {
      const next = { ...orgMemberBusy.value }
      delete next[user]
      orgMemberBusy.value = next
    }
  }
}

// An organization, section or mode change resets every local org detail.
watch(
  [activeSection, () => tenant.orgUUID, () => tenant.workspaceMode],
  ([section, orgUUID, workspaceMode], [previousSection, previousOrgUUID, previousWorkspaceMode]) => {
    if (section === previousSection && orgUUID === previousOrgUUID && workspaceMode === previousWorkspaceMode) return
    orgMemberContextGeneration++
    orgMembersRequest++
    orgMembers.value = []
    orgMembersHasSnapshot.value = false
    orgMembersReadDenied.value = false
    orgMembersError.value = null
    orgMembersLoading.value = false
    editingOrgName.value = false
    orgNameDraft.value = ''
    orgMemberBusy.value = {}
    orgResendBusy.value = {}
    failedOrgMemberRemovals.value = []
    recentOrgInvite.value = null
  },
)

watch(
  [activeSection, organizationTargetUUID],
  ([section, target]) => {
    if (section !== 'org-members') return
    void reloadOrgMembers(target)
  },
  { immediate: true },
)

// Settings always uses the same workspace as the product shell.
const selectedWorkspaceUUID = computed(() => selectedWorkspace.value?.uuid ?? null)
const scopedOrgUUID = ref<string | null>(null)
const workspaceListLoading = ref(false)
const workspaceListError = ref<string | null>(null)
const workspaceColumns = [
  { key: 'name', label: 'Name', primary: true },
  { key: 'status', label: 'Status' },
  { key: 'uuid', label: 'UUID' },
  { key: 'actions', label: '', ariaLabel: 'Actions' },
]
const workspaceFilters: TableFilterDefinition[] = [{
  key: 'status',
  label: 'Lifecycle',
  allLabel: 'All workspaces',
  options: [
    { value: 'Ready', label: 'Ready' },
    { value: 'Provisioning', label: 'Provisioning' },
  ],
}]
let workspaceListRequest = 0

// This computed list is intentionally fenced by scopedOrgUUID. The tenant
// store keeps a per-organization cache for the shell, but this page must not
// render the previous organization's rows while a new organization is being
// loaded.
const workspaces = computed<WorkspaceRow[]>(() => {
  const org = tenant.orgUUID
  if (!org || scopedOrgUUID.value !== org) return []
  return (tenant.workspacesByOrg[org] ?? []).filter((workspace) => workspace.orgUUID === org)
})

// A successful empty read is a snapshot too. Keep it through retries and
// transient failures; only an organization change invalidates its authority.
const workspaceListLoaded = computed(() => !!tenant.orgUUID && scopedOrgUUID.value === tenant.orgUUID)
const workspaceListInitialLoading = computed(() => workspaceListLoading.value && !workspaceListLoaded.value)
const workspaceRows = computed(() => workspaces.value.map((workspace) => ({
  ...workspace,
  name: workspace.displayName || workspace.uuid,
  status: workspaceStatus(workspace),
})))

const selectedWorkspace = computed<WorkspaceRow | null>(() => {
  if (tenant.workspaceMode !== 'workspace' || !tenant.workspaceUUID) return null
  return workspaces.value.find((workspace) => workspace.uuid === tenant.workspaceUUID) ?? null
})

function workspaceStatus(workspace: WorkspaceRow): 'Ready' | 'Provisioning' {
  return workspace.clusterName ? 'Ready' : 'Provisioning'
}

const workspaceInventoryVerified = computed(() =>
  tenant.orgLoadState === 'ready' && !tenant.orgError && tenant.orgListLoaded &&
  scopedOrgUUID.value === tenant.orgUUID && !workspaceListLoading.value && !workspaceListError.value &&
  tenant.workspaceLoadStateByOrg[tenant.orgUUID ?? ''] === 'ready' &&
  !tenant.workspaceErrorByOrg[tenant.orgUUID ?? ''],
)

type WorkspaceDeleteOutcome = { uuid: string; ok: boolean; error?: string }
type WorkspaceDeleteSummaryItem = {
  uuid: string
  name: string
  status: 'deleted' | 'failed'
  error?: string
  attempts: number
}
type WorkspaceDeleteSummary = { orgUUID: string; items: WorkspaceDeleteSummaryItem[] }
type WorkspaceDeleteProgress = { orgUUID: string; total: number; completed: number; succeeded: number; failed: number }
type WorkspaceDeleteContext = {
  orgUUID: string
  routePath: string
  generation: number
  workspaceMode: 'workspace' | 'organization'
  workspaceUUID: string | null
}

const selectedWorkspaceKeys = ref<Array<string | number>>([])
const workspaceDeleteBatchBusy = ref(false)
const workspaceDeleteProgress = ref<WorkspaceDeleteProgress | null>(null)
const workspaceDeleteSummary = ref<WorkspaceDeleteSummary | null>(null)
const workspaceDeleteAnnouncement = ref('')
let workspaceDeleteAnnouncementTimer: ReturnType<typeof setTimeout> | undefined

function clearWorkspaceDeleteAnnouncement(): void {
  clearTimeout(workspaceDeleteAnnouncementTimer)
  workspaceDeleteAnnouncementTimer = undefined
  workspaceDeleteAnnouncement.value = ''
}

function scheduleWorkspaceDeleteAnnouncement(): void {
  if (workspaceDeleteAnnouncementTimer !== undefined) return
  workspaceDeleteAnnouncementTimer = setTimeout(() => {
    workspaceDeleteAnnouncementTimer = undefined
    const progress = workspaceDeleteProgress.value
    if (progress) workspaceDeleteAnnouncement.value = `${progress.completed} of ${progress.total} workspace deletions finished. ${progress.succeeded} deleted; ${progress.failed} failed.`
  }, 1000)
}

function finishWorkspaceDeleteAnnouncement(outcomes: WorkspaceDeleteOutcome[]): void {
  clearTimeout(workspaceDeleteAnnouncementTimer)
  workspaceDeleteAnnouncementTimer = undefined
  const deleted = outcomes.filter((outcome) => outcome.ok).length
  workspaceDeleteAnnouncement.value = `Workspace deletion results: ${deleted} deleted; ${outcomes.length - deleted} failed.`
}
let workspaceDeleteScopeGeneration = 0
let workspaceSelectionRevision = 0
let workspaceDeleteRunSequence = 0
let activeWorkspaceDeleteRun = 0

watch(selectedWorkspaceKeys, () => { workspaceSelectionRevision++ }, { deep: true, flush: 'sync' })

// A route may leave Organization settings and return to the same org before
// an in-flight confirmation or worker finishes. The generation fence closes
// that same-ID race and makes every old shouldContinue callback stop sending.
watch(
  [() => route.fullPath, () => tenant.orgUUID, () => tenant.workspaceMode, () => tenant.workspaceUUID],
  () => {
    workspaceDeleteScopeGeneration++
    clearWorkspaceDeleteAnnouncement()
    selectedWorkspaceKeys.value = []
    workspaceDeleteProgress.value = null
    workspaceDeleteSummary.value = null
  },
  { flush: 'sync' },
)

const workspaceDeleteSelectionDisabled = computed(() =>
  workspaceDeleteBatchBusy.value || !workspaceInventoryVerified.value || !!deletingWorkspaceUUID.value ||
  !organizationTargetUUID.value,
)

function workspaceBulkDeleteDisabledReason(workspace: WorkspaceRow): string | null {
  if (!workspaceInventoryVerified.value) return 'Verify the current workspace inventory before deleting.'
  const targetOrg = organizationTargetUUID.value
  if (!targetOrg || activeSection.value !== 'org-workspaces' || workspace.orgUUID !== targetOrg || targetOrg !== tenant.orgUUID) {
    return 'This workspace is outside the current organization settings scope.'
  }
  if (workspace.role !== 'admin') return 'Workspace admin access is required to delete this workspace.'
  if (tenant.workspaceMode === 'workspace' && tenant.workspaceUUID === workspace.uuid) {
    return 'Switch to another operating workspace before deleting this one.'
  }
  if (deletingWorkspaceUUID.value) return 'Wait for the running deletion to finish before selecting workspaces.'
  return null
}

function workspaceRowSelectable(row: Record<string, unknown>): boolean {
  const workspace = workspaces.value.find((candidate) => candidate.uuid === String(row.uuid ?? ''))
  return !!workspace && !workspaceBulkDeleteDisabledReason(workspace)
}

function workspaceRowSelectionDisabledReason(row: Record<string, unknown>): string {
  const workspace = workspaces.value.find((candidate) => candidate.uuid === String(row.uuid ?? ''))
  return workspace ? workspaceBulkDeleteDisabledReason(workspace) ?? '' : 'Workspace details are not available in the verified inventory.'
}

function workspaceSelectionLabel(row: Record<string, unknown>): string {
  const name = String(row.name || row.displayName || row.uuid || 'Workspace')
  const uuid = String(row.uuid ?? '')
  return uuid ? `${name} (UUID ${uuid})` : name
}

const selectedWorkspaceDeleteTargets = computed(() => selectedWorkspaceKeys.value
  .map((key) => String(key))
  .map((uuid) => workspaces.value.find((workspace) => workspace.uuid === uuid))
  .filter((workspace): workspace is WorkspaceRow => !!workspace))

const workspaceDeleteActionDisabled = computed(() => {
  const selectedCount = selectedWorkspaceKeys.value.length
  return workspaceDeleteSelectionDisabled.value || selectedCount === 0 ||
    selectedWorkspaceDeleteTargets.value.length !== selectedCount ||
    selectedWorkspaceDeleteTargets.value.some((workspace) => !!workspaceBulkDeleteDisabledReason(workspace))
})

const retryableWorkspaceDeleteIDs = computed(() => {
  const summary = workspaceDeleteSummary.value
  if (!summary || summary.orgUUID !== organizationTargetUUID.value) return []
  const selected = new Set(selectedWorkspaceKeys.value.map((key) => String(key)))
  return summary.items
    .filter((item) => item.status === 'failed' && selected.has(item.uuid))
    .map((item) => item.uuid)
    .filter((uuid) => {
      const workspace = workspaces.value.find((candidate) => candidate.uuid === uuid)
      return !!workspace && !workspaceBulkDeleteDisabledReason(workspace)
    })
})
const workspaceDeleteDeletedCount = computed(() => workspaceDeleteSummary.value?.items.filter((item) => item.status === 'deleted').length ?? 0)
const workspaceDeleteFailedCount = computed(() => workspaceDeleteSummary.value?.items.filter((item) => item.status === 'failed').length ?? 0)

function workspaceDeleteContextIsCurrent(context: WorkspaceDeleteContext): boolean {
  return !pageDisposed && context.generation === workspaceDeleteScopeGeneration &&
    activeSection.value === 'org-workspaces' && route.fullPath === context.routePath &&
    tenant.orgUUID === context.orgUUID && organizationTargetUUID.value === context.orgUUID &&
    tenant.workspaceMode === context.workspaceMode && (tenant.workspaceUUID ?? null) === context.workspaceUUID
}

function workspaceDeleteDispatchIsAllowed(context: WorkspaceDeleteContext): boolean {
  return workspaceDeleteContextIsCurrent(context) &&
    workspaceInventoryVerified.value && !deletingWorkspaceUUID.value
}

function workspaceDeleteTargetIsEligible(context: WorkspaceDeleteContext, uuid: string): boolean {
  if (!workspaceDeleteDispatchIsAllowed(context)) return false
  const workspace = workspaces.value.find((candidate) => candidate.uuid === uuid)
  return !!workspace && !workspaceBulkDeleteDisabledReason(workspace)
}

function sameWorkspaceIDs(left: string[], right: string[]): boolean {
  return left.length === right.length && [...left].sort().every((uuid, index) => uuid === [...right].sort()[index])
}

function recordWorkspaceDeleteOutcomes(
  orgUUID: string,
  names: Map<string, string>,
  outcomes: WorkspaceDeleteOutcome[],
): void {
  const existing = workspaceDeleteSummary.value?.orgUUID === orgUUID
    ? [...workspaceDeleteSummary.value.items]
    : []
  const byUUID = new Map<string, WorkspaceDeleteSummaryItem>(existing.map((item): [string, WorkspaceDeleteSummaryItem] => [item.uuid, item]))
  for (const outcome of outcomes) {
    const previous = byUUID.get(outcome.uuid)
    byUUID.set(outcome.uuid, {
      uuid: outcome.uuid,
      name: names.get(outcome.uuid) ?? previous?.name ?? outcome.uuid,
      status: outcome.ok ? 'deleted' : 'failed',
      error: outcome.ok ? undefined : outcome.error || 'The request did not complete. Retry after checking the workspace inventory.',
      attempts: (previous?.attempts ?? 0) + 1,
    })
  }
  workspaceDeleteSummary.value = { orgUUID, items: [...byUUID.values()] }
}

async function requestWorkspaceDeletions(keys: Array<string | number>, retryOnly: boolean): Promise<void> {
  if (workspaceDeleteBatchBusy.value || !workspaceInventoryVerified.value || deletingWorkspaceUUID.value) return
  const orgUUID = organizationTargetUUID.value
  if (!orgUUID || activeSection.value !== 'org-workspaces') return

  const ids = [...new Set(keys.map((key) => String(key)))].filter(Boolean)
  if (retryOnly) {
    const failed = new Set(workspaceDeleteSummary.value?.orgUUID === orgUUID
      ? workspaceDeleteSummary.value.items.filter((item) => item.status === 'failed').map((item) => item.uuid)
      : [])
    if (!ids.length || ids.some((uuid) => !failed.has(uuid))) return
  }
  if (!ids.length || ids.some((uuid) => !workspaceDeleteTargetIsEligible({
    orgUUID,
    routePath: route.fullPath,
    generation: workspaceDeleteScopeGeneration,
    workspaceMode: tenant.workspaceMode,
    workspaceUUID: tenant.workspaceUUID ?? null,
  }, uuid))) return

  // A retry acts only on failed rows the user has kept selected. Capture the
  // whole selection so a clear, query reset, or other change while the modal
  // is open cannot silently submit a different set of targets.
  const selectedAtPrompt = selectedWorkspaceKeys.value.map((key) => String(key))
  if (ids.some((uuid) => !selectedAtPrompt.includes(uuid))) return
  const selectionRevisionAtPrompt = workspaceSelectionRevision
  const selectedIDsAtPrompt = [...selectedAtPrompt]
  const context: WorkspaceDeleteContext = {
    orgUUID,
    routePath: route.fullPath,
    generation: workspaceDeleteScopeGeneration,
    workspaceMode: tenant.workspaceMode,
    workspaceUUID: tenant.workspaceUUID ?? null,
  }
  const names = new Map<string, string>(ids.map((uuid): [string, string] => {
    const workspace = workspaces.value.find((candidate) => candidate.uuid === uuid)
    return [uuid, workspace?.displayName || uuid]
  }))
  const countLabel = `${ids.length} workspace${ids.length === 1 ? '' : 's'}`
  const workspaceSubject = ids.length === 1 ? 'This workspace' : `These ${countLabel}`
  const workspacePronoun = ids.length === 1 ? 'it' : 'them'
  const selectionList = ids.map((uuid) => `${names.get(uuid)} (UUID ${uuid})`).join('\n')
  const confirmed = await confirmDialog({
    title: `Delete ${countLabel}?`,
    message: `${workspaceSubject} in "${activeOrg.value?.displayName || orgUUID}" and everything in ${workspacePronoun} will be deleted permanently. This cannot be undone.\n\nSelected workspaces:\n${selectionList}`,
    danger: true,
    confirmLabel: `Delete ${countLabel}`,
  })
  if (!confirmed) return
  if (!workspaceDeleteContextIsCurrent(context) || workspaceSelectionRevision !== selectionRevisionAtPrompt ||
    !sameWorkspaceIDs(selectedWorkspaceKeys.value.map((key) => String(key)), selectedIDsAtPrompt) ||
    ids.some((uuid) => !workspaceDeleteTargetIsEligible(context, uuid))) return

  workspaceDeleteBatchBusy.value = true
  const runID = ++workspaceDeleteRunSequence
  activeWorkspaceDeleteRun = runID
  workspaceDeleteProgress.value = { orgUUID, total: ids.length, completed: 0, succeeded: 0, failed: 0 }
  clearWorkspaceDeleteAnnouncement()
  workspaceDeleteAnnouncement.value = `Deleting ${countLabel}.`
  const observed = new Map<string, WorkspaceDeleteOutcome>()
  try {
    const results = await tenant.deleteWorkspaces(orgUUID, ids, {
      shouldContinue: () => workspaceDeleteDispatchIsAllowed(context),
      onProgress: (outcome, completed, total) => {
        if (!workspaceDeleteContextIsCurrent(context)) return
        observed.set(outcome.uuid, outcome)
        const progress = workspaceDeleteProgress.value
        if (progress?.orgUUID === orgUUID) {
          progress.completed = completed
          progress.total = total
          progress.succeeded = [...observed.values()].filter((item) => item.ok).length
          progress.failed = [...observed.values()].filter((item) => !item.ok).length
          scheduleWorkspaceDeleteAnnouncement()
        }
        if (outcome.ok) {
          selectedWorkspaceKeys.value = selectedWorkspaceKeys.value.filter((key) => String(key) !== outcome.uuid)
        }
      },
    })
    for (const result of results) observed.set(result.uuid, result)
  } catch (error) {
    const detail = error instanceof Error ? error.message : 'The batch stopped before all results were confirmed.'
    for (const uuid of ids) {
      if (!observed.has(uuid)) observed.set(uuid, { uuid, ok: false, error: `Result not confirmed: ${detail}` })
    }
  } finally {
    if (workspaceDeleteContextIsCurrent(context)) {
      const outcomes = ids.map((uuid) => observed.get(uuid) ?? {
        uuid,
        ok: false,
        error: 'The request was not sent. Retry after checking the workspace inventory.',
      })
      recordWorkspaceDeleteOutcomes(orgUUID, names, outcomes)
      finishWorkspaceDeleteAnnouncement(outcomes)
      // The store drops deleted rows locally before returning. Refresh once
      // to adopt server state, but never hold the batch busy state on this GET.
      if (!workspaceListLoading.value) void reloadScopedWorkspaces(orgUUID)
    }
    if (activeWorkspaceDeleteRun === runID) {
      if (context.generation === workspaceDeleteScopeGeneration) workspaceDeleteProgress.value = null
      // Scope changes clear feedback and stop queued sends. Keep row actions locked
      // until this exact worker pool returns, without waiting for its follow-up GET.
      workspaceDeleteBatchBusy.value = false
      activeWorkspaceDeleteRun = 0
    }
  }
}

async function onDeleteSelectedWorkspaces(keys: Array<string | number>): Promise<void> {
  await requestWorkspaceDeletions(keys, false)
}

async function onRetryFailedWorkspaceDeletions(): Promise<void> {
  await requestWorkspaceDeletions(retryableWorkspaceDeleteIDs.value, true)
}

const deletingWorkspaceUUID = ref<string | null>(null)

function workspaceRowDeleteDisabledReason(workspace: WorkspaceRow): string | null {
  if (!workspaceInventoryVerified.value) return 'Verify the current workspace inventory before deleting.'
  if (workspace.orgUUID !== tenant.orgUUID || organizationTargetUUID.value !== tenant.orgUUID) {
    return 'This workspace is outside the current organization settings scope.'
  }
  if (workspace.role !== 'admin') return 'Workspace admin access is required to delete this workspace.'
  if (tenant.workspaceMode === 'workspace' && tenant.workspaceUUID === workspace.uuid) {
    return 'Switch to another operating workspace before deleting this one.'
  }
  if (deletingWorkspaceUUID.value || workspaceDeleteBatchBusy.value) {
    return 'Wait for the running workspace action to finish.'
  }
  return null
}

const workspaceInventoryHeading = ref<HTMLElement | null>(null)

// Deletes one workspace from the inventory. A delete is immediate and final,
// so the confirmation says so in plain words and names the exact target.
async function deleteWorkspaceRow(workspace: WorkspaceRow, event?: MouseEvent): Promise<void> {
  if (workspaceRowDeleteDisabledReason(workspace)) return
  const source = event && event.currentTarget instanceof HTMLElement && document.activeElement === event.currentTarget
    ? event.currentTarget : null
  const org = workspace.orgUUID
  const name = workspace.displayName || workspace.uuid
  const requestRoute = route.fullPath
  // The same fence the bulk delete uses: it moves on every route, organization
  // or operating-workspace change and on unmount, so a confirmation that was
  // open while the user left and came back to this same URL cannot send.
  const generation = workspaceDeleteScopeGeneration
  const confirmed = await confirmDialog({
    title: `Delete workspace "${name}"?`,
    message: `The workspace and everything in it are deleted permanently. This cannot be undone.\n\nWorkspace: ${name} (UUID ${workspace.uuid})`,
    danger: true,
    confirmLabel: 'Delete',
  })
  if (!confirmed) return
  // Re-validate after the modal: the route, organization, operating
  // workspace or inventory may have changed while it was open.
  const current = workspaces.value.find((candidate) => candidate.uuid === workspace.uuid)
  if (pageDisposed || generation !== workspaceDeleteScopeGeneration || !current || route.fullPath !== requestRoute || tenant.orgUUID !== org || workspaceRowDeleteDisabledReason(current)) return
  deletingWorkspaceUUID.value = workspace.uuid
  try {
    const ok = await tenant.deleteWorkspace(org, workspace.uuid)
    if (ok && tenant.orgUUID === org) {
      toast('ok', `Workspace "${name}" deleted.`)
      if (source) {
        await nextTick()
        if (!source.isConnected && document.activeElement === document.body &&
          !pageDisposed && generation === workspaceDeleteScopeGeneration && tenant.orgUUID === org) {
          const target = workspaceInventoryHeading.value ?? document.getElementById?.('organization-workspaces-title')
          if (target) {
            target.tabIndex = -1
            target.focus({ preventScroll: true })
          }
        }
      }
    }
  } finally {
    if (deletingWorkspaceUUID.value === workspace.uuid) deletingWorkspaceUUID.value = null
  }
}

async function reloadScopedWorkspaces(orgUUID: string | null): Promise<void> {
  const request = ++workspaceListRequest
  const refreshingCurrentScope = !!orgUUID && scopedOrgUUID.value === orgUUID
  if (!refreshingCurrentScope) scopedOrgUUID.value = null
  workspaceListError.value = null
  if (!orgUUID) {
    workspaceListLoading.value = false
    return
  }

  workspaceListLoading.value = true
  try {
    // Always refetch on an organization change. A cache entry may be useful to
    // the shell, but it is not authoritative for this page's new scope.
    await tenant.fetchWorkspaces(orgUUID, { selectDefault: false })
    if (request !== workspaceListRequest || tenant.orgUUID !== orgUUID) return
    // The store lets its newest per-organization request win. This page's
    // await can therefore resolve after its request was superseded; do not
    // adopt the cache (or clear the loading/error state) until the winning
    // request has reached a terminal state.
    const loadState = tenant.workspaceLoadStateByOrg[orgUUID] ?? 'idle'
    if (loadState === 'loading') return
    if (loadState === 'error') {
      if (!refreshingCurrentScope) scopedOrgUUID.value = null
      workspaceListError.value = tenant.workspaceErrorByOrg[orgUUID] ?? 'Failed to load workspaces.'
      return
    }
    if (loadState !== 'ready') {
      scopedOrgUUID.value = null
      workspaceListError.value = 'Failed to load workspaces.'
      return
    }
    scopedOrgUUID.value = orgUUID
    workspaceListError.value = null
  } finally {
    if (
      request === workspaceListRequest &&
      (tenant.workspaceLoadStateByOrg[orgUUID ?? ''] ?? 'idle') !== 'loading'
    ) workspaceListLoading.value = false
  }
}

// App bootstrap and the shell switcher may load the same organization's
// workspaces while Settings is mounting. The store intentionally lets the
// newest request win; if that supersedes this page's request, adopt the
// eventual ready/error state instead of leaving the page's scope permanently
// empty until the user retries or changes organizations.
watch(
  [
    () => tenant.orgUUID,
    () => tenant.orgUUID ? tenant.workspaceLoadStateByOrg[tenant.orgUUID] ?? 'idle' : 'idle',
  ],
  ([orgUUID, loadState]) => {
    if (
      !orgUUID ||
      (loadState !== 'ready' && loadState !== 'error')
    ) return

    // A page request can be superseded without changing the active org. Only
    // skip an adoption when this exact org already reflects a terminal ready
    // state; an error must still replace a stale/empty scope and expose Retry.
    if (loadState === 'ready' && scopedOrgUUID.value === orgUUID && !workspaceListError.value && !workspaceListLoading.value) return

    workspaceListError.value = loadState === 'error'
      ? tenant.workspaceErrorByOrg[orgUUID] ?? 'Failed to load workspaces.'
      : null
    if (loadState === 'error') {
      workspaceListLoading.value = false
      return
    }
    scopedOrgUUID.value = orgUUID
    workspaceListLoading.value = false
  },
)

// Organization switching happens in the standalone chooser or shell account
// menu. Reset immediately, then reload the newly active organization's rows.
watch(
  () => tenant.orgUUID,
  (orgUUID) => { void reloadScopedWorkspaces(orgUUID) },
  { immediate: true },
)

onMounted(() => {
  void tenant.fetchOrgs()
})

// Resolved row for the selected workspace. Null while the list is loading or
// the row vanished after a deletion/refetch.
const selWs = selectedWorkspace

const {
  unreachableCount: mcpUnreachableCount,
  setUnreachableCount: setMcpUnreachableCount,
} = useWorkspaceMcpHealth({
  orgUUID: () => tenant.orgUUID,
  workspaceUUID: () => tenant.workspaceUUID,
  hasWorkspace: () => hasWorkspaceContext.value,
  clusterName: () => (selWs.value ?? tenant.activeWorkspace)?.clusterName ?? '',
  workspaceType: () => (selWs.value ?? tenant.activeWorkspace)?.type,
  authToken: () => auth.token,
  isMcpActive: () => activeSection.value === 'ws-mcp',
})

type WorkspaceTarget = { org: string; ws: string }

function selectedTarget(): WorkspaceTarget | null {
  const org = activeOrg.value?.uuid
  const ws = selectedWorkspaceUUID.value
  return org && ws ? { org, ws } : null
}

function isCurrentTarget(target: WorkspaceTarget): boolean {
  return target.org === activeOrg.value?.uuid && target.ws === selectedWorkspaceUUID.value
}

// Capability gates, mirroring the server's authorization exactly so no
// control is ever rendered that can only 403:
//  - ws admin-only:    member management, rename, delete
//  - any ws member:    view member list
// The roles ride on the org/workspace REST projections (the caller's own
// UMI rows) — the same rows the tenant middleware resolves server-side.
const canManageWs = computed(() => selWs.value?.role === 'admin')
// An add-on workspace is named and deleted through its add-on, on its own page.
const canEditWs = computed(() => canManageWs.value && selWs.value?.type !== 'Addon')

// Self-removal is excluded from workspace bulk removal by the stable User CR
// name of the tenancy service's User "me". Never guess from the cached login email.
watch(() => auth.token, () => { void auth.fetchSelf() }, { immediate: true })

// ===== Workspace pane: rename / danger zone ================================

const editingWsName = ref(false)
const wsNameDraft = ref('')
const wsBusy = ref(false)

// A kubeconfig points kubectl at the workspace's kcp cluster. With an
// identity provider it signs in through the kubectl oidc-login plugin; a
// token session gets its own token written in, which the hub cannot do.
const kubeconfigBusy = ref(false)
async function downloadKubeconfig() {
  const ws = selWs.value
  if (!ws || kubeconfigBusy.value) return
  kubeconfigBusy.value = true
  try {
    const resp = await authFetch(kubeconfigURL(ws.orgUUID, ws.uuid))
    if (!resp.ok) {
      toast('error', (await statusMessage(resp)) || `Could not get the kubeconfig: ${resp.status}`)
      return
    }
    let text = await resp.text()
    const stored = loadAuth()
    if (stored && !stored.issuerUrl) text = withKubeconfigToken(text, stored.idToken)
    const link = document.createElement('a')
    link.href = URL.createObjectURL(new Blob([text], { type: 'application/yaml' }))
    link.download = kubeconfigFilename(resp, ws.uuid)
    link.click()
    URL.revokeObjectURL(link.href)
    toast('ok', `Kubeconfig downloaded. Use it with: kubectl --kubeconfig ${link.download} get namespaces`)
  } finally {
    kubeconfigBusy.value = false
  }
}
const wsRenameGeneration = ref(0)
const wsRenamePending = ref(false)
const wsNameInput = ref<HTMLInputElement | null>(null)
const wsRenameButton = ref<HTMLButtonElement | null>(null)
const wsRenameEditor = ref<HTMLElement | null>(null)

function cancelEditWsName() {
  if (wsBusy.value) return
  wsRenameGeneration.value++
  editingWsName.value = false
  nextTick(() => wsRenameButton.value?.focus())
}

function startEditWsName() {
  if (!selWs.value || !canManageWs.value) return
  // The default workspace has no display-name annotation, so the REST
  // projection omits the field — guard against undefined.
  wsRenameGeneration.value++
  wsNameDraft.value = selWs.value.displayName ?? ''
  editingWsName.value = true
  nextTick(() => { wsNameInput.value?.focus(); wsNameInput.value?.select() })
}

watch([activeSection, () => tenant.orgUUID, selectedWorkspaceUUID], () => {
  wsRenameGeneration.value++
  editingWsName.value = false
  if (wsRenamePending.value) wsBusy.value = false
  wsRenamePending.value = false
}, { flush: 'sync' })

async function saveWsName() {
  const target = selectedTarget()
  if (!target || !canManageWs.value || !wsNameDraft.value.trim() || wsBusy.value) return
  const generation = wsRenameGeneration.value
  const editor = wsRenameEditor.value
  const finishTrackingFocus = trackRenameFocus(editor)
  wsRenamePending.value = true
  wsBusy.value = true
  try {
    const ok = await tenant.patchWorkspaceDisplayName(target.org, target.ws, wsNameDraft.value.trim())
    if (generation !== wsRenameGeneration.value || !isCurrentTarget(target)) return
    if (ok) {
      toast('ok', 'Workspace renamed.')
      editingWsName.value = false
    }
  } finally {
    const restoreFocus = finishTrackingFocus()
    if (generation === wsRenameGeneration.value && isCurrentTarget(target)) {
      wsRenamePending.value = false
      wsBusy.value = false
      if (restoreFocus) void nextTick(() => {
        if (generation === wsRenameGeneration.value && (document.activeElement === document.body || editor?.contains(document.activeElement))) {
          (editingWsName.value ? wsNameInput.value : wsRenameButton.value)?.focus()
        }
      })
    }
  }
}

async function onDeleteWorkspace() {
  const target = selectedTarget()
  if (!target || !canManageWs.value) return
  const label = selWs.value?.displayName || target.ws
  const requestRoute = route.fullPath
  if (!(await confirmDialog({ title: `Delete workspace "${label}"?`, message: 'The workspace and everything in it are deleted permanently. This cannot be undone.', danger: true, confirmLabel: 'Delete' }))) return
  if (!isCurrentTarget(target) || !canManageWs.value || route.fullPath !== requestRoute) return
  wsBusy.value = true
  try {
    const ok = await tenant.deleteWorkspace(target.org, target.ws)
    if (ok && tenant.orgUUID === target.org) {
      toast('ok', 'Workspace deleted.')
      // The deleted workspace is no longer a valid scope: leave it for the
      // organization's workspace chooser unless the user already moved on.
      if (!pageDisposed && tenant.workspaceUUID === target.ws) await router.push(`/${target.org}/workspaces`)
    }
  } finally {
    wsBusy.value = false
  }
}

// ===== Workspace pane: members =============================================

const wsMembers = ref<MemberRow[]>([])
const wsMembersLoading = ref(false)
const wsMembersError = ref<string | null>(null)
const wsMembersHasSnapshot = ref(false)
const wsMembersReadDenied = ref(false)
const wsMemberBusy = ref<Record<string, boolean>>({})
let wsMembersRequestGeneration = 0
let wsMembersContextGeneration = 0
// Scope-only generation bumped on workspace/tab switches and unmount (not on
// sibling member mutations), mirroring orgMemberContextGeneration.
let wsMembersScopeGeneration = 0

function invalidateWsMembersRequests(): void {
  wsMembersRequestGeneration += 1
  wsMembersContextGeneration += 1
  wsMembersLoading.value = false
}

type WorkspaceAccessContext = { target: WorkspaceTarget; generation: number }

function isCurrentWsMembersContext(context: WorkspaceAccessContext): boolean {
  return context.generation === wsMembersContextGeneration &&
    activeSection.value === 'ws-members' &&
    isCurrentTarget(context.target) &&
    canManageWs.value
}

function isCurrentWsMembersScope(context: WorkspaceAccessContext): boolean {
  return !pageDisposed &&
    context.generation === wsMembersScopeGeneration &&
    activeSection.value === 'ws-members' &&
    isCurrentTarget(context.target)
}

async function reloadWsMembers() {
  const requestGeneration = ++wsMembersRequestGeneration
  const target = selectedTarget()
  if (!target || activeSection.value !== 'ws-members' || isPersonalOrg.value) {
    wsMembers.value = []
    wsMembersHasSnapshot.value = false
    wsMembersReadDenied.value = false
    wsMembersLoading.value = false
    wsMembersError.value = null
    return
  }
  wsMembersLoading.value = true
  wsMembersError.value = null
  try {
    const members = await tenant.listWorkspaceMembers(target.org, target.ws)
    if (requestGeneration === wsMembersRequestGeneration && isCurrentTarget(target) && activeSection.value === 'ws-members') {
      const readError = tenant.listReadError('workspace-members', target.org, target.ws)
      const readDenied = tenant.listReadDenied('workspace-members', target.org, target.ws)
      if (readDenied) {
        wsMembersReadDenied.value = true
        wsMembers.value = []
        wsMembersHasSnapshot.value = false
        wsMembersError.value = readError ?? 'You no longer have access to workspace members.'
      } else if (readError) {
        // A failed list is represented by [] from the tenant store. Retain
        // the last successful snapshot until this exact target reads cleanly.
        wsMembersError.value = readError
      } else {
        wsMembersReadDenied.value = false
        wsMembers.value = members
        wsMembersHasSnapshot.value = true
        wsMembersError.value = null
      }
    }
  } catch (error: unknown) {
    if (requestGeneration === wsMembersRequestGeneration && isCurrentTarget(target) && activeSection.value === 'ws-members') {
      wsMembersError.value = error instanceof Error ? error.message : 'Failed to load workspace members.'
    }
  } finally {
    if (requestGeneration === wsMembersRequestGeneration && isCurrentTarget(target) && activeSection.value === 'ws-members') {
      wsMembersLoading.value = false
    }
  }
}

async function onAddWsMember(
  user: string,
  role: 'admin' | 'member',
  options?: { invite?: boolean },
): Promise<boolean> {
  if (anySettingsAccessMutationBusy.value) return false
  const target = selectedTarget()
  if (!target || !canAddWsMembers.value) return false
  invalidateWsMembersRequests()
  const context: WorkspaceAccessContext = { target, generation: wsMembersContextGeneration }
  const feedbackGeneration = creationFeedbackGeneration
  wsMemberBusy.value = { ...wsMemberBusy.value, __new__: true }
  try {
    const created = await tenant.addWorkspaceMember(target.org, target.ws, user, role, { invite: options?.invite, notify: false })
    if (!isCurrentWsMembersContext(context)) return false
    if (!created) return false
    if (created.pending) {
      invalidateUserSuggestionsCache()
      const email = created.email || user
      const minted = await tenant.mintWorkspaceInviteLink(target.org, target.ws, created.user || user, { notify: true })
      if (!isCurrentWsMembersContext(context)) return false
      const emailQueued = minted?.emailQueued === true
      recentWsInvite.value = {
        orgUUID: target.org,
        wsUUID: target.ws,
        user: created.user || user,
        email,
        signInUrl: minted?.joinUrl || buildSignInLink(target.org, target.ws),
        emailQueued,
      }
      toast('ok', emailQueued ? `Invite queued for ${email}.` : `Invited ${email}.`)
    } else {
      recentWsInvite.value = null
      toast('ok', `Added ${user} to the workspace as ${role}.`, {
        action: { label: 'Show in list', run: () => {
          if (isCurrentCreationFeedback(feedbackGeneration) && canAddWsMembers.value) wsMemberList.value?.reveal(user)
        } },
      })
    }
    void reloadWsMembers()
    return true
  } finally {
    if (isCurrentWsMembersContext(context)) {
      const next = { ...wsMemberBusy.value }
      delete next.__new__
      wsMemberBusy.value = next
    }
  }
}

async function onChangeWsMemberRole(user: string, role: 'admin' | 'member') {
  if (anySettingsAccessMutationBusy.value) return
  const target = selectedTarget()
  if (!target || !canManageWs.value) return
  invalidateWsMembersRequests()
  const context: WorkspaceAccessContext = { target, generation: wsMembersContextGeneration }
  const member = wsMembers.value.find((candidate) => candidate.user === user)
  const label = member?.pending ? (member.email || user) : user
  wsMemberBusy.value = { ...wsMemberBusy.value, [user]: true }
  try {
    const ok = await tenant.patchWorkspaceMemberRole(target.org, target.ws, user, role)
    if (!isCurrentWsMembersContext(context)) return
    if (ok) {
      toast('ok', `Updated ${label}'s workspace role to ${role}.`)
      await reloadWsMembers()
    }
  } finally {
    if (isCurrentWsMembersContext(context)) {
      const next = { ...wsMemberBusy.value }
      delete next[user]
      wsMemberBusy.value = next
    }
  }
}

async function onRemoveWsMember(user: string) {
  if (anySettingsAccessMutationBusy.value) return
  const target = selectedTarget()
  if (!target || !canManageWs.value) return
  const member = wsMembers.value.find((candidate) => candidate.user === user)
  const label = member?.pending ? (member.email || user) : user
  if (!(await confirmDialog(member?.pending
    ? { title: `Revoke invite for ${label}?`, danger: true, confirmLabel: 'Revoke invite' }
    : { title: `Remove ${user} from this workspace?`, danger: true, confirmLabel: 'Remove' }))) return
  if (anySettingsAccessMutationBusy.value || !isCurrentTarget(target) || !canManageWs.value || activeSection.value !== 'ws-members') return
  invalidateWsMembersRequests()
  const context: WorkspaceAccessContext = { target, generation: wsMembersContextGeneration }
  wsMemberBusy.value = { ...wsMemberBusy.value, [user]: true }
  try {
    const ok = await tenant.removeWorkspaceMember(target.org, target.ws, user)
    if (!isCurrentWsMembersContext(context)) return
    if (ok) {
      if (
        recentWsInvite.value?.orgUUID === target.org &&
        recentWsInvite.value.wsUUID === target.ws &&
        recentWsInvite.value.user === user
      ) {
        recentWsInvite.value = null
      }
      toast('ok', member?.pending ? `Revoked invite for ${label}.` : `Removed ${user} from the workspace.`)
      await reloadWsMembers()
    }
  } finally {
    if (isCurrentWsMembersContext(context)) {
      const next = { ...wsMemberBusy.value }
      delete next[user]
      wsMemberBusy.value = next
    }
  }
}

onBeforeUnmount(() => {
  pageDisposed = true
  billingAbort?.abort()
  billingAbort = undefined
  orgRenameGeneration.value++
  wsRenameGeneration.value++
  creationFeedbackGeneration++
  orgMemberBulkScopeGeneration.value++
  orgMemberBulk.resetSelection()
  workspaceDeleteScopeGeneration++
  clearWorkspaceDeleteAnnouncement()
  selectedWorkspaceKeys.value = []
  workspaceDeleteProgress.value = null
  workspaceDeleteSummary.value = null
  workspaceDeleteBatchBusy.value = false
  settingsBulkScopeGeneration.value++
  wsMemberBulk.resetSelection()
  // A same-workspace navigation can leave the target IDs unchanged. Retire
  // this page's requests so late mutations cannot publish feedback or reload.
  orgMembersRequest++
  orgMemberContextGeneration++
  failedOrgMemberRemovals.value = []
  workspaceListRequest++
  wsMembersScopeGeneration++
  invalidateWsMembersRequests()
  tenant.clearError()
})

// ===== Workspace bulk access actions ======================================

type SettingsBulkContext = {
  target: WorkspaceTarget
  routePath: string
  generation: number
  workspaceName: string
  organizationName: string
}
type OrgMemberBulkContext = {
  target: string
  routePath: string
  generation: number
  organizationName: string
}

type WorkspaceMemberBulkItem = SettingsBulkItem & Pick<MemberRow, 'user' | 'role' | 'email' | 'userDisplayName'>
type OrgMemberBulkItem = SettingsBulkItem & Pick<MemberRow, 'user' | 'role' | 'email' | 'userDisplayName'>
type OrgMemberRetryTarget = OrgMemberBulkItem & { organizationUUID: string }

const settingsBulkScopeGeneration = ref(0)
const orgMemberBulkScopeGeneration = ref(0)
const anySettingsSingleMutationBusy = computed(() => Object.keys(wsMemberBusy.value).length > 0)
const orgMemberSingleMutationBusy = computed(() => Object.keys(orgMemberBusy.value).length > 0)

function captureOrgMemberBulkContext(): OrgMemberBulkContext | null {
  const target = organizationTargetUUID.value
  if (!target || activeSection.value !== 'org-members' || tenant.orgUUID !== target ||
    !canManageOrg.value || orgMembersReadDenied.value || orgBusy.value) return null
  return {
    target,
    routePath: route.fullPath,
    generation: orgMemberBulkScopeGeneration.value,
    organizationName: activeOrg.value?.displayName || target,
  }
}

function isCurrentOrgMemberBulkContext(context: OrgMemberBulkContext): boolean {
  return !pageDisposed && context.generation === orgMemberBulkScopeGeneration.value &&
    context.routePath === route.fullPath && activeSection.value === 'org-members' &&
    tenant.orgUUID === context.target && organizationTargetUUID.value === context.target &&
    activeOrg.value?.uuid === context.target && canManageOrg.value &&
    !orgMembersReadDenied.value && !orgBusy.value
}

function captureSettingsBulkContext(): SettingsBulkContext | null {
  const target = selectedTarget()
  if (!target || activeSection.value !== 'ws-members' || !canManageWs.value) return null
  return {
    target,
    routePath: route.fullPath,
    generation: settingsBulkScopeGeneration.value,
    workspaceName: selWs.value?.displayName || target.ws,
    organizationName: activeOrg.value?.displayName || target.org,
  }
}

function isCurrentSettingsBulkContext(context: SettingsBulkContext): boolean {
  return !pageDisposed && context.generation === settingsBulkScopeGeneration.value &&
    context.routePath === route.fullPath && activeSection.value === 'ws-members' &&
    isCurrentTarget(context.target) && canManageWs.value
}

function workspaceScopeDescription(context: SettingsBulkContext): string {
  return `Workspace "${context.workspaceName}" (UUID ${context.target.ws}) in organization "${context.organizationName}" (UUID ${context.target.org})`
}

function serializeBulkItem(item: object): string {
  return JSON.stringify(item) ?? ''
}

function orgMemberBulkSnapshot(item: OrgMemberBulkItem): string {
  return serializeBulkItem({
    key: item.key,
    name: item.name,
    user: item.user,
    role: item.role,
    email: item.email ?? '',
    userDisplayName: item.userDisplayName ?? '',
  })
}

function clearFailedOrgMemberRemoval(targetOrgUUID: string, user: string): void {
  failedOrgMemberRemovals.value = failedOrgMemberRemovals.value.filter((item) =>
    item.organizationUUID !== targetOrgUUID || item.user !== user)
}

function rememberFailedOrgMemberRemoval(context: OrgMemberBulkContext, item: OrgMemberBulkItem): void {
  const retained = failedOrgMemberRemovals.value.find((target) =>
    target.organizationUUID === context.target && target.user === item.user)
  if (retained && orgMemberBulkSnapshot(retained) === orgMemberBulkSnapshot(item)) return
  const next = failedOrgMemberRemovals.value.filter((target) =>
    target.organizationUUID !== context.target || target.user !== item.user)
  failedOrgMemberRemovals.value = [...next, { ...item, organizationUUID: context.target }]
}

const wsMemberBulk = useSettingsBulkAction<WorkspaceMemberBulkItem, SettingsBulkContext>({
  captureContext: captureSettingsBulkContext,
  isContextCurrent: isCurrentSettingsBulkContext,
  resolveItems: (_context, keys) => keys.flatMap((key) => {
    const row = wsMembers.value.find((candidate) => candidate.user === key)
    return row ? [{
      key: row.user,
      name: memberBulkName(row),
      user: row.user,
      role: row.role,
      email: row.email,
      userDisplayName: row.userDisplayName,
    }] : []
  }),
  snapshotItem: (item) => serializeBulkItem({
    key: item.key,
    name: item.name,
    user: item.user,
    role: item.role,
    email: item.email ?? '',
    userDisplayName: item.userDisplayName ?? '',
  }),
  ineligibleReason: (_context, item) => {
    if (!wsMembersHasSnapshot.value || wsMembersLoading.value || !!wsMembersError.value || wsMembersReadDenied.value) return 'Verify the current workspace member list before removing members.'
    if (!auth.self?.user) return 'Your identity is still loading. Wait before selecting workspace members.'
    if (item.user === auth.self?.user) return 'You cannot remove yourself with a bulk action. Use the individual remove action.'
    if (anySettingsSingleMutationBusy.value) return 'Wait for the current access action to finish.'
    return wsMembers.value.some((row) => row.user === item.user) ? null : 'This member is no longer in the current list.'
  },
  confirm: async (context, items) => confirmDialog({
    title: `Remove ${items.length} selected member${items.length === 1 ? '' : 's'}?`,
    message: `Remove these people from ${workspaceScopeDescription(context)}? They will lose workspace access.\n\nSelected members:\n${items.map((item) => item.name).join('\n')}`,
    confirmLabel: `Remove ${items.length} member${items.length === 1 ? '' : 's'}`,
    danger: true,
  }),
  mutate: (context, item) => tenant.removeWorkspaceMember(context.target.org, context.target.ws, item.user),
  clearError: () => tenant.clearError(),
  readError: () => tenant.error,
  onSuccess: (context, item) => {
    wsMembers.value = wsMembers.value.filter((row) => row.user !== item.user)
    if (
      recentWsInvite.value?.orgUUID === context.target.org &&
      recentWsInvite.value.wsUUID === context.target.ws &&
      recentWsInvite.value.user === item.user
    ) {
      recentWsInvite.value = null
    }
    const next = { ...wsMemberBusy.value }
    delete next[item.user]
    wsMemberBusy.value = next
  },
  refresh: async () => { await reloadWsMembers() },
  fallbackError: 'The member could not be removed. Retry after checking the current list.',
})

const orgMemberBulk = useSettingsBulkAction<OrgMemberBulkItem, OrgMemberBulkContext>({
  captureContext: captureOrgMemberBulkContext,
  isContextCurrent: isCurrentOrgMemberBulkContext,
  resolveItems: (_context, keys) => keys.flatMap((key) => {
    const row = orgMembers.value.find((candidate) => candidate.user === key)
    return row ? [{
      key: row.user,
      name: memberBulkName(row),
      user: row.user,
      role: row.role,
      email: row.email,
      userDisplayName: row.userDisplayName,
    }] : []
  }),
  snapshotItem: orgMemberBulkSnapshot,
  ineligibleReason: (_context, item) => {
    if (!orgMembersHasSnapshot.value || orgMembersLoading.value || !!orgMembersError.value || orgMembersReadDenied.value) return 'Verify the current organization member list before removing members.'
    if (!auth.self?.user) return 'Your identity is still loading. Wait before selecting organization members.'
    if (item.user === auth.self.user) return 'You cannot remove yourself with a bulk action. Use the individual remove action.'
    if (!canManageOrg.value) return 'Organization admin access is required.'
    if (orgBusy.value) return 'Wait for the current organization action to finish.'
    if (orgMemberSingleMutationBusy.value) return 'Wait for the current organization member action to finish.'
    return orgMembers.value.some((row) => row.user === item.user) ? null : 'This member is no longer in the current list.'
  },
  confirm: async (context, items) => confirmDialog({
    title: `Remove ${items.length} selected member${items.length === 1 ? '' : 's'}?`,
    message: `Remove these people from organization "${context.organizationName}" (UUID ${context.target})? They will lose organization-level access and membership in every child workspace in this organization.\n\nSelected members:\n${items.map((item) => item.name).join('\n')}`,
    confirmLabel: `Remove ${items.length} member${items.length === 1 ? '' : 's'}`,
    danger: true,
  }),
  mutate: (context, item) => tenant.removeOrgMember(context.target, item.user),
  clearError: () => tenant.clearError(),
  readError: () => tenant.error,
  onSuccess: (_context, item) => {
    orgMembers.value = orgMembers.value.filter((row) => row.user !== item.user)
    clearFailedOrgMemberRemoval(_context.target, item.user)
    if (recentOrgInvite.value?.orgUUID === _context.target && recentOrgInvite.value.user === item.user) {
      recentOrgInvite.value = null
    }
    const next = { ...orgMemberBusy.value }
    delete next[item.user]
    orgMemberBusy.value = next
  },
  onAttemptedFailure: (context, item) => rememberFailedOrgMemberRemoval(context, item),
  refresh: async (context) => { await reloadOrgMembers(context.target) },
  fallbackError: 'The member could not be removed. Retry after checking the current organization member list.',
})

function orgMemberRetryIneligibleReason(context: OrgMemberBulkContext, item: OrgMemberBulkItem): string | null {
  if (!orgMembersHasSnapshot.value || orgMembersLoading.value || !!orgMembersError.value || orgMembersReadDenied.value) {
    return 'Verify the current organization member list before retrying cleanup.'
  }
  if (!auth.self?.user) return 'Your identity is still loading. Wait before retrying organization member cleanup.'
  if (item.user === auth.self.user) return 'You cannot remove yourself with a bulk action. Use the individual remove action.'
  if (!canManageOrg.value) return 'Organization admin access is required.'
  if (orgBusy.value) return 'Wait for the current organization action to finish.'
  if (orgMemberSingleMutationBusy.value) return 'Wait for the current organization member action to finish.'
  const current = orgMembers.value.find((row) => row.user === item.user)
  if (current) {
    const currentItem: OrgMemberBulkItem = {
      key: current.user,
      name: memberBulkName(current),
      user: current.user,
      role: current.role,
      email: current.email,
      userDisplayName: current.userDisplayName,
    }
    if (orgMemberBulkSnapshot(currentItem) !== orgMemberBulkSnapshot(item)) {
      return 'This member changed after the failed removal. Review the current member before removing them.'
    }
  }
  return context.target === organizationTargetUUID.value ? null : 'The organization scope changed. Review the current organization.'
}

const orgMemberRetryActionDisabled = computed(() => {
  const context = captureOrgMemberBulkContext()
  const targets = failedOrgMemberRemovals.value.filter((item) => item.organizationUUID === context?.target)
  return orgMemberBulkBusy.value || orgMemberSingleMutationBusy.value || orgBusy.value || !context ||
    !orgMembersHasSnapshot.value || orgMembersLoading.value || !!orgMembersError.value ||
    orgMembersReadDenied.value || !auth.self?.user ||
    !targets.some((item) => !orgMemberRetryIneligibleReason(context, item))
})

const changedOrgMemberRetryTargets = computed(() => {
  const context = captureOrgMemberBulkContext()
  if (!context) return []
  return failedOrgMemberRemovals.value.filter((item) =>
    item.organizationUUID === context.target &&
    orgMemberRetryIneligibleReason(context, item) === 'This member changed after the failed removal. Review the current member before removing them.'
  )
})

async function onRetryFailedOrgMemberRemovals(): Promise<void> {
  if (orgMemberBulkLocked.value || orgMemberSingleMutationBusy.value || orgBusy.value || !auth.self?.user) return
  const context = captureOrgMemberBulkContext()
  if (!context) return
  const targets = failedOrgMemberRemovals.value
    .filter((item) => item.organizationUUID === context.target && !orgMemberRetryIneligibleReason(context, item))
    .map(({ organizationUUID: _organizationUUID, ...item }) => item)
  if (!targets.length) return

  const retainedResolver = (currentContext: OrgMemberBulkContext, keys: string[]): OrgMemberBulkItem[] => {
    if (currentContext.target !== context.target) return []
    const byUser = new Map(failedOrgMemberRemovals.value
      .filter((item) => item.organizationUUID === context.target)
      .map((item) => [item.user, item]))
    return keys.flatMap((key) => {
      const item = byUser.get(key)
      if (!item) return []
      const { organizationUUID: _organizationUUID, ...retained } = item
      return [retained]
    })
  }
  await orgMemberBulk.runItems(targets, {
    resolveItems: retainedResolver,
    ineligibleReason: orgMemberRetryIneligibleReason,
    confirm: async (retryContext, items) => confirmDialog({
      title: `Retry cleanup for ${items.length} failed member removal${items.length === 1 ? '' : 's'}?`,
      message: `Retry organization membership and child-workspace access cleanup in organization "${retryContext.organizationName}" (UUID ${retryContext.target}) for these original removal targets?\n\n${items.map((item) => item.name).join('\n')}`,
      confirmLabel: `Retry ${items.length} cleanup${items.length === 1 ? '' : 's'}`,
      danger: true,
    }),
  })
}

const selectedWsMemberKeys = wsMemberBulk.selectedKeys
const wsMemberBulkBusy = wsMemberBulk.busy
const wsMemberBulkOutcomes = wsMemberBulk.outcomes
const selectedOrgMemberKeys = orgMemberBulk.selectedKeys
const orgMemberBulkBusy = orgMemberBulk.busy
const orgMemberBulkLocked = orgMemberBulk.locked
const orgMemberBulkOutcomes = orgMemberBulk.outcomes
const anySettingsAccessMutationBusy = computed(() => wsMemberBulkBusy.value || anySettingsSingleMutationBusy.value)

function memberBulkName(member: MemberRow): string {
  const profile = member.email && member.userDisplayName
    ? `${member.userDisplayName} (${member.email})`
    : member.email || member.userDisplayName
  return profile ? `${profile} · ${member.user}` : member.user
}

const wsMemberBulkActionDisabled = computed(() => {
  const context = captureSettingsBulkContext()
  const keys = normalizedSettingsSelection(selectedWsMemberKeys.value)
  return anySettingsAccessMutationBusy.value || !context || !wsMembersHasSnapshot.value || wsMembersLoading.value || !!wsMembersError.value ||
    !auth.self?.user || !keys.length || wsMemberBulk.resolveItems(context, keys).length !== keys.length ||
    wsMemberBulk.resolveItems(context, keys).some((item) => wsMemberBulk.ineligibleReason(context, item))
})

const orgMemberBulkActionDisabled = computed(() => {
  const context = captureOrgMemberBulkContext()
  const keys = normalizedSettingsSelection(selectedOrgMemberKeys.value)
  return orgMemberBulkBusy.value || orgMemberSingleMutationBusy.value || !context ||
    !orgMembersHasSnapshot.value || orgMembersLoading.value || !!orgMembersError.value ||
    orgMembersReadDenied.value || !auth.self?.user || !keys.length ||
    orgMemberBulk.resolveItems(context, keys).length !== keys.length ||
    orgMemberBulk.resolveItems(context, keys).some((item) => orgMemberBulk.ineligibleReason(context, item))
})

function normalizedSettingsSelection(keys: readonly (string | number)[]): string[] {
  return [...new Set(keys.map(String).filter(Boolean))]
}

function wsMemberRowSelectable(row: Record<string, unknown>): boolean {
  const context = captureSettingsBulkContext()
  if (!context) return false
  const item = wsMemberBulk.resolveItems(context, [String(row.user ?? '')])[0]
  return !!item && !wsMemberBulk.ineligibleReason(context, item)
}

function orgMemberRowSelectable(row: Record<string, unknown>): boolean {
  const context = captureOrgMemberBulkContext()
  if (!context) return false
  const item = orgMemberBulk.resolveItems(context, [String(row.user ?? '')])[0]
  return !!item && !orgMemberBulk.ineligibleReason(context, item)
}

function orgMemberRowSelectionDisabledReason(row: Record<string, unknown>): string {
  const user = String(row.user ?? '')
  const member = orgMembers.value.find((candidate) => candidate.user === user)
  if (!member) return 'Member details are not available in the current list.'
  if (!auth.self?.user) return 'Your identity is still loading.'
  if (member.user === auth.self.user) return 'Use the individual remove action to remove yourself.'
  if (!orgMembersHasSnapshot.value || orgMembersLoading.value || !!orgMembersError.value || orgMembersReadDenied.value) return 'Verify the current organization member list before selecting members.'
  if (!canManageOrg.value) return 'Organization admin access is required.'
  if (orgBusy.value) return 'Wait for the current organization action to finish.'
  if (orgMemberSingleMutationBusy.value) return 'Wait for the current organization member action to finish.'
  return ''
}

function orgMemberSelectionLabel(row: Record<string, unknown>): string {
  const user = String(row.user ?? 'Member')
  const member = orgMembers.value.find((candidate) => candidate.user === user)
  return member ? `Select ${memberBulkName(member)} in ${activeOrg.value?.displayName || 'this organization'}` : `Select ${user} in this organization`
}

function wsMemberRowSelectionDisabledReason(row: Record<string, unknown>): string {
  const user = String(row.user ?? '')
  const member = wsMembers.value.find((candidate) => candidate.user === user)
  if (!member) return 'Member details are not available in the current list.'
  if (!auth.self?.user) return 'Your identity is still loading.'
  if (member.user === auth.self?.user) return 'Use the individual remove action to remove yourself.'
  if (!wsMembersHasSnapshot.value || wsMembersLoading.value || !!wsMembersError.value) return 'Verify the current workspace member list before selecting members.'
  if (Object.keys(wsMemberBusy.value).length > 0) return 'Wait for the current member action to finish.'
  return ''
}

function memberSelectionLabel(row: Record<string, unknown>): string {
  const user = String(row.user ?? 'Member')
  const member = wsMembers.value.find((candidate) => candidate.user === user)
  return member ? `Select ${memberBulkName(member)} in ${selWs.value?.displayName || 'this workspace'}` : `Select ${user} in this workspace`
}

async function onRemoveSelectedWsMembers(keys: Array<string | number>): Promise<void> {
  if (anySettingsAccessMutationBusy.value || !auth.self?.user) return
  await wsMemberBulk.run(keys)
}

async function onRemoveSelectedOrgMembers(keys: Array<string | number>): Promise<void> {
  if (orgMemberSingleMutationBusy.value || orgBusy.value || !auth.self?.user || !canManageOrg.value) return
  await orgMemberBulk.run(keys)
}

watch(
  [() => route.fullPath, () => tenant.orgUUID, () => activeOrg.value?.uuid, selectedWorkspaceUUID,
    () => tenant.workspaceMode, () => tenant.workspaceUUID, activeSection, canManageWs,
    wsMembersReadDenied,
    () => auth.token, () => auth.self?.user],
  () => {
    settingsBulkScopeGeneration.value++
    wsMemberBulk.resetSelection()
  },
  { flush: 'sync' },
)

watch(
  [() => route.fullPath, () => tenant.orgUUID, () => tenant.workspaceMode, organizationTargetUUID, activeSection,
    canManageOrg, orgMembersReadDenied, () => auth.token, () => auth.self?.user, orgBusy],
  () => {
    orgMemberBulkScopeGeneration.value++
    orgMemberBulk.resetSelection()
  },
  { flush: 'sync' },
)

watch(
  [() => route.fullPath, () => tenant.orgUUID, () => tenant.workspaceMode, organizationTargetUUID, activeSection,
    canManageOrg, orgMembersReadDenied, () => auth.token, () => auth.self?.user],
  () => { failedOrgMemberRemovals.value = [] },
  { flush: 'sync' },
)

function clearWorkspaceAccessState(): void {
  wsMembersScopeGeneration++
  invalidateWsMembersRequests()
  wsMembers.value = []
  wsMembersHasSnapshot.value = false
  wsMembersReadDenied.value = false
  wsMembersLoading.value = false
  wsMembersError.value = null
  wsMemberBusy.value = {}
  wsResendBusy.value = {}
  recentWsInvite.value = null
}

// Access state is scoped to the workspace settings tab as well as to the
// selected workspace and organization. Invalidate every generation on a tab
// or org transition; when returning to Workspaces, re-read the still-selected
// row only after the prior scope has been cleared.
watch(
  [activeSection, () => tenant.orgUUID],
  ([section, orgUUID], [previousSection, previousOrgUUID]) => {
    if (section === previousSection && orgUUID === previousOrgUUID) return
    clearWorkspaceAccessState()
    if (
      section === 'ws-members' &&
      previousSection !== 'ws-members' &&
      scopedOrgUUID.value === orgUUID &&
      selectedWorkspaceUUID.value
    ) {
      void reloadWsMembers()
    }
  },
)

// ===== Data loading per selected workspace ================================

// Overview renders immediately from the selected workspace row. Access data
// loads independently in the same continuous detail page, and the loader
// clears when selection or org scope changes so stale rows cannot cross
// workspace boundaries.
watch(
  selectedWorkspaceUUID,
  async () => {
    editingWsName.value = false
    clearWorkspaceAccessState()
    if (!selectedWorkspaceUUID.value) return
    await reloadWsMembers()
  },
  { immediate: true },
)

const memberDialog = ref<'workspace' | 'organization' | null>(null)
const wsMemberList = ref<InstanceType<typeof MemberList> | null>(null)
const orgMemberList = ref<InstanceType<typeof MemberList> | null>(null)
// Transport failures do not revoke creation permission or discard open drafts.
// A denied read stays denied throughout retries until a successful read restores it.
const canAddWsMembers = computed(() => canManageWs.value && !isPersonalOrg.value && !wsMembersReadDenied.value)
const canAddOrgMembers = computed(() => canManageOrg.value && !isPersonalOrg.value && !orgMembersReadDenied.value)

// Toast actions outlive individual mutations, but never a route, authority, or
// page lifetime. Retire them synchronously so leaving and returning cannot
// resurrect an old action, even when the final target IDs are the same.
watch(
  [() => route.fullPath, () => tenant.orgUUID, selectedWorkspaceUUID, organizationTargetUUID,
    canManageWs, canManageOrg, wsMembersReadDenied, orgMembersReadDenied],
  () => { creationFeedbackGeneration++ },
  { flush: 'sync' },
)

function dismissCreationDialogs() {
  memberDialog.value = null
  tenant.clearError()
}

function openMemberDialog(scope: 'workspace' | 'organization') {
  if (isPersonalOrg.value) return
  if (scope === 'workspace' && anySettingsAccessMutationBusy.value) return
  if (scope === 'organization' && (orgMemberBulkLocked.value || orgBusy.value)) return
  tenant.clearError()
  memberDialog.value = scope
}

watch(() => route.fullPath, dismissCreationDialogs)
watch([canAddWsMembers, canAddOrgMembers], ([workspace, organization]) => {
  if (memberDialog.value === 'workspace' && !workspace) memberDialog.value = null
  if (memberDialog.value === 'organization' && !organization) memberDialog.value = null
})

</script>

<template>
  <AppLayout
    settings-mode
    :settings-title="pageTitle"
    :settings-nav-groups="settingsNavGroups"
    :settings-back-to="settingsBackTo"
    :settings-back-label="settingsBackLabel"
  >
    <div class="sr-only" role="status" aria-live="polite" aria-atomic="true">{{ workspaceDeleteAnnouncement }}</div>
    <ResourcePage
      :title="pageTitle"
      :subtitle="pageSubtitle"
    >
      <div class="space-y-5">
        <InlineNotification
          v-if="tenant.error && tenant.error !== workspaceListError && activeOrg && !memberDialog"
          class="mb-4"
          tone="error"
          :title="isWorkspaceSection ? 'Workspace operation failed' : 'Organization operation failed'"
          :message="tenant.error"
          announce="auto"
        />
        <div
          v-if="tenant.loading && !tenant.orgs.length && !activeOrg"
          class="rounded-lg border border-border-subtle bg-surface-raised/60 p-8 text-center text-sm text-text-muted"
          role="status"
        >
          Loading organizations…
        </div>
        <section
          v-else-if="!activeOrg"
          class="mx-auto flex max-w-lg flex-col items-center rounded-lg border border-border-subtle bg-surface-raised/60 px-6 py-10 text-center"
          aria-labelledby="choose-organization-title"
        >
          <Building2 class="h-6 w-6 text-accent" :stroke-width="1.5" aria-hidden="true" />
          <h2 id="choose-organization-title" class="mt-3 text-base font-semibold text-text-primary">
            Choose an organization
          </h2>
          <p class="mt-1 max-w-sm text-[12px] text-text-muted">
            Select an organization before managing its settings.
          </p>
          <InlineNotification
            v-if="tenant.error"
            class="mt-3 w-full"
            tone="error"
            title="Unable to load organization"
            :message="tenant.error"
            announce="auto"
          />
          <router-link
            :to="{ path: '/organizations', query: { from: currentSectionPath } }"
            class="k-btn k-btn--primary mt-4 text-[11px]"
          >
            Choose organization
          </router-link>
        </section>

        <template v-else>
      <!-- ========== Workspace: MCP & tokens ========== -->
      <WorkspaceMCPSettings
        v-if="activeSection === 'ws-mcp'"
        @unreachable-count="setMcpUnreachableCount($event)"
      />

      <!-- ========== Workspace: General / Members ========== -->
      <div v-else-if="isWorkspaceSection" class="flex flex-col gap-5 lg:flex-row">
        <div class="min-w-0 flex-1 space-y-5">
          <InlineNotification v-if="workspaceListError" tone="error" title="Could not load workspace settings" :message="workspaceListError" announce="auto" action-label="Retry" :action-busy="workspaceListLoading" @action="reloadScopedWorkspaces(tenant.orgUUID)" />
          <div
            v-if="workspaceListInitialLoading"
            class="rounded-lg border border-border-subtle bg-surface-raised/60 p-6 text-sm text-text-muted"
            role="status"
          >
            Loading workspace details…
          </div>
          <div
            v-else-if="!selWs"
            class="rounded-lg border border-border-subtle bg-surface-raised/60 p-6 text-sm text-text-muted"
          >
            Choose a workspace to manage its settings.
          </div>

          <template v-else-if="activeSection === 'ws-general' && selWs">
            <WorkspaceControlHeader
              :workspace-name="selWs.displayName || selWs.uuid"
              :organization-name="activeOrg?.displayName || activeOrg?.uuid || 'Unknown Organization'"
              :status="workspaceStatus(selWs)"
              :status-tone="workspaceStatus(selWs) === 'Ready' ? 'success' : 'warning'"
            >
              <template #details>
                <div class="grid gap-4 sm:grid-cols-2" role="group" aria-label="Workspace details">
                <div class="sm:col-span-2">
                  <div class="text-[10px] font-semibold uppercase tracking-wider text-text-muted">Display name</div>
                  <div v-if="!editingWsName" class="mt-1 flex flex-wrap items-center gap-2">
                    <span class="text-sm text-text-primary">{{ selWs.displayName || selWs.uuid }}</span>
                    <button
                      v-if="canEditWs"
                      ref="wsRenameButton"
                      type="button"
                      class="k-btn k-btn--ghost min-h-11 px-2 text-[11px] text-text-muted hover:text-accent sm:min-h-0 sm:py-0.5"
                      @click="startEditWsName"
                    >
                      <Pencil class="h-3 w-3" :stroke-width="2" /> Rename Workspace
                    </button>
                    <span v-else-if="!canManageWs" class="k-badge k-badge--muted k-badge--label" title="Workspace admins manage this setting">
                      member
                    </span>
                  </div>
                  <div v-else ref="wsRenameEditor" class="mt-1 flex flex-col gap-2 sm:flex-row sm:items-center">
                    <input
                      ref="wsNameInput"
                      :disabled="wsBusy"
                      v-model="wsNameDraft"
                      class="k-input min-h-11 min-w-0 flex-1 px-2 text-base sm:min-h-0 sm:py-1 sm:text-sm"
                      aria-label="Workspace display name"
                      @keydown.enter="!$event.isComposing && $event.keyCode !== 229 && saveWsName()"
                      @keydown.esc="!$event.isComposing && $event.keyCode !== 229 && cancelEditWsName()"
                    />
                    <div class="flex gap-2">
                      <button type="button" class="k-btn k-btn--primary min-h-11 px-3 text-[11px] sm:min-h-0 sm:py-1" :disabled="wsBusy || !wsNameDraft.trim()" @click="saveWsName">
                        <Loader2 v-if="wsBusy" class="h-3 w-3 animate-spin" :stroke-width="2" />
                        <Check v-else class="h-3 w-3" :stroke-width="2" /> Save name
                      </button>
                      <button type="button" class="k-btn k-btn--ghost min-h-11 px-3 text-[11px] text-text-muted sm:min-h-0 sm:py-1" @click="cancelEditWsName" :disabled="wsBusy">Cancel</button>
                    </div>
                  </div>
                </div>
                <div>
                  <div class="text-[10px] font-semibold uppercase tracking-wider text-text-muted">UUID</div>
                  <div class="mt-1">
                    <CopyValue :value="selWs.uuid" label="Copy workspace UUID" />
                  </div>
                </div>
                <div>
                  <div class="text-[10px] font-semibold uppercase tracking-wider text-text-muted">Cluster</div>
                  <div class="mt-1">
                    <CopyValue v-if="selWs.clusterName" :value="selWs.clusterName" label="Copy cluster name" />
                    <span v-else class="text-[12px] text-text-secondary">provisioning…</span>
                  </div>
                </div>
                <div>
                  <div class="text-[10px] font-semibold uppercase tracking-wider text-text-muted">kubectl access</div>
                  <button
                    type="button"
                    class="k-btn k-btn--ghost mt-1 min-h-11 px-3 text-[11px] sm:min-h-0 sm:py-1"
                    :disabled="!selWs.clusterName || kubeconfigBusy"
                    @click="downloadKubeconfig"
                  >
                    <Loader2 v-if="kubeconfigBusy" class="h-3 w-3 animate-spin" :stroke-width="2" />
                    <Download v-else class="h-3 w-3" :stroke-width="2" /> Download kubeconfig
                  </button>
                </div>
                </div>
              </template>
            </WorkspaceControlHeader>

            <!-- Danger zone — workspace-admin only -->
            <section
              v-if="canEditWs"
              class="k-card flex flex-wrap items-center justify-between gap-4 border border-danger/25 px-4 py-4 sm:px-5"
              aria-labelledby="workspace-danger-zone-title"
            >
              <div class="min-w-0">
                <h2 id="workspace-danger-zone-title" class="text-[10px] font-semibold uppercase tracking-wider text-danger">Danger zone</h2>
                <h3 class="mt-1 text-[12px] font-semibold text-text-primary">Delete this workspace</h3>
                <p class="mt-0.5 text-[11px] text-text-muted">
                  Deleting this workspace is permanent. The workspace and everything in it are removed and cannot be recovered.
                </p>
              </div>
              <div class="flex shrink-0 flex-wrap gap-2">
                <button
                  type="button"
                  class="k-btn k-btn--danger min-h-11 px-2.5 text-[11px] disabled:opacity-50 sm:min-h-0 sm:py-1"
                  :disabled="wsBusy"
                  title="Delete permanently"
                  @click="onDeleteWorkspace"
                >
                  <Trash2 class="h-3 w-3" :stroke-width="2" /> Delete workspace
                </button>
              </div>
            </section>
          </template>

          <template v-else-if="activeSection === 'ws-members' && selWs">
            <ResourceSectionCard
              id="workspace-members"
              heading-id="workspace-members-title"
              title="Workspace members"
              :description="isPersonalOrg ? 'Workspaces in your personal organization are only accessible to you.' : `Manage who can open ${selWs.displayName || selWs.uuid}. Only workspace admins can add, remove, or change members.`"
              :aria-busy="!isPersonalOrg && wsMembersLoading"
            >
              <template #actions>
                <button v-if="canAddWsMembers" type="button" class="k-btn k-btn--primary shrink-0" :disabled="anySettingsAccessMutationBusy" @click="openMemberDialog('workspace')">
                  <Plus class="h-4 w-4" aria-hidden="true" /> Add member
                </button>
              </template>
              <InlineNotification
                v-if="isPersonalOrg"
                tone="info"
                announce="off"
                class="k-inline-notification--stack-actions"
                title="This workspace is private to you"
                :message="hasSharedOrgs ? 'Create a shared organization, or switch to an existing one, to share workspaces with others.' : 'Create a shared organization to share workspaces with others.'"
              >
                <template #actions>
                  <router-link :to="{ path: '/organizations/new', query: { from: scopePath('/settings/workspaces/members') } }" class="k-btn k-btn--primary shrink-0">
                    <Plus class="h-3.5 w-3.5" aria-hidden="true" /> Create organization
                  </router-link>
                  <router-link v-if="hasSharedOrgs" :to="{ path: '/organizations', query: { from: scopePath('/settings/workspaces/members') } }" class="k-btn k-btn--ghost shrink-0">
                    <ArrowRightLeft class="h-3.5 w-3.5" aria-hidden="true" /> Switch organization
                  </router-link>
                </template>
              </InlineNotification>
              <template v-else>
              <InlineNotification
                v-if="recentWsInvite && recentWsInvite.orgUUID === tenant.orgUUID && recentWsInvite.wsUUID === selectedWorkspaceUUID"
                class="mb-3"
                tone="success"
                :title="`${recentWsInvite.email} invited`"
                :message="inviteHandoffMessage(recentWsInvite.email, [], recentWsInvite.emailQueued, auth.inviteEmailDelivery)"
                :action-label="inviteCopiedField === 'ws' ? 'Copied' : 'Copy link'"
                announce="polite"
                dismissible
                dismiss-label="Dismiss invite link"
                @action="void handleCopyInviteLink(recentWsInvite.signInUrl, 'ws')"
                @dismiss="recentWsInvite = null"
              />
              <MemberList
                      :key="`${tenant.orgUUID}/${selectedWorkspaceUUID}`"
                      :members="wsMembers"
                      :loading="wsMembersLoading"
                      :loaded="wsMembersHasSnapshot"
                      :error="wsMembersError"
                      :stale="wsMembersHasSnapshot && !!wsMembersError"
                      retryable
                      @retry="reloadWsMembers"
                      :busy="wsMemberBusy"
                      scope-label="this workspace"
                      table-label="Workspace members"
                      :copy-invite-link="copyWsInviteLink"
                      :can-resend-invite="canManageWs && auth.inviteEmailDelivery"
                      :resend-busy="wsResendBusy"
                      ref="wsMemberList"
                      :readonly="!canManageWs"
                      :selectable="canManageWs"
                      v-model:selected-keys="selectedWsMemberKeys"
                      :selection-disabled="!auth.self?.user || anySettingsAccessMutationBusy || !wsMembersHasSnapshot || wsMembersLoading || !!wsMembersError"
                      :row-selectable="wsMemberRowSelectable"
                      :row-selection-disabled-reason="wsMemberRowSelectionDisabledReason"
                      :selection-label="memberSelectionLabel"
                      :bulk-busy="anySettingsAccessMutationBusy"
                      @change-role="onChangeWsMemberRole"
                      @remove="onRemoveWsMember"
                      @resend-invite="onResendWsInvite"
                    >
                      <template #selection-actions="{ keys, count }">
                        <button
                          type="button"
                          class="k-btn k-btn--danger inline-flex min-h-10 items-center gap-1.5 px-3 text-[12px] disabled:opacity-50 sm:min-h-0 sm:py-1.5"
                          :disabled="anySettingsAccessMutationBusy || wsMemberBulkActionDisabled"
                          :aria-busy="wsMemberBulkBusy || undefined"
                          :aria-label="`Remove ${count} selected workspace member${count === 1 ? '' : 's'}`"
                          @click="onRemoveSelectedWsMembers(keys)"
                        >
                          <Trash2 class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
                          {{ wsMemberBulkBusy ? 'Removing…' : 'Remove selected' }}
                        </button>
                      </template>
                    </MemberList>
                    <div v-if="wsMemberBulkOutcomes.length" class="mt-3 space-y-2">
                      <InlineNotification
                        :tone="wsMemberBulkOutcomes.some((item) => !item.succeeded) ? 'warning' : 'success'"
                        title="Workspace member removal results"
                        :message="`${wsMemberBulkOutcomes.filter((item) => item.succeeded).length} removed, ${wsMemberBulkOutcomes.filter((item) => !item.succeeded).length} failed.`"
                        announce="polite"
                        dismissible
                        dismiss-label="Dismiss workspace member removal results"
                        @dismiss="wsMemberBulkOutcomes.splice(0)"
                      />
                      <ul class="max-h-36 space-y-1 overflow-y-auto text-[11px]" aria-label="Workspace member removal result details">
                        <li v-for="item in wsMemberBulkOutcomes" :key="item.key" class="flex flex-col gap-0.5 sm:flex-row sm:justify-between sm:gap-4">
                          <span class="min-w-0 break-words text-text-primary">{{ item.name }}</span>
                          <span :class="item.succeeded ? 'shrink-0 text-success' : 'min-w-0 break-words text-danger'">{{ item.succeeded ? 'Removed' : item.error || 'Could not remove' }}</span>
                        </li>
                      </ul>
                      <p v-if="wsMemberBulkOutcomes.some((item) => !item.succeeded)" class="text-[11px] text-text-muted">
                        Failed members remain selected so you can retry them.
                      </p>
                    </div>
              </template>
            </ResourceSectionCard>

          </template>

        </div>
      </div>

      <!-- Organization settings are scoped to the active organization. -->
      <template v-else-if="activeSection === 'org-billing'">
        <div v-if="billingProbing" class="k-card p-6 text-sm text-text-muted" role="status">
          Loading plan &amp; billing…
        </div>
        <InlineNotification
          v-else-if="billingProbeError"
          tone="error"
          title="Could not load plan &amp; billing"
          :message="billingProbeError"
          announce="auto"
          action-label="Retry"
          :action-busy="billingProbing"
          @action="probeOrgBilling(undefined, { force: true })"
        />
        <OrgBillingCard
          v-else-if="billingInstalled && activeOrg.uuid === tenant.orgUUID"
          :org-name="activeOrg.displayName"
          :org-uuid="activeOrg.uuid"
          :can-manage="canManageOrg"
        />
        <div v-else class="k-card p-6 text-sm text-text-muted" role="status">
          Billing is not enabled for this organization.
        </div>
      </template>

      <template v-else-if="activeSection === 'org-general'">
          <ResourceSectionCard
            id="organization-settings"
            heading-id="organization-settings-title"
            :title="activeOrg.displayName"
            description="Organization metadata and lifecycle for this selected organization."
          >
            <template #actions>
              <StatusBadge status="Active" tone="success" />
            </template>

            <div class="grid gap-3 sm:grid-cols-2">
              <div>
                <div class="text-[10px] font-semibold uppercase tracking-wider text-text-muted">UUID</div>
                <div class="mt-1">
                  <CopyValue :value="activeOrg.uuid" label="Copy organization UUID" />
                </div>
              </div>
              <div>
                <div class="text-[10px] font-semibold uppercase tracking-wider text-text-muted">Type</div>
                <div class="text-[12px] text-text-secondary">
                  {{ activeOrg.personal ? 'Personal organization' : 'Shared organization' }}
                </div>
              </div>
              <div>
                <div class="text-[10px] font-semibold uppercase tracking-wider text-text-muted">Role</div>
                <span class="k-badge k-badge--muted k-badge--label">
                  {{ (activeOrg.role || 'member').replace(/^./, c => c.toUpperCase()) }}
                </span>
              </div>
              <div>
                <div class="text-[10px] font-semibold uppercase tracking-wider text-text-muted">Created</div>
                <div class="text-[12px] text-text-secondary"><ResourceTimestamp :value="activeOrg.createdAt" label="Organization created" /></div>
              </div>
            </div>

            <div class="mt-4 border-t border-border-default/30 pt-3">
              <div class="text-[10px] font-semibold uppercase tracking-wider text-text-muted">Display name</div>
              <div v-if="!editingOrgName" class="mt-1 flex flex-wrap items-center gap-2">
                <span class="text-sm text-text-primary">{{ activeOrg.displayName }}</span>
                <button
                  v-if="canManageOrg"
                  ref="orgRenameButton"
                  type="button"
                  class="k-btn k-btn--ghost px-2 py-0.5 text-[11px] text-text-muted transition-colors hover:text-accent disabled:opacity-50"
                  :disabled="orgMemberBulkBusy"
                  @click="startEditOrgName"
                >
                  <Pencil class="inline h-3 w-3" :stroke-width="2" /> Rename
                </button>
              </div>
              <div v-else ref="orgRenameEditor" class="mt-1 flex flex-wrap items-center gap-2">
                <input
                  ref="orgNameInput"
                  :disabled="orgBusy"
                  v-model="orgNameDraft"
                  class="k-input min-w-[180px] flex-1 px-2 py-1 text-sm"
                  aria-label="Organization name"
                  @keydown.enter="!$event.isComposing && $event.keyCode !== 229 && saveOrgName()"
                  @keydown.esc="!$event.isComposing && $event.keyCode !== 229 && cancelEditOrgName()"
                />
                <button
                  type="button"
                  class="k-btn k-btn--ghost px-2 py-1 text-[11px] text-success transition-colors hover:border-success/40 hover:bg-success-subtle disabled:opacity-60"
                  :disabled="orgBusy || orgMemberBulkBusy || !orgNameDraft.trim()"
                  @click="saveOrgName"
                >
                  <Loader2 v-if="orgBusy" class="inline h-3 w-3 animate-spin" :stroke-width="2" />
                  <Check v-else class="inline h-3 w-3" :stroke-width="2" /> Save
                </button>
                <button
                  type="button"
                  class="k-btn k-btn--ghost px-2 py-1 text-[11px] text-text-muted hover:text-text-secondary"
                  @click="cancelEditOrgName"
                  :disabled="orgBusy"
                >
                  Cancel
                </button>
              </div>
            </div>

            <div v-if="canManageOrg" class="mt-4">
              <h3 class="mb-2 text-[10px] font-semibold uppercase tracking-wider text-danger/80">Danger zone</h3>
              <div class="flex flex-wrap items-center justify-between gap-4 rounded-lg border border-danger/20 p-3">
                <div class="min-w-0">
                  <h4 class="text-[12px] font-semibold text-text-primary">Delete this organization</h4>
                  <p class="mt-1 text-[11px] text-text-muted">
                    Deleting this organization is permanent. Its workspaces, members and everything in them are removed and cannot be recovered.
                  </p>
                </div>
                <div class="flex shrink-0 flex-wrap items-center gap-2">
                  <button
                    v-if="canDeleteOrg"
                    type="button"
                    class="k-btn k-btn--danger inline-flex items-center gap-1 px-2.5 py-1 text-[11px] disabled:opacity-50"
                    :disabled="orgBusy || orgMemberBulkBusy"
                    title="Delete permanently"
                    @click="onDeleteOrg"
                  >
                    <Trash2 class="h-3 w-3" :stroke-width="2" /> Delete organization
                  </button>
                  <span v-else class="text-[11px] text-text-muted">
                    Personal organizations cannot be deleted.
                  </span>
                </div>
              </div>
            </div>
          </ResourceSectionCard>
      </template>

      <template v-else-if="activeSection === 'org-workspaces'">
          <ResourceSectionCard
            id="organization-workspaces"
            heading-id="organization-workspaces-title"
            title="Workspaces"
            description="All workspaces you can access in this organization."
            :aria-busy="workspaceListLoading"
          >
            <WorkspaceDeletionProgress
              v-if="workspaceDeleteBatchBusy && workspaceDeleteProgress?.orgUUID === organizationTargetUUID"
              :completed="workspaceDeleteProgress.completed"
              :total="workspaceDeleteProgress.total"
              :succeeded="workspaceDeleteProgress.succeeded"
              :failed="workspaceDeleteProgress.failed"
            />
            <section
              v-if="workspaceDeleteSummary?.orgUUID === organizationTargetUUID"
              class="space-y-2 border-t border-border-default/30 pt-3"
              aria-labelledby="workspace-delete-results-title"
            >
              <div class="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
                <div class="min-w-0">
                  <h3 id="workspace-delete-results-title" class="text-[13px] font-semibold text-text-primary">Workspace deletion results</h3>
                  <p class="mt-1 text-[11px] text-text-secondary">
                    {{ workspaceDeleteDeletedCount }} workspace{{ workspaceDeleteDeletedCount === 1 ? '' : 's' }} deleted
                    <span v-if="workspaceDeleteFailedCount"> · {{ workspaceDeleteFailedCount }} failed</span>.
                  </p>
                </div>
                <div class="flex shrink-0 flex-wrap items-center gap-2">
                  <button
                    v-if="workspaceDeleteFailedCount"
                    type="button"
                    class="k-btn k-btn--danger min-h-10 px-3 text-[12px] disabled:opacity-50 sm:min-h-0 sm:py-1.5"
                    :disabled="workspaceDeleteSelectionDisabled || retryableWorkspaceDeleteIDs.length === 0"
                    :aria-label="`Retry failed workspace deletions for ${retryableWorkspaceDeleteIDs.length} selected workspaces`"
                    @click="onRetryFailedWorkspaceDeletions"
                  >
                    Retry failed
                  </button>
                  <button
                    type="button"
                    class="k-btn k-btn--ghost min-h-10 px-3 text-[12px] text-text-secondary sm:min-h-0 sm:py-1.5"
                    @click="workspaceDeleteSummary = null"
                  >
                    Dismiss results
                  </button>
                </div>
              </div>
              <ul class="max-h-52 space-y-2 overflow-y-auto pr-2" aria-label="Workspace deletion result details">
                <li v-for="item in workspaceDeleteSummary.items" :key="item.uuid" class="flex flex-col gap-0.5 text-[11px] sm:flex-row sm:items-start sm:justify-between sm:gap-4">
                  <span class="min-w-0 break-words text-text-primary">
                    {{ item.name }} <span class="font-mono text-text-muted">(UUID {{ item.uuid }})</span>
                  </span>
                  <span v-if="item.status === 'deleted'" class="shrink-0 text-success">Deleted</span>
                  <span v-else class="min-w-0 break-words text-danger">{{ item.error }}</span>
                </li>
              </ul>
            </section>
            <ResourceTable
              :key="activeOrg.uuid"
              :columns="workspaceColumns"
              :rows="workspaceRows"
              aria-label="Organization workspaces"
              row-key="uuid"
              selectable
              v-model:selected-keys="selectedWorkspaceKeys"
              :row-selectable="workspaceRowSelectable"
              :row-selection-disabled-reason="workspaceRowSelectionDisabledReason"
              :selection-label="workspaceSelectionLabel"
              :selection-disabled="workspaceDeleteSelectionDisabled"
              :selection-clear-disabled="workspaceDeleteBatchBusy || !!deletingWorkspaceUUID"
              :interactive="false"
              :loaded="workspaceListLoaded"
              :loading="workspaceListLoading"
              :error="workspaceListError"
              :stale="workspaceListLoaded && !!workspaceListError"
              retryable
              searchable
              search-placeholder="Search workspaces"
              :search-keys="['name', 'uuid']"
              :filters="workspaceFilters"
              paginated
              empty-text="No workspaces in this organization yet."
              filter-empty-text="No workspaces match these filters."
              search-empty-text="No workspaces match your search."
              combined-filter-empty-text="No workspaces match your search and selected filters."
              @retry="reloadScopedWorkspaces(tenant.orgUUID)"
            >
              <template #selection-actions="{ keys, count }">
                <button
                  type="button"
                  class="k-btn k-btn--danger inline-flex min-h-10 items-center gap-1.5 px-3 text-[12px] disabled:opacity-50 sm:min-h-0 sm:py-1.5"
                  :disabled="workspaceDeleteActionDisabled"
                  :aria-label="`Delete ${count} selected workspaces`"
                  @click="onDeleteSelectedWorkspaces(keys)"
                >
                  <Trash2 class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
                  Delete selected
                </button>
              </template>
              <template #name="{ row }">
                <span>{{ row.name }}</span>
                <span v-if="tenant.workspaceMode === 'workspace' && tenant.workspaceUUID === row.uuid" class="k-badge k-badge--muted k-badge--label ml-2">Current workspace</span>
              </template>
              <template #uuid="{ row }">
                <CopyValue :value="String(row.uuid)" :label="`Copy the UUID of ${String(row.name)}`" />
              </template>
              <template #status="{ row }">
                <StatusBadge :status="String(row.status)" :tone="row.status === 'Ready' ? 'success' : 'warning'" />
              </template>
              <template #actions="{ row }">
                <div class="inline-flex items-center justify-end gap-2">
                  <router-link
                    v-if="row.clusterName"
                    :to="`/${encodeURIComponent(activeOrg.uuid)}/${encodeURIComponent(String(row.uuid))}/settings/workspaces`"
                    class="k-btn k-btn--text text-[12px]"
                  >
                    Open settings
                  </router-link>
                  <ResourceTableActionButton
                    v-if="row.role === 'admin'"
                    :icon="Trash2"
                    tone="danger"
                    :label="`Delete workspace ${String(row.name)}`"
                    :busy-label="`Deleting workspace ${String(row.name)}…`"
                    :busy="deletingWorkspaceUUID === row.uuid"
                    :disabled="!!workspaceRowDeleteDisabledReason(row as unknown as WorkspaceRow)"
                    @click="deleteWorkspaceRow(row as unknown as WorkspaceRow, $event)"
                  />
                </div>
              </template>
            </ResourceTable>
          </ResourceSectionCard>
      </template>

      <template v-else-if="activeSection === 'org-members'">
          <ResourceSectionCard
            id="organization-members"
            heading-id="organization-members-title"
            title="Organization members"
            :description="isPersonalOrg ? 'Personal organizations are just for you.' : 'Members can use this organization and its workspaces. Only organization admins can add, remove, or change roles.'"
            :aria-busy="!isPersonalOrg && orgMembersLoading"
          >
            <template #actions>
              <button v-if="canAddOrgMembers" type="button" class="k-btn k-btn--primary shrink-0" :disabled="orgMemberBulkBusy || orgBusy" @click="openMemberDialog('organization')">
                <Plus class="h-4 w-4" aria-hidden="true" /> Add member
              </button>
            </template>
            <InlineNotification
              v-if="isPersonalOrg"
              tone="info"
              announce="off"
              class="k-inline-notification--stack-actions"
              title="Personal organizations are for one person"
              :message="hasSharedOrgs ? 'Create a shared organization, or switch to an existing one, to invite and collaborate with others.' : 'Create a shared organization to invite and collaborate with others.'"
            >
              <template #actions>
                <router-link :to="{ path: '/organizations/new', query: { from: scopePath('/settings/organizations/members') } }" class="k-btn k-btn--primary shrink-0">
                  <Plus class="h-3.5 w-3.5" aria-hidden="true" /> Create organization
                </router-link>
                <router-link v-if="hasSharedOrgs" :to="{ path: '/organizations', query: { from: scopePath('/settings/organizations/members') } }" class="k-btn k-btn--ghost shrink-0">
                  <ArrowRightLeft class="h-3.5 w-3.5" aria-hidden="true" /> Switch organization
                </router-link>
              </template>
            </InlineNotification>
            <template v-else>
              <InlineNotification
                v-if="recentOrgInvite && recentOrgInvite.orgUUID === organizationTargetUUID"
                class="mb-3"
                :tone="recentOrgInvite.failedWorkspaceNames?.length ? 'warning' : 'success'"
                :title="`${recentOrgInvite.email} invited`"
                :message="inviteHandoffMessage(recentOrgInvite.email, recentOrgInvite.failedWorkspaceNames, recentOrgInvite.emailQueued, auth.inviteEmailDelivery)"
                :action-label="inviteCopiedField === 'org' ? 'Copied' : 'Copy link'"
                announce="polite"
                dismissible
                dismiss-label="Dismiss invite link"
                @action="void handleCopyInviteLink(recentOrgInvite.signInUrl, 'org')"
                @dismiss="recentOrgInvite = null"
              />
              <MemberList
                :key="organizationTargetUUID ?? ''"
                :members="orgMembers"
                :loading="orgMembersLoading"
                :loaded="orgMembersHasSnapshot"
                :error="orgMembersError"
                :stale="orgMembersHasSnapshot && !!orgMembersError"
                retryable
                @retry="reloadOrgMembers"
                :busy="orgMemberBusy"
                scope-label="this organization"
                table-label="Organization members"
                :copy-invite-link="copyOrgInviteLink"
                :can-resend-invite="canManageOrg && auth.inviteEmailDelivery"
                :resend-busy="orgResendBusy"
                ref="orgMemberList"
                :readonly="!canManageOrg"
                :selectable="canManageOrg"
                v-model:selected-keys="selectedOrgMemberKeys"
                :selection-disabled="orgMemberBulkBusy || orgMemberSingleMutationBusy || orgBusy || !auth.self?.user || !orgMembersHasSnapshot || orgMembersLoading || !!orgMembersError || orgMembersReadDenied"
                :selection-clear-disabled="orgMemberBulkBusy || orgMemberSingleMutationBusy || orgBusy"
                :row-selectable="orgMemberRowSelectable"
                :row-selection-disabled-reason="orgMemberRowSelectionDisabledReason"
                :selection-label="orgMemberSelectionLabel"
                :bulk-busy="orgMemberBulkBusy"
                @change-role="onChangeOrgMemberRole"
                @remove="onRemoveOrgMember"
                @resend-invite="onResendOrgInvite"
              >
                <template #selection-actions="{ keys, count }">
                  <button
                    type="button"
                    class="k-btn k-btn--danger inline-flex min-h-10 items-center gap-1.5 px-3 text-[12px] disabled:opacity-50 sm:min-h-0 sm:py-1.5"
                    :disabled="orgMemberBulkActionDisabled"
                    :aria-busy="orgMemberBulkBusy || undefined"
                    :aria-label="`Remove ${count} selected organization member${count === 1 ? '' : 's'}`"
                    @click="onRemoveSelectedOrgMembers(keys)"
                  >
                    <Trash2 class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
                    {{ orgMemberBulkBusy ? 'Removing…' : 'Remove selected' }}
                  </button>
                </template>
              </MemberList>
              <div v-if="failedOrgMemberRemovals.some((item) => item.organizationUUID === organizationTargetUUID)" class="mt-3 flex flex-col gap-2 sm:flex-row sm:items-start">
                <InlineNotification
                  class="min-w-0 flex-1"
                  tone="warning"
                  title="Organization access removal incomplete"
                  message="Some removals are incomplete. Retry to finish removing organization and workspace access."
                  announce="polite"
                />
                <button
                  type="button"
                  class="k-btn k-btn--danger inline-flex min-h-10 shrink-0 items-center justify-center gap-1.5 px-3 text-[12px] disabled:opacity-50 sm:min-h-0 sm:py-1.5"
                  :disabled="orgMemberRetryActionDisabled"
                  :aria-busy="orgMemberBulkBusy || undefined"
                  @click="onRetryFailedOrgMemberRemovals"
                >
                  <RotateCcw class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
                  {{ orgMemberBulkBusy ? 'Retrying removals…' : 'Retry failed removals' }}
                </button>
              </div>
              <InlineNotification
                v-if="changedOrgMemberRetryTargets.length"
                class="mt-2"
                tone="warning"
                :message="`${changedOrgMemberRetryTargets.length} member${changedOrgMemberRetryTargets.length === 1 ? '' : 's'} changed after the failed removal and will be skipped. Review ${changedOrgMemberRetryTargets.length === 1 ? 'that member' : 'those members'} in the list before trying again.`"
                announce="polite"
              />
              <div v-if="orgMemberBulkOutcomes.length" class="mt-3 space-y-2">
                <InlineNotification
                  :tone="orgMemberBulkOutcomes.some((item) => !item.succeeded) ? 'warning' : 'success'"
                  title="Organization member removal results"
                  :message="`${orgMemberBulkOutcomes.filter((item) => item.succeeded).length} removed, ${orgMemberBulkOutcomes.filter((item) => !item.succeeded).length} failed.`"
                  announce="polite"
                  dismissible
                  dismiss-label="Dismiss organization member removal results"
                  @dismiss="orgMemberBulkOutcomes.splice(0)"
                />
                <ul class="max-h-36 space-y-1 overflow-y-auto text-[11px]" aria-label="Organization member removal result details">
                  <li v-for="item in orgMemberBulkOutcomes" :key="item.key" class="flex flex-col gap-0.5 sm:flex-row sm:justify-between sm:gap-4">
                    <span class="min-w-0 break-words text-text-primary">{{ item.name }}</span>
                    <span :class="item.succeeded ? 'shrink-0 text-success' : 'min-w-0 break-words text-danger'">{{ item.succeeded ? 'Removed' : item.error || 'Could not remove' }}</span>
                  </li>
                </ul>
                <p v-if="orgMemberBulkOutcomes.some((item) => !item.succeeded)" class="text-[11px] text-text-muted">
                  You can retry incomplete removals above.
                </p>
              </div>
            </template>
          </ResourceSectionCard>
      </template>

        </template>
      </div>
    </ResourcePage>

    <AddMemberDialog
      v-if="memberDialog === 'workspace' && selWs && canAddWsMembers"
      :key="`workspace/${tenant.orgUUID}/${selectedWorkspaceUUID}`"
      scope="workspace"
      :scope-name="selWs.displayName || selWs.uuid"
      :organization-name="activeOrg?.displayName || ''"
      :organization-settings-path="scopePath('/settings/organizations/members')"
      :can-manage-organization="canManageOrg"
      :plan-limit-reached="tenant.lastPlanLimitMeter === 'members'"
      :review-plans-path="reviewPlansLocation"
      :members="wsMembers"
      :add="onAddWsMember"
      :error-message="tenant.error"
      @close="dismissCreationDialogs"
    />
    <AddMemberDialog
      v-if="memberDialog === 'organization' && activeOrg && canAddOrgMembers"
      :key="`organization/${organizationTargetUUID}`"
      scope="organization"
      :scope-name="activeOrg.displayName"
      :organization-name="activeOrg.displayName"
      :workspaces="orgInviteWorkspaces"
      :can-manage-organization="canManageOrg"
      :plan-limit-reached="tenant.lastPlanLimitMeter === 'members'"
      :review-plans-path="reviewPlansLocation"
      :members="orgMembers"
      :add="onAddOrgMember"
      :error-message="tenant.error"
      @close="dismissCreationDialogs"
    />
  </AppLayout>
</template>
