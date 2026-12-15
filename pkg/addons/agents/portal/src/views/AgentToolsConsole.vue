<script setup lang="ts">
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import { Check, ExternalLink } from 'lucide-vue-next'
import { aiPageHref, followAddonLink, type ApiClient } from '../api'
import ConfigSaveFeedback from '../components/ConfigSaveFeedback.vue'
import type { AppStore } from '../store'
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
  saveApprovals,
} = useAgentConfig({
  store: () => props.store,
  api: () => props.api,
  name: () => props.name,
})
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
        message="This agent uses the coding harness’s own tools. Switch to Model in Config under Runtime configuration to manage workspace tool connections."
      />
    </ResourceSectionCard>

    <template v-else>
      <ResourceSectionCard
        eyebrow="Permissions"
        title="Tool connections"
        description="Choose which tool connections are available in chat and background runs from schedules and triggers. Changes save automatically."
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

        <ConfigSaveFeedback :id="domID('agent-tools-save-feedback')" action="tool access" :status="feedbackStatus('tools')" :error="saveState.tools.error" />
        <p :id="domID('agent-background-permission-hint')" class="agents-hint">
          To grant background access, first allow the tool in chat. Existing background-only access can still be removed. Per-user OAuth connections require an interactive signed-in user and cannot run in background. Memory, asking you, skills and the web are always available; other add-ons’ tools come with the workspace-tools role.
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
          <div v-if="toolConnections.length" class="k-table agents-console-table">
            <table aria-label="Tool connection permissions" :aria-describedby="domID('agent-background-permission-hint')">
              <thead>
                <tr>
                  <th scope="col">Tool connection</th>
                  <th scope="col">Type</th>
                  <th scope="col">Interactive chat</th>
                  <th scope="col">Background runs</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="connection in toolConnections" :key="connection.metadata.name">
                  <th scope="row" class="agents-console-table__primary">
                    {{ connection.spec.displayName || connection.metadata.name }}
                    <span v-if="toolReadyCondition(connection)?.status === 'False'" class="agents-hint agents-warn-inline">
                      {{ toolReadyCondition(connection)?.message || 'Not ready.' }}
                      <a class="k-dashboard-action" :href="aiPageHref(api.ctx, `tools/${encodeURIComponent(connection.metadata.name)}`)" @click="followAddonLink(api.ctx, 'ai', `tools/${encodeURIComponent(connection.metadata.name)}`, $event)">Configure in AI</a>
                    </span>
                  </th>
                  <td><span class="k-badge k-badge--muted k-badge--label">{{ toolAuthNote(connection) }}</span></td>
                  <td>
                    <label class="agents-console-check k-checkbox-hit">
                      <input
                        class="k-checkbox"
                        type="checkbox"
                        :aria-label="`Allow in chat: ${connection.spec.displayName || connection.metadata.name}`"
                        :checked="toolEnabled(agent, connection.metadata.name)"
                        :disabled="saveState.tools.status === 'pending'"
                        @change="setToolLinked(agent, connection.metadata.name, ($event.target as HTMLInputElement).checked)"
                      />
                      <span>{{ toolEnabled(agent, connection.metadata.name) ? 'Allowed' : 'Off' }}</span>
                    </label>
                  </td>
                  <td>
                    <label class="agents-console-check k-checkbox-hit">
                      <input
                        class="k-checkbox"
                        type="checkbox"
                        :aria-label="`Allow in background: ${connection.spec.displayName || connection.metadata.name}`"
                        :checked="toolEnabled(agent, connection.metadata.name, true)"
                        :disabled="saveState.tools.status === 'pending' || (!toolEnabled(agent, connection.metadata.name) && !toolEnabled(agent, connection.metadata.name, true)) || (isUserScopedOAuth(connection) && !toolEnabled(agent, connection.metadata.name, true))"
                        :title="isUserScopedOAuth(connection) ? 'Per-user OAuth connections require an interactive signed-in user and cannot run in background.' : undefined"
                        @change="setToolBackground(agent, connection.metadata.name, ($event.target as HTMLInputElement).checked)"
                      />
                      <span>{{ toolEnabled(agent, connection.metadata.name, true) ? 'Allowed' : isUserScopedOAuth(connection) ? 'Interactive only' : toolEnabled(agent, connection.metadata.name) ? 'Off' : 'Enable chat first' }}</span>
                    </label>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
          <p v-else class="agents-hint">
            No tool connections yet — add a GitHub, HTTP, MCP or web-search connection
            <a class="k-dashboard-action" :href="aiPageHref(api.ctx, 'tools')" @click="followAddonLink(api.ctx, 'ai', 'tools', $event)">in AI</a>.
          </p>
        </template>
      </ResourceSectionCard>

      <ResourceSectionCard
        eyebrow="Safety"
        title="Approval rules"
        description="With autonomy Ask, a call matching one of these waits for your approval: a tool name, prefix*, *, or <connection>:<tool> / <connection>:*. Separate patterns with commas."
      >
        <div class="agents-console-form">
          <div class="agents-grid2">
            <label>
              <span :id="domID('agent-approval-chat-label')">In chat</span>
              <input v-model="approvalDrafts.interactive" class="k-input" placeholder="github:*" :aria-labelledby="domID('agent-approval-chat-label')" />
            </label>
            <label>
              <span :id="domID('agent-approval-bg-label')">In background</span>
              <input v-model="approvalDrafts.background" class="k-input" placeholder="github:*" :aria-labelledby="domID('agent-approval-bg-label')" />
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
              <Check :stroke-width="1.75" aria-hidden="true" />
              {{ saveState.tools.status === 'pending' ? 'Saving approval rules…' : 'Save approval rules' }}
            </button>
          </div>
        </div>
      </ResourceSectionCard>
    </template>
  </div>
</template>
