<script setup lang="ts">
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import { Check, ChevronRight, ExternalLink, Search, X } from 'lucide-vue-next'
import { computed, nextTick, ref, watch } from 'vue'
import { aiPageHref, followAddonLink, type ApiClient } from '../api'
import ConfigSaveFeedback from '../components/ConfigSaveFeedback.vue'
import type { AppStore } from '../store'
import type { Agent, ToolConnection } from '../types'
import { useAgentConfig } from '../vue/useAgentConfig'

const props = defineProps<{
  store: AppStore
  api: ApiClient
  name: string
}>()

const {
  domID,
  agent,
  toolSlice,
  toolConnections,
  harnessStored,
  saveState,
  feedbackStatus,
  toolEnabled,
  isUserScopedOAuth,
  toolAuthNote,
  toolReadyCondition,
  approvalDrafts,
  approvalsDirty,
  setToolLinked,
  setToolBackground,
  toolApprovalState,
  toolApprovalMode,
  setToolApprovalMode,
  saveApprovals,
} = useAgentConfig({
  store: () => props.store,
  api: () => props.api,
  name: () => props.name,
})

const searchQuery = ref('')
const searchInput = ref<HTMLInputElement | null>(null)
const chatApprovalInput = ref<HTMLInputElement | null>(null)
const customPatternsOpen = ref(false)
watch([() => props.store, () => props.name], () => {
  customPatternsOpen.value = false
}, { flush: 'sync' })
watch(approvalsDirty, (dirty) => {
  if (dirty) customPatternsOpen.value = true
}, { immediate: true })

function openCustomPatterns(): void {
  customPatternsOpen.value = true
  void nextTick(() => chatApprovalInput.value?.focus())
}

const APPROVAL_OPTIONS: readonly { id: 'allow' | 'ask'; label: string }[] = [
  { id: 'allow', label: 'Allow' },
  { id: 'ask', label: 'Ask' },
]

function onApprovalKeydown(event: KeyboardEvent, current: Agent, connectionName: string): void {
  if (saveState.tools.status === 'pending') return
  let delta = 0
  if (event.key === 'ArrowRight' || event.key === 'ArrowDown') delta = 1
  else if (event.key === 'ArrowLeft' || event.key === 'ArrowUp') delta = -1
  else return
  event.preventDefault()
  const activeMode = toolApprovalMode(current, connectionName)
  const index = APPROVAL_OPTIONS.findIndex(item => item.id === activeMode)
  const nextIndex = (index + delta + APPROVAL_OPTIONS.length) % APPROVAL_OPTIONS.length
  const nextMode = APPROVAL_OPTIONS[nextIndex].id
  setToolApprovalMode(current, connectionName, nextMode)
  const group = (event.currentTarget as HTMLElement | null)?.parentElement
  void nextTick(() => {
    group?.querySelectorAll<HTMLButtonElement>('[role="radio"]')[nextIndex]?.focus()
  })
}
function clearSearch(): void {
  searchQuery.value = ''
  searchInput.value?.focus()
}

function toolAuthLabel(connection: ToolConnection): string {
  return toolAuthNote(connection)
}

function isBackgroundDisabled(agent: Agent, connection: ToolConnection): boolean {
  return saveState.tools.status === 'pending'
    || (!toolEnabled(agent, connection.metadata.name) && !toolEnabled(agent, connection.metadata.name, true))
    || (isUserScopedOAuth(connection) && !toolEnabled(agent, connection.metadata.name, true))
}

const agentAutonomy = computed(() => agent.value?.spec.autonomy || 'ask')

const customPatternCount = computed(() => {
  const split = (s: string) => s.split(/[,\n]/).map(p => p.trim()).filter(Boolean)
  return split(approvalDrafts.interactive).length + split(approvalDrafts.background).length
})

const filteredConnections = computed(() => {
  const q = searchQuery.value.trim().toLocaleLowerCase()
  if (!q) return toolConnections.value
  return toolConnections.value.filter(conn =>
    (conn.spec.displayName || '').toLocaleLowerCase().includes(q)
    || conn.metadata.name.toLocaleLowerCase().includes(q)
    || (conn.spec.type || '').toLocaleLowerCase().includes(q),
  )
})

