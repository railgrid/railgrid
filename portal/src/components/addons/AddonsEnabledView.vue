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
<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { ChevronDown, KeyRound, Plug, Plus, Search, Wrench, X } from 'lucide-vue-next'
import { authFetch } from '@/auth/session'
import AddonLogo from '@/components/AddonLogo.vue'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { addonTint, buildAddonMenuItems } from '@/lib/addonsCatalog'
import type { AddonRow } from '@/lib/extensionsApi'
import { mcpEndpointURL, tokenRow, tokensURL, type MCPTool, type TokenObject, type TokenRow } from '@/lib/mcpApi'
import { statusMessage } from '@/lib/tenancyApi'
import ActionMenu, { type ActionMenuItem } from '@/portalkit/ActionMenu.vue'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import StatusBadge from '@/portalkit/StatusBadge.vue'
import { toast } from '@/portalkit/toast'
import { useClipboardFeedback } from '@/portalkit/useClipboardFeedback'

const props = defineProps<{
  boundAddons: readonly AddonRow[]
  orgUUID: string
  workspaceUUID: string
  clusterName: string
  canBind: boolean
  canCreate: boolean
  busy: string
  unbindBlockedReason: (addon: AddonRow) => string | undefined
  openPath: (addon: AddonRow) => string
  toolsByAddon: ReadonlyMap<string, MCPTool[]>
  toolsLoading: boolean
  toolsError: string
}>()

const emit = defineEmits<{
  openDetail: [name: string, tab?: string]
  unbind: [addon: AddonRow]
  browseCatalog: []
  createAddon: []
  retryTools: []
}>()

const router = useRouter()
const { scopePath } = useScopedNavigation()

const searchQuery = ref('')
const searchInput = ref<HTMLInputElement | null>(null)

const sectionsExpanded = ref({
  addons: true,
  tools: false,
  mcp: false,
})

// Workspace MCP tokens read (fenced by request generation & tenant scope)
const tokens = ref<TokenRow[]>([])
const tokensLoaded = ref(false)
const tokensLoading = ref(false)
const tokensError = ref('')
let tokensRequestID = 0

function tenantIdentity(): string {
  return `${props.orgUUID}:${props.workspaceUUID}:${props.clusterName}`
}

async function loadTokens(): Promise<void> {
  if (!props.orgUUID || !props.workspaceUUID) {
    tokensRequestID += 1
    tokens.value = []
    tokensLoaded.value = false
    tokensLoading.value = false
    tokensError.value = ''
    return
  }
  const requestID = ++tokensRequestID
  const identity = tenantIdentity()
  tokensLoading.value = true
  tokensError.value = ''
  try {
    const response = await authFetch(tokensURL(props.orgUUID, props.workspaceUUID))
    if (requestID !== tokensRequestID || identity !== tenantIdentity()) return
    if (!response.ok) {
      tokensError.value = (await statusMessage(response)) || `Could not load MCP tokens (HTTP ${response.status}).`
      return
    }
    const body = (await response.json()) as { items?: TokenObject[] }
    if (requestID !== tokensRequestID || identity !== tenantIdentity()) return
    tokens.value = (body.items ?? []).map(tokenRow).sort((a, b) => a.name.localeCompare(b.name))
    tokensLoaded.value = true
  } catch (e) {
    if (requestID === tokensRequestID && identity === tenantIdentity()) {
      tokensError.value = e instanceof Error ? e.message : 'Could not load MCP tokens.'
    }
  } finally {
    if (requestID === tokensRequestID && identity === tenantIdentity()) {
      tokensLoading.value = false
    }
  }
}

onMounted(loadTokens)
watch(tenantIdentity, () => {
  tokensRequestID += 1
  tokensLoading.value = false
  tokens.value = []
  tokensLoaded.value = false
  tokensError.value = ''
  savedSectionsBeforeSearch.value = null
  sectionsExpanded.value = { addons: true, tools: false, mcp: false }
  searchQuery.value = ''
  void loadTokens()
})

const endpointURL = computed(() =>
  typeof window !== 'undefined' && props.clusterName
    ? mcpEndpointURL(window.location.origin, props.clusterName)
    : '',
)

const { copy: copyValue } = useClipboardFeedback(tenantIdentity)

