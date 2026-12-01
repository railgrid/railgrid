<script setup lang="ts">
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AppLayout from '@/components/AppLayout.vue'
import ProviderEnableDialog from '@/components/ProviderEnableDialog.vue'
import SelfHostInstructions from '@/components/SelfHostInstructions.vue'
import SelfHostWizard from '@/components/SelfHostWizard.vue'
import { confirmDialog } from '@/portalkit/confirm'
import { toast } from '@/portalkit/toast'
import Tabs, { type PortalTabItem } from '@/portalkit/Tabs.vue'
import StatusBadge from '@/portalkit/StatusBadge.vue'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import ActionMenu, { type ActionMenuItem } from '@/portalkit/ActionMenu.vue'
import AddOnDialog from '@/components/AddOnDialog.vue'
import { useProviderEnableFlow } from '@/composables/useProviderEnableFlow'
import { useProviderSetupRun } from '@/composables/useProviderSetupRun'
import { useProvidersStore, type ProviderDTO } from '@/stores/providers'
import { useOrgProvidersStore, type OrgProviderRegistration } from '@/stores/orgProviders'
import { useTenantStore } from '@/stores/tenant'
import { useAdminStore } from '@/stores/admin'
import { addOnCardPresentation, addOnPlanFor, canAddInWorkspace, isDemoHidden, isInWorkspace } from '@/lib/addOnCatalog'
import { categoryIcons, fallbackCategoryIcon } from '@/lib/categoryIcons'
import { providerBindingAction } from '@/lib/providerBindingAction'
import { Puzzle, ExternalLink, AlertCircle, AlertTriangle, Loader2, Search, Server, Trash2, RefreshCw, X } from 'lucide-vue-next'

const { scopePath } = useScopedNavigation()
const route = useRoute()
const router = useRouter()

const providers = useProvidersStore()
const orgProviders = useOrgProvidersStore()
const tenant = useTenantStore()
const adminStore = useAdminStore()
const disableOperations = new Map<string, symbol>()
const disableErrors = ref(new Map<string, { label: string; message: string }>())
const currentTenantScope = computed(() => `${tenant.orgUUID ?? ''}/${tenant.workspaceUUID ?? ''}/${tenant.workspaceMode}`)
const providersHeading = ref<HTMLElement | null>(null)

async function retryProviderRead(action: () => Promise<unknown>) {
  const focused = document.activeElement
  const scope = currentTenantScope.value
  const currentTab = tab.value
  await action()
  await nextTick()
  if (scope === currentTenantScope.value && currentTab === tab.value && focused && !focused.isConnected && document.activeElement === document.body) providersHeading.value?.focus()
}

function retryCatalogRead() {
  if (providers.loading) return
  void retryProviderRead(() => providers.load(tenant.orgUUID))
}

function retryInventoryRead() {
  if (orgProviders.loading || providers.loading) return
  void retryProviderRead(refreshOrgProviderInventory)
}

// Two views of the same catalog: what you can turn on ("Catalog"), and what you
// can run yourself ("Self-Hosting"). They are separate tabs rather than one list
// because the actions differ in kind — enabling binds an API in a workspace,
// self-hosting hands you a credential and a deployment to run.
type Tab = 'catalog' | 'self-hosting'
const tab = computed<Tab>(() => route.query.tab === 'self-hosting' ? 'self-hosting' : 'catalog')

// The provider whose install details are open, and what the hub returned for it.
const activeRegistration = ref<OrgProviderRegistration | null>(null)
const inventoryScope = ref<string | null>(null)
const inventoryCurrent = computed(() => inventoryScope.value === currentTenantScope.value && orgProviders.loaded)
const orgProvidersAvailable = computed(() => !inventoryCurrent.value || orgProviders.supported)
const sectionTabs = computed<PortalTabItem[]>(() => [
  { id: 'catalog', label: 'Add-ons' },
  {
    id: 'self-hosting',
    label: 'Self-hosting',
    count: inventoryCurrent.value && orgProviders.items.length > 0 ? orgProviders.items.length : undefined,
  },
])
const requestedInstallName = computed(() => typeof route.query.install === 'string' ? route.query.install : null)
const installProvider = computed(() => {
  const name = requestedInstallName.value
  if (!name || tab.value !== 'self-hosting' || !inventoryCurrent.value) return null
  const existing = orgProviders.byName[name]
  if (existing?.deleting) return null
  if (!existing && (!providers.loaded || !providers.selfHostable.some(provider => provider.name === name))) return null
  return {
    name,
    displayName: providerDisplayName(existing ?? providers.byName(name) ?? { name }),
    resume: !!existing,
    manual: !!existing && route.query.manual === '1',
    requiredValues: providers.byName(name)?.serving?.selfHosting?.requiredValues,
  }
})
const canManageSelfHostedCredentials = computed(() => tenant.activeOrg?.role === 'admin' || tenant.activeOrg?.catalogEntryCreation === 'members')
const selfHostBusy = ref<Record<string, boolean>>({})
const instructionName = ref<string | null>(null)
const instructionError = ref<string | null>(null)
const selfHostedHeading = ref<HTMLElement | null>(null)
type SelfHostRemovalState = 'confirming' | 'requesting' | 'deleting'
const selfHostRemoval = ref<Record<string, SelfHostRemovalState>>({})
const migrationConfirming = ref<Record<string, boolean>>({})
const confirmingRemoval = ref(false)
const selfHostError = ref<string | null>(null)
const selfHostNotice = ref<string | null>(null)
let selfHostRequestGeneration = 0
const removalPollTimers = new Map<string, ReturnType<typeof setTimeout>>()
const removalOperations = new Map<string, symbol>()
const removalLabels = new Map<string, string>()
const removalPollProgress = new Map<string, { checks: number; failures: number }>()
const removalPollInFlight = new Map<string, symbol>()
let removalInventoryLoad: { scope: string; promise: Promise<boolean> } | null = null

watch(canManageSelfHostedCredentials, allowed => {
  if (!allowed) {
    selfHostRequestGeneration += 1
    activeRegistration.value = null
    instructionName.value = null
    instructionError.value = null
  }
})

const canSelfHost = computed(() => orgProviders.installTargetsEligible && orgProviders.eligibleInstallTargets.length > 0)

type ProviderPageQuery = 'tab' | 'install' | 'manage' | 'manual'
type QueryPatch = Partial<Record<ProviderPageQuery, string | null>>

function patchProviderQuery(patch: QueryPatch, replace = false) {
  const query = { ...route.query }
  let changed = false
  for (const key of ['tab', 'install', 'manage', 'manual'] as const) {
    if (!(key in patch)) continue
    const value = patch[key]
    if (value === null) {
      if (key in query) {
        delete query[key]
        changed = true
      }
    } else if (query[key] !== value) {
      query[key] = value!
      changed = true
    }
  }
  if (!changed) return
  const location = { query, hash: route.hash }
  return replace ? router.replace(location) : router.push(location)
}

function setTab(next: Tab) {
  if (next === tab.value && !requestedInstallName.value && route.query.manage === undefined) return
  patchProviderQuery({ tab: next, install: null, manage: null, manual: null })
}

function selectProviderTab(id: string): void {
  if (id === 'catalog' || id === 'self-hosting') setTab(id)
}

function validProviderName(name: string): boolean {
  return name.length <= 253 && name.split('.').every(label => /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/.test(label))
}

// Route state is deliberately limited to the Providers page's query keys.
// Provider micro-frontends own /providers/:name paths and keep their own routes.
function normalizeProviderRoute() {
  const patch: QueryPatch = {}
  const rawTab = route.query.tab
  if (rawTab !== undefined && (typeof rawTab !== 'string' || !['catalog', 'self-hosting'].includes(rawTab))) {
    patch.tab = null
    patch.install = null
    patch.manage = null
    patch.manual = null
  }
  const hasInstall = route.query.install !== undefined
  const hasManage = route.query.manage !== undefined
  const hasManual = route.query.manual !== undefined
  if (hasManage) {
    // `manage` opened the retired full-page workspace/enablement screen. Keep
    // old links on the Self-Hosting list; never fetch credentials from it.
    patch.tab = 'self-hosting'
    patch.manage = null
    patch.install = null
    patch.manual = null
  } else if (inventoryCurrent.value && !orgProviders.supported && tab.value === 'self-hosting') {
    patch.tab = 'catalog'
    patch.install = null
    patch.manage = null
    patch.manual = null
  } else if (tab.value !== 'self-hosting') {
    if (hasInstall) patch.install = null
    if (hasManual) patch.manual = null
  } else if (hasInstall) {
    const rawName = route.query.install
    const name = typeof rawName === 'string' ? rawName : null
    if (!name || !validProviderName(name)) {
      patch.install = null
      patch.manual = null
    } else if (inventoryCurrent.value) {
      const existing = orgProviders.byName[name]
      if (existing?.deleting) {
        patch.install = null
        patch.manual = null
      } else if (providers.loaded && !existing && !providers.selfHostable.some(provider => provider.name === name)) {
        patch.install = null
        patch.manual = null
      } else if (hasManual && (route.query.manual !== '1' || !existing)) {
        // A manual marker only records a choice for a provider that already
        // exists. With a fresh inventory the install route stays open in its
        // review step; the stale marker must never auto-register on mount.
        patch.manual = null
      }
    }
  } else if (hasManual) {
    patch.manual = null
  }
  if (hasManual && (!hasInstall || route.query.manual !== '1')) patch.manual = null
  if (inventoryCurrent.value && !orgProviders.supported && (tab.value === 'self-hosting' || patch.tab === 'self-hosting')) {
    patch.tab = 'catalog'
    patch.install = null
    patch.manage = null
    patch.manual = null
  }
  if (Object.keys(patch).length) patchProviderQuery(patch, true)
}