const toolColumns = [
  { key: 'name', label: 'Tool connection', primary: true },
  { key: 'type', label: 'Type' },
  { key: 'chat', label: 'Chat', align: 'center' as const },
  { key: 'background', label: 'Background', align: 'center' as const },
  { key: 'approval', label: 'Approval', align: 'end' as const },
]

const toolRows = computed(() => filteredConnections.value.map(connection => ({ id: connection.metadata.name, connection })))
</script>

<template>
  <LoadingSkeleton v-if="!agent" label="Loading tools…" />
  <div v-else class="agents-manage-stack">
    <ResourceSectionCard
      v-if="harnessStored"
      eyebrow="Permissions"
      title="Tool connections"
      description="Coding harness agents manage their own local tools."
    >
      <InlineNotification
        tone="warning"
        title="Agent tool grants do not apply"
        message="This agent uses the coding harness’s own tools. Switch to Model in Settings under Runtime to manage workspace tool connections."
      />
    </ResourceSectionCard>

    <template v-else>
      <ResourceSectionCard
        eyebrow="Permissions"
        title="Tool connections"
        description="Toggle access for chat and background runs. Changes save instantly."
      >
        <template #actions>
          <a
            class="k-btn k-btn--ghost"
            :href="aiPageHref(api.ctx, 'tools')"
            @click="followAddonLink(api.ctx, 'ai', 'tools', $event)"
          >
            Manage in AI <ExternalLink :size="14" aria-hidden="true" />
          </a>
        </template>

        <div v-if="toolConnections.length" class="agents-console-toolbar">
          <label class="k-ai-search k-ai-search--clearable">
            <Search class="k-ai-search__icon" :stroke-width="1.75" aria-hidden="true" />
            <input
              ref="searchInput"
              v-model="searchQuery"
              type="search"
              class="k-input k-ai-search__input"
              placeholder="Search tool connections"
              :aria-label="`Search tool connections for ${name}`"
            />
            <button
              v-if="searchQuery"
              type="button"
              class="k-ai-search__clear"
              aria-label="Clear tool search"
              @click="clearSearch"
            >
              <X :stroke-width="1.75" aria-hidden="true" />
            </button>
          </label>
          <span v-if="agentAutonomy === 'suggest'" class="agents-hint">Approval policy is <strong>Suggest</strong> — every tool call waits for approval.</span>
          <span v-else-if="agentAutonomy === 'auto'" class="agents-hint">Approval policy is <strong>Auto</strong> — tools run without prompting.</span>
        </div>

        <ConfigSaveFeedback :id="domID('agent-tools-save-feedback')" action="tool access" :status="feedbackStatus('tools')" :error="saveState.tools.error" />
        <p :id="domID('agent-background-permission-hint')" class="agents-hint">
          Enable Chat before granting Background access. Per-user OAuth connections stay interactive-only.
        </p>

        <InlineNotification
          v-if="toolSlice.error && !toolSlice.hasSnapshot"
          tone="error"
          title="Could not load tool connections"
          :message="toolSlice.error"
          action-label="Retry"
          action-busy-label="Retrying…"
          :action-busy="toolSlice.loading"
          @action="store.refresh('toolConnections')"
        />
        <LoadingSkeleton v-else-if="!toolSlice.hasSnapshot" label="Loading tool connections…" compact />
        <template v-else>
          <InlineNotification
            v-if="toolSlice.error"
            tone="warning"
            :message="`Showing the last loaded connections. ${toolSlice.error}`"
            action-label="Retry"
            action-busy-label="Retrying…"
            :action-busy="toolSlice.loading"
            @action="store.refresh('toolConnections')"
          />
          <ResourceTable
            v-if="filteredConnections.length"
            class="agents-console-table"
            variant="simple"
            appearance="workbench"
            :loaded="true"
            :interactive="false"
            aria-label="Tool connection permissions"
            :aria-describedby="domID('agent-background-permission-hint')"
            row-key="id"
            :columns="toolColumns"
            :rows="toolRows"
          >
            <template #name="{ row }">
              <div class="agents-console-table__primary">
                <span>{{ (row.connection as ToolConnection).spec.displayName || (row.connection as ToolConnection).metadata.name }}</span>
                <span v-if="toolReadyCondition(row.connection as ToolConnection)?.status === 'False'" class="agents-hint agents-warn-inline">
                  {{ toolReadyCondition(row.connection as ToolConnection)?.message || 'Not ready.' }}
                  <a class="k-dashboard-action" :href="aiPageHref(api.ctx, `tools/${encodeURIComponent((row.connection as ToolConnection).metadata.name)}`)" @click="followAddonLink(api.ctx, 'ai', `tools/${encodeURIComponent((row.connection as ToolConnection).metadata.name)}`, $event)">Configure in AI</a>
                </span>
              </div>
            </template>
            <template #type="{ row }">
              <span class="k-badge k-badge--muted k-badge--label">{{ toolAuthLabel(row.connection as ToolConnection) }}</span>
            </template>
            <template #chat="{ row }">
              <div class="agents-console-switch-cell">
                <button
                  type="button"
                  class="k-toggle"
                  role="switch"
                  :aria-checked="toolEnabled(agent, (row.connection as ToolConnection).metadata.name)"
                  :aria-label="`Enable ${(row.connection as ToolConnection).spec.displayName || (row.connection as ToolConnection).metadata.name} in chat`"
                  :disabled="saveState.tools.status === 'pending'"
                  @click="setToolLinked(agent, (row.connection as ToolConnection).metadata.name, !toolEnabled(agent, (row.connection as ToolConnection).metadata.name))"
                >
                  <span class="k-toggle__knob" />
                </button>
              </div>
            </template>
            <template #background="{ row }">
              <div class="agents-console-switch-cell">
                <button
                  type="button"
                  class="k-toggle"
                  role="switch"
                  :aria-checked="toolEnabled(agent, (row.connection as ToolConnection).metadata.name, true)"
                  :aria-label="`Enable ${(row.connection as ToolConnection).spec.displayName || (row.connection as ToolConnection).metadata.name} in background`"
                  :disabled="isBackgroundDisabled(agent, row.connection as ToolConnection)"
                  :title="isUserScopedOAuth(row.connection as ToolConnection) ? 'Per-user OAuth connections require an interactive signed-in user and cannot run in background.' : !toolEnabled(agent, (row.connection as ToolConnection).metadata.name) ? 'Enable Chat access first' : undefined"
                  @click="setToolBackground(agent, (row.connection as ToolConnection).metadata.name, !toolEnabled(agent, (row.connection as ToolConnection).metadata.name, true))"
                >
                  <span class="k-toggle__knob" />
                </button>
              </div>
            </template>
            <template #approval="{ row }">
              <div class="agents-console-approval-cell">
                <template v-if="!toolEnabled(agent, (row.connection as ToolConnection).metadata.name)">
                  <span class="muted" aria-label="Off">—</span>
                </template>
                <span v-else-if="agentAutonomy === 'suggest'" class="agents-approval-note">Always ask</span>
                <span v-else-if="agentAutonomy === 'auto'" class="agents-approval-note">Auto</span>
                <span
                  v-else-if="toolApprovalState(agent, (row.connection as ToolConnection).metadata.name) === 'global-ask'"
                  class="agents-approval-note"
                  title="Global * rule is set in Custom approval patterns"
                >Ask (global *)</span>
                <button
                  v-else-if="toolApprovalState(agent, (row.connection as ToolConnection).metadata.name) === 'custom'"
                  type="button"
                  class="k-btn k-btn--ghost agents-approval-custom-btn"
                  title="Managed by custom rules in Custom approval patterns"
                  @click="openCustomPatterns"
                >
                  Custom rules
                </button>
                <template v-else>
                  <div
                    class="agents-segmented agents-segmented--compact"
                    role="radiogroup"
                    :aria-label="`Approval mode for ${(row.connection as ToolConnection).spec.displayName || (row.connection as ToolConnection).metadata.name}`"
                  >
                    <button
                      v-for="option in APPROVAL_OPTIONS"
                      :key="option.id"
                      type="button"
                      role="radio"
                      class="agents-segmented__btn"
                      :class="{ 'is-active': toolApprovalMode(agent, (row.connection as ToolConnection).metadata.name) === option.id }"
                      :tabindex="toolApprovalMode(agent, (row.connection as ToolConnection).metadata.name) === option.id ? 0 : -1"
                      :aria-checked="toolApprovalMode(agent, (row.connection as ToolConnection).metadata.name) === option.id"
                      :aria-disabled="saveState.tools.status === 'pending' || undefined"
                      @click="saveState.tools.status !== 'pending' && setToolApprovalMode(agent, (row.connection as ToolConnection).metadata.name, option.id)"
                      @keydown="onApprovalKeydown($event, agent, (row.connection as ToolConnection).metadata.name)"
                    >
                      {{ option.label }}
                    </button>
                  </div>
                </template>
              </div>
            </template>
          </ResourceTable>
          <p v-else-if="toolConnections.length && searchQuery.trim()" class="agents-hint" role="status">
            No tool connections match “{{ searchQuery.trim() }}”.
          </p>
          <p v-else class="agents-hint">
            No tool connections yet — add a GitHub, HTTP, MCP or web-search connection
            <a class="k-dashboard-action" :href="aiPageHref(api.ctx, 'tools')" @click="followAddonLink(api.ctx, 'ai', 'tools', $event)">in AI</a>.
          </p>
        </template>
      </ResourceSectionCard>

      <details
        class="k-card agents-advanced-disclosure"
        :open="customPatternsOpen"
        @toggle="customPatternsOpen = ($event.target as HTMLDetailsElement).open"
      >
        <summary class="agents-advanced-disclosure__summary">
          <span class="agents-advanced-disclosure__title">
            <ChevronRight :size="15" :stroke-width="2" class="agents-advanced-disclosure__chevron" aria-hidden="true" />
            Custom approval patterns (Advanced)
          </span>
          <span class="agents-advanced-disclosure__meta">
            {{ customPatternCount ? `${customPatternCount} ${customPatternCount === 1 ? 'pattern' : 'patterns'}` : 'None' }}
          </span>
        </summary>
        <div class="agents-advanced-disclosure__body">
          <div class="agents-console-form">
            <p class="agents-hint">
              With approval policy <strong>Ask</strong>, calls matching a glob wait for review: a tool name, <code>prefix*</code>, <code>*</code>, or <code>&lt;connection&gt;:&lt;tool&gt;</code>. Separate patterns with commas.
            </p>
            <div class="agents-grid2">
              <label>
                <span :id="domID('agent-approval-chat-label')">In chat</span>
                <input ref="chatApprovalInput" v-model="approvalDrafts.interactive" class="k-input mono" placeholder="github:*" :aria-labelledby="domID('agent-approval-chat-label')" />
              </label>
              <label>
                <span :id="domID('agent-approval-bg-label')">In background</span>
                <input v-model="approvalDrafts.background" class="k-input mono" placeholder="github:*" :aria-labelledby="domID('agent-approval-bg-label')" />
              </label>
            </div>
            <div class="agents-form-actions">
              <button
                class="k-btn k-btn--primary"
                type="button"
                :disabled="saveState.tools.status === 'pending' || !approvalsDirty"
                :aria-busy="saveState.tools.status === 'pending' ? 'true' : undefined"
                @click="saveApprovals"
              >
                <Check :size="14" :stroke-width="1.75" aria-hidden="true" />
                {{ saveState.tools.status === 'pending' ? 'Saving rules…' : 'Save rules' }}
              </button>
            </div>
          </div>
        </div>
      </details>
    </template>
  </div>
</template>
