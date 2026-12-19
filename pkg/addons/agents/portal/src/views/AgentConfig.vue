<script setup lang="ts">
// An agent's configuration: v1's Config pane, section by section, on the v2
// Agent spec. Each section saves on its own (a merge patch of the fields it
// owns) and says whether it is saved; tool grants save as they are toggled.
// The tools and automation sections teleport into their workbench tabs.
//
// Gone from v1 with the v2 API: budgets, toolsets, tool families and
// built-in capabilities, the run-output setting, and model credentials
// (Models are the ai add-on's now). New: the agent's identity (its
// ServiceAccount, and granting it what it uses) and memory. Delegates and
// self-configuration are AgentDelegationConfig's.
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ConditionsPanel from '@portal/portalkit/ConditionsPanel.vue'
import CopyValue from '@portal/portalkit/CopyValue.vue'
import FormSelect from '@portal/portalkit/FormSelect.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import AIWorkbenchPane from '@portal/agentkit/AIWorkbenchPane.vue'
import { Check, ChevronRight, Circle, ExternalLink, Plus, Send, Star, Trash2, X } from 'lucide-vue-next'
import { computed } from 'vue'
import { APP_BUILDER_ROLE, aiPageHref, edgesPageHref, followAddonLink, type ApiClient } from '../api'
import ConfigSaveFeedback from '../components/ConfigSaveFeedback.vue'
import SecretHandoff from '../components/SecretHandoff.vue'
import type { Route } from '../routes'
import type { AppStore } from '../store'
import type { Agent, ToolConnection } from '../types'
import { AUTONOMY_MODES, BACKEND_MODES, WORKSPACE_PERMISSION_LEVELS, useAgentConfig } from '../vue/useAgentConfig'
import AgentsWorkbenchSection from './AgentsWorkbenchSection.vue'
import AgentDelegationConfig from '../components/AgentDelegationConfig.vue'
import Automation from './Automation.vue'

const props = withDefaults(defineProps<{
  store: AppStore
  api: ApiClient
  name: string
  /** Move the tools and automation sections into AgentDetail workbench panels. */
  workbenchSections?: boolean
  automationActive?: boolean
}>(), { workbenchSections: false, automationActive: true })
const emit = defineEmits<{ navigate: [route: Route, mode?: 'push' | 'replace'] }>()

const {
  domID,
  executionSummary,
  displayName,
  description,
  systemPrompt,
  modelRef,
  backgroundModel,
  fallbacks,
  backendType,
  harnessEdge,
  harnessCredential,
  harnessAdditionalModels,
  availableHarnessModels,
  harnessAdditionalModelOptions,
  missingHarnessAdditionalModels,
  addHarnessModel,
  removeHarnessModel,
  harnessBackgroundModel,
  harnessBackgroundOptions,
  harnessWorkspace,
  harnessGitHubConnection,
  harnessError,
  autonomy,
  maxToolTurns,
  timeoutSeconds,
  memoryEnabled,
  maxNotes,
  channels,
  channelError,
  slackRequestURL,
  workspacePermissions,
  formHydrated,
  executionSettingsOpen,
  saveState,
  agent,
  agentReadState,
  modelSlice,
  toolSlice,
  channelSlice,
  edgeSlice,
  chatModelList,
  harnessModelList,
  toolConnections,
  channelObjects,
  harnessStored,
  modelBacked,
  missingModel,
  missingFallbacks,
  unreadyFallbacks,
  fallbackStatusMessage,
  availableFallbacks,
  credentialOptions,
  backgroundOptions,
  fallbackOptions,
  fallbackSummary,
  edgeOptions,
  selectedEdge,
  selectedEdgePermissionMode,
  selectedEdgePath,
  harnessAutoCapped,
  harnessCredentialOptions,
  workspaceOptions,
  selectedHarness,
  harnessWarning,
  githubConnectionOptions,
  channelOptions,
  backendCondition,
  backendReadinessStale,
  backendSummary,
  policySummary,
  personaDirty,
  modelDirty,
  policyDirty,
  backendDirty,
  channelsDirty,
  feedbackStatus,
  feedbackDescription,
  savePersona,
  saveModel,
  addFallback,
  removeFallback,
  maxToolTurnsError,
  timeoutSecondsError,
  maxNotesError,
  policyInvalid,
  savePolicy,
  saveBackend,
  toolEnabled,
  isUserScopedOAuth,
  toolAuthNote,
  toolReadyCondition,
  approvalDrafts,
  setToolLinked,
  setToolBackground,
  saveApprovals,
  addChannel,
  removeChannel,
  patchChannelRow,
  setPrimaryChannel,
  saveChannels,
  inboundState,
  enableInbound,
  testChannel,
  serviceAccount,
  identityCondition,
  grantEdge,
  usesDenied,
  access,
  accessError,
  accessLoading,
  revoking,
  loadAccess,
  missingUses,
  roleUpdating,
  roleFeedback,
  workspaceAccessBadge,
  appBuilderBadge,
  setAppBuilder,
  useLabel,
  managedByLabel,
  grantVia,
  revokeUse,
  revokeOwn,
  setWorkspacePermissions,
  conditionList,
} = useAgentConfig({
  store: () => props.store,
  api: () => props.api,
  name: () => props.name,
})

function toolAuthLabel(connection: ToolConnection): string {
  return toolAuthNote(connection)
}

function isBackgroundDisabled(agent: Agent, connection: ToolConnection): boolean {
  return saveState.tools.status === 'pending'
    || (!toolEnabled(agent, connection.metadata.name) && !toolEnabled(agent, connection.metadata.name, true))
    || (isUserScopedOAuth(connection) && !toolEnabled(agent, connection.metadata.name, true))
}

const accessTableRows = computed(() => {
  if (!access.value) return []
  const rows: Array<Record<string, unknown>> = []
  for (const use of access.value.uses) {
    if (!use.grants.length) {
      rows.push({
        id: `${use.resource}/${use.name}`,
        kind: 'ungranted',
        name: use.name,
        kindLabel: useLabel(use.resource),
      })
      continue
    }
    for (const grant of use.grants) {
      rows.push({
        id: `${use.resource}/${use.name}/${grant.binding}`,
        kind: 'grant',
        name: use.name,
        kindLabel: useLabel(use.resource),
        resource: use.resource,
        grant,
        reconciledBy: grant.reconciledBy ?? '',
        binding: grant.binding,
        revokeKey: `${use.resource}/${use.name}/${grant.binding}`,
        viaLabel: grantVia(grant, use.resource, use.name),
        onRevoke: () => revokeUse(use.resource, use.name, grant),
      })
    }
  }
  if (grantEdge.value) {
    rows.push({
      id: `edge/${grantEdge.value}`,
      kind: 'edge',
      name: grantEdge.value,
      kindLabel: 'Machine and harness',
      edge: access.value.edge,
      edgeManagedBy: access.value.edgeManagedBy,
    })
  }
  return rows
})

