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
  The add-ons a team workspace may use: the platform's and the published
  add-ons of its organization, each with whether this workspace has bound it. A workspace
  admin binds and unbinds; anyone who may create workspaces here may start an
  add-on of their own.
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { storeToRefs } from 'pinia'
import { useRoute, useRouter } from 'vue-router'
import { Blocks, Check, ListFilter, Loader2, Lock, Plus, Search, X } from 'lucide-vue-next'
import { authFetch } from '@/auth/session'
import AddonLogo from '@/components/AddonLogo.vue'
import AddonDetailView from '@/components/addons/AddonDetailView.vue'
import AddonsEnabledView from '@/components/addons/AddonsEnabledView.vue'
import AddonsFeaturedHero from '@/components/addons/AddonsFeaturedHero.vue'
import CreateAddonDialog from '@/components/CreateAddonDialog.vue'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { ADDON_CATEGORIES, addonTint, buildAddonMenuItems, categoryForAddon, groupAddonsByCategory } from '@/lib/addonsCatalog'
import { addonBindingsURL, bindAddonRequest, type AddonRow } from '@/lib/extensionsApi'
import { groupTools, jsonRPC, mcpEndpointPath, parseJSONRPC, type MCPTool } from '@/lib/mcpApi'
import { statusMessage } from '@/lib/tenancyApi'
import { confirmDialog } from '@/portalkit/confirm'
import ActionMenu from '@/portalkit/ActionMenu.vue'
import ResourcePage from '@/portalkit/ResourcePage.vue'
import StatusBadge from '@/portalkit/StatusBadge.vue'
import { toast } from '@/portalkit/toast'
import { useAddonsStore } from '@/stores/addons'
import { useTenantStore } from '@/stores/tenant'

const props = defineProps<{ orgUUID: string; workspaceUUID: string }>()
const tenant = useTenantStore()
const route = useRoute()
const router = useRouter()
const { scopePath } = useScopedNavigation()

// The list is the store's: the navigation shows a bound add-on's pages.
const store = useAddonsStore()
const { addons, loading, loaded, error } = storeToRefs(store)
// busy is the add-on being bound or unbound; mutationID fences across workspace switches.
const busy = ref('')
let mutationID = 0
const creating = ref(false)

const canBind = computed(() => tenant.activeWorkspace?.role === 'admin')
// Starting an add-on follows who may create workspaces in the organization.
const canCreate = computed(() => tenant.activeOrg?.role === 'admin' ||
  (tenant.activeOrg?.workspaceCreation === 'members' && tenant.activeWorkspace?.role === 'admin'))

const clusterName = computed(() => tenant.activeWorkspace?.clusterName ?? '')

type CatalogTab = 'catalog' | 'enabled'
const tab = computed<CatalogTab>(() => route.query.tab === 'enabled' ? 'enabled' : 'catalog')

const boundAddons = computed(() => addons.value.filter((addon) => addon.bound))
const sectionTabs = computed<readonly { id: CatalogTab; label: string; count?: number }[]>(() => [
  { id: 'catalog', label: 'Catalog' },
  { id: 'enabled', label: 'Enabled', count: boundAddons.value.length },
])

const detailName = computed(() => {
  const raw = route.query.detail
  return typeof raw === 'string' && /^[a-z0-9-]{1,63}$/.test(raw) ? raw : ''
})
const selectedAddon = computed<AddonRow | null>(() =>
  detailName.value ? addons.value.find((addon) => addon.name === detailName.value) ?? null : null,
)
const detailInitialTab = ref('overview')

function selectTab(next: string) {
  if (next !== 'catalog' && next !== 'enabled') return
  filtersOpen.value = false
  const query = { ...route.query }
  delete query.detail
  if (next === 'catalog') delete query.tab
  else query.tab = 'enabled'
  void router.push({ query })
}

