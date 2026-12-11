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
import { computed, ref, watch } from 'vue'
import { ArrowUpRight, ChevronDown, ExternalLink, Loader2, Plus, X } from 'lucide-vue-next'
import AddonLogo from '@/components/AddonLogo.vue'
import { addonExamples, addonOverviewSummary, addonTint } from '@/lib/addonsCatalog'
import type { AddonRow } from '@/lib/extensionsApi'
import type { MCPTool } from '@/lib/mcpApi'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import ResourceBackLink from '@/portalkit/ResourceBackLink.vue'
import StatusBadge from '@/portalkit/StatusBadge.vue'
import Tabs, { type PortalTabItem } from '@/portalkit/Tabs.vue'

const props = defineProps<{
  addon: AddonRow
  allAddons: readonly AddonRow[]
  backHref: string
  openPath: string
  canBind: boolean
  busy: boolean
  bindBlockedReason?: string
  unbindBlockedReason?: string
  boundDependents: readonly string[]
  tools: readonly MCPTool[]
  toolsLoading: boolean
  toolsError: string
  initialTab?: string
}>()

const emit = defineEmits<{
  back: []
  bind: [addon: AddonRow]
  unbind: [addon: AddonRow]
  selectAddon: [name: string]
  retryTools: []
}>()

const activeTab = ref('overview')
const toolsExpanded = ref(true)
const pagesExpanded = ref(true)

watch(
  () => [props.addon.name, props.initialTab] as const,
  ([, tab]) => {
    const allowed = ['overview', 'tools', 'dependencies']
    activeTab.value = tab && allowed.includes(tab) ? tab : 'overview'
  },
  { immediate: true },
)

const examples = computed(() => addonExamples(props.addon))
const overviewSummary = computed(() => addonOverviewSummary(props.addon, props.tools.length))

const dependencyRows = computed(() => {
  const byName = new Map(props.allAddons.map((item) => [item.name, item]))
  return props.addon.requires.map((name) => {
    const target = byName.get(name)
    return {
      name,
      displayName: target?.displayName ?? name,
      satisfied: !!target?.bound,
      exists: !!target,
    }
  })
})

const detailTabs = computed<PortalTabItem[]>(() => [
  { id: 'overview', label: 'Overview' },
  {
    id: 'tools',
    label: 'Tools',
    count: props.tools.length > 0 ? props.tools.length : undefined,
  },
  {
    id: 'dependencies',
    label: 'Dependencies',
    count: props.addon.requires.length > 0 ? props.addon.requires.length : undefined,
  },
])
</script>

