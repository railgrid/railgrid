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
  MCP Access: the workspace's one MCP endpoint, with the tools of every add-on
  bound in it. Reached from the account menu, like Settings. Three parts: how
  to connect a client (as the signed-in user, token injected only on copy),
  the Tokens of the workspace for programs that keep running, and what the
  endpoint serves right now, asked of the endpoint itself as the signed-in
  user.
-->
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ChevronDown, ChevronRight, KeyRound, Loader2, Plus, RefreshCw, Wrench } from 'lucide-vue-next'
import { authFetch, getBearerToken } from '@/auth/session'
import AppLayout from '@/components/AppLayout.vue'
import {
  clients, createTokenRequest, groupTools, jsonRPC, mcpEndpointPath, mcpEndpointURL, parseJSONRPC, snippet, TOKEN_NAME_PATTERN,
  TOKEN_PLACEHOLDER, tokenRow, tokensURL, type AddonTools, type Client, type MCPTool, type TokenObject, type TokenRow, type WorkspaceAddon,
} from '@/lib/mcpApi'
import { apiOrigin } from '@/lib/apiOrigin'
import { statusMessage } from '@/lib/tenancyApi'
import { confirmDialog } from '@/portalkit/confirm'
import CopyValue from '@/portalkit/CopyValue.vue'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import ResourcePage from '@/portalkit/ResourcePage.vue'
import ResourceSectionCard from '@/portalkit/ResourceSectionCard.vue'
import ResourceTable from '@/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@/portalkit/ResourceTableDeleteButton.vue'
import StatusBadge from '@/portalkit/StatusBadge.vue'
import Tabs, { type PortalTabItem } from '@/portalkit/Tabs.vue'
import { toast } from '@/portalkit/toast'
import { useClipboardFeedback } from '@/portalkit/useClipboardFeedback'
import { useTenantStore } from '@/stores/tenant'

const tenant = useTenantStore()
const workspace = computed(() => tenant.activeWorkspace)
const cluster = computed(() => workspace.value?.clusterName ?? '')
const orgUUID = computed(() => tenant.orgUUID ?? '')
const workspaceUUID = computed(() => workspace.value?.uuid ?? '')
const ready = computed(() => !!cluster.value && !!orgUUID.value && !!workspaceUUID.value && workspace.value?.type !== 'Addon')
const endpoint = computed(() => cluster.value ? mcpEndpointURL(apiOrigin(), cluster.value) : '')

// ===== connecting =====
const selectedClient = ref<Client>('claude-code')
const clientTabs: readonly PortalTabItem[] = clients.map((c) => ({ id: c.id, label: c.label }))
const displaySnippet = computed(() => endpoint.value ? snippet(selectedClient.value, endpoint.value, TOKEN_PLACEHOLDER) : '')
// The snippet is shown with a placeholder; copying puts the signed-in user's
// own token in, which the page never displays.
const { copy, copiedField, pendingField, errors: copyErrors } = useClipboardFeedback(() => [cluster.value, selectedClient.value])
async function copySnippet() {
  const token = (await getBearerToken()) ?? TOKEN_PLACEHOLDER
  await copy(snippet(selectedClient.value, endpoint.value, token), 'snippet', 'Could not copy. Copy the snippet shown and put your token in.')
}

// ===== tokens =====
const tokens = ref<TokenRow[]>([])
const tokensLoading = ref(false)
const tokensLoaded = ref(false)
const tokensError = ref('')
const tokenColumns = [
  { key: 'name', label: 'Token', primary: true },
  { key: 'description', label: 'Description' },
  { key: 'identity', label: 'Identity' },
  { key: 'actions', label: '', ariaLabel: 'Actions', align: 'end' as const },
]
const tokenRows = computed(() => tokens.value.map((t) => ({ ...t })))
const creating = ref(false)
const deleting = ref('')
const name = ref('')
const description = ref('')
// minted is the Token just created, with its bearer: the one time it can be
// read.
const minted = ref<TokenRow | null>(null)

