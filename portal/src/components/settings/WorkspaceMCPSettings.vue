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
  Workspace MCP & tokens settings section: connects AI clients to the active
  workspace's aggregate MCP endpoint, manages long-lived workspace tokens via a
  2-step modal with built-in client snippets, and offers a quiet collapsible
  inspector for the live tools exposed by bound add-ons.
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { ChevronDown, ChevronRight, KeyRound, Loader2, Plus, RefreshCw, Search } from 'lucide-vue-next'
import { authFetch, getBearerToken } from '@/auth/session'
import {
  clients, countUnreachableAddons, createTokenRequest, groupTools, jsonRPC, mcpEndpointPath, mcpEndpointURL,
  parseJSONRPC, readWorkspaceAddons, snippet, TOKEN_NAME_PATTERN, TOKEN_PLACEHOLDER, tokenRow, tokensURL,
  type AddonTools, type Client, type MCPTool, type TokenObject, type TokenRow, type WorkspaceAddon,
} from '@/lib/mcpApi'
import { apiOrigin } from '@/lib/apiOrigin'
import { statusMessage } from '@/lib/tenancyApi'
import { confirmDialog } from '@/portalkit/confirm'
import CopyValue from '@/portalkit/CopyValue.vue'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import ModalDialog from '@/portalkit/ModalDialog.vue'
import ResourceSectionCard from '@/portalkit/ResourceSectionCard.vue'
import ResourceTable from '@/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@/portalkit/ResourceTableDeleteButton.vue'
import ResourceTimestamp from '@/portalkit/ResourceTimestamp.vue'
import StatusBadge from '@/portalkit/StatusBadge.vue'
import Tabs, { type PortalTabItem } from '@/portalkit/Tabs.vue'
import { toast } from '@/portalkit/toast'
import { useClipboardFeedback } from '@/portalkit/useClipboardFeedback'
import { trackEvent } from '@/telemetry/track'
import { useAddonsStore } from '@/stores/addons'
import { useTenantStore } from '@/stores/tenant'

const emit = defineEmits<{
  unreachableCount: [count: number]
}>()

const tenant = useTenantStore()
const addonsStore = useAddonsStore()

const workspace = computed(() => tenant.activeWorkspace)
const cluster = computed(() => workspace.value?.clusterName ?? '')
const orgUUID = computed(() => tenant.orgUUID ?? '')
const workspaceUUID = computed(() => workspace.value?.uuid ?? '')
const workspaceName = computed(() => workspace.value?.displayName || workspaceUUID.value || 'this workspace')
const ready = computed(() => !!cluster.value && !!orgUUID.value && !!workspaceUUID.value && workspace.value?.type !== 'Addon')
const endpoint = computed(() => cluster.value ? mcpEndpointURL(apiOrigin(), cluster.value) : '')

// ===== connecting =====
const selectedClient = ref<Client>('claude-code')
const clientTabs: readonly PortalTabItem[] = clients.map((c) => ({ id: c.id, label: c.label }))
const displaySnippet = computed(() => endpoint.value ? snippet(selectedClient.value, endpoint.value, TOKEN_PLACEHOLDER) : '')

const { copy, copiedField, pendingField, errors: copyErrors } = useClipboardFeedback(() => [cluster.value, selectedClient.value])
async function copySnippet() {
  const targetClient = selectedClient.value
  const targetEndpoint = endpoint.value
  const scope = scopeKey()
  let token: string
  try {
    token = (await getBearerToken()) ?? TOKEN_PLACEHOLDER
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') return
    token = TOKEN_PLACEHOLDER
  }
  if (disposed || scope !== scopeKey() || selectedClient.value !== targetClient || !targetEndpoint) return
  if (await copy(snippet(targetClient, targetEndpoint, token), 'snippet', 'Could not copy. Copy the snippet shown and put your token in.')) {
    trackEvent('mcp_config_copied', { client: targetClient })
  }
}

// ===== tokens =====
type ModalClient = Client | 'raw'
const mintedTabs: readonly PortalTabItem[] = [
  ...clientTabs,
  { id: 'raw', label: 'Raw token' },
]