function onTabKeydown(event: KeyboardEvent) {
  let nextTab: CatalogTab | null = null
  if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
    nextTab = tab.value === 'catalog' ? 'enabled' : 'catalog'
  } else if (event.key === 'Home') {
    nextTab = 'catalog'
  } else if (event.key === 'End') {
    nextTab = 'enabled'
  }
  if (!nextTab) return
  event.preventDefault()
  selectTab(nextTab)
  const list = (event.currentTarget as HTMLElement | null)?.parentElement
  void nextTick(() => {
    list?.querySelector<HTMLButtonElement>(`[data-addon-tab="${nextTab}"]`)?.focus()
  })
}

function openDetail(name: string, subTab = 'overview') {
  filtersOpen.value = false
  detailInitialTab.value = subTab
  void router.push({ query: { ...route.query, detail: name } })
}

function closeDetail() {
  const query = { ...route.query }
  delete query.detail
  void router.push({ query })
}

const backToAddonsHref = computed(() =>
  scopePath(tab.value === 'enabled' ? '/addons?tab=enabled' : '/addons'),
)

function addonOpenPath(addon: AddonRow): string {
  return scopePath(`/addons/${encodeURIComponent(addon.name)}`)
}

function catalogAddonMenuItems(addon: AddonRow) {
  return buildAddonMenuItems(addon, {
    canBind: canBind.value,
    busy: busy.value,
    unbindBlockedReason: unbindBlockedReason(addon),
  })
}

function onCatalogAddonMenuSelect(addon: AddonRow, actionId: string): void {
  if (actionId === 'open') {
    void router.push(addonOpenPath(addon))
    return
  }
  if (actionId === 'details') {
    openDetail(addon.name)
    return
  }
  if (actionId === 'docs' && addon.docsURL) {
    window.open(addon.docsURL, '_blank', 'noopener,noreferrer')
    return
  }
  if (actionId === 'disable') {
    void unbind(addon)
  }
}

// Catalog search & filter menu state
const search = ref('')
const catalogSearch = ref<HTMLInputElement | null>(null)
const filtersOpen = ref(false)
const filterContainer = ref<HTMLElement | null>(null)
const filterTrigger = ref<HTMLButtonElement | null>(null)
const filterMenuRef = ref<HTMLElement | null>(null)
const selectedCategory = ref<string>('all')
const selectedStatus = ref<'all' | 'enabled' | 'available'>('all')

const hasActivePopoverFilters = computed(() =>
  selectedCategory.value !== 'all' || selectedStatus.value !== 'all',
)

const hasActiveCatalogFilters = computed(() =>
  search.value.trim().length > 0 || hasActivePopoverFilters.value,
)

const availableCategories = computed(() => {
  const present = new Set(addons.value.map((addon) => categoryForAddon(addon).id))
  return ADDON_CATEGORIES.filter((cat) => present.has(cat.id))
})

watch(availableCategories, (cats) => {
  if (selectedCategory.value !== 'all' && !cats.some((cat) => cat.id === selectedCategory.value)) {
    selectedCategory.value = 'all'
  }
})

const selectedCategoryMeta = computed(() =>
  availableCategories.value.find((cat) => cat.id === selectedCategory.value) ?? null,
)

function filterMenuItems(): HTMLButtonElement[] {
  return filterMenuRef.value
    ? [...filterMenuRef.value.querySelectorAll<HTMLButtonElement>('[role="menuitemcheckbox"], [role="menuitem"]')]
    : []
}

function onFilterTriggerKeydown(event: KeyboardEvent) {
  if (event.key !== 'ArrowDown') return
  event.preventDefault()
  filtersOpen.value = true
  void nextTick(() => filterMenuItems()[0]?.focus())
}

function onFilterMenuKeydown(event: KeyboardEvent) {
  const items = filterMenuItems()
  if (!items.length) return
  const currentIdx = items.indexOf(document.activeElement as HTMLButtonElement)
  if (event.key === 'ArrowDown') {
    event.preventDefault()
    const nextIdx = currentIdx < 0 ? 0 : (currentIdx + 1) % items.length
    items[nextIdx]?.focus()
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    const prevIdx = currentIdx <= 0 ? items.length - 1 : currentIdx - 1
    items[prevIdx]?.focus()
  } else if (event.key === 'Home') {
    event.preventDefault()
    items[0]?.focus()
  } else if (event.key === 'End') {
    event.preventDefault()
    items[items.length - 1]?.focus()
  } else if (event.key === 'Tab') {
    filtersOpen.value = false
    filterTrigger.value?.focus()
  }
}