const nameProblem = computed(() => {
  const value = name.value.trim()
  if (!value) return ''
  if (!TOKEN_NAME_PATTERN.test(value)) return 'Lowercase letters, digits and hyphens, starting and ending with a letter or digit.'
  if (tokens.value.some((t) => t.name === value)) return 'A token of that name exists.'
  return ''
})
const canCreate = computed(() => !!name.value.trim() && !nameProblem.value && !creating.value)

async function loadTokens() {
  if (!ready.value) return
  tokensLoading.value = true
  tokensError.value = ''
  try {
    const response = await authFetch(tokensURL(orgUUID.value, workspaceUUID.value))
    if (!response.ok) {
      tokensError.value = (await statusMessage(response)) || `HTTP ${response.status}`
      return
    }
    const list = (await response.json()) as { items?: TokenObject[] }
    tokens.value = (list.items ?? []).map(tokenRow).sort((a, b) => a.name.localeCompare(b.name))
    tokensLoaded.value = true
  } catch (e) {
    tokensError.value = e instanceof Error ? e.message : String(e)
  } finally {
    tokensLoading.value = false
  }
}

async function createToken() {
  if (!canCreate.value) return
  creating.value = true
  try {
    const response = await authFetch(tokensURL(orgUUID.value, workspaceUUID.value), createTokenRequest(name.value.trim(), description.value.trim()))
    if (!response.ok) {
      toast('error', (await statusMessage(response)) || `Could not create the token (HTTP ${response.status}).`)
      return
    }
    minted.value = tokenRow((await response.json()) as TokenObject)
    name.value = ''
    description.value = ''
    await loadTokens()
  } finally {
    creating.value = false
  }
}

async function revoke(token: TokenRow) {
  if (deleting.value) return
  const confirmed = await confirmDialog({
    title: `Revoke ${token.name}?`,
    message: 'Every client using this token loses access to the workspace now.',
    confirmLabel: 'Revoke',
    danger: true,
    irreversibleMessage: 'This cannot be undone.',
  })
  if (!confirmed || deleting.value) return
  deleting.value = token.name
  try {
    const response = await authFetch(tokensURL(orgUUID.value, workspaceUUID.value, token.name), { method: 'DELETE' })
    if (!response.ok && response.status !== 404) {
      toast('error', (await statusMessage(response)) || `Could not revoke ${token.name} (HTTP ${response.status}).`)
      return
    }
    if (minted.value?.name === token.name) minted.value = null
    toast('ok', `${token.name} is revoked.`)
    await loadTokens()
  } finally {
    deleting.value = ''
  }
}

// ===== what the endpoint serves =====
const inventory = ref<AddonTools[]>([])
const addons = ref<WorkspaceAddon[]>([])
const inventoryLoading = ref(false)
const inventoryError = ref('')
const open = ref<Set<string>>(new Set())

// The page asks the endpoint the way a client would, as the signed-in user:
// the answer is exactly what that user's client gets.
async function ask<T>(method: string, params: unknown): Promise<T> {
  const response = await authFetch(mcpEndpointPath(cluster.value), jsonRPC(method, params))
  if (!response.ok) throw new Error((await statusMessage(response)) || `HTTP ${response.status}`)
  return parseJSONRPC<T>(await response.text())
}

async function loadInventory() {
  if (!ready.value) return
  inventoryLoading.value = true
  inventoryError.value = ''
  try {
    const [listed, resource] = await Promise.all([
      ask<{ tools?: MCPTool[] }>('tools/list', {}),
      ask<{ contents?: { text?: string }[] }>('resources/read', { uri: 'railgrid://workspace' }),
    ])
    inventory.value = groupTools(listed.tools ?? [])
    const text = resource.contents?.[0]?.text
    addons.value = text ? ((JSON.parse(text) as { addons?: WorkspaceAddon[] }).addons ?? []) : []
    if (open.value.size === 0 && inventory.value.length === 1) open.value = new Set([inventory.value[0]!.addon])
  } catch (e) {
    inventoryError.value = e instanceof Error ? e.message : String(e)
  } finally {
    inventoryLoading.value = false
  }
}