const tokens = ref<TokenRow[]>([])
const tokensLoading = ref(false)
const tokensLoaded = ref(false)
const tokensError = ref('')
let tokensRequestID = 0
let createRequestID = 0
let disposed = false

const tokenColumns = [
  { key: 'name', label: 'Token', primary: true },
  { key: 'created', label: 'Created' },
  { key: 'identity', label: 'Service identity' },
  { key: 'actions', label: '', ariaLabel: 'Actions', align: 'end' as const },
]
const tokenRows = computed(() => tokens.value.map((t) => ({ ...t })))

const createModalOpen = ref(false)
const creating = ref(false)
const createError = ref('')
const deleting = ref('')
const name = ref('')
const description = ref('')
const nameInputRef = ref<HTMLInputElement | null>(null)
// minted is the Token just created, with its bearer: the one time it can be read.
const minted = ref<TokenRow | null>(null)
const modalClient = ref<ModalClient>('claude-code')

const mintedSnippet = computed(() => {
  if (!minted.value) return ''
  if (modalClient.value === 'raw') return minted.value.token
  return snippet(modalClient.value, endpoint.value, minted.value.token, minted.value.name)
})

const { copy: copyMinted, copiedField: mintedCopiedField, pendingField: mintedPendingField, errors: mintedCopyErrors } =
  useClipboardFeedback(() => [cluster.value, minted.value?.name ?? '', modalClient.value])

async function copyMintedSnippet() {
  if (!mintedSnippet.value) return
  await copyMinted(mintedSnippet.value, 'minted', 'Could not copy. Select the value above and copy it manually.')
}

const nameProblem = computed(() => {
  const value = name.value.trim()
  if (!value) return ''
  if (!TOKEN_NAME_PATTERN.test(value)) return 'Lowercase letters, digits and hyphens, starting and ending with a letter or digit.'
  if (tokens.value.some((t) => t.name === value)) return 'A token of that name exists.'
  return ''
})
const canCreate = computed(() => !!name.value.trim() && !nameProblem.value && !creating.value)

function openCreateModal() {
  minted.value = null
  createError.value = ''
  modalClient.value = selectedClient.value
  name.value = ''
  description.value = ''
  createModalOpen.value = true
  void nextTick(() => nameInputRef.value?.focus())
}

function closeCreateModal() {
  if (creating.value) return
  createModalOpen.value = false
  minted.value = null
  createError.value = ''
}

function scopeKey(): string {
  return `${orgUUID.value}:${workspaceUUID.value}:${cluster.value}`
}

async function loadTokens() {
  if (!ready.value) return
  const reqID = ++tokensRequestID
  const scope = scopeKey()
  tokensLoading.value = true
  tokensError.value = ''
  try {
    const response = await authFetch(tokensURL(orgUUID.value, workspaceUUID.value))
    if (disposed || reqID !== tokensRequestID || scope !== scopeKey()) return
    if (!response.ok) {
      tokensError.value = (await statusMessage(response)) || `HTTP ${response.status}`
      return
    }
    const list = (await response.json()) as { items?: TokenObject[] }
    if (disposed || reqID !== tokensRequestID || scope !== scopeKey()) return
    tokens.value = (list.items ?? []).map(tokenRow).sort((a, b) => a.name.localeCompare(b.name))
    tokensLoaded.value = true
  } catch (e) {
    if (!disposed && reqID === tokensRequestID && scope === scopeKey()) {
      tokensError.value = e instanceof Error ? e.message : String(e)
    }
  } finally {
    if (!disposed && reqID === tokensRequestID && scope === scopeKey()) {
      tokensLoading.value = false
    }
  }
}

async function createToken() {
  if (!canCreate.value) return
  const reqID = ++createRequestID
  const scope = scopeKey()
  creating.value = true
  createError.value = ''
  try {
    const response = await authFetch(tokensURL(orgUUID.value, workspaceUUID.value), createTokenRequest(name.value.trim(), description.value.trim()))
    if (disposed || reqID !== createRequestID || scope !== scopeKey()) return
    if (!response.ok) {
      createError.value = (await statusMessage(response)) || `Could not create the token (HTTP ${response.status}).`
      return
    }
    const tokenObject = (await response.json()) as TokenObject
    if (disposed || reqID !== createRequestID || scope !== scopeKey()) return
    minted.value = tokenRow(tokenObject)
    trackEvent('mcp_token_created')
    name.value = ''
    description.value = ''
    creating.value = false
    void loadTokens()
  } catch (e) {
    if (!disposed && reqID === createRequestID && scope === scopeKey()) {
      createError.value = e instanceof Error ? e.message : String(e)
    }
  } finally {
    if (!disposed && reqID === createRequestID && scope === scopeKey()) {
      creating.value = false
    }
  }
}