function closeFilterMenu() {
  const active = typeof document === 'undefined' ? null : document.activeElement
  const restoreFocus = Boolean(active && filterMenuRef.value?.contains(active))
  filtersOpen.value = false
  if (restoreFocus) filterTrigger.value?.focus()
}

function toggleCategoryFilter(id: string) {
  selectedCategory.value = selectedCategory.value === id ? 'all' : id
  closeFilterMenu()
}

function toggleStatusFilter(status: 'enabled' | 'available') {
  selectedStatus.value = selectedStatus.value === status ? 'all' : status
  closeFilterMenu()
}

function resetPopoverFilters() {
  selectedCategory.value = 'all'
  selectedStatus.value = 'all'
  closeFilterMenu()
}

async function clearCatalogFilters() {
  search.value = ''
  selectedCategory.value = 'all'
  selectedStatus.value = 'all'
  filtersOpen.value = false
  await nextTick()
  catalogSearch.value?.focus()
}

function closeFilterFromOutsidePointer(event: PointerEvent) {
  if (!filtersOpen.value) return
  const target = event.target as Node | null
  if (target && filterContainer.value?.contains(target)) return
  filtersOpen.value = false
}

function closeFilterOnEscape(event: KeyboardEvent) {
  if (!filtersOpen.value || event.key !== 'Escape') return
  event.preventDefault()
  filtersOpen.value = false
  filterTrigger.value?.focus()
}

onMounted(() => {
  document.addEventListener('pointerdown', closeFilterFromOutsidePointer, true)
  document.addEventListener('keydown', closeFilterOnEscape)
})

onBeforeUnmount(() => {
  document.removeEventListener('pointerdown', closeFilterFromOutsidePointer, true)
  document.removeEventListener('keydown', closeFilterOnEscape)
})

const filteredAddons = computed(() => {
  const q = search.value.trim().toLowerCase()
  return addons.value.filter((addon) => {
    if (selectedCategory.value !== 'all' && categoryForAddon(addon).id !== selectedCategory.value) return false
    if (selectedStatus.value === 'enabled' && !addon.bound) return false
    if (selectedStatus.value === 'available' && addon.bound) return false
    if (!q) return true
    return (
      addon.displayName.toLowerCase().includes(q) ||
      addon.name.toLowerCase().includes(q) ||
      addon.description.toLowerCase().includes(q) ||
      addon.exportName.toLowerCase().includes(q)
    )
  })
})

const catalogShelves = computed(() => groupAddonsByCategory(filteredAddons.value))

// Dependency guards
const missingRequiresByName = computed<Record<string, string[]>>(() => {
  const byName = new Map(addons.value.map(addon => [addon.name, addon]))
  const result: Record<string, string[]> = {}
  for (const addon of addons.value) {
    result[addon.name] = addon.requires
      .filter(name => !byName.get(name)?.bound)
      .map(name => byName.get(name)?.displayName || name)
  }
  return result
})

const boundDependentsByName = computed<Record<string, string[]>>(() => {
  const result: Record<string, string[]> = {}
  for (const addon of addons.value) {
    if (!addon.bound) continue
    for (const req of addon.requires) {
      ;(result[req] ??= []).push(addon.displayName)
    }
  }
  return result
})

function bindBlockedReason(addon: AddonRow): string | undefined {
  const missing = missingRequiresByName.value[addon.name]
  return missing?.length ? `Bind ${missing.join(', ')} first` : undefined
}

function unbindBlockedReason(addon: AddonRow): string | undefined {
  const deps = boundDependentsByName.value[addon.name]
  return deps?.length ? `Unbind ${deps.join(', ')} first` : undefined
}