watch(
  () => [route.query.tab, route.query.install, route.query.manage, route.query.manual, inventoryScope.value, orgProviders.loaded, orgProviders.supported, orgProviders.items.map(p => `${p.name}:${p.deleting}`).join('|'), providers.loaded],
  normalizeProviderRoute,
  { immediate: true },
)

function startInstall(p: { name: string }) {
  if (orgProviders.byName[p.name]?.deleting) return
  selfHostRequestGeneration += 1
  activeRegistration.value = null
  instructionName.value = null
  instructionError.value = null
  patchProviderQuery({ tab: 'self-hosting', install: p.name, manage: null, manual: null })
}

function cancelInstall() {
  patchProviderQuery({ install: null, manual: null })
}

function resumeManualInstall() {
  patchProviderQuery({ manual: '1' }, true)
}

function resumeConsoleInstall() {
  patchProviderQuery({ manual: null }, true)
}

function clearProviderPageRouteState() {
  patchProviderQuery({ tab: null, install: null, manage: null, manual: null }, true)
}

async function loadOrgProviderInventory(reset = false) {
  const targetScope = currentTenantScope.value
  if (reset || inventoryScope.value !== targetScope) {
    inventoryScope.value = null
    if (reset) orgProviders.resetForOrganization()
  }
  await orgProviders.load()
  if (targetScope === currentTenantScope.value && (orgProviders.loaded || orgProviders.error)) inventoryScope.value = targetScope
}

async function refreshOrgProviderInventory() {
  const targetOrgUUID = tenant.orgUUID
  const targetScope = dialogScope.value
  await Promise.all([
    loadOrgProviderInventory(),
    refreshSelfHostingCatalog(targetOrgUUID, targetScope),
  ])
}

// Keep idle health current without polling hidden tabs or the installation wizard.
let inventoryPollTimer: ReturnType<typeof setTimeout> | null = null
let inventoryPollGeneration = 0
let inventoryPollingMounted = false
function canPollSelfHostingList() {
  return inventoryPollingMounted && document.visibilityState !== 'hidden' &&
    tab.value === 'self-hosting' && !requestedInstallName.value && !!tenant.orgUUID
}
function stopInventoryPolling() {
  inventoryPollGeneration += 1
  if (inventoryPollTimer) clearTimeout(inventoryPollTimer)
  inventoryPollTimer = null
}
function canPollInventory() {
  return canPollSelfHostingList() && removalOperations.size === 0
}
function scheduleInventoryPoll(generation: number) {
  if (!canPollInventory() || generation !== inventoryPollGeneration) return
  inventoryPollTimer = setTimeout(async () => {
    inventoryPollTimer = null
    if (!canPollInventory() || generation !== inventoryPollGeneration) return
    try {
      await loadOrgProviderInventory()
    } finally {
      if (generation === inventoryPollGeneration) scheduleInventoryPoll(generation)
    }
  }, 15000)
}
function restartInventoryPolling(refresh = true) {
  stopInventoryPolling()
  if (!canPollSelfHostingList()) {
    pauseSelfHostRemovalPolling()
    return
  }
  if (removalOperations.size) {
    resumeSelfHostRemovalPolling()
    return
  }
  const generation = inventoryPollGeneration
  if (refresh) {
    void loadOrgProviderInventory().finally(() => scheduleInventoryPoll(generation))
  } else scheduleInventoryPoll(generation)
}
function onInventoryVisibilityChange() {
  restartInventoryPolling()
}
watch(() => `${tab.value}:${requestedInstallName.value ?? ''}:${currentTenantScope.value}`, () => restartInventoryPolling())

async function refreshSelfHostingCatalog(targetOrgUUID: string | null, targetScope: string): Promise<void> {
  if (!targetOrgUUID || tenant.orgUUID !== targetOrgUUID || dialogScope.value !== targetScope) return
  // The org's catalog entry shadows the platform DTO. Once its workspace is
  // gone, reload the catalog so the platform recipe can become self-hostable.
  await providers.load(targetOrgUUID)
  if (tenant.orgUUID !== targetOrgUUID || dialogScope.value !== targetScope) return
}

watch(
  () => `${route.params.orgID ?? ''}/${route.params.workspaceID ?? ''}`,
  (scope, previous) => {
    if (previous !== undefined && scope !== previous) clearProviderPageRouteState()
  },
  { flush: 'sync' },
)

function providerDisplayName(p: { name: string; displayName?: string }) {
  return (p.displayName !== p.name && p.displayName) || providers.byName(p.name)?.displayName || p.name
}

async function finishInstall(name: string) {
  const targetScope = dialogScope.value
  activeRegistration.value = null
  instructionName.value = null
  instructionError.value = null
  await patchProviderQuery({ tab: 'self-hosting', install: null, manage: null, manual: null }, true)
  if (dialogScope.value !== targetScope) return
  selfHostNotice.value = `${providerDisplayName(orgProviders.items.find(provider => provider.name === name) ?? providers.byName(name) ?? { name })} is ready. Workspace access is managed in Catalog.`
  void loadOrgProviderInventory()
  void providers.load()
  await nextTick()
  if (dialogScope.value === targetScope) selfHostedHeading.value?.focus()
}

// Existing workspace connections follow their native Edges binding. An org
// installation offer cannot hide a healthy platform copy or stand in for an
// unavailable bound copy. Unbound workspaces still use the catalog offer.
type EdgesSelfHostState = 'absent' | 'unready' | 'ready'

const edgesProvider = computed(() => providers.workspaceProvider('edges'))
const edgesSelfHostState = computed<EdgesSelfHostState>(() => {
  const edges = edgesProvider.value
  if (!edges) return providers.isEnabled('edges') ? 'unready' : 'absent'
  return edges.ready && !!edges.serving?.ui ? 'ready' : 'unready'
})

function showEdgesCatalogEntry() {
  setTab('catalog')
  selectedCategory.value = null
  search.value = 'edges'
}

function bindingAction(p: ProviderDTO) {
  return providerBindingAction({
    hasAPIExport: !!p.export?.name,
    enabled: providers.isEnabled(p.name),
    disabling: providers.isDisabling(p.name),
  })
}

type WorkspaceProviderCopy = 'organization' | 'platform' | 'unknown' | 'not-enabled' | 'not-self-hosted'

function bindingProjectionIsCurrent(): boolean {
  return tenant.workspaceMode === 'workspace' && !!tenant.orgUUID && !!tenant.workspaceUUID &&
    providers.bindingsLoadState === 'ready' && !providers.bindingsStale &&
    providers.bindingsOrgUUID === tenant.orgUUID && providers.bindingsWorkspace === tenant.workspaceUUID &&
    providers.bindingsRequestOrgUUID === tenant.orgUUID && providers.bindingsRequestWorkspaceUUID === tenant.workspaceUUID
}

function currentWorkspaceBinding(p: ProviderDTO) {
  return bindingProjectionIsCurrent() ? providers.bindingsByProvider[p.name] ?? null : null
}

// Retain the confirmed copy for presentation while this same workspace is
// refreshing. Actions must continue to use currentWorkspaceBinding instead.
function displayedWorkspaceBinding(p: ProviderDTO) {
  if (bindingProjectionIsCurrent()) return currentWorkspaceBinding(p)
  const refreshingSameWorkspace = providers.bindingsLoadState === 'loading' && providers.bindingsStale &&
    tenant.workspaceMode === 'workspace' && !!tenant.orgUUID && !!tenant.workspaceUUID &&
    providers.bindingsOrgUUID === tenant.orgUUID && providers.bindingsWorkspace === tenant.workspaceUUID &&
    providers.bindingsRequestOrgUUID === tenant.orgUUID && providers.bindingsRequestWorkspaceUUID === tenant.workspaceUUID
  return refreshingSameWorkspace ? providers.bindingsByProvider[p.name] ?? null : null
}

function workspaceProviderCopy(p: ProviderDTO): WorkspaceProviderCopy {
  if (!providers.isSelfManaged(p)) return 'not-self-hosted'
  if (!providers.isEnabled(p.name)) return 'not-enabled'
  const binding = displayedWorkspaceBinding(p)
  if (!binding) return 'unknown'
  return binding.selfHosted ? 'organization' : 'platform'
}

function bindingIdentity(binding: NonNullable<ReturnType<typeof currentWorkspaceBinding>>): string {
  return `${binding.bindingName}\n${binding.exportPath}\n${binding.selfHosted}`
}

function canDisableFromThisProjection(p: ProviderDTO): boolean {
  return providers.isSelfManaged(p) && providers.isEnabled(p.name)
    ? !!currentWorkspaceBinding(p)
    : true
}

function bindingUnavailable(p: ProviderDTO, binding = currentWorkspaceBinding(p)): boolean {
  return !!binding && (binding.ready === false || !providers.workspaceProvider(p.name))
}

function canOpenProvider(p: ProviderDTO): boolean {
  if (providers.isEnabled(p.name)) {
    const bound = providers.workspaceProvider(p.name)
    return bindingProjectionIsCurrent() && !bindingUnavailable(p) && !!bound?.ready && !!bound.serving?.ui
  }
  return !!p.ready && !!p.serving?.ui && !p.export?.name
}

function providerStatusLabel(p: ProviderDTO): string {
  const binding = displayedWorkspaceBinding(p)
  if (bindingUnavailable(p, binding)) return binding?.selfHosted ? 'Unavailable · org copy' : 'Unavailable · platform copy'
  if (!(binding ? providers.workspaceProvider(p.name)?.ready : p.ready)) {
    const copy = providers.isSelfManaged(p) ? workspaceProviderCopy(p) : 'not-self-hosted'
    if (copy === 'platform') return 'Not ready · platform copy'
    if (copy === 'organization') return 'Not ready · org copy'
    return 'Not ready'
  }
  if (p.serving?.ui?.builtinRoute) return 'Built-in'
  if (providers.isDisabling(p.name)) return 'Disabling'
  if (providers.isEnabled(p.name)) {
    if (!providers.isSelfManaged(p)) return 'Enabled'
    const copy = workspaceProviderCopy(p)
    if (copy === 'platform') return 'Enabled · platform copy'
    if (copy === 'organization') return 'Enabled · org copy'
    return 'Enabled · copy unknown'
  }
  return providers.hasMissingDependencies(p) ? 'Blocked' : 'Available'
}