async function revoke(token: TokenRow) {
  if (deleting.value) return
  const scope = scopeKey()
  const confirmed = await confirmDialog({
    title: `Revoke ${token.name}?`,
    message: 'Every client using this token loses access to the workspace now.',
    confirmLabel: 'Revoke',
    danger: true,
    irreversibleMessage: 'This cannot be undone.',
  })
  if (disposed || !confirmed || deleting.value || scope !== scopeKey()) return
  deleting.value = token.name
  try {
    const response = await authFetch(tokensURL(orgUUID.value, workspaceUUID.value, token.name), { method: 'DELETE' })
    if (disposed || scope !== scopeKey()) return
    if (!response.ok && response.status !== 404) {
      toast('error', (await statusMessage(response)) || `Could not revoke ${token.name} (HTTP ${response.status}).`)
      return
    }
    if (minted.value?.name === token.name) minted.value = null
    toast('ok', `${token.name} revoked.`)
    deleting.value = ''
    void loadTokens()
  } catch (e) {
    if (!disposed && scope === scopeKey()) {
      toast('error', e instanceof Error ? e.message : `Could not revoke ${token.name}.`)
    }
  } finally {
    if (!disposed && deleting.value === token.name) deleting.value = ''
  }
}

// ===== exposed tools =====
const inventory = ref<AddonTools[]>([])
const addons = ref<WorkspaceAddon[]>([])
const inventoryLoading = ref(false)
const inventoryLoaded = ref(false)
const inventoryError = ref('')
const toolsExpanded = ref(false)
const toolsSearch = ref('')
const openAddons = ref<Set<string>>(new Set())
const searchClosedAddons = ref<Set<string>>(new Set())
let inventoryRequestID = 0

watch(toolsSearch, () => {
  searchClosedAddons.value = new Set()
})

const addonDisplayNames = computed(() => {
  const map = new Map<string, string>()
  for (const item of addonsStore.addons) {
    if (item.name && item.displayName) map.set(item.name, item.displayName)
  }
  return map
})

function addonLabel(name: string): string {
  return addonDisplayNames.value.get(name) || name || 'Workspace'
}

function hasAddonEndpoint(addon: WorkspaceAddon): boolean {
  return Boolean(addon.endpoint || addon.endpoints?.length)
}

async function ask<T>(method: string, params: unknown): Promise<T> {
  const response = await authFetch(mcpEndpointPath(cluster.value), jsonRPC(method, params))
  if (!response.ok) throw new Error((await statusMessage(response)) || `HTTP ${response.status}`)
  return parseJSONRPC<T>(await response.text())
}

async function loadInventory() {
  if (!ready.value) return
  const reqID = ++inventoryRequestID
  const scope = scopeKey()
  inventoryLoading.value = true
  inventoryError.value = ''
  try {
    const [listed, workspaceAddons] = await Promise.all([
      ask<{ tools?: MCPTool[] }>('tools/list', {}),
      readWorkspaceAddons(cluster.value, authFetch, { statusMessage }),
    ])
    if (disposed || reqID !== inventoryRequestID || scope !== scopeKey()) return
    const wasLoaded = inventoryLoaded.value
    const previousUnreachable = new Set(addons.value.filter((a) => Boolean(a.error)).map((a) => a.name))
    inventory.value = groupTools(listed.tools ?? [])
    addons.value = workspaceAddons
    inventoryLoaded.value = true
    const nextOpen = new Set(openAddons.value)
    let hasNewUnreachable = false
    for (const addon of addons.value) {
      if (addon.error && (!wasLoaded || !previousUnreachable.has(addon.name))) {
        nextOpen.add(addon.name)
        hasNewUnreachable = true
      }
    }
    if (!wasLoaded && rows.value.length === 1) {
      nextOpen.add(rows.value[0]!.addon.name)
    }
    openAddons.value = nextOpen
    if (hasNewUnreachable) {
      toolsExpanded.value = true
    }
  } catch (e) {
    if (!disposed && reqID === inventoryRequestID && scope === scopeKey()) {
      inventoryError.value = e instanceof Error ? e.message : String(e)
    }
  } finally {
    if (!disposed && reqID === inventoryRequestID && scope === scopeKey()) {
      inventoryLoading.value = false
    }
  }
}