async function copyEndpoint(): Promise<void> {
  if (!endpointURL.value) return
  const ok = await copyValue(endpointURL.value, 'mcp-endpoint', 'Could not copy MCP endpoint.')
  if (ok) toast('ok', 'Copied workspace MCP endpoint.')
}

const searchActive = computed(() => searchQuery.value.trim().length > 0)
const normalizedQuery = computed(() => searchQuery.value.trim().toLowerCase())
const savedSectionsBeforeSearch = ref<{ addons: boolean; tools: boolean; mcp: boolean } | null>(null)

watch(searchActive, (active) => {
  if (active) {
    savedSectionsBeforeSearch.value = { ...sectionsExpanded.value }
    sectionsExpanded.value = { addons: true, tools: true, mcp: true }
  } else if (savedSectionsBeforeSearch.value) {
    sectionsExpanded.value = { ...savedSectionsBeforeSearch.value }
    savedSectionsBeforeSearch.value = null
  }
})

const filteredAddons = computed(() => {
  const q = normalizedQuery.value
  if (!q) return props.boundAddons
  return props.boundAddons.filter((addon) =>
    addon.displayName.toLowerCase().includes(q) ||
    addon.name.toLowerCase().includes(q) ||
    addon.description.toLowerCase().includes(q) ||
    addon.exportName.toLowerCase().includes(q),
  )
})

const allActiveTools = computed(() => {
  const byName = new Map(props.boundAddons.map((addon) => [addon.name, addon]))
  const list: { addonName: string; addonDisplayName: string; hasAddon: boolean; tool: MCPTool }[] = []
  for (const [addonName, tools] of props.toolsByAddon.entries()) {
    const addon = byName.get(addonName)
    const addonDisplayName = addon?.displayName ?? (addonName || 'Workspace')
    for (const tool of tools) {
      list.push({ addonName, addonDisplayName, hasAddon: !!addon, tool })
    }
  }
  return list.sort((a, b) => a.tool.name.localeCompare(b.tool.name))
})

const filteredTools = computed(() => {
  const q = normalizedQuery.value
  if (!q) return allActiveTools.value
  return allActiveTools.value.filter((entry) =>
    entry.tool.name.toLowerCase().includes(q) ||
    (entry.tool.title ?? '').toLowerCase().includes(q) ||
    (entry.tool.description ?? '').toLowerCase().includes(q) ||
    entry.addonDisplayName.toLowerCase().includes(q),
  )
})

const filteredTokens = computed(() => {
  const q = normalizedQuery.value
  if (!q) return tokens.value
  return tokens.value.filter((t) =>
    t.name.toLowerCase().includes(q) ||
    t.description.toLowerCase().includes(q) ||
    t.identity.toLowerCase().includes(q),
  )
})

const endpointMatchesSearch = computed(() => {
  const q = normalizedQuery.value
  if (!q) return true
  return (
    'workspace mcp endpoint'.includes(q) ||
    'mcp'.includes(q) ||
    endpointURL.value.toLowerCase().includes(q)
  )
})

const mcpAccessCount = computed(() => (endpointMatchesSearch.value && props.clusterName ? 1 : 0) + filteredTokens.value.length)

const isAddonsOpen = computed(() => sectionsExpanded.value.addons)
const isToolsOpen = computed(() => sectionsExpanded.value.tools)
const isMcpOpen = computed(() => sectionsExpanded.value.mcp)

function toggleSection(key: keyof typeof sectionsExpanded.value): void {
  sectionsExpanded.value[key] = !sectionsExpanded.value[key]
}

function clearSearch(): void {
  searchQuery.value = ''
  searchInput.value?.focus()
}

function addonMenuItems(addon: AddonRow): ActionMenuItem[] {
  return buildAddonMenuItems(addon, {
    canBind: props.canBind,
    busy: props.busy,
    unbindBlockedReason: props.unbindBlockedReason(addon),
  })
}

function onAddonMenuSelect(addon: AddonRow, actionId: string): void {
  if (actionId === 'open') {
    void router.push(props.openPath(addon))
    return
  }
  if (actionId === 'details') {
    emit('openDetail', addon.name)
    return
  }
  if (actionId === 'docs' && addon.docsURL) {
    window.open(addon.docsURL, '_blank', 'noopener,noreferrer')
    return
  }
  if (actionId === 'disable') {
    emit('unbind', addon)
  }
}