function providerStatusTone(p: ProviderDTO): 'warning' | 'muted' | 'success' {
  const binding = displayedWorkspaceBinding(p)
  if (bindingUnavailable(p, binding)) return 'warning'
  if (!(binding ? providers.workspaceProvider(p.name)?.ready : p.ready)) return 'warning'
  if (p.serving?.ui?.builtinRoute) return 'muted'
  if (providers.isDisabling(p.name)) return 'warning'
  if (providers.isEnabled(p.name)) {
    return providers.isSelfManaged(p) && workspaceProviderCopy(p) === 'platform'
      ? 'warning'
      : 'success'
  }
  if (providers.hasMissingDependencies(p)) return 'warning'
  return 'success'
}

function selfHostedPlatformBinding(p: ProviderDTO): boolean {
  return providers.isSelfManaged(p) && !!p.shadowsPlatform && workspaceProviderCopy(p) === 'platform'
}

async function showInstructions(name: string) {
  if (!canManageSelfHostedCredentials.value || orgProviders.byName[name]?.deleting || selfHostBusy.value[name] || activeRegistration.value?.provider.name === name) return
  const requestGeneration = ++selfHostRequestGeneration
  const targetScope = dialogScope.value
  instructionName.value = name
  instructionError.value = null
  activeRegistration.value = null
  selfHostBusy.value = { ...selfHostBusy.value, [name]: true }
  try {
    const registration = await orgProviders.instructions(name)
    if (canManageSelfHostedCredentials.value && requestGeneration === selfHostRequestGeneration && dialogScope.value === targetScope && instructionName.value === name) {
      activeRegistration.value = registration
    }
  } catch (e) {
    if (canManageSelfHostedCredentials.value && requestGeneration === selfHostRequestGeneration && dialogScope.value === targetScope && instructionName.value === name) {
      instructionError.value = e instanceof Error ? e.message : String(e)
    }
  } finally {
    if (requestGeneration === selfHostRequestGeneration) selfHostBusy.value = { ...selfHostBusy.value, [name]: false }
  }
}

function closeInstructions(name: string) {
  if (instructionName.value !== name) return
  selfHostRequestGeneration += 1
  activeRegistration.value = null
  instructionName.value = null
  instructionError.value = null
  selfHostBusy.value = { ...selfHostBusy.value, [name]: false }
}

async function removeSelfHosted(name: string) {
  if (!canManageSelfHostedCredentials.value || confirmingRemoval.value || selfHostRemoval.value[name] || orgProviders.byName[name]?.deleting) return
  const targetOrgUUID = tenant.orgUUID
  const targetScope = dialogScope.value
  const operation = Symbol(name)
  removalOperations.set(name, operation)
  removalLabels.set(name, providerDisplayName(orgProviders.items.find(provider => provider.name === name) ?? providers.byName(name) ?? { name }))
  removalPollProgress.set(name, { checks: 0, failures: 0 })
  stopInventoryPolling()
  selfHostRemoval.value = { ...selfHostRemoval.value, [name]: 'confirming' }
  selfHostError.value = null
  try {
    confirmingRemoval.value = true
    let confirmed: boolean
    try {
      confirmed = await confirmDialog({
        title: `Remove self-hosted "${name}"?`,
        message: 'Back up provider resources first. You’ll lose access to them, even after reinstalling.\nHelm releases and workloads must be uninstalled separately.',
        confirmLabel: 'Remove',
        danger: true,
      })
    } finally {
      confirmingRemoval.value = false
    }
    if (!confirmed) return
    // Confirmation is asynchronous. Do not apply a destructive action to a
    // same-named provider after the user has switched organizations or scope,
    // or after their organization policy no longer allows provider changes.
    if (!canManageSelfHostedCredentials.value || tenant.orgUUID !== targetOrgUUID || dialogScope.value !== targetScope) return
    selfHostRemoval.value = { ...selfHostRemoval.value, [name]: 'requesting' }
    selfHostNotice.value = null
    if (instructionName.value === name) closeInstructions(name)
    await orgProviders.remove(name)
    if (removalOperations.get(name) !== operation || dialogScope.value !== targetScope) return
    if (orgProviders.byName[name]) {
      selfHostRemoval.value = { ...selfHostRemoval.value, [name]: 'deleting' }
      scheduleSelfHostRemovalPoll(name, operation, targetOrgUUID, targetScope)
    } else {
      await finishSelfHostRemoval(name, operation, targetOrgUUID, targetScope)
    }
  } catch (e) {
    if (removalOperations.get(name) === operation && dialogScope.value === targetScope) {
      selfHostError.value = e instanceof Error ? e.message : String(e)
    }
  } finally {
    if (removalOperations.get(name) === operation && selfHostRemoval.value[name] !== 'deleting') {
      clearSelfHostRemoval(name, operation)
    }
  }
}

function clearSelfHostRemoval(name: string, operation: symbol): void {
  if (removalOperations.get(name) !== operation) return
  const timer = removalPollTimers.get(name)
  if (timer) clearTimeout(timer)
  removalPollTimers.delete(name)
  removalOperations.delete(name)
  removalLabels.delete(name)
  removalPollProgress.delete(name)
  const next = { ...selfHostRemoval.value }
  delete next[name]
  selfHostRemoval.value = next
  if (!removalOperations.size) restartInventoryPolling(false)
}

async function finishSelfHostRemoval(name: string, operation: symbol, targetOrgUUID: string | null, targetScope: string): Promise<void> {
  if (removalOperations.get(name) !== operation || tenant.orgUUID !== targetOrgUUID || dialogScope.value !== targetScope) return
  const label = removalLabels.get(name) ?? providerDisplayName(orgProviders.items.find(provider => provider.name === name) ?? providers.byName(name) ?? { name })
  clearSelfHostRemoval(name, operation)
  toast('ok', `${label} was removed from self-hosting.`, { scope: targetScope })
  await refreshSelfHostingCatalog(targetOrgUUID, targetScope)
}

const removalPollFastChecks = 5
const removalPollFastInterval = 2000
const removalPollSteadyInterval = 15000
function removalPollDelay(name: string): number {
  const progress = removalPollProgress.get(name) ?? { checks: 0, failures: 0 }
  if (progress.failures) return Math.min(removalPollFastInterval * 2 ** progress.failures, removalPollSteadyInterval)
  return progress.checks < removalPollFastChecks ? removalPollFastInterval : removalPollSteadyInterval
}

function loadSelfHostRemovalInventory(targetScope: string): Promise<boolean> {
  if (removalInventoryLoad?.scope === targetScope) return removalInventoryLoad.promise
  const entry: { scope: string; promise: Promise<boolean> } = {
    scope: targetScope,
    promise: Promise.resolve(false),
  }
  entry.promise = orgProviders.load()
    .then(loaded => loaded && !orgProviders.error)
    .catch(() => false)
    .finally(() => {
      if (removalInventoryLoad === entry) removalInventoryLoad = null
    })
  removalInventoryLoad = entry
  return entry.promise
}

function scheduleSelfHostRemovalPoll(name: string, operation: symbol, targetOrgUUID: string | null, targetScope: string, delay = removalPollDelay(name)): void {
  if (removalOperations.get(name) !== operation || removalPollTimers.has(name) || removalPollInFlight.has(name) || !canPollSelfHostingList()) return
  const timer = setTimeout(async () => {
    removalPollTimers.delete(name)
    if (removalOperations.get(name) !== operation || tenant.orgUUID !== targetOrgUUID || dialogScope.value !== targetScope || !canPollSelfHostingList()) return
    removalPollInFlight.set(name, operation)
    try {
      const loaded = await loadSelfHostRemovalInventory(targetScope)
      if (removalOperations.get(name) !== operation || tenant.orgUUID !== targetOrgUUID || dialogScope.value !== targetScope) return
      if (loaded && !orgProviders.error && !orgProviders.byName[name]) {
        await finishSelfHostRemoval(name, operation, targetOrgUUID, targetScope)
        return
      }
      const progress = removalPollProgress.get(name)
      if (progress) {
        if (loaded && !orgProviders.error) {
          progress.checks += 1
          progress.failures = 0
        } else {
          progress.failures += 1
        }
      }
    } finally {
      if (removalPollInFlight.get(name) === operation) removalPollInFlight.delete(name)
      const currentOperation = removalOperations.get(name)
      if (currentOperation === operation && dialogScope.value === targetScope) {
        scheduleSelfHostRemovalPoll(name, operation, targetOrgUUID, targetScope)
      } else if (currentOperation && selfHostRemoval.value[name] === 'deleting') {
        // A resumed operation may have waited behind this stale request. Once
        // the old request settles, give the current operation its own check.
        scheduleSelfHostRemovalPoll(name, currentOperation, tenant.orgUUID, dialogScope.value, 0)
      }
    }
  }, delay)
  removalPollTimers.set(name, timer)
}

function pauseSelfHostRemovalPolling(): void {
  for (const timer of removalPollTimers.values()) clearTimeout(timer)
  removalPollTimers.clear()
}

function resumeSelfHostRemovalPolling(): void {
  for (const [name, operation] of removalOperations) {
    if (selfHostRemoval.value[name] !== 'deleting') continue
    scheduleSelfHostRemovalPoll(name, operation, tenant.orgUUID, dialogScope.value, 0)
  }
}