const rows = computed(() => {
  const byAddon = new Map(inventory.value.map((group) => [group.addon, group.tools]))
  const seen = new Set<string>()
  const out: { addon: WorkspaceAddon; displayName: string; tools: MCPTool[] }[] = []
  for (const addon of addons.value) {
    seen.add(addon.name)
    out.push({ addon, displayName: addonLabel(addon.name), tools: byAddon.get(addon.name) ?? [] })
  }
  for (const group of inventory.value) {
    if (!seen.has(group.addon)) {
      const name = group.addon || 'railgrid'
      out.push({ addon: { name, tools: group.tools.length }, displayName: addonLabel(name), tools: group.tools })
    }
  }
  return out.sort((a, b) => a.displayName.localeCompare(b.displayName))
})

const unreachableRows = computed(() => rows.value.filter((row) => Boolean(row.addon.error)))
const unreachableCount = computed(() => countUnreachableAddons(addons.value))
const toolCount = computed(() => inventory.value.reduce((n, group) => n + group.tools.length, 0))
const toolsSummary = computed(() => {
  if (inventoryLoading.value && !inventoryLoaded.value) return 'Checking endpoint…'
  if (inventoryError.value && !inventoryLoaded.value) return 'Could not read tools'
  const t = `${toolCount.value} ${toolCount.value === 1 ? 'tool' : 'tools'}`
  const a = `${rows.value.length} ${rows.value.length === 1 ? 'add-on' : 'add-ons'}`
  return `${t} across ${a}`
})

const filteredRows = computed(() => {
  const q = toolsSearch.value.trim().toLowerCase()
  if (!q) return rows.value
  return rows.value
    .map((row) => {
      const addonMatches = row.displayName.toLowerCase().includes(q) || row.addon.name.toLowerCase().includes(q)
      const matchingTools = addonMatches
        ? row.tools
        : row.tools.filter((t) =>
            t.name.toLowerCase().includes(q) ||
            (t.title ?? '').toLowerCase().includes(q) ||
            (t.description ?? '').toLowerCase().includes(q),
          )
      if (!addonMatches && matchingTools.length === 0) return null
      return { ...row, tools: matchingTools }
    })
    .filter((entry): entry is NonNullable<typeof entry> => entry !== null)
})

const toolsSectionRef = ref<HTMLElement | null>(null)
function isAddonOpen(name: string): boolean {
  if (toolsSearch.value.trim().length > 0) return !searchClosedAddons.value.has(name)
  return openAddons.value.has(name)
}
function toggleAddon(name: string) {
  if (toolsSearch.value.trim().length > 0) {
    const next = new Set(searchClosedAddons.value)
    if (next.has(name)) next.delete(name)
    else next.add(name)
    searchClosedAddons.value = next
    return
  }
  const next = new Set(openAddons.value)
  if (next.has(name)) next.delete(name)
  else next.add(name)
  openAddons.value = next
}
const allAddonsOpen = computed(() =>
  filteredRows.value.length > 0 && filteredRows.value.every((r) => openAddons.value.has(r.addon.name)),
)
function toggleAllAddons() {
  if (allAddonsOpen.value) {
    openAddons.value = new Set()
    return
  }
  const next = new Set(openAddons.value)
  for (const r of filteredRows.value) next.add(r.addon.name)
  openAddons.value = next
}
function inspectTools() {
  toolsExpanded.value = true
  void nextTick(() => toolsSectionRef.value?.scrollIntoView({ behavior: 'smooth', block: 'nearest' }))
}

watch(
  unreachableCount,
  (count) => { emit('unreachableCount', count) },
  { immediate: true },
)