<template>
  <div class="space-y-6">
    <div>
      <ResourceBackLink :href="backHref" @back="emit('back')">Add-ons</ResourceBackLink>
    </div>

    <!-- Header -->
    <div>
      <div class="flex flex-wrap items-center justify-between gap-4">
        <div class="flex min-w-0 items-center gap-3.5">
          <AddonLogo :logo="addon.logo" size="lg" :tint="addonTint(addon)" :active="addon.bound" />
          <div class="flex min-w-0 flex-wrap items-center gap-2.5">
            <h1 class="truncate text-xl font-semibold tracking-tight text-text-primary">
              {{ addon.displayName }}
            </h1>
            <StatusBadge v-if="addon.bound" status="Enabled" tone="success" />
          </div>
        </div>

        <div class="flex flex-wrap items-center gap-2">
          <router-link
            v-if="addon.bound && addon.hasUI"
            :to="openPath"
            class="k-btn k-btn--primary inline-flex items-center gap-1.5"
          >
            <span>Open</span>
            <ArrowUpRight class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
          </router-link>

          <a
            v-if="addon.docsURL"
            :href="addon.docsURL"
            target="_blank"
            rel="noopener noreferrer"
            class="k-btn k-btn--ghost inline-flex items-center gap-1 border border-border-default"
          >
            <span>Docs</span>
            <ExternalLink class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
          </a>

          <template v-if="canBind">
            <button
              v-if="!addon.bound"
              type="button"
              class="k-btn k-btn--primary inline-flex items-center gap-1.5"
              :disabled="busy || !!bindBlockedReason"
              :title="bindBlockedReason"
              :aria-busy="busy || undefined"
              @click="emit('bind', addon)"
            >
              <Loader2 v-if="busy" class="h-3.5 w-3.5 animate-spin" :stroke-width="2" aria-hidden="true" />
              <Plus v-else class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
              <span>{{ busy ? 'Enabling…' : 'Enable' }}</span>
            </button>

            <button
              v-else
              type="button"
              class="k-btn k-btn--ghost inline-flex items-center gap-1.5 border border-border-default text-danger hover:border-danger/40 hover:bg-danger-subtle"
              :disabled="busy || !!unbindBlockedReason"
              :title="unbindBlockedReason"
              :aria-busy="busy || undefined"
              @click="emit('unbind', addon)"
            >
              <Loader2 v-if="busy" class="h-3.5 w-3.5 animate-spin" :stroke-width="2" aria-hidden="true" />
              <X v-else class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
              <span>{{ busy ? 'Disabling…' : 'Disable' }}</span>
            </button>
          </template>
        </div>
      </div>

      <p v-if="addon.description" class="mt-3 text-sm text-text-secondary">
        {{ addon.description }}
      </p>
    </div>

    <InlineNotification
      v-if="!addon.bound && bindBlockedReason"
      tone="warning"
      title="Dependency required"
      :message="`${bindBlockedReason} before enabling ${addon.displayName}.`"
    />

    <InlineNotification
      v-if="addon.bound && unbindBlockedReason"
      tone="info"
      title="Required by other enabled add-ons"
      :message="`${addon.displayName} is required by ${boundDependents.join(', ')}. ${unbindBlockedReason} to disable it.`"
    />

    <!-- 3-row workflow examples panel (mirrors Screenshot 2) -->
    <div class="divide-y divide-border-subtle rounded-lg border border-border-subtle bg-surface-raised">
      <div
        v-for="(example, idx) in examples"
        :key="idx"
        class="flex items-center gap-3 px-4 py-3 text-xs text-text-primary sm:text-sm"
      >
        <AddonLogo :logo="addon.logo" size="xs" frameless :tint="addonTint(addon)" :active="true" />
        <span>{{ example }}</span>
      </div>
    </div>

    <!-- Sub-tabs -->
    <Tabs
      :tabs="detailTabs"
      :active="activeTab"
      variant="secondary"
      aria-label="Add-on details"
      @select="(id) => { activeTab = id }"
    />

    <!-- Overview tab -->
    <div v-if="activeTab === 'overview'" class="space-y-6">
      <p class="max-w-3xl text-sm leading-relaxed text-text-secondary">
        {{ overviewSummary }}
      </p>

      <!-- Collapsible MCP Tools (mirrors Commands accordion in Screenshot 2) -->
      <div>
        <button
          type="button"
          class="inline-flex items-center gap-2 py-1 text-sm font-semibold text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          :aria-expanded="toolsExpanded"
          @click="toolsExpanded = !toolsExpanded"
        >
          <span>MCP Tools</span>
          <span
            class="inline-flex h-5 min-w-5 items-center justify-center rounded-lg bg-surface-overlay px-1.5 font-sans text-[11px] font-medium leading-none tabular-nums"
            :class="tools.length > 0 ? 'text-text-secondary' : 'text-text-muted'"
          >
            {{ tools.length }}
          </span>
          <ChevronDown
            class="h-4 w-4 text-text-muted transition-transform"
            :class="{ '-rotate-90': !toolsExpanded }"
            :stroke-width="2"
            aria-hidden="true"
          />
        </button>

        <div v-if="toolsExpanded" class="mt-2.5 space-y-2.5">
          <InlineNotification
            v-if="toolsError && addon.bound"
            tone="warning"
            title="Could not discover MCP tools"
            :message="toolsError"
            action-label="Retry"
            action-busy-label="Retrying…"
            :action-busy="toolsLoading"
            @action="emit('retryTools')"
          />
          <p v-else-if="!addon.bound" class="text-xs text-text-muted">
            Enable {{ addon.displayName }} in this workspace to register and inspect its live MCP tools.
          </p>
          <p v-else-if="toolsLoading && !tools.length" class="text-xs text-text-muted">
            Discovering tools from workspace MCP endpoint&hellip;
          </p>
          <p v-else-if="!tools.length" class="text-xs text-text-muted">
            {{ addon.displayName }} does not expose MCP tools on the workspace endpoint.
          </p>
          <div
            v-else
            class="divide-y divide-border-subtle rounded-lg border border-border-subtle bg-surface-raised"
          >
            <div
              v-for="tool in tools"
              :key="tool.name"
              class="flex flex-col gap-1 px-4 py-3 sm:flex-row sm:items-baseline sm:gap-4"
            >
              <span class="flex-shrink-0 font-mono text-xs font-semibold text-text-primary sm:w-64">
                {{ tool.name }}
              </span>
              <span class="flex-1 text-xs text-text-secondary">
                {{ tool.description || tool.title || 'Workspace MCP tool' }}
              </span>
            </div>
          </div>
        </div>
      </div>

      <!-- Collapsible Workspace Pages -->
      <div v-if="addon.pages.length">
        <button
          type="button"
          class="inline-flex items-center gap-2 py-1 text-sm font-semibold text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
          :aria-expanded="pagesExpanded"
          @click="pagesExpanded = !pagesExpanded"
        >
          <span>Workspace Pages</span>
          <span
            class="inline-flex h-5 min-w-5 items-center justify-center rounded-lg bg-surface-overlay px-1.5 font-sans text-[11px] font-medium leading-none tabular-nums"
            :class="addon.pages.length > 0 ? 'text-text-secondary' : 'text-text-muted'"
          >
            {{ addon.pages.length }}
          </span>
          <ChevronDown
            class="h-4 w-4 text-text-muted transition-transform"
            :class="{ '-rotate-90': !pagesExpanded }"
            :stroke-width="2"
            aria-hidden="true"
          />
        </button>

        <div v-if="pagesExpanded" class="mt-2 flex flex-wrap gap-2">
          <span
            v-for="page in addon.pages"
            :key="page.path"
            class="rounded-md border border-border-subtle bg-surface-raised px-2.5 py-1 text-xs text-text-secondary"
          >
            {{ page.displayName }}
          </span>
        </div>
      </div>

      <!-- Bottom Metadata Grid -->
      <div class="grid grid-cols-2 gap-4 border-t border-border-subtle pt-5 sm:grid-cols-4">
        <div>
          <div class="text-xs text-text-muted">API Export</div>
          <div
            class="mt-1 truncate font-mono text-xs font-semibold text-text-primary"
            :title="addon.exportName || 'None'"
          >
            {{ addon.exportName || 'None' }}
          </div>
        </div>
        <div>
          <div class="text-xs text-text-muted">UI API Group</div>
          <div
            class="mt-1 truncate font-mono text-xs font-semibold text-text-primary"
            :title="addon.api.group ? `${addon.api.group}/${addon.api.version}` : 'None'"
          >
            {{ addon.api.group ? `${addon.api.group}/${addon.api.version}` : 'None' }}
          </div>
        </div>
        <div>
          <div class="text-xs text-text-muted">Surfaces</div>
          <div class="mt-1 flex flex-wrap gap-1.5">
            <span v-if="addon.hasUI" class="k-badge k-badge--muted k-badge--label font-mono">UI</span>
            <span v-if="addon.exportName" class="k-badge k-badge--muted k-badge--label font-mono">API</span>
            <span v-if="tools.length" class="k-badge k-badge--muted k-badge--label font-mono">MCP</span>
            <span v-if="!addon.hasUI && !addon.exportName && !tools.length" class="text-xs text-text-muted">—</span>
          </div>
        </div>
        <div>
          <div class="text-xs text-text-muted">Documentation</div>
          <div class="mt-1">
            <a
              v-if="addon.docsURL"
              :href="addon.docsURL"
              target="_blank"
              rel="noopener noreferrer"
              class="inline-flex items-center gap-1 text-xs font-medium text-accent underline-offset-2 hover:underline"
            >
              <span>Open docs</span>
              <ExternalLink class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />
            </a>
            <span v-else class="text-xs text-text-muted">—</span>
          </div>
        </div>
      </div>
    </div>

    <!-- Tools tab -->
    <div v-else-if="activeTab === 'tools'" class="space-y-3">
      <InlineNotification
        v-if="toolsError && addon.bound"
        tone="warning"
        title="Could not discover MCP tools"
        :message="toolsError"
        action-label="Retry"
        action-busy-label="Retrying…"
        :action-busy="toolsLoading"
        @action="emit('retryTools')"
      />

      <div
        v-if="!addon.bound"
        class="rounded-lg border border-border-subtle bg-surface-raised p-6 text-sm text-text-secondary"
      >
        Enable {{ addon.displayName }} in this workspace to inspect its live MCP tools.
      </div>

      <div
        v-else-if="toolsLoading && !tools.length"
        class="rounded-lg border border-border-subtle bg-surface-raised p-6 text-sm text-text-secondary"
      >
        Discovering tools from workspace MCP endpoint&hellip;
      </div>

      <div
        v-else-if="!tools.length && !toolsError"
        class="rounded-lg border border-border-subtle bg-surface-raised p-6 text-sm text-text-secondary"
      >
        {{ addon.displayName }} does not expose MCP tools in this workspace.
      </div>

      <div
        v-else-if="tools.length"
        class="divide-y divide-border-subtle rounded-lg border border-border-subtle bg-surface-raised"
      >
        <div
          v-for="tool in tools"
          :key="tool.name"
          class="px-4 py-3.5"
        >
          <div class="flex flex-wrap items-center gap-2">
            <span class="font-mono text-xs font-semibold text-text-primary">{{ tool.name }}</span>
            <span v-if="tool.title" class="text-xs text-text-muted">· {{ tool.title }}</span>
          </div>
          <p v-if="tool.description" class="mt-1 text-xs text-text-secondary">
            {{ tool.description }}
          </p>
        </div>
      </div>
    </div>

    <!-- Dependencies tab -->
    <div v-else-if="activeTab === 'dependencies'" class="space-y-5">
      <div>
        <h2 class="mb-2 text-xs font-semibold uppercase tracking-wider text-text-secondary">
          Required add-ons
        </h2>
        <p v-if="!dependencyRows.length" class="text-xs text-text-muted">
          No add-on dependencies required.
        </p>
        <div
          v-else
          class="divide-y divide-border-subtle rounded-lg border border-border-subtle bg-surface-raised"
        >
          <div
            v-for="dep in dependencyRows"
            :key="dep.name"
            class="flex flex-wrap items-center justify-between gap-3 px-4 py-3"
          >
            <div class="flex items-center gap-2.5">
              <span class="text-xs font-semibold text-text-primary">{{ dep.displayName }}</span>
              <StatusBadge
                :status="dep.satisfied ? 'Enabled' : 'Not enabled'"
                :tone="dep.satisfied ? 'success' : 'warning'"
              />
            </div>
            <button
              v-if="dep.exists"
              type="button"
              class="text-xs font-medium text-accent underline-offset-2 hover:underline"
              @click="emit('selectAddon', dep.name)"
            >
              View {{ dep.displayName }}
            </button>
          </div>
        </div>
      </div>

      <div v-if="boundDependents.length">
        <h2 class="mb-2 text-xs font-semibold uppercase tracking-wider text-text-secondary">
          Required by enabled add-ons
        </h2>
        <div class="flex flex-wrap gap-2">
          <span
            v-for="depName in boundDependents"
            :key="depName"
            class="rounded-md border border-border-subtle bg-surface-raised px-2.5 py-1 text-xs text-text-secondary"
          >
            {{ depName }}
          </span>
        </div>
      </div>
    </div>
  </div>
</template>