// Live workspace MCP tool inventory (used by Enabled view & Add-on detail view)
const toolsByAddon = ref<Map<string, MCPTool[]>>(new Map())
const toolsLoading = ref(false)
const toolsError = ref('')
let toolsRequestID = 0

function toolsScopeKey(): string {
  return `${props.orgUUID}:${props.workspaceUUID}:${clusterName.value}`
}

async function loadToolsInventory(): Promise<void> {
  if (!clusterName.value || boundAddons.value.length === 0) {
    toolsRequestID += 1
    toolsByAddon.value = new Map()
    toolsLoading.value = false
    toolsError.value = ''
    return
  }
  const requestID = ++toolsRequestID
  const scope = toolsScopeKey()
  toolsLoading.value = true
  toolsError.value = ''
  try {
    const response = await authFetch(mcpEndpointPath(clusterName.value), jsonRPC('tools/list', {}))
    if (requestID !== toolsRequestID || scope !== toolsScopeKey()) return
    if (!response.ok) {
      toolsError.value = (await statusMessage(response)) || `HTTP ${response.status}`
      return
    }
    const listed = parseJSONRPC<{ tools?: MCPTool[] }>(await response.text())
    if (requestID !== toolsRequestID || scope !== toolsScopeKey()) return
    const next = new Map<string, MCPTool[]>()
    for (const group of groupTools(listed.tools ?? [])) {
      next.set(group.addon, group.tools)
    }
    toolsByAddon.value = next
  } catch (e) {
    if (requestID === toolsRequestID && scope === toolsScopeKey()) {
      toolsError.value = e instanceof Error ? e.message : String(e)
    }
  } finally {
    if (requestID === toolsRequestID && scope === toolsScopeKey()) {
      toolsLoading.value = false
    }
  }
}

function load() {
  return store.load(props.orgUUID, props.workspaceUUID)
}

async function bind(addon: AddonRow) {
  if (busy.value) return
  const { orgUUID, workspaceUUID } = props
  const opID = ++mutationID
  busy.value = addon.name
  try {
    const response = await authFetch(addonBindingsURL(orgUUID, workspaceUUID), bindAddonRequest(addon.name))
    const sameScope = props.orgUUID === orgUUID && props.workspaceUUID === workspaceUUID
    if (!sameScope || opID !== mutationID) return
    if (!response.ok) {
      toast('error', (await statusMessage(response)) || `Could not bind ${addon.displayName} (HTTP ${response.status}).`)
      return
    }
    toast('ok', `${addon.displayName} is enabled in this workspace.`)
    const prevBoundKey = boundAddons.value.map((a) => a.name).join(',')
    await load()
    if (
      props.orgUUID === orgUUID &&
      props.workspaceUUID === workspaceUUID &&
      opID === mutationID &&
      boundAddons.value.map((a) => a.name).join(',') === prevBoundKey
    ) {
      void loadToolsInventory()
    }
  } catch (e) {
    if (props.orgUUID === orgUUID && props.workspaceUUID === workspaceUUID && opID === mutationID) {
      toast('error', e instanceof Error ? e.message : `Could not bind ${addon.displayName}.`)
    }
  } finally {
    if (opID === mutationID) busy.value = ''
  }
}