watch(
  () => [orgUUID.value, workspaceUUID.value, cluster.value, workspace.value?.type],
  () => {
    tokensRequestID += 1
    createRequestID += 1
    inventoryRequestID += 1
    creating.value = false
    minted.value = null
    createModalOpen.value = false
    createError.value = ''
    tokens.value = []
    tokensLoaded.value = false
    tokensError.value = ''
    inventory.value = []
    addons.value = []
    inventoryLoaded.value = false
    inventoryError.value = ''
    toolsExpanded.value = false
    toolsSearch.value = ''
    openAddons.value = new Set()
    searchClosedAddons.value = new Set()
    if (ready.value) {
      void loadTokens()
      void loadInventory()
    } else {
      emit('unreachableCount', 0)
    }
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  disposed = true
  tokensRequestID += 1
  createRequestID += 1
  inventoryRequestID += 1
})
</script>

<template>
  <div v-if="!workspace" class="k-card p-6 text-sm text-text-muted" role="status">
    Choose a workspace to configure MCP access.
  </div>
  <div v-else-if="workspace.type === 'Addon'" class="k-card p-6 text-sm text-text-muted" role="status">
    An add-on's own workspace has no MCP endpoint; its tools are served to the workspaces that bind it.
  </div>
  <div v-else-if="!cluster" class="k-card p-6 text-sm text-text-muted" role="status">
    The workspace is still being prepared. Its MCP endpoint and tokens appear once it is ready.
  </div>

  <div v-else class="grid min-w-0 gap-5">
    <InlineNotification
      v-if="unreachableRows.length > 0"
      tone="error"
      :title="`${unreachableRows.length} ${unreachableRows.length === 1 ? 'add-on' : 'add-ons'} unreachable (${unreachableRows.map((r) => r.displayName).join(', ')})`"
      :message="`${unreachableRows.length === 1 ? 'Its' : 'Their'} tools are currently unavailable.`"
      action-label="Inspect tools"
      announce="auto"
      @action="inspectTools"
    />

    <!-- Card 1: Connect an AI client -->
    <ResourceSectionCard
      id="mcp-connect"
      title="Connect an AI client"
      description="Expose this workspace's bound add-ons to Claude Code, Codex, or any MCP client."
    >
      <div class="grid min-w-0 gap-4">
        <div class="flex flex-wrap items-center gap-2 rounded-md border border-border-subtle bg-surface-overlay px-3 py-2">
          <span class="shrink-0 text-[10px] font-semibold uppercase tracking-wider text-text-muted">Endpoint</span>
          <div class="min-w-0 flex-1">
            <CopyValue :value="endpoint" label="Copy the MCP endpoint" select-all />
          </div>
        </div>

        <div class="grid min-w-0 gap-2.5">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <Tabs
              mode="tablist"
              variant="secondary"
              :tabs="clientTabs"
              :model-value="selectedClient"
              aria-label="AI client setup"
              @update:model-value="selectedClient = $event as Client"
            />
            <button
              type="button"
              class="k-btn k-btn--primary shrink-0 text-[12px]"
              :aria-busy="pendingField === 'snippet' || undefined"
              @click="copySnippet"
            >
              <Loader2 v-if="pendingField === 'snippet'" class="h-3.5 w-3.5 animate-spin" :stroke-width="2" aria-hidden="true" />
              {{ copiedField === 'snippet' ? 'Copied with your session' : 'Copy with my session' }}
            </button>
          </div>
          <div class="min-w-0 max-w-full" role="tabpanel">
            <pre class="block w-full min-w-0 max-w-full overflow-x-auto whitespace-pre rounded-md border border-border-subtle bg-surface-overlay p-3.5 font-mono text-[12px] leading-relaxed text-text-secondary"><code>{{ displaySnippet }}</code></pre>
            <InlineNotification v-if="copyErrors.snippet" tone="error" :message="copyErrors.snippet" class="mt-2" />
          </div>
          <div class="flex flex-wrap items-center justify-between gap-2 text-[12px] text-text-muted">
            <span>Inserts your current session token on copy (expires when you sign out).</span>
            <button type="button" class="k-btn k-btn--text text-[12px]" @click="openCreateModal">
              Need permanent access? Create a token
            </button>
          </div>
        </div>
      </div>
    </ResourceSectionCard>

    <!-- Card 2: Workspace tokens -->
    <ResourceSectionCard
      id="mcp-tokens"
      title="Workspace tokens"
      description="Long-lived credentials for headless agents, CI, and local clients. Scoped to this workspace only."
    >
      <template #actions>
        <button type="button" class="k-btn k-btn--primary shrink-0 text-[12px]" @click="openCreateModal">
          <Plus class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
          Create token
        </button>
      </template>

      <ResourceTable
        variant="simple"
        :columns="tokenColumns"
        :rows="tokenRows"
        row-key="name"
        :interactive="false"
        :loaded="tokensLoaded"
        :loading="tokensLoading"
        :error="tokensError || null"
        :stale="tokensLoaded && !!tokensError"
        retryable
        aria-label="Workspace MCP tokens"
        empty-text="No workspace tokens yet. Create one for long-lived clients or automation."
        @retry="loadTokens"
      >
        <template #name="{ row }">
          <div class="min-w-0">
            <div class="inline-flex items-center gap-2">
              <KeyRound class="h-3.5 w-3.5 shrink-0 text-text-muted" :stroke-width="1.5" aria-hidden="true" />
              <span class="font-mono font-medium text-text-primary">{{ row.name }}</span>
            </div>
            <div class="mt-0.5 pl-[22px] text-[12px] text-text-muted">{{ row.description || '—' }}</div>
          </div>
        </template>
        <template #created="{ row }">
          <div class="text-[12px]">
            <div class="text-text-primary">
              <ResourceTimestamp v-if="row.createdAt" :value="String(row.createdAt)" label="Token created" />
              <span v-else class="text-text-muted">—</span>
            </div>
            <div v-if="row.createdBy" class="mt-0.5 text-text-muted">{{ row.createdBy }}</div>
          </div>
        </template>
        <template #identity="{ value }">
          <CopyValue v-if="value" :value="String(value)" label="Copy token identity" />
          <span v-else class="text-text-muted">—</span>
        </template>
        <template #actions="{ row }">
          <ResourceTableDeleteButton
            :label="`Revoke token ${String(row.name)}`"
            :busy-label="`Revoking ${String(row.name)}…`"
            :busy="deleting === row.name"
            :disabled="!!deleting"
            @click="revoke(row as unknown as TokenRow)"
          />
        </template>
      </ResourceTable>
    </ResourceSectionCard>

    <!-- Quiet disclosure section: Exposed tools -->
    <section
      id="mcp-tools"
      ref="toolsSectionRef"
      class="k-card min-w-0 overflow-hidden"
      aria-labelledby="mcp-tools-heading"
    >
      <div class="flex flex-wrap items-center justify-between gap-3 px-4 py-3 sm:px-5">
        <button
          type="button"
          class="flex min-w-0 flex-1 flex-wrap items-center gap-2 rounded-md border-0 bg-transparent p-0 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          :aria-expanded="toolsExpanded"
          @click="toolsExpanded = !toolsExpanded"
        >
          <component :is="toolsExpanded ? ChevronDown : ChevronRight" class="h-3.5 w-3.5 shrink-0 text-text-muted" :stroke-width="2" aria-hidden="true" />
          <h2 id="mcp-tools-heading" class="text-sm font-semibold text-text-primary">Exposed tools</h2>
          <span class="text-[12px] tabular-nums text-text-muted">{{ toolsSummary }}</span>
          <StatusBadge
            v-if="unreachableRows.length > 0"
            :status="`${unreachableRows.length} unreachable`"
            tone="danger"
          />
        </button>

        <div class="flex shrink-0 items-center gap-2">
          <button
            type="button"
            class="k-btn k-btn--ghost h-8 px-2.5 text-[12px]"
            :disabled="inventoryLoading"
            :aria-busy="inventoryLoading || undefined"
            @click="loadInventory"
          >
            <Loader2 v-if="inventoryLoading" class="h-3.5 w-3.5 animate-spin" :stroke-width="2" aria-hidden="true" />
            <RefreshCw v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
            Refresh
          </button>
          <button
            type="button"
            class="k-btn k-btn--ghost h-8 px-2.5 text-[12px]"
            @click="toolsExpanded = !toolsExpanded"
          >
            {{ toolsExpanded ? 'Hide' : 'Inspect' }}
          </button>
        </div>
      </div>

      <div v-if="toolsExpanded" class="grid min-w-0 gap-3 border-t border-border-subtle bg-surface/50 p-4 sm:p-5">
        <InlineNotification
          v-if="inventoryError"
          tone="error"
          title="Could not read exposed tools"
          :message="inventoryError"
          announce="auto"
          action-label="Retry"
          :action-busy="inventoryLoading"
          @action="loadInventory"
        />
        <p v-else-if="inventoryLoading && rows.length === 0" class="text-[12px] text-text-muted" role="status">
          Reading tools from the workspace endpoint…
        </p>
        <p v-else-if="rows.length === 0" class="text-[12px] text-text-muted">
          No add-on is bound in this workspace yet. Enable one from Add-ons and its tools appear here.
        </p>
        <template v-else>
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="relative w-full sm:w-64">
              <Search class="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-text-muted" :stroke-width="1.75" aria-hidden="true" />
              <input
                v-model="toolsSearch"
                type="search"
                aria-label="Filter tools or add-ons"
                placeholder="Filter tools or add-ons…"
                class="k-input w-full pl-8 text-[12px]"
              />
            </div>
            <div class="flex items-center gap-3 text-[11px] text-text-muted">
              <button
                v-if="filteredRows.length > 1 && !toolsSearch.trim()"
                type="button"
                class="k-btn k-btn--text text-[11px]"
                @click="toggleAllAddons"
              >
                {{ allAddonsOpen ? 'Collapse all' : 'Expand all' }}
              </button>
              <span>Live result from <code class="font-mono">tools/list</code></span>
            </div>
          </div>

          <p v-if="filteredRows.length === 0" class="py-3 text-center text-[12px] text-text-muted">
            No tools match "{{ toolsSearch.trim() }}".
          </p>
          <div v-else class="grid min-w-0 gap-2">
            <div
              v-for="row in filteredRows"
              :key="row.addon.name"
              class="min-w-0 overflow-hidden rounded-md border border-border-subtle bg-surface-raised"
            >
              <button
                type="button"
                class="flex w-full flex-wrap items-center justify-between gap-2 bg-surface-overlay/50 px-3.5 py-2.5 text-left transition-colors hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent"
                :aria-expanded="isAddonOpen(row.addon.name)"
                @click="toggleAddon(row.addon.name)"
              >
                <span class="flex min-w-0 flex-wrap items-center gap-2">
                  <component
                    :is="isAddonOpen(row.addon.name) ? ChevronDown : ChevronRight"
                    class="h-3.5 w-3.5 shrink-0 text-text-muted"
                    :stroke-width="2"
                    aria-hidden="true"
                  />
                  <span class="min-w-0 break-words text-[12px] font-semibold text-text-primary">{{ row.displayName }}</span>
                  <span v-if="row.displayName !== row.addon.name" class="font-mono text-[11px] text-text-muted">{{ row.addon.name }}</span>
                  <StatusBadge v-if="row.addon.error" status="Unreachable" tone="danger" />
                </span>
                <span class="shrink-0 text-[11px] tabular-nums text-text-muted">
                  {{ row.tools.length }} {{ row.tools.length === 1 ? 'tool' : 'tools' }}
                </span>
              </button>
              <div
                v-if="isAddonOpen(row.addon.name)"
                class="border-t border-border-subtle p-3.5"
                role="region"
                :aria-label="`${row.displayName} tools`"
              >
                <p v-if="row.addon.error" class="rounded-md border border-danger/30 bg-danger/5 p-2.5 font-mono text-[12px] text-danger [overflow-wrap:anywhere]">
                  {{ row.addon.error }}
                </p>
                <p v-else-if="!hasAddonEndpoint(row.addon) && row.tools.length === 0" class="text-[12px] text-text-muted">
                  This add-on exposes APIs without MCP tools.
                </p>
                <p v-else-if="row.tools.length === 0" class="text-[12px] text-text-muted">
                  No tools returned by this add-on.
                </p>
                <ul v-if="row.tools.length" class="divide-y divide-border-subtle">
                  <li
                    v-for="t in row.tools"
                    :key="t.name"
                    class="flex flex-col gap-0.5 py-2 first:pt-0 last:pb-0 sm:flex-row sm:items-baseline sm:gap-3 [overflow-wrap:anywhere]"
                  >
                    <code class="shrink-0 font-mono text-[12px] font-medium text-text-primary">{{ t.name }}</code>
                    <span class="min-w-0 text-[12px] leading-relaxed text-text-secondary">
                      {{ t.description || t.title || '' }}
                    </span>
                  </li>
                </ul>
              </div>
            </div>
          </div>
        </template>
      </div>
    </section>

    <!-- 2-step Create Token Modal -->
    <ModalDialog
      :open="createModalOpen"
      :title="minted ? `Token ${minted.name} ready` : 'Create workspace token'"
      :description="minted ? undefined : `Create a long-lived credential scoped to ${workspaceName}.`"
      size="md"
      :busy="creating"
      :dismissible="!minted"
      @close="closeCreateModal"
    >
      <form v-if="!minted" id="create-mcp-token-form" class="grid gap-4" @submit.prevent="createToken">
        <InlineNotification v-if="createError" tone="error" :message="createError" announce="auto" />
        <label class="block min-w-0">
          <span class="block text-[12px] font-medium text-text-primary">Token name</span>
          <input
            ref="nameInputRef"
            v-model="name"
            class="k-input mt-1.5 w-full font-mono text-[12px]"
            placeholder="claude-laptop"
            autocomplete="off"
            spellcheck="false"
            :aria-invalid="!!nameProblem || undefined"
          />
          <span v-if="nameProblem" class="mt-1 block text-[11px] text-danger" role="alert">{{ nameProblem }}</span>
        </label>
        <label class="block min-w-0">
          <span class="block text-[12px] font-medium text-text-primary">Description <span class="font-normal text-text-muted">(optional)</span></span>
          <input
            v-model="description"
            class="k-input mt-1.5 w-full text-[12px]"
            placeholder="What client or automation uses it?"
            maxlength="256"
          />
        </label>
        <p class="text-[12px] text-text-muted">
          Acts in <span class="font-medium text-text-primary">{{ workspaceName }}</span> only, with access to bound add-ons' APIs and MCP tools.
        </p>
      </form>

      <div v-else class="grid gap-4">
        <InlineNotification
          tone="success"
          title="Copy it now"
          message="For security, this bearer token is shown once and cannot be retrieved again."
          announce="auto"
        />
        <div class="grid min-w-0 gap-2">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <Tabs
              mode="tablist"
              variant="secondary"
              :tabs="mintedTabs"
              :model-value="modalClient"
              aria-label="Token snippet format"
              @update:model-value="modalClient = $event as ModalClient"
            />
            <button
              type="button"
              class="k-btn k-btn--primary shrink-0 text-[12px]"
              :aria-busy="mintedPendingField === 'minted' || undefined"
              @click="copyMintedSnippet"
            >
              <Loader2 v-if="mintedPendingField === 'minted'" class="h-3.5 w-3.5 animate-spin" :stroke-width="2" aria-hidden="true" />
              {{ mintedCopiedField === 'minted' ? 'Copied' : 'Copy' }}
            </button>
          </div>
          <pre class="block w-full min-w-0 max-w-full overflow-x-auto whitespace-pre rounded-md border border-border-subtle bg-surface-overlay p-3 font-mono text-[12px] leading-relaxed text-text-secondary"><code>{{ mintedSnippet }}</code></pre>
          <InlineNotification v-if="mintedCopyErrors.minted" tone="error" :message="mintedCopyErrors.minted" />
        </div>
      </div>

      <template #footer>
        <template v-if="!minted">
          <button type="button" class="k-btn k-btn--ghost text-[12px]" :disabled="creating" @click="closeCreateModal">
            Cancel
          </button>
          <button type="submit" form="create-mcp-token-form" class="k-btn k-btn--primary text-[12px]" :disabled="!canCreate">
            <Loader2 v-if="creating" class="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
            <Plus v-else class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
            Create token
          </button>
        </template>
        <button v-else type="button" class="k-btn k-btn--ghost text-[12px]" @click="closeCreateModal">
          Done
        </button>
      </template>
    </ModalDialog>
  </div>
</template>