// rows is every add-on the workspace has bound, deduplicated by add-on name so
// multi-group APIExports render once with their aggregated tools.
const rows = computed(() => {
  const byAddon = new Map(inventory.value.map((group) => [group.addon, group.tools]))
  const merged = new Map<string, WorkspaceAddon>()
  for (const addon of addons.value) {
    const prev = merged.get(addon.name)
    if (!prev) {
      merged.set(addon.name, { ...addon })
      continue
    }
    const toolsTotal = prev.tools + addon.tools
    const errors = [prev.error, addon.error].filter((msg): msg is string => Boolean(msg))
    const uniqueErrors = [...new Set(errors)]
    const combinedError = uniqueErrors.length ? uniqueErrors.join('; ') : undefined
    const { error: _ignoredError, ...prevRest } = prev
    merged.set(addon.name, {
      ...prevRest,
      endpoint: prev.endpoint || addon.endpoint,
      tools: toolsTotal,
      ...(combinedError ? { error: combinedError } : {}),
    })
  }
  const out: { addon: WorkspaceAddon; tools: MCPTool[] }[] = []
  for (const addon of merged.values()) {
    out.push({ addon, tools: byAddon.get(addon.name) ?? [] })
  }
  for (const group of inventory.value) {
    if (!merged.has(group.addon)) out.push({ addon: { name: group.addon || 'railgrid', tools: group.tools.length }, tools: group.tools })
  }
  return out.sort((a, b) => a.addon.name.localeCompare(b.addon.name))
})
const toolCount = computed(() => inventory.value.reduce((n, group) => n + group.tools.length, 0))

function toggle(addon: string) {
  const next = new Set(open.value)
  if (next.has(addon)) next.delete(addon)
  else next.add(addon)
  open.value = next
}

function statusOf(row: { addon: WorkspaceAddon; tools: MCPTool[] }): { label: string; tone: 'success' | 'danger' | 'muted' } {
  if (row.addon.error) return { label: 'Unreachable', tone: 'danger' }
  if (!row.addon.endpoint && row.tools.length === 0) return { label: 'No tools', tone: 'muted' }
  return { label: 'Reachable', tone: 'success' }
}

watch(() => [orgUUID.value, workspaceUUID.value, cluster.value], () => {
  minted.value = null
  tokens.value = []
  tokensLoaded.value = false
  void loadTokens()
  void loadInventory()
}, { immediate: true })
</script>