const mcpEndpointMenuItems: ActionMenuItem[] = [
  { id: 'open', label: 'Open MCP Access' },
  { id: 'copy', label: 'Copy endpoint' },
]

function onMcpEndpointMenuSelect(actionId: string): void {
  if (actionId === 'open') {
    void router.push(scopePath('/mcp'))
    return
  }
  if (actionId === 'copy') {
    void copyEndpoint()
  }
}
</script>

<template>
  <div class="space-y-6">
    <!-- Full-width search bar -->
    <div class="relative">
      <Search
        class="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-text-muted"
        :stroke-width="1.75"
        aria-hidden="true"
      />
      <label for="enabled-inventory-search" class="sr-only">
        Search enabled add-ons, tools, and MCP access
      </label>
      <input
        id="enabled-inventory-search"
        ref="searchInput"
        v-model="searchQuery"
        type="search"
        placeholder="Search enabled add-ons, tools, MCP access…"
        class="enabled-search-input k-input w-full bg-surface-raised py-2 pr-9 text-sm"
      />
      <button
        v-if="searchQuery"
        type="button"
        aria-label="Clear search"
        class="absolute right-2.5 top-1/2 -translate-y-1/2 rounded-sm p-1 text-text-muted hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
        @click="clearSearch"
      >
        <X class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
      </button>
    </div>

    <!-- Section 1: Add-ons (expanded by default) -->
    <section>
      <div class="mb-2 flex items-center justify-between gap-3">
        <button
          type="button"
          class="inline-flex items-center gap-2.5 py-1 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          :aria-expanded="isAddonsOpen"
          @click="toggleSection('addons')"
        >
          <span class="text-base font-semibold text-text-primary">Add-ons</span>
          <span
            class="inline-flex h-5 min-w-5 items-center justify-center rounded-lg bg-surface-overlay px-1.5 font-sans text-[11px] font-medium leading-none tabular-nums"
            :class="filteredAddons.length > 0 ? 'text-text-secondary' : 'text-text-muted'"
          >
            {{ filteredAddons.length }}
          </span>
          <ChevronDown
            class="h-4 w-4 text-text-muted transition-transform"
            :class="{ '-rotate-90': !isAddonsOpen }"
            :stroke-width="2"
            aria-hidden="true"
          />
        </button>

        <button
          v-if="canCreate"
          type="button"
          class="k-btn k-btn--ghost inline-flex items-center gap-1.5 border-transparent px-2.5 py-1 text-xs text-text-secondary hover:text-text-primary"
          @click="emit('createAddon')"
        >
          <Plus class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
          <span>Create</span>
        </button>
      </div>

      <div v-if="isAddonsOpen">
        <div
          v-if="!filteredAddons.length"
          class="rounded-lg border border-border-subtle bg-surface-raised p-6 text-center"
        >
          <p class="text-sm text-text-secondary">
            {{ searchActive ? 'No enabled add-ons match your search.' : 'No add-ons are enabled in this workspace yet.' }}
          </p>
          <button
            v-if="searchActive"
            type="button"
            class="k-btn k-btn--ghost mt-3 border border-border-default"
            @click="clearSearch"
          >
            Clear search
          </button>
          <button
            v-else
            type="button"
            class="k-btn k-btn--primary mt-3"
            @click="emit('browseCatalog')"
          >
            Browse Catalog
          </button>
        </div>

        <div v-else class="grid grid-cols-1 gap-x-8 gap-y-1 md:grid-cols-2">
          <div
            v-for="addon in filteredAddons"
            :key="addon.name"
            role="button"
            tabindex="0"
            class="group flex cursor-pointer items-center gap-3.5 rounded-lg px-3 py-3 transition-colors hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
            @click="emit('openDetail', addon.name)"
            @keydown.enter.self="emit('openDetail', addon.name)"
            @keydown.space.self.prevent="emit('openDetail', addon.name)"
          >
            <AddonLogo :logo="addon.logo" size="md" :tint="addonTint(addon)" :active="true" />

            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-2">
                <span class="truncate text-sm font-semibold text-text-primary">
                  {{ addon.displayName }}
                </span>
                <span
                  v-if="unbindBlockedReason(addon)"
                  class="k-badge k-badge--muted k-badge--label"
                  :title="unbindBlockedReason(addon)"
                >
                  Required
                </span>
              </div>
              <p class="mt-0.5 truncate text-xs text-text-secondary">
                {{ addon.description || addon.exportName || addon.name }}
              </p>
            </div>

            <div class="flex flex-shrink-0 items-center" @click.stop>
              <ActionMenu
                orientation="vertical"
                quiet
                :label="`Actions for ${addon.displayName}`"
                :items="addonMenuItems(addon)"
                @select="onAddonMenuSelect(addon, $event)"
              />
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- Section 2: MCP Tools -->
    <section>
      <div class="mb-2 flex items-center justify-between gap-3">
        <button
          type="button"
          class="inline-flex items-center gap-2.5 py-1 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          :aria-expanded="isToolsOpen"
          @click="toggleSection('tools')"
        >
          <span class="text-base font-semibold text-text-primary">MCP Tools</span>
          <span
            class="inline-flex h-5 min-w-5 items-center justify-center rounded-lg bg-surface-overlay px-1.5 font-sans text-[11px] font-medium leading-none tabular-nums"
            :class="filteredTools.length > 0 ? 'text-text-secondary' : 'text-text-muted'"
          >
            {{ filteredTools.length }}
          </span>
          <ChevronDown
            class="h-4 w-4 text-text-muted transition-transform"
            :class="{ '-rotate-90': !isToolsOpen }"
            :stroke-width="2"
            aria-hidden="true"
          />
        </button>
      </div>

      <div v-if="isToolsOpen" class="space-y-3">
        <InlineNotification
          v-if="toolsError"
          tone="warning"
          title="Could not discover MCP tools"
          :message="toolsError"
          action-label="Retry"
          action-busy-label="Retrying…"
          :action-busy="toolsLoading"
          @action="emit('retryTools')"
        />

        <p v-else-if="toolsLoading && !filteredTools.length" class="px-1 text-xs text-text-muted">
          Discovering workspace MCP tools&hellip;
        </p>

        <p v-else-if="!filteredTools.length" class="px-1 text-xs text-text-muted">
          {{ searchActive ? 'No MCP tools match your search.' : 'No MCP tools exposed by enabled add-ons yet.' }}
        </p>

        <div v-else class="grid grid-cols-1 gap-x-8 gap-y-1 md:grid-cols-2">
          <div
            v-for="entry in filteredTools"
            :key="`${entry.addonName}:${entry.tool.name}`"
            role="button"
            tabindex="0"
            class="flex cursor-pointer items-center gap-3.5 rounded-lg px-3 py-3 transition-colors hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
            @click="entry.hasAddon ? emit('openDetail', entry.addonName, 'tools') : router.push(scopePath('/mcp'))"
            @keydown.enter.self="entry.hasAddon ? emit('openDetail', entry.addonName, 'tools') : router.push(scopePath('/mcp'))"
            @keydown.space.self.prevent="entry.hasAddon ? emit('openDetail', entry.addonName, 'tools') : router.push(scopePath('/mcp'))"
          >
            <div class="flex h-10 w-10 flex-shrink-0 items-center justify-center rounded-lg border border-border-subtle bg-surface">
              <Wrench class="h-5 w-5 text-accent" :stroke-width="1.75" aria-hidden="true" />
            </div>
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-2">
                <span class="truncate font-mono text-sm font-semibold text-text-primary">
                  {{ entry.tool.name }}
                </span>
                <span class="k-badge k-badge--muted k-badge--label">{{ entry.addonDisplayName }}</span>
              </div>
              <p class="mt-0.5 truncate text-xs text-text-secondary">
                {{ entry.tool.description || entry.tool.title || 'Workspace MCP tool' }}
              </p>
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- Section 3: MCP Access -->
    <section>
      <div class="mb-2 flex items-center justify-between gap-3">
        <button
          type="button"
          class="inline-flex items-center gap-2.5 py-1 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          :aria-expanded="isMcpOpen"
          @click="toggleSection('mcp')"
        >
          <span class="text-base font-semibold text-text-primary">MCP Access</span>
          <span
            class="inline-flex h-5 min-w-5 items-center justify-center rounded-lg bg-surface-overlay px-1.5 font-sans text-[11px] font-medium leading-none tabular-nums"
            :class="mcpAccessCount > 0 ? 'text-text-secondary' : 'text-text-muted'"
          >
            {{ mcpAccessCount }}
          </span>
          <ChevronDown
            class="h-4 w-4 text-text-muted transition-transform"
            :class="{ '-rotate-90': !isMcpOpen }"
            :stroke-width="2"
            aria-hidden="true"
          />
        </button>

        <router-link
          v-if="isMcpOpen"
          :to="scopePath('/mcp')"
          class="k-btn k-btn--ghost inline-flex items-center gap-1.5 border-transparent px-2.5 py-1 text-xs text-text-secondary hover:text-text-primary"
        >
          <Plus class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
          <span>Manage MCP</span>
        </router-link>
      </div>

      <div v-if="isMcpOpen" class="space-y-3">
        <InlineNotification
          v-if="tokensError"
          :tone="tokensLoaded ? 'warning' : 'error'"
          title="Could not load MCP tokens"
          :message="`${tokensLoaded ? 'Showing the last successful result. ' : ''}${tokensError}`"
          action-label="Retry"
          action-busy-label="Retrying…"
          :action-busy="tokensLoading"
          @action="loadTokens"
        />

        <p v-if="!mcpAccessCount && !tokensLoading && !tokensError" class="px-1 text-xs text-text-muted">
          No MCP endpoints or tokens match your search.
        </p>

        <div v-else class="grid grid-cols-1 gap-x-8 gap-y-1 md:grid-cols-2">
          <!-- Workspace MCP Endpoint -->
          <div
            v-if="endpointMatchesSearch && clusterName"
            role="button"
            tabindex="0"
            class="flex cursor-pointer items-center gap-3.5 rounded-lg px-3 py-3 transition-colors hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
            @click="router.push(scopePath('/mcp'))"
            @keydown.enter.self="router.push(scopePath('/mcp'))"
            @keydown.space.self.prevent="router.push(scopePath('/mcp'))"
          >
            <div class="flex h-10 w-10 flex-shrink-0 items-center justify-center rounded-lg border border-border-subtle bg-surface">
              <Plug class="h-5 w-5 text-accent" :stroke-width="1.75" aria-hidden="true" />
            </div>
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-2">
                <span class="truncate text-sm font-semibold text-text-primary">Workspace MCP Endpoint</span>
                <span class="k-badge k-badge--muted k-badge--label">Built-in</span>
              </div>
              <p class="mt-0.5 truncate font-mono text-xs text-text-secondary">
                {{ endpointURL }}
              </p>
            </div>
            <div class="flex flex-shrink-0 items-center" @click.stop>
              <ActionMenu
                orientation="vertical"
                quiet
                label="Actions for Workspace MCP Endpoint"
                :items="mcpEndpointMenuItems"
                @select="onMcpEndpointMenuSelect($event)"
              />
            </div>
          </div>

          <!-- Workspace MCP Tokens -->
          <div
            v-for="token in filteredTokens"
            :key="token.name"
            role="button"
            tabindex="0"
            class="flex cursor-pointer items-center gap-3.5 rounded-lg px-3 py-3 transition-colors hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
            @click="router.push(scopePath('/mcp'))"
            @keydown.enter.self="router.push(scopePath('/mcp'))"
            @keydown.space.self.prevent="router.push(scopePath('/mcp'))"
          >
            <div class="flex h-10 w-10 flex-shrink-0 items-center justify-center rounded-lg border border-border-subtle bg-surface">
              <KeyRound class="h-5 w-5 text-text-secondary" :stroke-width="1.75" aria-hidden="true" />
            </div>
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-2">
                <span class="truncate font-mono text-sm font-semibold text-text-primary">{{ token.name }}</span>
                <StatusBadge status="Active" tone="success" />
              </div>
              <p class="mt-0.5 truncate text-xs text-text-secondary">
                {{ token.description || token.identity || 'Workspace MCP token' }}
              </p>
            </div>
          </div>
        </div>
      </div>
    </section>
  </div>
</template>

<style scoped>
.enabled-search-input.k-input {
  height: 2.5rem;
  padding-left: 2.25rem;
  background: var(--color-surface-raised);
}

.enabled-search-input::-webkit-search-cancel-button {
  -webkit-appearance: none;
  appearance: none;
}
</style>