const toolTableRows = computed(() => toolConnections.value.map(connection => ({ id: connection.metadata.name, connection })))
</script>

<template>
  <AIWorkbenchPane body-overflow="visible" class="agents-config-pane" title="Config" description="Edit this agent’s instructions, model, identity and operating settings.">
  <div v-if="!formHydrated && agentReadState.error" class="k-card agents-state agents-state-error" role="alert">
    Could not load configuration. {{ agentReadState.error }}
    <button class="k-btn k-btn--ghost" type="button" :disabled="agentReadState.loading" @click="store.refresh('agents')">{{ agentReadState.loading ? 'Retrying…' : 'Retry' }}</button>
  </div>
  <LoadingSkeleton v-else-if="!agent || !formHydrated" label="Loading configuration…" />
  <template v-else>
    <AgentsWorkbenchSection class="agents-config-sec" :heading-id="domID('agent-persona-heading')" title="Instructions">
      <textarea v-model="systemPrompt" class="k-input" rows="5" :aria-labelledby="domID('agent-persona-heading')" placeholder="Describe how this agent should help."></textarea>
      <details class="agents-setting-disclosure">
        <summary><span>Agent name and description</span><ChevronRight :size="16" aria-hidden="true" /></summary>
        <div class="agents-setting-disclosure__body">
          <label>Display name<input v-model="displayName" class="k-input" /></label>
          <label>Description<input v-model="description" class="k-input" placeholder="What this agent is for — shown to you, not to the model." /></label>
        </div>
      </details>
      <div class="agents-form-actions">
        <button class="k-btn k-btn--primary" type="button" :disabled="saveState.persona.status === 'pending'" :aria-busy="saveState.persona.status === 'pending' ? 'true' : undefined" :aria-describedby="feedbackDescription('persona', personaDirty)" @click="savePersona"><Check :stroke-width="1.75" aria-hidden="true" /> {{ saveState.persona.status === 'pending' ? 'Saving persona…' : 'Save persona' }}</button>
        <ConfigSaveFeedback :id="domID('agent-persona-save-feedback')" action="persona" :status="feedbackStatus('persona', personaDirty)" :error="saveState.persona.error" />
      </div>
    </AgentsWorkbenchSection>

    <AgentsWorkbenchSection v-if="modelBacked" class="agents-config-sec" :heading-id="domID('agent-model-heading')" title="Default model" description="The Model interactive turns run on. Models are managed in the AI add-on.">
      <template v-if="modelSlice.hasSnapshot && modelSlice.errorStatus !== 403 && chatModelList.length" #actions>
        <a class="k-btn k-btn--ghost" :href="aiPageHref(api.ctx, 'models')" @click="followAddonLink(api.ctx, 'ai', 'models', $event)">Manage models in AI</a>
      </template>
      <InlineNotification
        v-if="modelSlice.errorStatus === 403"
        tone="warning"
        message="You may not list this workspace’s models. Ask a workspace administrator for access."
      />
      <div v-else-if="modelSlice.error && !modelSlice.hasSnapshot" class="agents-state agents-state-error" role="alert">
        <span>Could not load models. {{ modelSlice.error }}</span>
        <button class="k-btn k-btn--ghost secondary" type="button" :disabled="modelSlice.loading" @click="store.refresh('models')">{{ modelSlice.loading ? 'Retrying…' : 'Retry' }}</button>
      </div>
      <LoadingSkeleton v-else-if="!modelSlice.hasSnapshot" label="Loading models…" compact />
      <div v-else-if="modelSlice.error" class="agents-stale" role="status">
        Showing the last loaded models. {{ modelSlice.error }}
        <button class="k-btn k-btn--ghost secondary" type="button" :disabled="modelSlice.loading" @click="store.refresh('models')">{{ modelSlice.loading ? 'Retrying…' : 'Retry' }}</button>
      </div>
      <template v-if="modelSlice.hasSnapshot && modelSlice.errorStatus !== 403">
        <InlineNotification
          v-if="missingModel || !chatModelList.length"
          :id="domID('agent-model-unavailable')"
          tone="warning"
          :title="missingModel ? 'Selected model is unavailable' : 'Add a model to continue'"
        >
          <template v-if="missingModel">The configured model <code>{{ modelRef }}</code> is not in this workspace. </template>{{ chatModelList.length ? 'Choose a replacement below to restore this agent.' : 'Add a chat model in the AI add-on to restore this agent.' }}
        </InlineNotification>
        <label v-if="chatModelList.length">
          <span :id="domID('agent-model-credential-label')" class="sr-only">Default model</span>
          <FormSelect v-model="modelRef" :options="credentialOptions" :invalid="missingModel" :labelledby="domID('agent-model-credential-label')" :describedby="missingModel ? domID('agent-model-unavailable') : undefined" />
        </label>
        <div v-else class="agents-form-actions">
          <a class="k-btn k-btn--primary" :href="aiPageHref(api.ctx, 'create/model')" @click="followAddonLink(api.ctx, 'ai', 'create/model', $event)">Add a model <ExternalLink :size="14" aria-hidden="true" /></a>
        </div>
      </template>
      <details v-if="modelSlice.hasSnapshot && modelSlice.errorStatus !== 403 && chatModelList.length" class="agents-setting-disclosure">
        <summary>
          <span :id="domID('agent-background-model-label')">Background model</span>
          <span class="agents-setting-disclosure__value">{{ backgroundModel || 'Same as the default' }}</span>
          <ChevronRight :size="16" aria-hidden="true" />
        </summary>
        <div class="agents-setting-disclosure__body">
          <p class="agents-hint">Schedules, triggers and other unattended turns run on this model, often a cheaper one.</p>
          <FormSelect v-model="backgroundModel" :options="backgroundOptions" :labelledby="domID('agent-background-model-label')" />
        </div>
      </details>
      <details v-if="modelSlice.hasSnapshot && modelSlice.errorStatus !== 403" class="agents-setting-disclosure">
        <summary>
          <span :id="domID('agent-fallbacks-label')">Model fallbacks</span>
          <span class="agents-setting-disclosure__value">{{ fallbackSummary }}</span>
          <ChevronRight :size="16" aria-hidden="true" />
        </summary>
        <div class="agents-setting-disclosure__body">
          <p class="agents-hint">Fallbacks are tried in order when the model does not answer at all: an outage, a rate limit, a timeout.</p>
          <div v-if="fallbacks.length" class="agents-chiprow">
            <span v-for="(fallback, index) in fallbacks" :key="`${fallback}-${index}`" class="agents-chip" :title="fallbackStatusMessage(fallback) || undefined">
              {{ fallback }}{{ missingFallbacks.includes(fallback) ? ' — unavailable' : unreadyFallbacks.includes(fallback) ? ' — not ready' : '' }}
              <button class="k-icon-action agents-chip-x" :aria-label="`Remove fallback ${fallback}`" type="button" @click="removeFallback(index)"><X :stroke-width="1.75" aria-hidden="true" /></button>
            </span>
          </div>
          <FormSelect v-if="availableFallbacks.length" class="agents-addselect" :model-value="''" :options="fallbackOptions" :labelledby="domID('agent-fallbacks-label')" :describedby="fallbacks.length === 0 ? domID('agent-fallbacks-empty') : undefined" @update:model-value="addFallback" />
          <span v-if="fallbacks.length === 0" :id="domID('agent-fallbacks-empty')" class="agents-hint">None — a model failure fails the turn.</span>
        </div>
      </details>
      <div v-if="modelSlice.hasSnapshot && chatModelList.length && modelSlice.errorStatus !== 403" class="agents-form-actions">
        <p v-if="missingFallbacks.length" class="agents-hint" role="status">Open Model fallbacks and remove unavailable models before saving.</p>
        <button class="k-btn k-btn--primary" type="button" :disabled="saveState.model.status === 'pending' || missingModel || missingFallbacks.length > 0" :aria-busy="saveState.model.status === 'pending' ? 'true' : undefined" :aria-describedby="feedbackDescription('model', modelDirty)" @click="saveModel"><Check :stroke-width="1.75" aria-hidden="true" /> {{ saveState.model.status === 'pending' ? 'Saving model…' : 'Save model' }}</button>
        <ConfigSaveFeedback :id="domID('agent-model-save-feedback')" action="model" :status="feedbackStatus('model', modelDirty)" :error="saveState.model.error" />
      </div>
    </AgentsWorkbenchSection>

    <details class="agents-setting-disclosure">
      <summary>
        <h3>
          <span>Autonomy, memory &amp; limits</span>
          <span class="agents-setting-disclosure__value">{{ policySummary }}</span>
          <ChevronRight :size="16" aria-hidden="true" />
        </h3>
      </summary>
      <div class="agents-setting-disclosure__body">
        <p class="agents-setting-disclosure__description">How freely this agent acts, what it remembers, and how long one turn may run.</p>
        <fieldset class="agents-cap-fs" :aria-describedby="backendType === 'harness' ? domID('agent-harness-permission-policy') : undefined">
          <legend>Autonomy</legend>
          <p v-if="backendType === 'harness'" :id="domID('agent-harness-permission-policy')" class="agents-hint" role="status">
            Applies to workspace MCP tools and sets the coding harness’s requested permission mode (Suggest → default, Ask → acceptEdits, Auto → bypassPermissions). The edge’s harness permission ceiling<template v-if="selectedEdge"> (currently <code>{{ selectedEdgePermissionMode }}</code> on {{ selectedEdge.spec?.displayName || selectedEdge.metadata.name }})</template> still caps what the harness may run without asking.
          </p>
          <InlineNotification
            v-if="harnessAutoCapped"
            :id="domID('agent-harness-auto-capped')"
            tone="warning"
            title="Edge permission ceiling still requires approval"
          >
            {{ selectedEdge?.spec?.displayName || selectedEdge?.metadata.name }} is set to <code>acceptEdits</code>, so the coding harness will still prompt before shell commands and other tools even in Auto mode.
            <template v-if="selectedEdgePath">
              {{ ' ' }}<a class="k-dashboard-action" :href="edgesPageHref(api.ctx, selectedEdgePath)" @click="followAddonLink(api.ctx, 'edges', selectedEdgePath, $event)">Open edge harness permissions</a>
            </template>
          </InlineNotification>
          <div class="agents-radiocards">
            <label v-for="mode in AUTONOMY_MODES" :key="mode.id" class="agents-radiocard k-checkbox-hit" :class="{ sel: mode.id === autonomy }">
              <input class="k-checkbox" v-model="autonomy" type="radio" :name="domID('autonomy')" :value="mode.id" />
              <span class="agents-radiocard-t">{{ mode.label }}</span><span class="agents-radiocard-b">{{ mode.blurb }}</span>
            </label>
          </div>
        </fieldset>
        <div class="agents-fieldset">
          <span class="agents-fieldset-legend">Memory</span>
          <label class="agents-check k-checkbox-hit"><input v-model="memoryEnabled" class="k-checkbox" type="checkbox" /> Keep long-term memory notes</label>
          <label v-if="memoryEnabled"><span :id="domID('agent-max-notes-label')">Notes per turn</span><input v-model="maxNotes" class="k-input" inputmode="numeric" placeholder="blank = add-on default" :aria-labelledby="domID('agent-max-notes-label')" :aria-invalid="maxNotesError ? 'true' : undefined" /><span v-if="maxNotesError" class="agents-fielderr" role="alert">{{ maxNotesError }}</span></label>
          <p class="agents-hint">The agent saves, lists and forgets notes with its memory tools; up to this many go into each turn.</p>
        </div>
        <div class="agents-fieldset">
          <span class="agents-fieldset-legend">Limits</span>
          <div class="agents-grid2">
            <label v-if="!harnessStored"><span :id="domID('agent-max-tool-turns-label')">Max tool turns</span><input v-model="maxToolTurns" class="k-input" inputmode="numeric" placeholder="blank = engine default" :aria-labelledby="domID('agent-max-tool-turns-label')" :aria-invalid="maxToolTurnsError ? 'true' : undefined" :aria-describedby="domID('agent-max-tool-turns-hint')" /><span :id="domID('agent-max-tool-turns-hint')" class="agents-hint">How many tool-call rounds one turn may take before it stops (blank: 100 in chat and channels, 32 in background runs).</span><span v-if="maxToolTurnsError" class="agents-fielderr" role="alert">{{ maxToolTurnsError }}</span></label>
            <label><span :id="domID('agent-run-timeout-label')">Turn timeout (seconds)</span><input v-model="timeoutSeconds" class="k-input" inputmode="numeric" placeholder="blank = engine default" :aria-labelledby="domID('agent-run-timeout-label')" :aria-invalid="timeoutSecondsError ? 'true' : undefined" :aria-describedby="domID('agent-run-timeout-hint')" /><span :id="domID('agent-run-timeout-hint')" class="agents-hint">A turn that runs longer fails. Time spent waiting on you does not count.</span><span v-if="timeoutSecondsError" class="agents-fielderr" role="alert">{{ timeoutSecondsError }}</span></label>
          </div>
        </div>
        <div class="agents-form-actions">
          <button class="k-btn k-btn--primary" type="button" :disabled="saveState.policy.status === 'pending' || policyInvalid" :aria-busy="saveState.policy.status === 'pending' ? 'true' : undefined" :aria-describedby="feedbackDescription('policy', policyDirty)" @click="savePolicy"><Check :stroke-width="1.75" aria-hidden="true" /> {{ saveState.policy.status === 'pending' ? 'Saving policy…' : 'Save policy' }}</button>
          <ConfigSaveFeedback :id="domID('agent-policy-save-feedback')" action="autonomy, memory and limits" :status="feedbackStatus('policy', policyDirty)" :error="saveState.policy.error" />
        </div>
      </div>
    </details>

    <section class="agents-setting-region" :aria-labelledby="domID('agent-backend-heading')">
    <details class="agents-setting-disclosure" :open="executionSettingsOpen" @toggle="executionSettingsOpen = ($event.target as HTMLDetailsElement).open">
      <summary ref="executionSummary">
        <h3>
          <span :id="domID('agent-backend-heading')">Execution settings</span>
          <span class="agents-setting-disclosure__value">{{ backendSummary }}</span>
          <ChevronRight :size="16" aria-hidden="true" />
        </h3>
      </summary>
      <div class="agents-setting-disclosure__body">
        <p class="agents-setting-disclosure__description">Choose where this agent runs its turns.</p>
        <fieldset class="agents-cap-fs">
          <legend>Execution backend</legend>
          <div class="agents-radiocards">
            <label v-for="mode in BACKEND_MODES" :key="mode.id" class="agents-radiocard k-checkbox-hit" :class="{ sel: mode.id === backendType }">
              <input class="k-checkbox" v-model="backendType" type="radio" :name="domID('backend-type')" :value="mode.id" />
              <span class="agents-radiocard-t">{{ mode.label }}</span><span class="agents-radiocard-b">{{ mode.blurb }}</span>
            </label>
          </div>
        </fieldset>

        <template v-if="backendType === 'harness'">
          <InlineNotification
            v-if="edgeSlice.error && !edgeSlice.hasSnapshot"
            tone="error"
            action-label="Retry"
            action-busy-label="Retrying…"
            :action-busy="edgeSlice.loading"
            @action="store.refresh('edges')"
          >
            Could not load machines. {{ edgeSlice.error }}
          </InlineNotification>
          <LoadingSkeleton v-else-if="!edgeSlice.hasSnapshot" label="Loading machines…" compact />
          <template v-else>
            <InlineNotification
              v-if="edgeSlice.error"
              tone="warning"
              action-label="Retry"
              action-busy-label="Retrying…"
              :action-busy="edgeSlice.loading"
              @action="store.refresh('edges')"
            >
              Showing the last loaded machines. {{ edgeSlice.error }}
            </InlineNotification>
            <div class="agents-grid2">
              <div class="agents-form-field">
                <label :id="domID('agent-harness-edge-label')" :for="domID('agent-harness-edge-input')">Machine *</label>
                <FormSelect :id="domID('agent-harness-edge-input')" v-model="harnessEdge" :options="edgeOptions" :required="true" :labelledby="domID('agent-harness-edge-label')" :invalid="Boolean(harnessError) && !harnessEdge" :describedby="domID('agent-harness-edge-hint')" />
                <span :id="domID('agent-harness-edge-hint')" class="agents-hint" :class="{ 'agents-warn-inline': harnessWarning }">{{ harnessWarning || 'A Linux machine or a Mac connected with the edges add-on; it reports which harnesses are ready.' }}</span>
                <span v-if="edgeSlice.data.length === 0" class="agents-hint">No Linux machine or Mac in this workspace yet.
                  <a :href="edgesPageHref(api.ctx)" target="_blank" rel="noopener noreferrer" class="k-btn k-btn--ghost">Connect a machine (new tab)</a>
                  <button type="button" class="k-btn k-btn--ghost" :disabled="edgeSlice.loading" @click="store.refresh('edges')">{{ edgeSlice.loading ? 'Checking machines…' : 'Check again' }}</button>
                </span>
              </div>
              <div class="agents-form-field">
                <label :id="domID('agent-harness-credential-label')" :for="domID('agent-harness-credential-input')">Harness credential *</label>
                <FormSelect :id="domID('agent-harness-credential-input')" v-model="harnessCredential" :options="harnessCredentialOptions" :required="true" :labelledby="domID('agent-harness-credential-label')" :invalid="Boolean(harnessError) && Boolean(harnessEdge) && !harnessCredential" :describedby="domID('agent-harness-credential-hint')" />
                <span v-if="harnessModelList.length === 0" class="agents-hint">No harness credentials yet.
                  <a :href="aiPageHref(api.ctx, 'providers')" target="_blank" rel="noopener noreferrer" class="k-btn k-btn--ghost">Add a Claude Code, Codex, or Antigravity provider in AI (new tab)</a>
                  <button type="button" class="k-btn k-btn--ghost" :disabled="modelSlice.loading" @click="store.refresh('models'); store.refresh('modelProviders')">Check again</button>
                </span>
                <span :id="domID('agent-harness-credential-hint')" class="agents-hint">{{ selectedHarness ? `Runs ${selectedHarness} — decided by this credential’s provider.` : 'A claude-code Model means Claude Code; codex means Codex; antigravity means Antigravity.' }}</span>
              </div>
            </div>
            <div v-if="harnessCredential" class="agents-form-field">
              <label :id="domID('agent-harness-background-label')" :for="domID('agent-harness-background-input')">Background model</label>
              <FormSelect :id="domID('agent-harness-background-input')" v-model="harnessBackgroundModel" :options="harnessBackgroundOptions" :labelledby="domID('agent-harness-background-label')" :describedby="domID('agent-harness-background-hint')" />
              <span :id="domID('agent-harness-background-hint')" class="agents-hint">Optional — model of the same harness provider used for unattended schedules and triggers.</span>
            </div>
            <div v-if="harnessCredential" class="agents-form-field">
              <span :id="domID('agent-harness-models-label')">Additional models</span>
              <p class="agents-hint">Additional models of the same harness provider that users can switch to inside a chat thread.</p>
              <div v-if="harnessAdditionalModels.length" class="agents-chiprow">
                <span v-for="(modelName, index) in harnessAdditionalModels" :key="`${modelName}-${index}`" class="agents-chip">
                  {{ modelName }}{{ missingHarnessAdditionalModels.includes(modelName) ? ' — unavailable' : '' }}
                  <button class="k-icon-action agents-chip-x" :aria-label="`Remove model ${modelName}`" type="button" @click="removeHarnessModel(index)"><X :stroke-width="1.75" aria-hidden="true" /></button>
                </span>
              </div>
              <FormSelect
                v-if="availableHarnessModels.length"
                class="agents-addselect"
                :model-value="''"
                :options="harnessAdditionalModelOptions"
                :labelledby="domID('agent-harness-models-label')"
                @update:model-value="addHarnessModel"
              />
            </div>
            <div class="agents-grid2">
              <label>
                <span :id="domID('agent-harness-workspace-label')">Working directory</span>
                <FormSelect v-model="harnessWorkspace" :options="workspaceOptions" :labelledby="domID('agent-harness-workspace-label')" />
              </label>
              <label>
                <span :id="domID('agent-harness-github-label')">GitHub connection</span>
                <FormSelect v-model="harnessGitHubConnection" :options="githubConnectionOptions" :labelledby="domID('agent-harness-github-label')" :describedby="domID('agent-harness-github-hint')" />
                <span :id="domID('agent-harness-github-hint')" class="agents-hint">Optional — its token reaches the harness as GH_TOKEN and GITHUB_TOKEN for each turn, so `gh` can read and review pull requests as that connection.</span>
              </label>
            </div>
          </template>
        </template>

        <div v-if="harnessError" :id="domID('agent-backend-error')" class="agents-fielderr" role="alert">{{ harnessError }}</div>

        <div class="agents-fieldset">
          <span class="agents-fieldset-legend">Saved backend readiness</span>
          <div v-if="saveState.backend.status === 'pending'" class="agents-hint" role="status">Saving backend changes…</div>
          <div v-else-if="backendReadinessStale" class="agents-hint" role="status">Checking the saved backend configuration…</div>
          <div v-else-if="!backendCondition" class="agents-hint" role="status">Waiting for the backend readiness check.</div>
          <template v-else-if="backendCondition.status === 'True'">
            <StatusBadge status="Backend ready" tone="success" />
          </template>
          <template v-else>
            <p class="agents-hint agents-warn-inline" role="status"><Circle :stroke-width="1.75" aria-hidden="true" /> This agent cannot start a turn because its backend is not ready.</p>
            <p v-if="backendCondition.reason" class="agents-hint">Readiness reason: <strong>{{ backendCondition.reason }}</strong></p>
            <p v-if="backendCondition.message" class="agents-hint">Details: {{ backendCondition.message }}</p>
          </template>
        </div>

        <div class="agents-form-actions">
          <button class="k-btn k-btn--primary" type="button" :disabled="saveState.backend.status === 'pending'" :aria-busy="saveState.backend.status === 'pending' ? 'true' : undefined" :aria-describedby="[harnessError ? domID('agent-backend-error') : '', feedbackDescription('backend', backendDirty) || ''].filter(Boolean).join(' ') || undefined" @click="saveBackend"><Check :stroke-width="1.75" aria-hidden="true" /> {{ saveState.backend.status === 'pending' ? 'Saving backend…' : 'Save backend' }}</button>
          <ConfigSaveFeedback :id="domID('agent-backend-save-feedback')" action="the backend" :status="feedbackStatus('backend', backendDirty)" :error="saveState.backend.error" />
        </div>
      </div>
    </details>
    </section>

    <AgentsWorkbenchSection class="agents-config-sec" :heading-id="domID('agent-identity-heading')" title="Identity" description="Runs as its own ServiceAccount with add-on grants to named resources.">
      <div v-if="serviceAccount" class="agents-identity">
        <span class="agents-fieldset-legend">ServiceAccount</span>
        <CopyValue :value="`${serviceAccount.namespace}/${serviceAccount.name}`" label="Copy ServiceAccount" select-all />
      </div>
      <p v-else class="agents-hint" role="status">{{ identityCondition?.message || 'Waiting for the agent’s ServiceAccount.' }}</p>
      <InlineNotification v-for="c in usesDenied" :key="c!.type" tone="warning" :title="c!.type === 'ModelUsable' ? 'The agent may not use its model' : 'The agent may not use its tool connections'" :message="c!.message || c!.reason || ''" />
      <template v-if="serviceAccount">
        <div class="agents-access">
          <span class="agents-fieldset-legend">Access</span>
          <p v-if="accessError" class="agents-hint agents-warn-inline" role="status" aria-live="polite">Could not read the workspace’s grants. {{ accessError }} <button type="button" class="k-btn k-btn--text agents-access-revoke" :disabled="accessLoading" @click="loadAccess">Retry</button></p>
          <LoadingSkeleton v-else-if="accessLoading && !access" label="Reading grants…" compact />
          <ResourceTable
            v-else-if="access && (access.uses.length || grantEdge)"
            class="agents-permission-table agents-access-table"
            variant="simple"
            appearance="workbench"
            :loaded="true"
            :interactive="false"
            aria-label="What the agent may use"
            row-key="id"
            :columns="[
              { key: 'object', label: 'Object', primary: true },
              { key: 'access', label: 'Access' },
              { key: 'actions', label: '', ariaLabel: 'Actions', align: 'end' },
            ]"
            :rows="accessTableRows"
          >
            <template #object="{ row }">
              <span>{{ row.name }} <span class="agents-permission-note">{{ row.kindLabel }}</span></span>
            </template>
            <template #access="{ row }">
              <StatusBadge v-if="row.kind === 'ungranted'" status="Not granted" tone="warning" />
              <template v-else-if="row.kind === 'grant'">
                <div v-if="row.reconciledBy" class="agents-access-grant">
                  <StatusBadge status="Managed" tone="success" />
                  <span class="agents-access-grant__meta" :title="String(row.binding)">{{ managedByLabel(String(row.reconciledBy)) }}</span>
                </div>
                <div v-else class="agents-access-grant">
                  <code class="agents-access-grant__code">{{ row.viaLabel }}</code>
                </div>
              </template>
              <template v-else>
                <div v-if="row.edge" class="agents-access-grant">
                  <code class="agents-access-grant__code">agent-{{ name }}-edge</code>
                </div>
                <div v-else-if="row.edgeManagedBy" class="agents-access-grant">
                  <StatusBadge status="Managed" tone="success" />
                  <span class="agents-access-grant__meta">{{ managedByLabel(String(row.edgeManagedBy)) }}</span>
                </div>
                <StatusBadge v-else status="Not granted" tone="warning" />
              </template>
            </template>
            <template #actions="{ row }">
              <button
                v-if="row.kind === 'grant' && !row.reconciledBy"
                type="button"
                class="k-btn k-btn--ghost agents-access-revoke"
                :disabled="!!revoking"
                :aria-busy="revoking === row.revokeKey || undefined"
                :aria-label="`Revoke use of ${row.name}`"
                @click="typeof row.onRevoke === 'function' && row.onRevoke()"
              >{{ revoking === row.revokeKey ? 'Revoking…' : 'Revoke' }}</button>
              <button
                v-else-if="row.kind === 'edge' && row.edge"
                type="button"
                class="k-btn k-btn--ghost agents-access-revoke"
                :disabled="!!revoking"
                :aria-busy="revoking === 'edge' || undefined"
                :aria-label="`Revoke access to ${row.name}`"
                @click="revokeOwn('edge')"
              >{{ revoking === 'edge' ? 'Revoking…' : 'Revoke' }}</button>
            </template>
          </ResourceTable>
          <p v-else-if="access" class="agents-hint">No named models, tool connections, or machines configured yet.</p>
          <p v-if="missingUses.length" class="agents-hint" role="status" aria-live="polite">Not granted yet: {{ missingUses.map(use => use.name).join(', ') }}.</p>
        </div>
        <fieldset class="agents-cap-fs agents-access-setting" :aria-describedby="domID('agent-workspace-access-hint')">
          <legend class="agents-access-setting__head">
            <span class="agents-access-setting__title">Workspace access</span>
            <StatusBadge :status="workspaceAccessBadge.status" :tone="workspaceAccessBadge.tone" />
          </legend>
          <div class="agents-radiocards">
            <label v-for="level in WORKSPACE_PERMISSION_LEVELS" :key="level.id" class="agents-radiocard k-checkbox-hit" :class="{ sel: level.id === workspacePermissions }">
              <input class="k-checkbox" type="radio" :name="domID('agent-workspace-permissions')" :value="level.id" :checked="level.id === workspacePermissions" :disabled="saveState.identity.status === 'pending'" @change="setWorkspacePermissions(level.id)" />
              <span class="agents-radiocard-t">{{ level.label }}</span>
              <span class="agents-radiocard-b">{{ level.blurb }} <code v-if="level.role">{{ level.role }}</code></span>
            </label>
          </div>
          <p :id="domID('agent-workspace-access-hint')" class="agents-hint agents-access-setting__hint">Write by default; saves automatically. Whether a write waits for you is the agent’s autonomy: Suggest holds every call.</p>
          <ConfigSaveFeedback :id="domID('agent-identity-save-feedback')" action="workspace access" :status="saveState.identity.status" :error="saveState.identity.error" />
        </fieldset>
        <div class="agents-access-setting">
          <label class="agents-check k-checkbox-hit">
            <input class="k-checkbox" type="checkbox" :checked="Boolean(access?.appBuilder)" :disabled="Boolean(roleUpdating) || !access" :aria-describedby="domID('agent-app-builder-hint')" @change="setAppBuilder(($event.target as HTMLInputElement).checked, $event.target as HTMLInputElement)" />
            <span class="agents-check-copy">
              <span class="agents-access-setting__head">
                <span class="agents-access-setting__title">App building</span>
                <StatusBadge :status="appBuilderBadge.status" :tone="appBuilderBadge.tone" />
              </span>
              <span class="agents-hint">Create and edit development apps in this workspace (<code>railgrid:app-builder</code>).</span>
            </span>
          </label>
          <p :id="domID('agent-app-builder-hint')" class="agents-hint agents-access-setting__hint">Bound using your workspace permissions; excludes production promotion and project deletion.</p>
          <ConfigSaveFeedback :id="domID('agent-app-builder-feedback')" action="app building" :status="roleFeedback[APP_BUILDER_ROLE].status" :error="roleFeedback[APP_BUILDER_ROLE].error" />
        </div>
      </template>
    </AgentsWorkbenchSection>

    <Teleport :to="'#' + domID('agents-workbench-panel-tools')" defer :disabled="!workbenchSections">
      <component
        :is="workbenchSections ? AIWorkbenchPane : AgentsWorkbenchSection"
        :id="domID('agent-tools-heading')"
        title="Tools"
        description="Choose the tool connections for chat and for background runs from schedules and triggers. Changes save automatically."
      >
        <!-- A harness brings its own tools; the grants below do not apply to it. -->
        <p v-if="harnessStored" class="agents-hint agents-warn-inline" data-tools-disabled role="status">
          <Circle :stroke-width="1.75" aria-hidden="true" /> This agent uses the coding harness’s own tools. Agent tool grants do not apply; switch to <strong>Model</strong> in Config under Execution settings to configure these tools.
        </p>
        <template v-else>
          <ConfigSaveFeedback :id="domID('agent-tools-save-feedback')" action="tool access" :status="feedbackStatus('tools')" :error="saveState.tools.error" />
          <p :id="domID('agent-background-permission-hint')" class="agents-hint">To grant background access, first allow the tool in chat. Existing background-only access can still be removed. Per-user OAuth connections require an interactive signed-in user and cannot run in background. Memory, asking you, skills and the web are always there; the other add-ons’ tools come with the workspace-tools role.</p>
          <AgentsWorkbenchSection title="Tool connections">
            <fieldset class="agents-permission-group" :aria-describedby="domID('agent-background-permission-hint')">
              <legend class="sr-only">Tool connections</legend>
              <div v-if="toolSlice.error && !toolSlice.hasSnapshot" class="agents-state agents-state-error" role="alert">
                <span>Could not load tool connections. {{ toolSlice.error }}</span>
                <button class="k-btn k-btn--ghost" type="button" :disabled="toolSlice.loading" @click="store.refresh('toolConnections')">{{ toolSlice.loading ? 'Retrying…' : 'Retry' }}</button>
              </div>
              <LoadingSkeleton v-else-if="!toolSlice.hasSnapshot" label="Loading tool connections…" compact />
              <template v-else>
                <div v-if="toolSlice.error" class="agents-stale" role="status">
                  Showing the last loaded connections. {{ toolSlice.error }}
                  <button class="k-btn k-btn--ghost" type="button" :disabled="toolSlice.loading" @click="store.refresh('toolConnections')">{{ toolSlice.loading ? 'Retrying…' : 'Retry' }}</button>
                </div>
                <ResourceTable
                  v-if="toolConnections.length"
                  class="agents-permission-table"
                  variant="simple"
                  appearance="workbench"
                  :loaded="true"
                  :interactive="false"
                  aria-label="Tool connection permissions"
                  row-key="id"
                  :columns="[
                    { key: 'tool', label: 'Tool', primary: true },
                    { key: 'chat', label: 'Chat' },
                    { key: 'background', label: 'Background' },
                  ]"
                  :rows="toolTableRows"
                >
                  <template #tool="{ row }">
                    <span>
                      {{ (row.connection as ToolConnection).spec.displayName || (row.connection as ToolConnection).metadata.name }}
                      <span class="agents-permission-note">{{ toolAuthLabel(row.connection as ToolConnection) }}</span>
                      <span v-if="toolReadyCondition(row.connection as ToolConnection)?.status === 'False'" class="agents-hint agents-warn-inline">
                        {{ toolReadyCondition(row.connection as ToolConnection)?.message || 'Not ready.' }}
                        <a class="k-dashboard-action" :href="aiPageHref(api.ctx, `tools/${encodeURIComponent((row.connection as ToolConnection).metadata.name)}`)" @click="followAddonLink(api.ctx, 'ai', `tools/${encodeURIComponent((row.connection as ToolConnection).metadata.name)}`, $event)">Configure in AI</a>
                      </span>
                    </span>
                  </template>
                  <template #chat="{ row }">
                    <label class="agents-permission-check k-checkbox-hit">
                      <input
                        class="k-checkbox"
                        type="checkbox"
                        :aria-label="`Allow in chat: ${(row.connection as ToolConnection).spec.displayName || (row.connection as ToolConnection).metadata.name}`"
                        :checked="toolEnabled(agent, (row.connection as ToolConnection).metadata.name)"
                        :disabled="saveState.tools.status === 'pending'"
                        @change="setToolLinked(agent, (row.connection as ToolConnection).metadata.name, ($event.target as HTMLInputElement).checked)"
                      />
                    </label>
                  </template>
                  <template #background="{ row }">
                    <label class="agents-permission-check k-checkbox-hit">
                      <input
                        class="k-checkbox"
                        type="checkbox"
                        :aria-label="`Allow in background: ${(row.connection as ToolConnection).spec.displayName || (row.connection as ToolConnection).metadata.name}`"
                        :checked="toolEnabled(agent, (row.connection as ToolConnection).metadata.name, true)"
                        :disabled="isBackgroundDisabled(agent, row.connection as ToolConnection)"
                        :title="isUserScopedOAuth(row.connection as ToolConnection) ? 'Per-user OAuth connections require an interactive signed-in user and cannot run in background.' : undefined"
                        @change="setToolBackground(agent, (row.connection as ToolConnection).metadata.name, ($event.target as HTMLInputElement).checked)"
                      />
                    </label>
                  </template>
                </ResourceTable>
                <p v-else class="agents-hint">No tool connections yet — add a GitHub, HTTP, MCP or web-search connection <a class="k-dashboard-action" :href="aiPageHref(api.ctx, 'tools')" @click="followAddonLink(api.ctx, 'ai', 'tools', $event)">in AI</a>.</p>
              </template>
            </fieldset>
          </AgentsWorkbenchSection>
          <AgentsWorkbenchSection title="Approvals">
            <p class="agents-hint">With autonomy Ask, a call matching one of these waits for you: a tool name, <code>prefix*</code>, <code>*</code>, or <code>&lt;connection&gt;:&lt;tool&gt;</code> / <code>&lt;connection&gt;:*</code>. Separate with commas.</p>
            <div class="agents-grid2">
              <label><span :id="domID('agent-approval-chat-label')">In chat</span><input v-model="approvalDrafts.interactive" class="k-input" placeholder="github:*" :aria-labelledby="domID('agent-approval-chat-label')" /></label>
              <label><span :id="domID('agent-approval-bg-label')">In background</span><input v-model="approvalDrafts.background" class="k-input" placeholder="github:*" :aria-labelledby="domID('agent-approval-bg-label')" /></label>
            </div>
            <div class="agents-form-actions">
              <button class="k-btn k-btn--primary" type="button" :disabled="saveState.tools.status === 'pending'" @click="saveApprovals"><Check :stroke-width="1.75" aria-hidden="true" /> Save approvals</button>
            </div>
          </AgentsWorkbenchSection>
        </template>
      </component>
    </Teleport>

    <AgentsWorkbenchSection class="agents-config-sec" :heading-id="domID('agent-channels-heading')" title="Channels" description="Where this agent messages you — and, for chat channels, where you message it. Bind a primary channel plus named secondaries; schedules and triggers can route to any of them by name.">
      <SecretHandoff v-if="slackRequestURL" :value="slackRequestURL" label="Slack request URL" copy-label="Copy Slack request URL" @cleared="slackRequestURL = ''" />
      <div v-if="channelSlice.error && !channelSlice.hasSnapshot" class="agents-state agents-state-error" role="alert">
        <span>Could not load channels. {{ channelSlice.error }}</span>
        <button class="k-btn k-btn--ghost" type="button" :disabled="channelSlice.loading" @click="store.refresh('channels')">{{ channelSlice.loading ? 'Retrying…' : 'Retry' }}</button>
      </div>
      <LoadingSkeleton v-else-if="!channelSlice.hasSnapshot" label="Loading channels…" compact />
      <div v-else-if="channelSlice.error" class="agents-stale" role="status">
        Showing the last loaded channels. {{ channelSlice.error }}
        <button class="k-btn k-btn--ghost" type="button" :disabled="channelSlice.loading" @click="store.refresh('channels')">{{ channelSlice.loading ? 'Retrying…' : 'Retry' }}</button>
      </div>
      <p v-if="channelSlice.hasSnapshot && channelObjects.length === 0" class="agents-hint">No channels yet — add a Telegram, Slack, Discord or email channel under <button type="button" class="k-dashboard-action" @click="emit('navigate', { kind: 'menu', menu: 'channels' })">Channels</button>.</p>
      <div v-if="channelSlice.hasSnapshot" class="agents-chan-editor" role="group" :aria-labelledby="domID('agent-channels-heading')" :aria-describedby="channelError ? domID('agent-channels-error') : undefined">
        <div v-for="row in channels" :key="row.key" class="agents-chan-row">
          <input class="k-input agents-chan-name" placeholder="primary" aria-label="Channel role name" :value="row.name || ''" @input="patchChannelRow(row.key, { name: ($event.target as HTMLInputElement).value })" />
          <FormSelect class="agents-chan-conn" :model-value="row.channelRef.name" :options="channelOptions" :labelledby="domID(`agent-channel-${row.key}-label`)" @update:model-value="patchChannelRow(row.key, { channel: $event })" />
          <span :id="domID(`agent-channel-${row.key}-label`)" class="sr-only">Channel</span>
          <label class="agents-chan-primary k-checkbox-hit" title="Default channel for output with no channel set"><input class="k-checkbox" type="radio" :name="domID('chan-primary')" :checked="Boolean(row.primary)" @change="setPrimaryChannel(row.key)" /> primary</label>
          <button class="k-icon-action agents-iconbtn-danger" type="button" :aria-label="`Remove channel ${row.name || ''}`" title="Remove channel" @click="removeChannel(row.key)"><Trash2 :stroke-width="1.75" aria-hidden="true" /></button>
        </div>
      </div>
      <div v-if="channelSlice.hasSnapshot && channelError" :id="domID('agent-channels-error')" class="agents-fielderr" role="alert">{{ channelError }}</div>
      <div v-if="channelSlice.hasSnapshot" class="agents-form-actions">
        <button class="k-btn k-btn--ghost secondary" type="button" :disabled="channelObjects.length === 0" @click="addChannel"><Plus :stroke-width="1.75" aria-hidden="true" /> Add channel</button>
        <button class="k-btn k-btn--primary" type="button" :disabled="saveState.channels.status === 'pending'" :aria-busy="saveState.channels.status === 'pending' ? 'true' : undefined" :aria-describedby="[channelError ? domID('agent-channels-error') : '', feedbackDescription('channels', channelsDirty) || ''].filter(Boolean).join(' ') || undefined" @click="saveChannels"><Check :stroke-width="1.75" aria-hidden="true" /> {{ saveState.channels.status === 'pending' ? 'Saving channels…' : 'Save channels' }}</button>
        <ConfigSaveFeedback :id="domID('agent-channels-save-feedback')" action="channels" :status="feedbackStatus('channels', channelsDirty)" :error="saveState.channels.error" />
      </div>
      <div v-if="channelSlice.hasSnapshot && agent.spec?.channels?.length" class="agents-chan-inbound">
        <div v-for="bound in agent.spec.channels" :key="`${bound.name}-${bound.channelRef.name}`" class="agents-inbound-line">
          <template v-if="inboundState(bound.channelRef.name).found">
            <span class="k-badge k-badge--muted k-badge--label agents-badge">
              {{ bound.name }}<Star v-if="bound.primary" :size="12" :stroke-width="1.75" aria-label="primary" />
            </span>
            <StatusBadge :status="inboundState(bound.channelRef.name).on ? 'inbound on' : 'inbound off'" :tone="inboundState(bound.channelRef.name).on ? 'success' : 'muted'" />
            <span class="muted">{{ inboundState(bound.channelRef.name).note }}</span>
            <span class="agents-inbound-actions">
              <button v-if="inboundState(bound.channelRef.name).canEnable" class="k-btn k-btn--ghost secondary" type="button" @click="enableInbound(bound.channelRef.name)">Enable inbound</button>
              <button class="k-btn k-btn--ghost secondary" type="button" @click="testChannel(bound.channelRef.name)"><Send :stroke-width="1.75" aria-hidden="true" /> Test</button>
            </span>
          </template>
          <template v-else>
            <span class="k-badge k-badge--muted k-badge--label agents-badge">{{ bound.name }}</span><span class="muted">Channel “{{ bound.channelRef.name }}” not found — pick one above and save.</span>
          </template>
        </div>
      </div>
    </AgentsWorkbenchSection>

    <Teleport :to="'#' + domID('agents-workbench-panel-automation')" defer :disabled="!workbenchSections">
      <component :is="workbenchSections ? AIWorkbenchPane : 'div'" v-bind="workbenchSections ? { title: 'Schedules & triggers', description: 'Set when this agent runs in the background.' } : {}">
        <Automation :store="store" :api="api" kind="schedule" :agent="name" :workbench="workbenchSections" :workbench-active="automationActive" @navigate="(route: Route, mode?: 'push' | 'replace') => emit('navigate', route, mode)" />
        <Automation :store="store" :api="api" kind="trigger" :agent="name" :workbench="workbenchSections" :workbench-active="automationActive" @navigate="(route: Route, mode?: 'push' | 'replace') => emit('navigate', route, mode)" />
      </component>
    </Teleport>

    <AgentDelegationConfig :store="store" :api="api" :name="name" />

    <AgentsWorkbenchSection class="agents-config-sec" :heading-id="domID('agent-status-heading')" title="Status" description="What the agent reconciler last reported.">
      <ConditionsPanel :conditions="conditionList" :generation="agent.metadata.generation" :observed-generation="agent.status?.observedGeneration" :show-title="false" empty-text="The agent has not been reconciled yet." />
    </AgentsWorkbenchSection>

    <slot name="destructive-actions" />
  </template>
  </AIWorkbenchPane>
</template>