async function unbind(addon: AddonRow) {
  if (busy.value) return
  const { orgUUID, workspaceUUID } = props
  const confirmed = await confirmDialog({
    title: `Disable ${addon.displayName}?`,
    message: `Its API leaves this workspace, and everything this workspace created with it is deleted.`,
    confirmLabel: 'Disable',
    danger: true,
    irreversibleMessage: 'This cannot be undone.',
  })
  if (!confirmed || busy.value || props.orgUUID !== orgUUID || props.workspaceUUID !== workspaceUUID) return
  const opID = ++mutationID
  busy.value = addon.name
  try {
    const response = await authFetch(addonBindingsURL(orgUUID, workspaceUUID, addon.name), { method: 'DELETE' })
    const sameScope = props.orgUUID === orgUUID && props.workspaceUUID === workspaceUUID
    if (!sameScope || opID !== mutationID) return
    if (!response.ok) {
      toast('error', (await statusMessage(response)) || `Could not disable ${addon.displayName} (HTTP ${response.status}).`)
      return
    }
    toast('ok', `${addon.displayName} is no longer enabled in this workspace.`)
    const prevBoundKey = boundAddons.value.map((a) => a.name).join(',')
    await load()
    if (
      props.orgUUID === orgUUID &&
      props.workspaceUUID === workspaceUUID &&
      opID === mutationID &&
      boundAddons.value.map((a) => a.name).join(',') === prevBoundKey
    ) {
      void loadToolsInventory()
    }
  } catch (e) {
    if (props.orgUUID === orgUUID && props.workspaceUUID === workspaceUUID && opID === mutationID) {
      toast('error', e instanceof Error ? e.message : `Could not disable ${addon.displayName}.`)
    }
  } finally {
    if (opID === mutationID) busy.value = ''
  }
}

watch(() => [props.orgUUID, props.workspaceUUID], () => {
  mutationID += 1
  busy.value = ''
  search.value = ''
  selectedCategory.value = 'all'
  selectedStatus.value = 'all'
  filtersOpen.value = false
  void load()
}, { immediate: true })
watch(toolsScopeKey, () => {
  toolsRequestID += 1
  toolsLoading.value = false
  toolsByAddon.value = new Map()
  toolsError.value = ''
})
watch(
  () => `${toolsScopeKey()}|${boundAddons.value.map((a) => a.name).join(',')}`,
  () => void loadToolsInventory(),
  { immediate: true },
)
</script>