function stopSelfHostRemovalPolling(): void {
  for (const timer of removalPollTimers.values()) clearTimeout(timer)
  removalPollTimers.clear()
  removalOperations.clear()
  removalLabels.clear()
  removalPollProgress.clear()
  removalPollInFlight.clear()
  selfHostRemoval.value = {}
}

function trackDeletingSelfHostedProviders(): void {
  if (!inventoryCurrent.value) return
  for (const provider of orgProviders.items) {
    if (!provider.deleting || removalOperations.has(provider.name)) continue
    const operation = Symbol(provider.name)
    removalOperations.set(provider.name, operation)
    removalLabels.set(provider.name, providerDisplayName(provider))
    removalPollProgress.set(provider.name, { checks: 0, failures: 0 })
    stopInventoryPolling()
    selfHostRemoval.value = { ...selfHostRemoval.value, [provider.name]: 'deleting' }
    scheduleSelfHostRemovalPoll(provider.name, operation, tenant.orgUUID, dialogScope.value)
  }
}

// Platform providers offering self-hosting that this org has not taken up yet.
const availableToSelfHost = computed(() =>
  providers.selfHostable.filter((p) => !inventoryCurrent.value || !orgProviders.isSelfHosted(p.name)),
)

// A card is a provider plus the resolved category metadata it belongs to.
// We carry the category on each card (rather than in a section header) so
// the grid can stay flat: categories become a chip inside the block and a
// filter control above it, instead of a separate section per category —
// which produced one header per provider when a category had a single entry.
interface ProviderCard extends ProviderDTO {
  categoryName: string
  categoryIcon: string | null
}

// Synthetic bucket name for providers that declare no category.
const OTHER = 'Other'

// allCards flattens providers into a single, stably-ordered list. Ordering
// matches the side-nav: registry categories first (by declared order), then
// ad-hoc categories alphabetically, then uncategorized ("Other") last; within
// a category, providers sort alphabetically by display name.
const allCards = computed<ProviderCard[]>(() => {
  const known = new Map(providers.categories.map((c) => [c.name, c]))
  const visible = providers.items.filter(
    (p) => !isDemoHidden(p, adminStore.isAdmin === true, providers.isEnabled(p.name)),
  )
  return visible
    .map((p) => ({
      ...p,
      categoryName: p.category || OTHER,
      categoryIcon: p.category ? (known.get(p.category)?.icon ?? null) : null,
    }))
    .sort((a, b) => a.displayName.localeCompare(b.displayName))
})

// categoryChips is the ordered, de-duplicated list of categories present in
// the catalog — drives the filter row.
const categoryChips = computed(() => {
  const seen = new Map<string, string | null>()
  for (const c of allCards.value) {
    if (!seen.has(c.categoryName)) seen.set(c.categoryName, c.categoryIcon)
  }
  return [...seen.entries()].map(([name, icon]) => ({ name, icon }))
})

// Active filters. selectedCategory === null means "All".
const search = ref('')
const catalogSearch = ref<HTMLInputElement | null>(null)
const selectedCategory = ref<string | null>(null)
const customProviderSetupOpen = ref(false)
const customProviderSetupHeading = ref<HTMLHeadingElement | null>(null)
const openDetails = ref<Record<string, boolean>>({})

function toggleDetails(name: string) {
  openDetails.value = { ...openDetails.value, [name]: !openDetails.value[name] }
}

function needsReview(p: ProviderDTO): boolean {
  if (!providers.isEnabled(p.name)) return false
  const cs = providers.claimState(p.name)
  return (
    providers.pendingHubAccess(p.name).length > 0
    || providers.pendingCompositions(p.name).length > 0
    || (cs?.pending?.length ?? 0) > 0
    || (cs?.rejected?.length ?? 0) > 0
  )
}

const canAdd = computed(() => canAddInWorkspace(tenant.activeOrg?.role, tenant.activeWorkspace?.role))

function cardState(p: ProviderDTO) {
  const enabled = providers.isEnabled(p.name)
  const cs = providers.claimState(p.name)
  const deletionBlocked = providers.isDisabling(p.name) && Boolean(providers.deletionBlocked(p.name))
  return addOnCardPresentation(p, {
    isEnabled: enabled,
    isDisabling: providers.isDisabling(p.name),
    deletionBlocked,
    bindingUnavailable: bindingUnavailable(p),
    needsReview: needsReview(p) || Boolean(cs?.mismatch),
    canOpen: canOpenProvider(p),
    canAdd: canAdd.value,
    byName: providers.workspaceProvider,
    isProviderEnabled: providers.isEnabled,
  })
}

function cardMenuItems(p: ProviderDTO): ActionMenuItem[] {
  const items: ActionMenuItem[] = [
    { id: 'details', label: openDetails.value[p.name] ? 'Hide details' : 'Details' },
  ]
  if (providers.isEnabled(p.name) && needsReview(p)) {
    items.push({ id: 'review', label: 'Review access' })
  }
  if (bindingAction(p) === 'disable' && !providers.isDisabling(p.name)) {
    items.push({
      id: 'remove',
      label: migrationConfirming.value[p.name] ? 'Confirming…' : 'Remove',
      tone: 'danger',
      separatorBefore: true,
      disabled: !!busy.value[p.name] || !!migrationConfirming.value[p.name] || !canDisableFromThisProjection(p),
      busy: !!busy.value[p.name] || !!migrationConfirming.value[p.name],
    })
  }
  return items
}

function onCardMenuSelect(p: ProviderDTO, actionId: string) {
  if (actionId === 'details') {
    toggleDetails(p.name)
  } else if (actionId === 'review') {
    openEnableDialog(p)
  } else if (actionId === 'remove') {
    void onDisable(p)
  }
}

function transportLabels(p: ProviderDTO): string[] {
  const out: string[] = []
  if (p.serving?.ui) out.push('UI')
  if (p.serving?.backend) out.push('Backend')
  if (p.export?.name) out.push('API')
  return out
}

const addTarget = ref<ProviderDTO | null>(null)
const addPlan = computed(() =>
  addTarget.value
    ? addOnPlanFor(addTarget.value.name, providers.workspaceProvider, providers.isEnabled)
    : { plan: [], dependencies: [], blockedReason: null },
)

function addOnUsable(name: string): boolean {
  const provider = providers.workspaceProvider(name)
  if (!provider?.ready) return false
  if (!provider.export?.name) return true
  const binding = providers.bindingsByProvider[name]
  return providers.isEnabled(name) && binding?.ready !== false && !binding?.terminating
}

const setupRunController = useProviderSetupRun({
  isDataCurrent: () => providers.loaded && bindingProjectionIsCurrent(),
  isEnabled: (name) => providers.isEnabled(name),
  isUsable: (name) => addOnUsable(name),
  workspaceProvider: (name) => providers.workspaceProvider(name),
  hasMissingDependencies: (provider) => providers.hasMissingDependencies(provider),
  enable: (provider, claims, hubAccess, compositions, review) =>
    providers.enable(provider, claims, hubAccess, compositions, review),
  onFailure: () => providers.load(),
})

function openAddDialog(p: ProviderDTO) {
  setupRunController.reset()
  addTarget.value = p
}

function closeAddDialog() {
  if (setupRunController.pending.value) return
  setupRunController.reset()
  addTarget.value = null
}

async function confirmAdd() {
  if (!addTarget.value || !canAdd.value || addPlan.value.blockedReason) return
  const remaining = addPlan.value.plan.filter((p) => !providers.isEnabled(p.name))
  const result = await setupRunController.run(remaining, {
    actionVerb: 'Adding',
    preserveSucceeded: true,
  })
  if (result.ok) {
    setupRunController.reset()
    addTarget.value = null
  }
}

async function clearCatalogFilters() {
  search.value = ''
  selectedCategory.value = null
  await nextTick()
  catalogSearch.value?.focus()
}

async function setCustomProviderSetupOpen(open: boolean) {
  customProviderSetupOpen.value = open
  if (open) {
    await nextTick()
    customProviderSetupHeading.value?.focus()
  }
}

// filteredCards applies the search query (matched against display name,
// provider name, and category) and the active category chip.
const filteredCards = computed<ProviderCard[]>(() => {
  const q = search.value.trim().toLowerCase()
  return allCards.value.filter((c) => {
    if (selectedCategory.value && c.categoryName !== selectedCategory.value) return false
    if (!q) return true
    return (
      c.displayName.toLowerCase().includes(q) ||
      c.name.toLowerCase().includes(q) ||
      c.categoryName.toLowerCase().includes(q)
    )
  })
})
const catalogEmptyMessage = computed(() => {
  if (!providers.loaded || filteredCards.value.length) return ''
  return allCards.value.length ? 'No add-ons match your filters.' : 'No add-ons available yet.'
})

// orderedCards splits visible cards into "In this workspace" (enabled and
// built-in) and "Available" (everything else), each alphabetical by displayName.
const orderedCards = computed<ProviderCard[]>(() => {
  const workspaceCards = filteredCards.value
    .filter((c) => isInWorkspace(c, providers.isEnabled(c.name)))
    .sort((a, b) => a.displayName.localeCompare(b.displayName))
  const availableCards = filteredCards.value
    .filter((c) => !isInWorkspace(c, providers.isEnabled(c.name)))
    .sort((a, b) => a.displayName.localeCompare(b.displayName))
  return [...workspaceCards, ...availableCards]
})

function sectionHeaderFor(card: ProviderCard, index: number): { title: string } | null {
  const own = isInWorkspace(card, providers.isEnabled(card.name))
  const previous = index > 0 ? orderedCards.value[index - 1] : null
  const boundary = previous === null || isInWorkspace(previous, providers.isEnabled(previous.name)) !== own
  if (!boundary) return null
  return own ? { title: 'In this workspace' } : { title: 'Available' }
}