<template>
  <AppLayout>
    <ResourcePage
      title="MCP Access"
      subtitle="One endpoint that connects AI clients to this workspace's tools: those of every add-on bound here."
    >
      <div v-if="!workspace" class="k-card p-6 text-sm text-text-muted" role="status">
        Choose a workspace to see its MCP endpoint.
      </div>
      <div v-else-if="workspace.type === 'Addon'" class="k-card p-6 text-sm text-text-muted" role="status">
        An add-on's own workspace has no MCP endpoint; its tools are served to the workspaces that bind it.
      </div>
      <div v-else-if="!cluster" class="k-card p-6 text-sm text-text-muted" role="status">
        The workspace is still being prepared. Its endpoint appears once it is ready.
      </div>

      <div v-else class="grid min-w-0 gap-4">
        <ResourceSectionCard id="mcp-connect" eyebrow="Connection" title="Connect an AI client" description="Use a client-specific setup snippet to connect to this workspace's endpoint as yourself.">
          <div class="grid min-w-0 gap-3">
            <div class="min-w-0">
              <p class="k-eyebrow">Endpoint</p>
              <div class="mt-1 min-w-0"><CopyValue :value="endpoint" label="Copy the MCP endpoint" select-all /></div>
            </div>
            <div class="grid min-w-0 gap-2">
              <Tabs
                mode="tablist"
                :tabs="clientTabs"
                :model-value="selectedClient"
                aria-label="AI client setup"
                @update:model-value="selectedClient = $event as Client"
              />
              <div class="min-w-0 max-w-full" role="tabpanel">
                <div class="flex items-center justify-end rounded-t-md border border-b-0 border-border-subtle bg-surface-overlay px-2 py-1.5" role="toolbar" aria-label="Snippet actions">
                  <button type="button" class="k-btn k-btn--ghost h-8 px-2.5 text-[11px]" :aria-busy="pendingField === 'snippet' || undefined" @click="copySnippet">
                    <Loader2 v-if="pendingField === 'snippet'" class="h-3.5 w-3.5 animate-spin" :stroke-width="2" aria-hidden="true" />
                    {{ copiedField === 'snippet' ? 'Copied with your token' : 'Copy with my token' }}
                  </button>
                </div>
                <pre class="block w-full min-w-0 max-w-full overflow-x-auto whitespace-pre rounded-b-md border border-t-0 border-border-subtle bg-surface-overlay p-3 font-mono text-[12px] leading-relaxed text-text-secondary"><code>{{ displaySnippet }}</code></pre>
                <InlineNotification v-if="copyErrors.snippet" tone="error" :message="copyErrors.snippet" class="mt-2" />
              </div>
            </div>
            <p class="text-[11px] text-text-muted">Your token is masked and put in only on copy. It expires with your sign-in; a program that keeps running wants a token of the workspace, below.</p>
          </div>
        </ResourceSectionCard>

        <ResourceSectionCard id="mcp-tokens" eyebrow="Credentials" title="Tokens" description="Long-lived credentials for programs. A token acts in this workspace alone, with the add-ons' APIs and nothing else.">
          <div class="grid min-w-0 gap-3">
            <InlineNotification
              v-if="minted"
              tone="success"
              :title="`Token ${minted.name} is ready`"
              message="Copy it now. It is shown this once and cannot be read again."
              announce="auto"
            >
              <div class="mt-2 space-y-2">
                <CopyValue :value="minted.token" label="Copy the token" select-all />
                <pre class="overflow-x-auto rounded-md border border-border-subtle bg-surface-overlay p-3 font-mono text-[11px] leading-relaxed text-text-secondary"><code>{{ snippet(selectedClient, endpoint, minted.token, minted.name) }}</code></pre>
              </div>
            </InlineNotification>

            <form class="grid gap-3 sm:grid-cols-[1fr_2fr_auto] sm:items-end" @submit.prevent="createToken">
              <label class="block min-w-0">
                <span class="k-eyebrow">Name</span>
                <input v-model="name" class="k-input mt-1 w-full font-mono text-[12px]" placeholder="claude-laptop" autocomplete="off" spellcheck="false" :aria-invalid="!!nameProblem || undefined" />
              </label>
              <label class="block min-w-0">
                <span class="k-eyebrow">Description</span>
                <input v-model="description" class="k-input mt-1 w-full text-[12px]" placeholder="What uses it" maxlength="256" />
              </label>
              <button type="submit" class="k-btn k-btn--primary text-[12px]" :disabled="!canCreate">
                <Loader2 v-if="creating" class="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
                <Plus v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                Create token
              </button>
              <p v-if="nameProblem" class="text-[11px] text-danger sm:col-span-3" role="alert">{{ nameProblem }}</p>
            </form>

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
              empty-text="No tokens yet."
              @retry="loadTokens"
            >
              <template #name="{ row }">
                <span class="inline-flex items-center gap-2">
                  <KeyRound class="h-3.5 w-3.5 shrink-0 text-text-muted" :stroke-width="1.5" aria-hidden="true" />
                  <span class="font-medium text-text-primary">{{ row.name }}</span>
                </span>
              </template>
              <template #description="{ value }">
                <span class="text-text-secondary">{{ value || '—' }}</span>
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
          </div>
        </ResourceSectionCard>

        <ResourceSectionCard id="mcp-tools" eyebrow="Inventory" title="Add-ons &amp; tools" description="What the endpoint serves you right now, asked of it as you.">
          <template #actions>
            <span class="flex items-center gap-2 text-[11px] text-text-muted">
              <span v-if="!inventoryLoading && !inventoryError" class="inline-flex items-center gap-1.5 tabular-nums"><Wrench class="h-3 w-3" :stroke-width="2" aria-hidden="true" />{{ toolCount }} {{ toolCount === 1 ? 'tool' : 'tools' }}</span>
              <button type="button" class="k-btn k-btn--ghost h-8 px-2.5 text-[11px]" :disabled="inventoryLoading" :aria-busy="inventoryLoading || undefined" @click="loadInventory">
                <Loader2 v-if="inventoryLoading" class="h-3.5 w-3.5 animate-spin" :stroke-width="2" aria-hidden="true" />
                <RefreshCw v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                Refresh
              </button>
            </span>
          </template>
          <InlineNotification v-if="inventoryError" tone="error" title="Could not ask the endpoint" :message="inventoryError" announce="auto" action-label="Retry" :action-busy="inventoryLoading" @action="loadInventory" />
          <p v-else-if="inventoryLoading && rows.length === 0" class="text-[12px] text-text-muted" role="status">Asking the endpoint…</p>
          <p v-else-if="rows.length === 0" class="text-[12px] text-text-muted">No add-on is bound in this workspace yet. Bind one on the workspace page and its tools appear here.</p>
          <div v-else class="grid min-w-0 gap-2">
            <div v-for="row in rows" :key="row.addon.name" class="min-w-0 overflow-hidden rounded-md border border-border-subtle bg-surface-overlay">
              <button
                type="button"
                class="k-btn k-btn--ghost flex w-full flex-wrap items-center justify-between rounded-none border-0 bg-transparent p-3 text-left hover:bg-surface-hover"
                :aria-expanded="open.has(row.addon.name)"
                @click="toggle(row.addon.name)"
              >
                <span class="flex min-w-0 flex-wrap items-center gap-2">
                  <component :is="open.has(row.addon.name) ? ChevronDown : ChevronRight" class="h-3.5 w-3.5 shrink-0 text-text-muted" :stroke-width="2" aria-hidden="true" />
                  <span class="min-w-0 break-words text-[13px] font-semibold text-text-primary">{{ row.addon.name }}</span>
                  <StatusBadge :status="statusOf(row).label" :tone="statusOf(row).tone" />
                </span>
                <span class="flex shrink-0 items-center gap-1.5 text-[11px] tabular-nums text-text-muted">
                  <Wrench class="h-3 w-3" :stroke-width="2" aria-hidden="true" />{{ row.tools.length }} {{ row.tools.length === 1 ? 'tool' : 'tools' }}
                </span>
              </button>
              <div v-if="open.has(row.addon.name)" class="border-t border-border-subtle p-3.5" role="region" :aria-label="`${row.addon.name} tools`">
                <p v-if="row.addon.error" class="rounded-md border border-danger/30 bg-danger/5 p-2.5 text-[12px] text-danger [overflow-wrap:anywhere]">{{ row.addon.error }}</p>
                <p v-else-if="!row.addon.endpoint && row.tools.length === 0" class="text-[12px] text-text-muted">This add-on brings an API, not tools.</p>
                <p v-else-if="row.tools.length === 0" class="text-[12px] text-text-muted">This add-on serves no tools right now.</p>
                <ul v-if="row.tools.length" class="grid min-w-0 gap-1.5">
                  <li v-for="t in row.tools" :key="t.name" class="min-w-0 rounded-md bg-surface p-3 [overflow-wrap:anywhere]">
                    <p v-if="t.title && t.title !== t.name" class="text-[13px] font-medium text-text-primary">{{ t.title }}</p>
                    <code class="block font-mono text-[12px] text-text-secondary">{{ t.name }}</code>
                    <p v-if="t.description" class="mt-1 text-[12px] leading-relaxed text-text-secondary">{{ t.description }}</p>
                  </li>
                </ul>
              </div>
            </div>
          </div>
        </ResourceSectionCard>
      </div>
    </ResourcePage>
  </AppLayout>
</template>