<template>
  <ResourcePage
    title="Add-ons"
    :show-header="!selectedAddon"
    :loaded="loaded"
    :loading="loading"
    :error="error || null"
    :stale="loaded && !!error"
    retryable
    @retry="load"
  >
    <template #header>
      <div class="flex w-full flex-wrap items-center justify-between gap-4">
        <h1 class="k-resource-page__title addons-page-title font-semibold tracking-tight text-text-primary" tabindex="-1">
          Add-ons
        </h1>
        <div
          class="inline-flex items-center rounded-md border border-border-subtle bg-surface-raised p-1"
          role="tablist"
          aria-label="Add-on views"
        >
          <button
            v-for="item in sectionTabs"
            :key="item.id"
            type="button"
            role="tab"
            :data-addon-tab="item.id"
            :aria-selected="tab === item.id"
            :tabindex="tab === item.id ? 0 : -1"
            class="inline-flex items-center gap-1.5 rounded-sm border px-3 py-1.5 text-xs font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
            :class="tab === item.id
              ? 'border-border-default bg-surface-overlay text-text-primary'
              : 'border-transparent text-text-muted hover:text-text-primary'"
            @click="selectTab(item.id)"
            @keydown="onTabKeydown"
          >
            <span>{{ item.label }}</span>
            <span
              v-if="item.count !== undefined"
              class="inline-flex h-5 min-w-5 items-center justify-center rounded-lg px-1.5 font-sans text-[11px] font-medium leading-none tabular-nums"
              :class="tab === item.id ? 'bg-accent-subtle text-accent' : (item.count > 0 ? 'bg-surface-overlay text-text-secondary' : 'bg-surface-overlay text-text-muted')"
            >
              {{ item.count }}
            </span>
          </button>
        </div>
      </div>
    </template>

    <AddonDetailView
      v-if="selectedAddon"
      :addon="selectedAddon"
      :all-addons="addons"
      :back-href="backToAddonsHref"
      :open-path="addonOpenPath(selectedAddon)"
      :can-bind="canBind"
      :busy="busy === selectedAddon.name"
      :bind-blocked-reason="bindBlockedReason(selectedAddon)"
      :unbind-blocked-reason="unbindBlockedReason(selectedAddon)"
      :bound-dependents="boundDependentsByName[selectedAddon.name] ?? []"
      :tools="toolsByAddon.get(selectedAddon.name) ?? []"
      :tools-loading="toolsLoading"
      :tools-error="toolsError"
      :initial-tab="detailInitialTab"
      @back="closeDetail"
      @bind="bind"
      @unbind="unbind"
      @select-addon="(name) => openDetail(name)"
      @retry-tools="loadToolsInventory"
    />

    <AddonsEnabledView
      v-else-if="tab === 'enabled'"
      :bound-addons="boundAddons"
      :org-u-u-i-d="orgUUID"
      :workspace-u-u-i-d="workspaceUUID"
      :cluster-name="clusterName"
      :can-bind="canBind"
      :can-create="canCreate"
      :busy="busy"
      :unbind-blocked-reason="unbindBlockedReason"
      :open-path="addonOpenPath"
      :tools-by-addon="toolsByAddon"
      :tools-loading="toolsLoading"
      :tools-error="toolsError"
      @open-detail="openDetail"
      @unbind="unbind"
      @browse-catalog="selectTab('catalog')"
      @create-addon="creating = true"
      @retry-tools="loadToolsInventory"
    />

    <div v-else>
      <div v-if="addons.length === 0" class="rounded-lg border border-dashed border-border-default px-4 py-10 text-center">
        <Blocks class="mx-auto h-6 w-6 text-text-muted" :stroke-width="1.5" aria-hidden="true" />
        <h2 class="mt-3 text-[13px] font-semibold text-text-primary">No add-ons yet</h2>
        <p class="mx-auto mt-1 max-w-sm text-[12px] text-text-secondary">
          Add-ons published in this organization appear here for its workspaces to bind.
        </p>
      </div>

      <template v-else>
        <!-- Full-width search + right-side filter menu -->
        <div class="mb-6 space-y-2.5">
          <div class="flex items-center gap-2">
            <div class="relative min-w-0 flex-1">
              <Search
                class="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-text-muted"
                :stroke-width="1.75"
                aria-hidden="true"
              />
              <label for="addon-catalog-search" class="sr-only">Search add-ons</label>
              <input
                id="addon-catalog-search"
                ref="catalogSearch"
                v-model="search"
                type="search"
                aria-label="Search add-ons"
                placeholder="Search add-ons…"
                class="addon-catalog-search k-input w-full bg-surface-raised py-2 pr-9 text-sm"
              />
              <button
                v-if="search"
                type="button"
                aria-label="Clear search"
                class="absolute right-2.5 top-1/2 -translate-y-1/2 rounded-sm p-1 text-text-muted hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
                @click="search = ''; catalogSearch?.focus()"
              >
                <X class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
              </button>
            </div>

            <div ref="filterContainer" class="relative flex-shrink-0">
              <button
                ref="filterTrigger"
                type="button"
                class="k-btn h-10 w-10 justify-center border p-0 transition-colors"
                :class="filtersOpen || hasActivePopoverFilters
                  ? 'border-accent bg-accent-subtle text-accent'
                  : 'border-border-default bg-surface-raised text-text-secondary hover:bg-surface-hover hover:text-text-primary'"
                aria-haspopup="menu"
                :aria-controls="filtersOpen ? 'addon-catalog-filter-menu' : undefined"
                :aria-expanded="filtersOpen"
                aria-label="Filter add-ons"
                @click="filtersOpen = !filtersOpen"
                @keydown="onFilterTriggerKeydown"
              >
                <ListFilter class="h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
              </button>

              <div
                v-if="filtersOpen"
                id="addon-catalog-filter-menu"
                ref="filterMenuRef"
                role="menu"
                aria-label="Filter add-ons"
                class="k-menu absolute right-0 top-[calc(100%+6px)] w-60 border-border-default p-1.5"
                @keydown="onFilterMenuKeydown"
              >
                <div class="px-2.5 pb-1 pt-1 text-[11px] font-medium text-text-muted">Category</div>
                <button
                  v-for="cat in availableCategories"
                  :key="cat.id"
                  type="button"
                  role="menuitemcheckbox"
                  :aria-checked="selectedCategory === cat.id"
                  class="k-menu-item justify-between px-2.5 py-2 text-[13px] font-medium text-text-primary"
                  :class="{ 'is-selected': selectedCategory === cat.id }"
                  @click="toggleCategoryFilter(cat.id)"
                >
                  <span class="truncate">{{ cat.name }}</span>
                  <Check
                    v-if="selectedCategory === cat.id"
                    class="h-3.5 w-3.5 shrink-0"
                    :stroke-width="2"
                    aria-hidden="true"
                  />
                </button>

                <div class="k-menu-sep" role="separator" aria-hidden="true" />
                <div class="px-2.5 pb-1 pt-1 text-[11px] font-medium text-text-muted">Status</div>
                <button
                  v-for="opt in [
                    { id: 'enabled', label: 'Enabled' },
                    { id: 'available', label: 'Available' },
                  ] as const"
                  :key="opt.id"
                  type="button"
                  role="menuitemcheckbox"
                  :aria-checked="selectedStatus === opt.id"
                  class="k-menu-item justify-between px-2.5 py-2 text-[13px] font-medium text-text-primary"
                  :class="{ 'is-selected': selectedStatus === opt.id }"
                  @click="toggleStatusFilter(opt.id)"
                >
                  <span>{{ opt.label }}</span>
                  <Check
                    v-if="selectedStatus === opt.id"
                    class="h-3.5 w-3.5 shrink-0"
                    :stroke-width="2"
                    aria-hidden="true"
                  />
                </button>

                <template v-if="hasActivePopoverFilters">
                  <div class="k-menu-sep" role="separator" aria-hidden="true" />
                  <button
                    type="button"
                    role="menuitem"
                    class="k-menu-item px-2.5 py-1.5 text-xs font-medium text-text-muted hover:text-text-primary"
                    @click="resetPopoverFilters"
                  >
                    Clear filters
                  </button>
                </template>
              </div>
            </div>
          </div>

          <div v-if="hasActivePopoverFilters" class="flex flex-wrap items-center gap-1.5">
            <button
              v-if="selectedCategoryMeta"
              type="button"
              class="inline-flex items-center gap-1.5 rounded-md border border-accent/30 bg-accent-subtle px-2.5 py-1 text-xs font-medium text-accent transition-colors hover:border-accent"
              :aria-label="`Remove category filter ${selectedCategoryMeta.name}`"
              @click="selectedCategory = 'all'"
            >
              <span>{{ selectedCategoryMeta.name }}</span>
              <X class="h-3 w-3" :stroke-width="2" aria-hidden="true" />
            </button>
            <button
              v-if="selectedStatus !== 'all'"
              type="button"
              class="inline-flex items-center gap-1.5 rounded-md border border-accent/30 bg-accent-subtle px-2.5 py-1 text-xs font-medium text-accent transition-colors hover:border-accent"
              :aria-label="`Remove status filter ${selectedStatus}`"
              @click="selectedStatus = 'all'"
            >
              <span>{{ selectedStatus === 'enabled' ? 'Enabled' : 'Available' }}</span>
              <X class="h-3 w-3" :stroke-width="2" aria-hidden="true" />
            </button>
            <button
              type="button"
              class="px-1.5 py-1 text-xs font-medium text-text-muted hover:text-text-primary"
              @click="resetPopoverFilters"
            >
              Clear
            </button>
          </div>
        </div>

        <!-- Featured showcase hero -->
        <AddonsFeaturedHero
          v-if="!hasActiveCatalogFilters"
          :addons="addons"
          :can-bind="canBind"
          :busy="busy"
          :bind-blocked-reason="bindBlockedReason"
          :open-path="addonOpenPath"
          @bind="bind"
          @details="(addon) => openDetail(addon.name)"
        />

        <!-- Empty filtered state -->
        <div
          v-if="!catalogShelves.length"
          class="rounded-lg border border-border-subtle bg-surface-raised p-6 text-center text-sm text-text-muted"
        >
          <p role="status">No add-ons match your filters.</p>
          <button type="button" class="k-btn k-btn--ghost mt-2" @click="clearCatalogFilters">
            Clear filters
          </button>
        </div>

        <!-- Category shelves (2-column borderless rows matching Screenshot 1) -->
        <div v-else class="space-y-8">
          <section v-for="shelf in catalogShelves" :key="shelf.id">
            <div class="mb-3 px-1">
              <h2 class="text-base font-semibold text-text-primary">{{ shelf.name }}</h2>
              <p class="mt-0.5 text-xs text-text-secondary">{{ shelf.description }}</p>
            </div>

            <ul class="grid grid-cols-1 gap-x-8 gap-y-1 md:grid-cols-2">
              <li
                v-for="addon in shelf.items"
                :key="addon.name"
                class="group flex min-w-0 items-center gap-2 rounded-lg px-3 py-3 transition-colors hover:bg-surface-hover"
              >
                <button
                  type="button"
                  class="flex min-w-0 flex-1 cursor-pointer items-center gap-3.5 rounded-md text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
                  @click="openDetail(addon.name)"
                >
                  <AddonLogo :logo="addon.logo" size="row" :tint="addonTint(addon)" :active="addon.bound" />

                  <span class="block min-w-0 flex-1">
                    <span class="flex flex-wrap items-center gap-2">
                      <span class="truncate text-sm font-semibold text-text-primary">{{ addon.displayName }}</span>
                      <StatusBadge v-if="addon.bound" status="Enabled" tone="success" />
                    </span>
                    <span class="mt-0.5 block truncate text-xs text-text-secondary">
                      {{ addon.description || addon.exportName || addon.name }}
                    </span>
                    <span
                      v-if="!addon.bound && missingRequiresByName[addon.name]?.length"
                      class="mt-0.5 block truncate text-xs text-warning"
                    >
                      {{ bindBlockedReason(addon) }}
                    </span>
                  </span>
                </button>

                <div class="flex flex-shrink-0 items-center">
                  <ActionMenu
                    v-if="addon.bound"
                    orientation="vertical"
                    quiet
                    :label="`Actions for ${addon.displayName}`"
                    :items="catalogAddonMenuItems(addon)"
                    @select="onCatalogAddonMenuSelect(addon, $event)"
                  />

                  <template v-else-if="canBind">
                    <button
                      v-if="(missingRequiresByName[addon.name]?.length ?? 0) > 0"
                      type="button"
                      class="k-btn k-btn--ghost h-8 w-8 justify-center border-transparent p-0 text-warning opacity-80 disabled:cursor-not-allowed"
                      disabled
                      :title="bindBlockedReason(addon)"
                      :aria-label="bindBlockedReason(addon)"
                    >
                      <Lock class="h-4 w-4" :stroke-width="2" aria-hidden="true" />
                    </button>

                    <button
                      v-else
                      type="button"
                      class="k-btn k-btn--ghost h-8 w-8 justify-center border-transparent p-0 text-text-muted hover:bg-accent-subtle hover:text-accent disabled:cursor-not-allowed disabled:opacity-50"
                      :disabled="!!busy"
                      :title="`Enable ${addon.displayName}`"
                      :aria-label="`Enable ${addon.displayName}`"
                      :aria-busy="busy === addon.name || undefined"
                      @click="bind(addon)"
                    >
                      <Loader2 v-if="busy === addon.name" class="h-4 w-4 animate-spin" aria-hidden="true" />
                      <Plus v-else class="h-4 w-4" :stroke-width="2" aria-hidden="true" />
                    </button>
                  </template>
                </div>
              </li>
            </ul>
          </section>
        </div>
      </template>
    </div>

    <CreateAddonDialog v-if="creating" @close="creating = false" />
  </ResourcePage>
</template>

<style scoped>
.k-resource-page__title.addons-page-title {
  font-size: 1.25rem;
  line-height: 1.75rem;
}

.addon-catalog-search.k-input {
  height: 2.5rem;
  padding-left: 2.25rem;
  background: var(--color-surface-raised);
}

.addon-catalog-search::-webkit-search-cancel-button {
  -webkit-appearance: none;
  appearance: none;
}
</style>