function categoryIcon(name: string | null): unknown {
  if (!name) return fallbackCategoryIcon
  return categoryIcons[name] ?? fallbackCategoryIcon
}

// The shared flow owns consent, per-provider busy state, and stale-response
// fencing for both this page and the onboarding wizard.
const {
  busy,
  actionError,
  dialogProvider,
  dialogScope,
  openEnableDialog,
  closeEnableDialog,
  onDialogConfirm,
} = useProviderEnableFlow({
  scope: () => `${tenant.orgUUID ?? ''}/${tenant.workspaceUUID ?? ''}/${tenant.workspaceMode}`,
  enable: (p, accept, acceptHubAccess, acceptCompositions) =>
    providers.enable(p, accept, acceptHubAccess, acceptCompositions),
  dependencyError: (p) => {
    const missing = providers.missingDependencies(p)
    return missing.length > 0
      ? `${p.displayName} requires ${providers.dependencyLabels(missing).join(', ')} to be enabled first.`
      : null
  },
})

// Always refetch on mount. The store's initial load happens at app boot
// (App.vue), but new CatalogEntry installs are common while the portal is
// open — users navigate here precisely to see what's now installed, so a
// stale cached list defeats the page's purpose. The store guards against
// concurrent calls so a no-op fast-path is safe.
onMounted(() => {
  inventoryPollingMounted = true
  document.addEventListener('visibilitychange', onInventoryVisibilityChange)
  restartInventoryPolling(false)
  providers.load()
  void loadOrgProviderInventory(true)
  // Loaded up front rather than when the tab opens: the Self-Host actions must
  // never render enabled and then become disabled a moment later.
  orgProviders.loadInstallTargets()
})

watch(dialogScope, () => {
  // Install instructions are scoped to this organization and workspace.
  disableOperations.clear()
  disableErrors.value.clear()
  selfHostRequestGeneration += 1
  activeRegistration.value = null
  instructionName.value = null
  instructionError.value = null
  inventoryScope.value = null
  customProviderSetupOpen.value = false
  stopSelfHostRemovalPolling()
  clearProviderPageRouteState()
  selfHostError.value = null
  selfHostNotice.value = null
  void loadOrgProviderInventory(true)
  void orgProviders.loadInstallTargets()
})

// APIBinding deletion is asynchronous. Keep the card current until kcp has
// removed the binding, including when deletion-blocking conditions change.
let deletionPollTimer: ReturnType<typeof setTimeout> | null = null
let deletionPollGeneration = 0
function hasPendingDeletion() {
  return Object.values(providers.bindingsByProvider).some(binding => binding.terminating)
}
function stopDeletionPolling() {
  deletionPollGeneration += 1
  if (deletionPollTimer) clearTimeout(deletionPollTimer)
  deletionPollTimer = null
}
function scheduleDeletionPoll(generation: number) {
  deletionPollTimer = setTimeout(async () => {
    deletionPollTimer = null
    try {
      await providers.refreshBindings()
    } catch {
      // The store exposes refresh errors and retains the last known state.
    } finally {
      if (generation === deletionPollGeneration && hasPendingDeletion()) scheduleDeletionPoll(generation)
    }
  }, 2500)
}
watch(() => `${dialogScope.value}:${hasPendingDeletion()}`, () => {
  stopDeletionPolling()
  if (hasPendingDeletion()) scheduleDeletionPoll(deletionPollGeneration)
}, { immediate: true })
watch(
  () => `${inventoryCurrent.value}:${orgProviders.items.filter(p => p.deleting).map(p => p.name).sort().join(',')}`,
  trackDeletingSelfHostedProviders,
  { immediate: true },
)
onUnmounted(() => {
  inventoryPollingMounted = false
  stopInventoryPolling()
  document.removeEventListener('visibilitychange', onInventoryVisibilityChange)
  stopDeletionPolling()
  stopSelfHostRemovalPolling()
})

watch(tab, () => {
  customProviderSetupOpen.value = false
  selfHostRequestGeneration += 1
  activeRegistration.value = null
  instructionName.value = null
  instructionError.value = null
})

async function onDisable(p: ProviderDTO) {
  if (busy.value[p.name] || disableOperations.has(p.name)) return
  const operation = Symbol(p.name)
  const scope = dialogScope.value
  const targetOrgUUID = tenant.orgUUID
  const targetWorkspaceUUID = tenant.workspaceUUID
  const targetWorkspaceMode = tenant.workspaceMode
  const bindingBefore = currentWorkspaceBinding(p)
  const migrationConfirmRequired = selfHostedPlatformBinding(p)
  const staleShadowBinding = providers.isSelfManaged(p) && !!p.shadowsPlatform &&
    providers.isEnabled(p.name) && !bindingBefore
  const isCurrent = () => disableOperations.get(p.name) === operation &&
    dialogScope.value === scope && tenant.orgUUID === targetOrgUUID &&
    tenant.workspaceUUID === targetWorkspaceUUID && tenant.workspaceMode === targetWorkspaceMode
  const reportFailure = (message: string) => {
    disableErrors.value.set(p.name, { label: providerDisplayName(p), message })
  }

  if (staleShadowBinding) {
    reportFailure('Workspace provider details are not current. Refresh the Catalog before disabling this provider.')
    return
  }
  disableOperations.set(p.name, operation)
  try {
    if (migrationConfirmRequired) {
      migrationConfirming.value = { ...migrationConfirming.value, [p.name]: true }
      const confirmed = await confirmDialog({
        title: `Disable the platform copy of ${providerDisplayName(p)}?`,
        message: 'This deletes this workspace’s provider resources. Export them first.\nThen enable your self-hosted copy and recreate the resources. Nothing is migrated automatically.',
        confirmLabel: 'Disable platform copy',
        danger: true,
      })
      if (!confirmed || !isCurrent()) return

      const currentProvider = providers.byName(p.name)
      if (!currentProvider || !providers.isSelfManaged(currentProvider) || !currentProvider.shadowsPlatform) return
      await providers.refreshBindings()
      if (!isCurrent()) return
      const bindingAfter = currentWorkspaceBinding(currentProvider)
      if (!bindingAfter || bindingIdentity(bindingAfter) !== bindingIdentity(bindingBefore!)) {
        reportFailure('This workspace provider binding changed while confirmation was open. Review the current Catalog status before trying again.')
        return
      }
    }
    if (!isCurrent()) return
    busy.value = { ...busy.value, [p.name]: true }
    await providers.disable(p)
    if (isCurrent()) disableErrors.value.delete(p.name)
  } catch (e) {
    if (isCurrent()) {
      reportFailure(e instanceof Error ? e.message : String(e))
    }
  } finally {
    if (disableOperations.get(p.name) === operation) {
      disableOperations.delete(p.name)
      const confirming = { ...migrationConfirming.value }
      delete confirming[p.name]
      migrationConfirming.value = confirming
      const next = { ...busy.value }
      delete next[p.name]
      busy.value = next
    }
  }
}

async function dismissDisableError(name: string) {
  disableErrors.value.delete(name)
  await nextTick()
  if (document.activeElement === document.body) providersHeading.value?.focus()
}
</script>

<template>
  <AppLayout>
    <SelfHostWizard
      v-if="installProvider"
      :key="`${dialogScope}/${installProvider.name}`"
      :name="installProvider.name"
      :display-name="providerDisplayName(installProvider)"
      :resume="installProvider.resume"
      :manual="installProvider.manual"
      :required-values="installProvider.requiredValues"
      @cancel="cancelInstall"
      @manual="resumeManualInstall"
      @console="resumeConsoleInstall"
      @completed="finishInstall"
    />
    <div v-else>
      <header class="mb-6">
        <h1 ref="providersHeading" tabindex="-1" class="text-xl font-semibold text-text-primary flex items-center gap-2">
          <Puzzle class="h-5 w-5 text-accent" :stroke-width="1.75" />
          Add-ons
        </h1>
        <p class="mt-1 text-sm text-text-muted">
          What “{{ tenant.activeWorkspace?.displayName || 'this workspace' }}” can do. Adding one puts it in the sidebar and gives agents its tools.
        </p>
      </header>

      <InlineNotification v-if="providers.error" class="mb-4"
        :tone="providers.loaded ? 'warning' : 'error'" title="Could not load provider catalog"
        :message="`${providers.loaded ? 'Showing the last successful result. ' : ''}${providers.error}`"
        action-label="Retry" action-busy-label="Retrying…" :action-busy="providers.loading" @action="retryCatalogRead" />

      <InlineNotification v-if="actionError && !dialogProvider" class="mb-4" tone="error" :message="actionError" />
      <InlineNotification v-for="[name, failure] in disableErrors" :key="name" class="mb-4" tone="error"
        :title="`Could not disable ${failure.label}`" :message="failure.message" dismissible
        :announce="dialogProvider ? 'off' : 'auto'" @dismiss="dismissDisableError(name)" />

      <!-- Catalog vs Self-Hosting. Hidden entirely when the hub has no
           org-provider support, so the tab never leads to a dead surface. -->
      <Tabs
        v-if="orgProvidersAvailable"
        class="mb-5"
        :tabs="sectionTabs"
        :active="tab"
        aria-label="Provider sections"
        @select="selectProviderTab"
      />

      <div v-if="providers.loading && !providers.loaded && !providers.error" class="text-sm text-text-muted">
        Loading providers&hellip;
      </div>

      <!-- ===== Self-Hosting tab ===== -->
      <div v-else-if="tab === 'self-hosting'" class="space-y-6">
        <p v-if="!inventoryCurrent && orgProviders.loading && !orgProviders.error" role="status" class="text-sm text-text-muted">Loading self-hosted providers…</p>
        <InlineNotification v-if="inventoryScope === currentTenantScope && orgProviders.error"
          :tone="inventoryCurrent ? 'warning' : 'error'" title="Could not load self-hosted providers"
          :message="inventoryCurrent ? 'Showing the last successful result.' : 'Check your connection and try again.'"
          action-label="Retry" action-busy-label="Retrying…" :action-busy="orgProviders.loading || providers.loading" @action="retryInventoryRead" />
        <p class="text-sm text-text-muted">
          Run a provider inside your own cluster instead of using the platform's copy. railgrid
          prepares an isolated organization workspace and can install the provider through a
          connected Edge. Your workspaces enable your copy separately, like any other provider.
        </p>
        <p class="-mt-3 text-[11px] text-text-muted">
          The cluster must be connected to railgrid as an edge first. railgrid reaches a
          self-hosted provider over that cluster's outbound tunnel — there is no route
          into your network from the platform side.
        </p>

        <div
          v-if="selfHostError"
          class="rounded-lg border border-danger/30 bg-danger-subtle px-3 py-2 text-sm text-danger flex items-start gap-2"
          role="alert"
          aria-live="assertive"
        >
          <AlertCircle class="h-4 w-4 flex-shrink-0 mt-0.5" :stroke-width="1.75" />
          <span>{{ selfHostError }}</span>
        </div>
        <p v-if="selfHostNotice" class="text-sm text-success" role="status" aria-live="polite">{{ selfHostNotice }}</p>

        <!-- No cluster the hub can reach → say so, and say what to do about it.
             The Self-Host buttons below are disabled off the same condition, so
             this block is the explanation for them, not a separate warning. -->
        <div
          v-if="orgProviders.installTargetsLoaded && !canSelfHost"
          class="rounded-lg border border-warning/30 bg-warning-subtle px-3 py-2.5 text-sm text-warning flex items-start gap-2"
        >
          <AlertTriangle class="h-4 w-4 flex-shrink-0 mt-0.5" :stroke-width="1.75" />
          <div class="min-w-0">
            <p>{{ orgProviders.installTargetsReason || 'no connected cluster to install into' }}</p>
            <button
              v-if="orgProviders.installTargetsError"
              type="button"
              class="mt-1 inline-flex items-center gap-1 font-medium underline disabled:cursor-wait disabled:opacity-60"
              :disabled="orgProviders.installTargetsLoading"
              @click="orgProviders.loadInstallTargets"
            >
              <Loader2 v-if="orgProviders.installTargetsLoading" class="h-3 w-3 animate-spin" :stroke-width="2" />
              <RefreshCw v-else class="h-3 w-3" :stroke-width="2" />
              Retry check
            </button>
            <router-link
              v-else-if="edgesSelfHostState === 'ready'"
              :to="scopePath('/providers/edges')"
              class="mt-1 inline-flex items-center gap-1 text-[11px] font-medium underline"
            >
              Connect a Kubernetes cluster
              <ExternalLink class="h-3 w-3" :stroke-width="2" />
            </router-link>
            <div v-else-if="edgesSelfHostState === 'unready'" class="mt-1 text-[11px] leading-relaxed">
              <p>Edges is installed but is not ready. Open its catalog entry for status, or ask a platform administrator to repair it.</p>
              <button
                type="button"
                class="mt-1 font-medium underline"
                @click="showEdgesCatalogEntry"
              >
                View Edges in catalog
              </button>
            </div>
            <p v-else-if="edgesSelfHostState === 'absent'" class="mt-1 text-[11px] leading-relaxed">
              Edges is not installed in this catalog. Ask a platform administrator to install it before self-hosting a provider.
            </p>
          </div>
        </div>

        <!-- What this org already runs itself. -->
        <section v-if="inventoryCurrent && orgProviders.items.length">
          <h2 ref="selfHostedHeading" tabindex="-1" class="mb-2 text-xs font-semibold uppercase tracking-wider text-text-secondary">
            Self-hosted providers
          </h2>
          <ul class="space-y-2">
            <li
              v-for="p in orgProviders.items"
              :key="p.name"
              :aria-busy="!!selfHostRemoval[p.name] || p.deleting || undefined"
              class="flex flex-wrap items-center gap-3 rounded-xl border border-border-subtle bg-surface-raised/60 p-4"
            >
              <div class="flex h-9 w-9 flex-shrink-0 items-center justify-center rounded-lg border border-border-subtle bg-surface-overlay">
                <Server class="h-4 w-4 text-accent" :stroke-width="1.75" />
              </div>
              <div class="min-w-0 flex-[1_1_12rem]">
                <div class="flex flex-wrap items-center gap-2">
                  <h3 class="truncate text-sm font-semibold text-text-primary">
                    {{ providerDisplayName(p) }}
                  </h3>
                  <StatusBadge
                    :status="p.deleting || selfHostRemoval[p.name] === 'requesting' || selfHostRemoval[p.name] === 'deleting' ? 'Removing' : p.ready ? 'Ready' : p.registered ? 'Not ready' : 'Awaiting registration'"
                    :tone="p.ready && !p.deleting && selfHostRemoval[p.name] !== 'requesting' && selfHostRemoval[p.name] !== 'deleting' ? 'success' : 'warning'"
                  />
                  <StatusBadge
                    v-if="p.upgradeAvailable && !p.deleting"
                    status="Update available"
                    tone="warning"
                  />
                </div>
                <p class="mt-0.5 truncate font-mono text-[10px] text-text-muted">
                  {{ p.name }}
                </p>
                <p class="mt-1 flex flex-wrap gap-x-3 gap-y-1 text-[10px] text-text-muted">
                  <span>
                    Hosting Edge: <strong class="font-medium text-text-secondary">{{ p.hostingEdge?.name || 'Unavailable' }}</strong>
                    <template v-if="p.hostingEdge"> · Workspace: {{ p.hostingEdge.workspaceDisplayName || p.hostingEdge.workspace }}</template>
                  </span>
                  <span>
                    Version: {{ p.installedVersion || p.version || 'Not reported' }}<span
                      v-if="p.upgradeAvailable && p.availableVersion"
                    > · published {{ p.availableVersion }}</span>
                  </span>
                  <span>Health: {{ p.deleting ? 'Removing' : p.ready ? 'Ready' : p.registered ? 'Not ready' : 'Awaiting registration' }}</span>
                </p>
                <!-- The gap between "workspace exists" and "chart installed" is
                     where a half-finished install sits; say so explicitly. -->
                <p v-if="p.deleting || selfHostRemoval[p.name] === 'requesting' || selfHostRemoval[p.name] === 'deleting'" class="mt-1 text-[11px] text-text-muted" role="status">
                  Removing the organization workspace and API registration. The Helm release in your cluster is not removed.
                </p>
                <p v-else-if="selfHostRemoval[p.name] === 'confirming'" class="mt-1 text-[11px] text-text-muted" role="status">
                  Waiting for removal confirmation.
                </p>
                <p v-else-if="!p.registered" class="mt-1 text-[11px] text-text-muted">
                  The workspace is ready but the provider has not registered itself yet.
                  Continue installation to check progress and readiness.
                </p>
                <p v-else-if="!p.ready" class="mt-1 text-[11px] text-text-muted">
                  The provider registered, but is not ready. Resume to check its status and installation.
                </p>
                <p v-else-if="p.upgradeAvailable && canManageSelfHostedCredentials && !p.deleting" class="mt-1 text-[11px] text-text-muted">
                  A newer chart is available.
                </p>
                <p v-else-if="p.upgradeAvailable && !p.deleting" class="mt-1 text-[11px] text-text-muted">
                  A newer chart is available.
                </p>
              </div>
              <div class="ml-auto flex flex-shrink-0 items-center gap-2">
                <button
                  v-if="!p.ready && !p.deleting"
                  type="button"
                  class="k-btn k-btn--ghost px-2.5 py-1 text-[11px] text-text-muted transition-colors hover:text-accent disabled:opacity-60"
                  :disabled="!!selfHostBusy[p.name] || !!selfHostRemoval[p.name]"
                  @click="startInstall(p)"
                >
                  <RefreshCw class="h-3 w-3" :stroke-width="2" />
                  Continue installation
                </button>
                <button
                  v-if="canManageSelfHostedCredentials"
                  type="button"
                  class="k-btn k-btn--danger px-2.5 py-1 text-[11px] disabled:opacity-60"
                  :disabled="confirmingRemoval || !!selfHostBusy[p.name] || !!selfHostRemoval[p.name] || !!p.deleting"
                  @click="removeSelfHosted(p.name)"
                >
                  <Loader2 v-if="selfHostRemoval[p.name] || p.deleting" class="h-3 w-3 animate-spin" :stroke-width="2" />
                  <Trash2 v-else class="h-3 w-3" :stroke-width="2" />
                  {{ selfHostRemoval[p.name] === 'confirming' ? 'Confirming…' : selfHostRemoval[p.name] || p.deleting ? 'Removing…' : 'Remove' }}
                </button>
              </div>
              <div
                v-if="instructionName === p.name"
                :id="`self-hosted-instructions-${p.name}`"
                class="mt-4 w-full basis-full border-t border-border-subtle pt-4"
              >
                <div class="mb-3 flex items-start justify-between gap-3">
                  <div>
                    <h4 class="text-sm font-semibold text-text-primary">
                      {{ activeRegistration?.provider.name === p.name && activeRegistration.provider.upgradeAvailable ? 'Manual upgrade instructions' : 'Manual commands and credentials' }}
                    </h4>
                    <p class="mt-1 text-[11px] text-text-muted">
                      Run these commands on this provider’s hosting cluster.
                    </p>
                  </div>
                  <button type="button" class="k-btn k-btn--ghost p-1" aria-label="Close installation details" @click="closeInstructions(p.name)">
                    <X class="h-4 w-4" :stroke-width="2" aria-hidden="true" />
                  </button>
                </div>
                <p v-if="selfHostBusy[p.name]" role="status" class="text-sm text-text-muted">Loading installation details…</p>
                <div v-else-if="instructionError" class="text-sm text-danger" role="alert">
                  {{ instructionError }}
                  <button type="button" class="k-btn k-btn--ghost ml-2" @click="showInstructions(p.name)">Retry</button>
                </div>
                <SelfHostInstructions v-else-if="activeRegistration?.provider.name === p.name" :registration="activeRegistration" />
              </div>
            </li>
          </ul>
        </section>

        <!-- What could be self-hosted but isn't yet. -->
        <section>
          <h2 class="mb-2 text-xs font-semibold uppercase tracking-wider text-text-secondary">
            Available to self-host
          </h2>
          <div
            v-if="availableToSelfHost.length === 0"
            class="rounded-lg border border-border-subtle bg-surface-raised/60 p-6 text-center text-sm text-text-muted"
          >
            {{
              inventoryCurrent && orgProviders.items.length
                ? 'You are already self-hosting every provider that offers it.'
                : 'No provider in this catalog publishes a self-hosting recipe yet.'
            }}
          </div>
          <ul v-else class="grid grid-cols-[repeat(auto-fill,minmax(240px,320px))] justify-start gap-3">
            <li
              v-for="p in availableToSelfHost"
              :key="p.name"
              class="rounded-xl border border-border-subtle bg-surface-raised/60 p-4 transition-colors hover:border-accent/30"
            >
              <div class="flex items-start gap-3">
                <div class="flex h-10 w-10 flex-shrink-0 items-center justify-center rounded-lg border border-border-subtle bg-surface-overlay">
                  <img v-if="p.iconURL" :src="p.iconURL" alt="" class="h-6 w-6" @error="(e) => ((e.target as HTMLImageElement).style.display = 'none')" />
                  <Puzzle v-else class="h-5 w-5 text-text-muted" :stroke-width="1.75" />
                </div>
                <div class="min-w-0 flex-1">
                  <h3 class="truncate text-sm font-semibold text-text-primary">{{ p.displayName }}</h3>
                  <p class="mt-0.5 truncate font-mono text-[10px] text-text-muted">
                    {{ p.name }}<span v-if="p.version"> · {{ p.version }}</span>
                  </p>
                </div>
              </div>
              <p v-if="p.description" class="mt-3 line-clamp-3 text-[11px] leading-relaxed text-text-muted">
                {{ p.description }}
              </p>
              <div class="mt-4 flex items-center gap-2">
                <button
                  type="button"
                  class="k-btn k-btn--primary px-2.5 py-1 text-[11px] disabled:cursor-not-allowed disabled:opacity-50"
                  :disabled="!!selfHostBusy[p.name] || !canSelfHost"
                  :title="canSelfHost ? undefined : (orgProviders.installTargetsReason ?? 'no connected cluster to install into')"
                  @click="startInstall(p)"
                >
                  <Loader2 v-if="selfHostBusy[p.name]" class="h-3 w-3 animate-spin" :stroke-width="2" />
                  <Server v-else class="h-3 w-3" :stroke-width="2" />
                  Self-host
                </button>
                <a
                  v-if="p.serving?.selfHosting?.docsURL"
                  :href="p.serving?.selfHosting?.docsURL"
                  target="_blank"
                  rel="noreferrer noopener"
                  class="inline-flex items-center gap-1 text-[11px] text-text-muted hover:text-accent"
                >
                  Docs
                  <ExternalLink class="h-3 w-3" :stroke-width="2" />
                </a>
              </div>
            </li>
          </ul>
        </section>
      </div>

      <!-- ===== Catalog tab ===== -->
      <div v-else>
        <!-- Search + category filter. The grid stays flat (one card per
             provider); categories are a filter here and a chip on each card
             rather than a per-category section header. -->
        <div class="mb-4 flex flex-wrap items-center gap-3">
          <div class="relative w-full sm:w-80 sm:max-w-full">
            <Search class="pointer-events-none absolute left-2.5 top-1/2 h-4 w-4 -translate-y-1/2 text-text-muted" :stroke-width="1.75" />
            <label for="provider-catalog-search" class="sr-only">Search add-ons</label>
            <input
              id="provider-catalog-search"
              ref="catalogSearch"
              v-model="search"
              type="search"
              aria-label="Search add-ons"
              placeholder="Search add-ons"
              class="catalog-search-input k-input w-full bg-surface-raised/60 py-1.5 pr-3 text-sm"
            />
          </div>
          <div class="flex flex-wrap items-center gap-1.5" role="group" aria-label="Filter providers by category">
            <button
              type="button"
              class="k-btn k-btn--ghost rounded-sm px-2.5 py-1 text-[11px] font-medium transition-colors"
              :aria-pressed="selectedCategory === null"
              :class="
                selectedCategory === null
                  ? 'border-accent/40 bg-accent/10 text-accent'
                  : 'border-border-subtle text-text-muted hover:border-accent/30'
              "
              @click="selectedCategory = null"
            >
              All
            </button>
            <button
              v-for="chip in categoryChips"
              :key="chip.name"
              type="button"
              class="k-btn k-btn--ghost inline-flex items-center gap-1 rounded-sm px-2.5 py-1 text-[11px] font-medium transition-colors"
              :aria-pressed="selectedCategory === chip.name"
              :class="
                selectedCategory === chip.name
                  ? 'border-accent/40 bg-accent/10 text-accent'
                  : 'border-border-subtle text-text-muted hover:border-accent/30'
              "
              @click="selectedCategory = selectedCategory === chip.name ? null : chip.name"
            >
              <component :is="categoryIcon(chip.icon)" class="h-3 w-3" :stroke-width="2" />
              {{ chip.name }}
            </button>
          </div>
          <button
            v-if="orgProvidersAvailable"
            type="button"
            class="text-sm text-accent underline-offset-2 hover:underline focus-visible:underline pointer-coarse:min-h-11"
            :aria-expanded="customProviderSetupOpen"
            aria-controls="custom-provider-setup"
            @click="setCustomProviderSetupOpen(!customProviderSetupOpen)"
          >
            Adding a custom provider?
          </button>
        </div>

        <section
          v-if="orgProvidersAvailable"
          v-show="customProviderSetupOpen"
          id="custom-provider-setup"
          aria-labelledby="custom-provider-setup-heading"
          class="mb-4 rounded-lg border border-border-subtle bg-surface-raised/60 p-4"
        >
          <h2
            id="custom-provider-setup-heading"
            ref="customProviderSetupHeading"
            tabindex="-1"
            class="text-sm font-semibold text-text-primary"
          >
            Add a custom Railgrid provider
          </h2>
          <p class="mt-1 max-w-prose text-sm text-text-secondary">
            Register with the Hub API and deploy with Helm on a connected Kubernetes Edge.
            Once it’s ready, enable it in each workspace that needs it.
          </p>
          <a
            href="https://github.com/railgrid/railgrid/blob/main/docs/byo-providers.md#manual-installation"
            target="_blank"
            rel="noopener noreferrer"
            class="mt-3 inline-flex items-center gap-1 text-sm text-accent underline-offset-2 hover:underline focus-visible:underline pointer-coarse:min-h-11"
          >
            View setup guide
            <ExternalLink class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
          </a>
        </section>

        <div
          :class="catalogEmptyMessage
            ? 'rounded-lg border border-border-subtle bg-surface-raised/60 p-6 text-center text-sm text-text-muted'
            : 'sr-only'"
        >
          <p role="status">{{ catalogEmptyMessage }}</p>
          <button
            v-if="catalogEmptyMessage && allCards.length"
            type="button"
            class="k-btn k-btn--ghost mt-2"
            @click="clearCatalogFilters"
          >
            Clear filters
          </button>
          <button
            v-else-if="catalogEmptyMessage && orgProvidersAvailable"
            type="button"
            class="mt-2 text-accent underline underline-offset-2 pointer-coarse:min-h-11"
            :aria-expanded="customProviderSetupOpen"
            aria-controls="custom-provider-setup"
            @click="setCustomProviderSetupOpen(true)"
          >
            Learn how to add a custom provider
          </button>
          <p v-else-if="catalogEmptyMessage" class="mt-2 text-xs">
            See <code>docs/providers.md</code> and <code>providers/quickstart/</code> for an example.
          </p>
        </div>

        <ul v-if="orderedCards.length" class="grid grid-cols-[repeat(auto-fill,minmax(240px,320px))] justify-start gap-3">
          <template v-for="(p, i) in orderedCards" :key="p.name">
          <!-- Full-width section divider inside the same grid, so the cards
               below it keep their column alignment. -->
          <li v-if="sectionHeaderFor(p, i)" class="col-span-full mt-2 first:mt-0">
            <h2 class="text-xs font-semibold uppercase tracking-wider text-text-secondary">
              {{ sectionHeaderFor(p, i)!.title }}
            </h2>
          </li>
          <li
            class="k-card flex min-w-0 flex-col p-4 [overflow-wrap:anywhere] transition-colors hover:border-accent/30"
          >
          <div class="flex items-start gap-3">
            <div class="flex h-10 w-10 flex-shrink-0 items-center justify-center rounded-md border border-border-subtle bg-surface-overlay">
              <img v-if="p.iconURL" :src="p.iconURL" alt="" class="h-6 w-6" @error="(e) => ((e.target as HTMLImageElement).style.display = 'none')" />
              <Puzzle v-else class="h-5 w-5 text-text-muted" :stroke-width="1.75" />
            </div>
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <h2 class="truncate text-sm font-semibold text-text-primary">{{ p.displayName }}</h2>
                <StatusBadge v-if="cardState(p).badge" :status="cardState(p).badge!" tone="muted" />
              </div>
            </div>
          </div>

          <p v-if="p.description" class="mt-3 line-clamp-3 text-[11px] leading-relaxed text-text-muted">
            {{ p.description }}
          </p>

          <p
            v-if="cardState(p).stateLine"
            class="mt-2.5 text-[11px] font-medium"
            :class="cardState(p).stateTone === 'warning' ? 'text-warning' : 'text-text-secondary'"
          >
            {{ cardState(p).stateLine }}
          </p>

          <div class="mt-auto flex items-center gap-2 pt-4">
            <router-link
              v-if="cardState(p).primaryAction === 'open' && !cardState(p).primaryDisabled"
              :to="scopePath(p.serving?.ui?.builtinRoute ? `/${p.serving.ui.builtinRoute}` : `/providers/${p.name}`)"
              class="k-btn k-btn--ghost inline-flex items-center gap-1 px-2.5 py-1 text-[11px] font-medium text-accent transition-colors hover:bg-accent-subtle"
            >
              Open
              <ExternalLink class="h-3 w-3" :stroke-width="2" />
            </router-link>
            <button
              v-else-if="cardState(p).primaryAction === 'open'"
              type="button"
              class="k-btn k-btn--ghost px-2.5 py-1 text-[11px] font-medium disabled:cursor-not-allowed disabled:opacity-60"
              disabled
            >
              Open
            </button>
            <button
              v-else-if="cardState(p).primaryAction === 'review'"
              type="button"
              class="k-btn k-btn--primary px-2.5 py-1 text-[11px]"
              @click="openEnableDialog(p)"
            >
              Review
            </button>
            <button
              v-else-if="cardState(p).primaryAction === 'add'"
              type="button"
              class="k-btn k-btn--primary px-2.5 py-1 text-[11px] disabled:cursor-not-allowed disabled:opacity-60"
              :disabled="cardState(p).primaryDisabled || !!busy[p.name]"
              @click="openAddDialog(p)"
            >
              Add
            </button>
            <button
              v-else-if="cardState(p).primaryAction === 'request'"
              type="button"
              class="k-btn k-btn--ghost px-2.5 py-1 text-[11px] disabled:cursor-not-allowed disabled:opacity-60"
              :disabled="cardState(p).primaryDisabled"
              @click="openAddDialog(p)"
            >
              Request
            </button>

            <div class="ml-auto">
              <ActionMenu
                :label="`${p.displayName} details and actions`"
                :items="cardMenuItems(p)"
                @select="(id) => onCardMenuSelect(p, id)"
              />
            </div>
          </div>

          <div
            v-if="openDetails[p.name]"
            class="k-resource-technical mt-3 space-y-2 border-t border-border-subtle pt-3 text-[11px]"
          >
            <dl class="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-[10px]">
              <dt class="text-text-muted">ID</dt>
              <dd class="font-mono text-text-secondary">{{ p.name }}</dd>
              <template v-if="p.version">
                <dt class="text-text-muted">Version</dt>
                <dd class="font-mono text-text-secondary">{{ p.version }}</dd>
              </template>
              <dt class="text-text-muted">Category</dt>
              <dd class="text-text-secondary">{{ p.categoryName }}</dd>
              <dt class="text-text-muted">Hosting</dt>
              <dd class="text-text-secondary">
                {{ providers.isSelfManaged(p) ? 'Organization (Self-hosted)' : 'Platform' }}
                <span
                  v-if="providers.isSelfManaged(p) && p.shadowsPlatform"
                  title="Your organization’s entry shadows the platform entry, but existing workspace bindings may still use either copy."
                > · Overrides platform provider</span>
              </dd>
              <template v-if="transportLabels(p).length">
                <dt class="text-text-muted">Transport</dt>
                <dd class="text-text-secondary">{{ transportLabels(p).join(', ') }}</dd>
              </template>
              <dt class="text-text-muted">Status</dt>
              <dd :class="providerStatusTone(p) === 'warning' ? 'text-warning' : 'text-text-secondary'">
                {{ providerStatusLabel(p) }}<span v-if="p.readinessMessage"> — {{ p.readinessMessage }}</span>
              </dd>
            </dl>

            <div
              v-if="providers.isDisabling(p.name) && providers.deletionBlocked(p.name)"
              class="rounded-md border border-warning/30 bg-warning-subtle p-2.5"
            >
              <div class="flex items-center gap-1.5 text-[10px] font-semibold text-warning">
                <AlertTriangle class="h-3 w-3 flex-shrink-0" :stroke-width="2" />
                Disable is stuck
              </div>
              <p class="mt-1 text-[10px] leading-relaxed text-warning">
                {{ providers.deletionBlocked(p.name) }}
              </p>
              <p class="mt-1.5 text-[10px] leading-relaxed text-text-muted">
                Some of this provider's resources are still waiting to be cleaned
                up. If this doesn't resolve on its own, delete the resources listed
                above (or remove their finalizers) to let the disable finish.
              </p>
            </div>

            <p v-if="bindingUnavailable(p)" class="text-xs text-warning" role="alert">
              {{ currentWorkspaceBinding(p)?.unavailable || 'This workspace’s provider binding is unavailable. Remove it before adding another copy.' }}
            </p>

            <div
              v-if="providers.isEnabled(p.name) && providers.pendingHubAccess(p.name).length"
              class="rounded-md border border-border-subtle bg-surface-overlay/40 p-2.5"
            >
              <p class="text-[10px] leading-relaxed text-text-muted">
                Asks for access it doesn't have here yet:
                {{ providers.pendingHubAccess(p.name).map((h) => `${h.capability} (${h.scope})`).join(', ') }}.
              </p>
              <button
                type="button"
                class="k-btn k-btn--ghost mt-1 px-1.5 py-0.5 text-[10px] text-accent"
                @click="openEnableDialog(p)"
              >
                Review access
              </button>
            </div>

            <div
              v-if="providers.isEnabled(p.name) && providers.claimState(p.name)"
              class="rounded-md border border-border-subtle bg-surface-overlay/40 p-2.5"
            >
              <p
                v-if="providers.claimState(p.name)?.pending?.length || providers.claimState(p.name)?.rejected?.length"
                class="text-[10px] leading-relaxed text-text-muted"
              >
                Permissions not in force here:
                {{
                  [...(providers.claimState(p.name)?.pending ?? []), ...(providers.claimState(p.name)?.rejected ?? [])]
                    .map((c) => (c.group ? `${c.group}/${c.resource}` : c.resource))
                    .join(', ')
                }}.
              </p>
              <p v-if="providers.claimState(p.name)?.mismatch" class="text-[10px] leading-relaxed text-text-muted">
                The provider narrowed what it asks for since it was enabled here. Remove and re-add to apply the new scope.
              </p>
              <button
                v-if="providers.claimState(p.name)?.pending?.length || providers.claimState(p.name)?.rejected?.length"
                type="button"
                class="k-btn k-btn--ghost mt-1 px-1.5 py-0.5 text-[10px] text-accent"
                @click="openEnableDialog(p)"
              >
                Review access
              </button>
            </div>

            <div
              v-if="providers.isEnabled(p.name) && providers.pendingCompositions(p.name).length"
              class="rounded-md border border-border-subtle bg-surface-overlay/40 p-2.5"
            >
              <p class="text-[10px] leading-relaxed text-text-muted">
                Waiting to manage resources here:
                {{ providers.pendingCompositions(p.name).map((c) => `${c.group}/${c.resource}`).join(', ') }}.
                Until a workspace or organization admin accepts, it cannot create them.
              </p>
              <button
                type="button"
                class="k-btn k-btn--ghost mt-1 px-1.5 py-0.5 text-[10px] text-accent"
                @click="openEnableDialog(p)"
              >
                Review access
              </button>
            </div>

            <div v-if="bindingAction(p) === 'disable' && !providers.isDisabling(p.name)" class="pt-1">
              <button
                type="button"
                class="k-btn k-btn--danger px-2.5 py-1 text-[11px] disabled:cursor-not-allowed disabled:opacity-60"
                :disabled="!!busy[p.name] || !!migrationConfirming[p.name] || !canDisableFromThisProjection(p)"
                :title="canDisableFromThisProjection(p) ? undefined : 'Waiting for current workspace binding details.'"
                @click="onDisable(p)"
              >
                <Loader2 v-if="busy[p.name] || migrationConfirming[p.name]" class="h-3 w-3 animate-spin" :stroke-width="2" />
                <X v-else class="h-3 w-3" :stroke-width="2" />
                {{ migrationConfirming[p.name] ? 'Confirming…' : 'Remove' }}
              </button>
            </div>
          </div>
          </li>
          </template>
        </ul>
      </div>
    </div>

    <AddOnDialog
      :target="addTarget"
      :plan="addPlan.plan"
      :workspace-name="tenant.activeWorkspace?.displayName || 'this workspace'"
      :can-add="canAdd"
      :blocked-reason="addPlan.blockedReason"
      :pending="setupRunController.pending.value"
      :progress="setupRunController.progress.value"
      :error="setupRunController.error.value || null"
      :succeeded-names="setupRunController.succeededNames.value"
      :failed-name="setupRunController.failedName.value"
      :org-role="tenant.activeOrg?.role"
      :workspace-role="tenant.activeWorkspace?.role"
      @cancel="closeAddDialog"
      @confirm="confirmAdd"
    />

    <ProviderEnableDialog
      :provider="dialogProvider"
      :org-role="tenant.activeOrg?.role"
      :workspace-role="tenant.activeWorkspace?.role"
      :busy="dialogProvider ? !!busy[dialogProvider.name] : false"
      :error="dialogProvider ? actionError : null"
      @cancel="closeEnableDialog"
      @confirm="onDialogConfirm"
    />
  </AppLayout>
</template>

<style scoped>
/* Keep room for the icon when PortalKit injects its unlayered input styles. */
.catalog-search-input {
  padding-left: 2rem;
}
</style>
