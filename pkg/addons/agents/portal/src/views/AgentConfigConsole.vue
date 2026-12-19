<script setup lang="ts">
import ConditionsPanel from '@portal/portalkit/ConditionsPanel.vue'
import CopyValue from '@portal/portalkit/CopyValue.vue'
import FormSelect from '@portal/portalkit/FormSelect.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { Check, Circle, ExternalLink, Plus, RotateCcw, Send, Star, Trash2, X } from 'lucide-vue-next'
import { computed } from 'vue'
import { APP_BUILDER_ROLE, aiPageHref, edgesPageHref, followAddonLink, type ApiClient } from '../api'
import AgentDelegationConfig from '../components/AgentDelegationConfig.vue'
import ConfigSaveFeedback from '../components/ConfigSaveFeedback.vue'
import SecretHandoff from '../components/SecretHandoff.vue'
import type { Route } from '../routes'
import type { AppStore } from '../store'
import { AUTONOMY_MODES, BACKEND_MODES, WORKSPACE_PERMISSION_LEVELS, useAgentConfig } from '../vue/useAgentConfig'

const props = defineProps<{
  store: AppStore
  api: ApiClient
  name: string
}>()
const emit = defineEmits<{ navigate: [route: Route, mode?: 'push' | 'replace'] }>()

const {
  domID,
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
  saveState,
  agent,
  agentReadState,
  modelSlice,
  channelSlice,
  edgeSlice,
  chatModelList,
  harnessModelList,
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
  maxToolTurnsError,
  timeoutSecondsError,
  maxNotesError,
  policyInvalid,
  channelsDirty,
  specDirtySections,
  hasDirtySpec,
  specSaving,
  specSaveError,
  discardSpecChanges,
  saveAllDirtySpec,
  addFallback,
  removeFallback,
  addChannel,
  removeChannel,
  patchChannelRow,
  setPrimaryChannel,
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

const accessColumns = [
  { key: 'object', label: 'Object', primary: true },
  { key: 'access', label: 'Access' },
  { key: 'actions', label: '', ariaLabel: 'Actions', align: 'end' as const },
]

const accessRows = computed(() => {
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
</script>

<template>
  <div v-if="!formHydrated && agentReadState.error">
    <InlineNotification
      tone="error"
      title="Could not load configuration"
      :message="agentReadState.error"
      action-label="Retry"
      action-busy-label="Retrying…"
      :action-busy="agentReadState.loading"
      @action="store.refresh('agents')"
    />
  </div>
  <LoadingSkeleton v-else-if="!agent || !formHydrated" label="Loading configuration…" />
  <div v-else class="agents-manage-stack">
    <ResourceSectionCard
      eyebrow="Identity"
      title="Profile & instructions"
      description="Name, purpose, and system instructions applied to interactive and background turns."
    >
      <div class="agents-console-form">
        <div class="agents-grid2">
          <label>
            <span>Display name</span>
            <input v-model="displayName" class="k-input" />
          </label>
          <label>
            <span>Description</span>
            <input v-model="description" class="k-input" placeholder="What this agent is for — shown to you, not to the model." />
          </label>
        </div>
        <label>
          <span :id="domID('agent-persona-heading')">Instructions</span>
          <textarea v-model="systemPrompt" class="k-input" rows="5" :aria-labelledby="domID('agent-persona-heading')" placeholder="Describe how this agent should help."></textarea>
          <span class="agents-hint">Loaded as the system prompt at the start of every thread and background run.</span>
        </label>
      </div>
    </ResourceSectionCard>

    <ResourceSectionCard
      id="agent-runtime-section"
      eyebrow="Model & execution"
      title="Runtime configuration"
      description="Interactive model, background model, fallbacks, and where turns execute."
    >
      <template #actions>
        <a
          v-if="modelBacked && chatModelList.length"
          class="k-btn k-btn--ghost"
          :href="aiPageHref(api.ctx, 'models')"
          @click="followAddonLink(api.ctx, 'ai', 'models', $event)"
        >
          Manage models in AI <ExternalLink :size="14" aria-hidden="true" />
        </a>
      </template>

      <div class="agents-console-form">
        <fieldset class="agents-cap-fs">
          <legend>Execution backend</legend>
          <div class="agents-radiocards">
            <label v-for="mode in BACKEND_MODES" :key="mode.id" class="agents-radiocard k-checkbox-hit" :class="{ sel: mode.id === backendType }">
              <input class="k-checkbox" v-model="backendType" type="radio" :name="domID('console-backend-type')" :value="mode.id" />
              <span class="agents-radiocard-t">{{ mode.label }}</span>
              <span class="agents-radiocard-b">{{ mode.blurb }}</span>
            </label>
          </div>
        </fieldset>

        <template v-if="modelBacked">
          <InlineNotification
            v-if="modelSlice.errorStatus === 403"
            tone="warning"
            message="You may not list this workspace’s models. Ask a workspace administrator for access."
          />
          <InlineNotification
            v-else-if="modelSlice.error && !modelSlice.hasSnapshot"
            tone="error"
            title="Could not load models"
            :message="modelSlice.error"
            action-label="Retry"
            action-busy-label="Retrying…"
            :action-busy="modelSlice.loading"
            @action="store.refresh('models')"
          />
          <LoadingSkeleton v-else-if="!modelSlice.hasSnapshot" label="Loading models…" compact />
          <template v-else>
            <InlineNotification
              v-if="modelSlice.error"
              tone="warning"
              :message="`Showing the last loaded models. ${modelSlice.error}`"
              action-label="Retry"
              action-busy-label="Retrying…"
              :action-busy="modelSlice.loading"
              @action="store.refresh('models')"
            />
            <InlineNotification
              v-if="missingModel || !chatModelList.length"
              :id="domID('agent-model-unavailable')"
              tone="warning"
              :title="missingModel ? 'Selected model is unavailable' : 'Add a model to continue'"
            >
              <template v-if="missingModel">The configured model <code>{{ modelRef }}</code> is not in this workspace. </template>{{ chatModelList.length ? 'Choose a replacement below to restore this agent.' : 'Add a chat model in the AI add-on to restore this agent.' }}
            </InlineNotification>
            <div v-if="!chatModelList.length" class="agents-form-actions">
              <a class="k-btn k-btn--primary" :href="aiPageHref(api.ctx, 'create/model')" @click="followAddonLink(api.ctx, 'ai', 'create/model', $event)">Add a model <ExternalLink :size="14" aria-hidden="true" /></a>
            </div>
            <template v-if="chatModelList.length">
              <div class="agents-grid2">
                <div class="agents-form-field">
                  <label :id="domID('agent-model-credential-label')" :for="domID('agent-model-credential-input')">Default model</label>
                  <FormSelect :id="domID('agent-model-credential-input')" v-model="modelRef" :options="credentialOptions" :invalid="missingModel" :labelledby="domID('agent-model-credential-label')" :describedby="missingModel ? domID('agent-model-unavailable') : undefined" />
                  <span class="agents-hint">Model interactive turns run on.</span>
                </div>
                <div class="agents-form-field">
                  <label :id="domID('agent-background-model-label')" :for="domID('agent-background-model-input')">Background model</label>
                  <FormSelect :id="domID('agent-background-model-input')" v-model="backgroundModel" :options="backgroundOptions" :labelledby="domID('agent-background-model-label')" />
                  <span class="agents-hint">Used for schedules, triggers, and unattended turns.</span>
                </div>
              </div>
              <div class="agents-fieldset">
                <span :id="domID('agent-fallbacks-label')" class="agents-fieldset-legend">Model fallbacks</span>
                <div v-if="fallbacks.length" class="agents-chiprow">
                  <span v-for="(fallback, index) in fallbacks" :key="`${fallback}-${index}`" class="agents-chip" :title="fallbackStatusMessage(fallback) || undefined">
                    {{ fallback }}{{ missingFallbacks.includes(fallback) ? ' — unavailable' : unreadyFallbacks.includes(fallback) ? ' — not ready' : '' }}
                    <button class="k-icon-action agents-chip-x" :aria-label="`Remove fallback ${fallback}`" type="button" @click="removeFallback(index)"><X :stroke-width="1.75" aria-hidden="true" /></button>
                  </span>
                </div>
                <FormSelect v-if="availableFallbacks.length" class="agents-addselect" :model-value="''" :options="fallbackOptions" :labelledby="domID('agent-fallbacks-label')" :describedby="fallbacks.length === 0 ? domID('agent-fallbacks-empty') : undefined" @update:model-value="addFallback" />
                <span v-if="fallbacks.length === 0" :id="domID('agent-fallbacks-empty')" class="agents-hint">None — a model failure fails the turn.</span>
                <p v-if="missingFallbacks.length" class="agents-hint agents-warn-inline" role="status">Remove unavailable fallback models before saving.</p>
              </div>
            </template>
          </template>
        </template>

        <template v-else>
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

        <div v-if="harnessError" class="agents-fielderr" role="alert">{{ harnessError }}</div>

        <div class="agents-fieldset">
          <span class="agents-fieldset-legend">Saved backend readiness</span>
          <div v-if="specSaving" class="agents-hint" role="status">Saving backend changes…</div>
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
      </div>
    </ResourceSectionCard>

    <ResourceSectionCard
      eyebrow="Behavior"
      title="Autonomy, memory & limits"
      description="How freely this agent acts, what it remembers, and how long one turn may run."
    >
      <div class="agents-console-form">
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
              <input class="k-checkbox" v-model="autonomy" type="radio" :name="domID('console-autonomy')" :value="mode.id" />
              <span class="agents-radiocard-t">{{ mode.label }}</span>
              <span class="agents-radiocard-b">{{ mode.blurb }}</span>
            </label>
          </div>
        </fieldset>

        <div class="agents-fieldset">
          <span class="agents-fieldset-legend">Memory</span>
          <label class="agents-check k-checkbox-hit"><input v-model="memoryEnabled" class="k-checkbox" type="checkbox" /> Keep long-term memory notes</label>
          <label v-if="memoryEnabled">
            <span :id="domID('agent-max-notes-label')">Notes per turn</span>
            <input v-model="maxNotes" class="k-input" inputmode="numeric" placeholder="blank = add-on default" :aria-labelledby="domID('agent-max-notes-label')" :aria-invalid="maxNotesError ? 'true' : undefined" />
            <span v-if="maxNotesError" class="agents-fielderr" role="alert">{{ maxNotesError }}</span>
          </label>
          <p class="agents-hint">The agent saves, lists and forgets notes with its memory tools; up to this many go into each turn.</p>
        </div>

        <div class="agents-fieldset">
          <span class="agents-fieldset-legend">Limits</span>
          <div class="agents-grid2">
            <label v-if="!harnessStored">
              <span :id="domID('agent-max-tool-turns-label')">Max tool turns</span>
              <input v-model="maxToolTurns" class="k-input" inputmode="numeric" placeholder="blank = engine default" :aria-labelledby="domID('agent-max-tool-turns-label')" :aria-invalid="maxToolTurnsError ? 'true' : undefined" :aria-describedby="domID('agent-max-tool-turns-hint')" />
              <span :id="domID('agent-max-tool-turns-hint')" class="agents-hint">How many tool-call rounds one turn may take before it stops (blank: 100 in chat and channels, 32 in background runs).</span>
              <span v-if="maxToolTurnsError" class="agents-fielderr" role="alert">{{ maxToolTurnsError }}</span>
            </label>
            <label>
              <span :id="domID('agent-run-timeout-label')">Turn timeout (seconds)</span>
              <input v-model="timeoutSeconds" class="k-input" inputmode="numeric" placeholder="blank = engine default" :aria-labelledby="domID('agent-run-timeout-label')" :aria-invalid="timeoutSecondsError ? 'true' : undefined" :aria-describedby="domID('agent-run-timeout-hint')" />
              <span :id="domID('agent-run-timeout-hint')" class="agents-hint">A turn that runs longer fails. Time spent waiting on you does not count.</span>
              <span v-if="timeoutSecondsError" class="agents-fielderr" role="alert">{{ timeoutSecondsError }}</span>
            </label>
          </div>
        </div>
      </div>
    </ResourceSectionCard>

    <ResourceSectionCard
      eyebrow="Access & identity"
      title="ServiceAccount & workspace grants"
      description="The agent acts as its own ServiceAccount. Workspace access and grant revocations apply immediately."
    >
      <template #actions>
        <span class="k-badge k-badge--muted k-badge--label">Live grants</span>
      </template>

      <div v-if="serviceAccount" class="agents-identity">
        <span class="agents-fieldset-legend">ServiceAccount</span>
        <CopyValue :value="`${serviceAccount.namespace || 'default'}/${serviceAccount.name}`" label="Copy ServiceAccount" select-all />
      </div>
      <p v-else class="agents-hint" role="status">{{ identityCondition?.message || 'Waiting for the agent’s ServiceAccount.' }}</p>

      <InlineNotification v-for="c in usesDenied" :key="c!.type" tone="warning" :title="c!.type === 'ModelUsable' ? 'The agent may not use its model' : 'The agent may not use its tool connections'" :message="c!.message || c!.reason || ''" />

      <template v-if="serviceAccount">
        <div class="agents-access">
          <span class="agents-fieldset-legend">Access</span>
          <p v-if="accessError" class="agents-hint agents-warn-inline" role="status" aria-live="polite">Could not read the workspace’s grants. {{ accessError }} <button type="button" class="k-btn k-btn--text k-btn--sm" :disabled="accessLoading" @click="loadAccess">Retry</button></p>
          <LoadingSkeleton v-else-if="accessLoading && !access" label="Reading grants…" compact />
          <ResourceTable
            v-else-if="access && (access.uses.length || grantEdge)"
            class="agents-console-table"
            variant="simple"
            appearance="workbench"
            :loaded="true"
            :interactive="false"
            aria-label="What the agent may use"
            row-key="id"
            :columns="accessColumns"
            :rows="accessRows"
          >
            <template #object="{ row }">
              <div class="agents-console-table__primary">{{ row.name }} <span class="agents-permission-note">{{ row.kindLabel }}</span></div>
            </template>
            <template #access="{ row }">
              <StatusBadge v-if="row.kind === 'ungranted'" status="Not granted" tone="warning" />
              <div v-else-if="row.kind === 'grant'" class="agents-console-table__wrap">
                <div v-if="row.reconciledBy" class="agents-access-grant">
                  <StatusBadge status="Managed" tone="success" />
                  <span class="agents-access-grant__meta" :title="String(row.binding)">{{ managedByLabel(String(row.reconciledBy)) }}</span>
                </div>
                <div v-else class="agents-access-grant">
                  <code class="agents-access-grant__code">{{ row.viaLabel }}</code>
                </div>
              </div>
              <div v-else class="agents-console-table__wrap">
                <div v-if="row.edge" class="agents-access-grant">
                  <code class="agents-access-grant__code">agent-{{ name }}-edge</code>
                </div>
                <div v-else-if="row.edgeManagedBy" class="agents-access-grant">
                  <StatusBadge status="Managed" tone="success" />
                  <span class="agents-access-grant__meta">{{ managedByLabel(String(row.edgeManagedBy)) }}</span>
                </div>
                <StatusBadge v-else status="Not granted" tone="warning" />
              </div>
            </template>
            <template #actions="{ row }">
              <div class="agents-console-table-actions">
                <button
                  v-if="row.kind === 'grant' && !row.reconciledBy"
                  type="button"
                  class="k-btn k-btn--ghost k-btn--sm"
                  :disabled="!!revoking"
                  :aria-busy="revoking === row.revokeKey || undefined"
                  :aria-label="`Revoke use of ${row.name}`"
                  @click="typeof row.onRevoke === 'function' && row.onRevoke()"
                >{{ revoking === row.revokeKey ? 'Revoking…' : 'Revoke' }}</button>
                <button
                  v-else-if="row.kind === 'edge' && row.edge"
                  type="button"
                  class="k-btn k-btn--ghost k-btn--sm"
                  :disabled="!!revoking"
                  :aria-busy="revoking === 'edge' || undefined"
                  :aria-label="`Revoke access to ${row.name}`"
                  @click="revokeOwn('edge')"
                >{{ revoking === 'edge' ? 'Revoking…' : 'Revoke' }}</button>
              </div>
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
    </ResourceSectionCard>

    <ResourceSectionCard
      eyebrow="Routing"
      title="Channels"
      description="Where this agent messages you — and, for chat channels, where you message it. Bind a primary channel plus named secondaries."
    >
      <template #actions>
        <button
          v-if="channelSlice.hasSnapshot"
          class="k-btn k-btn--ghost"
          type="button"
          :disabled="channelObjects.length === 0"
          @click="addChannel"
        >
          <Plus :size="14" :stroke-width="1.75" aria-hidden="true" />
          Add channel
        </button>
      </template>

      <SecretHandoff v-if="slackRequestURL" :value="slackRequestURL" label="Slack request URL" copy-label="Copy Slack request URL" @cleared="slackRequestURL = ''" />
      <InlineNotification
        v-if="channelSlice.error && !channelSlice.hasSnapshot"
        tone="error"
        title="Could not load channels"
        :message="channelSlice.error"
        action-label="Retry"
        action-busy-label="Retrying…"
        :action-busy="channelSlice.loading"
        @action="store.refresh('channels')"
      />
      <LoadingSkeleton v-else-if="!channelSlice.hasSnapshot" label="Loading channels…" compact />
      <template v-else>
        <InlineNotification
          v-if="channelSlice.error"
          tone="warning"
          :message="`Showing the last loaded channels. ${channelSlice.error}`"
          action-label="Retry"
          action-busy-label="Retrying…"
          :action-busy="channelSlice.loading"
          @action="store.refresh('channels')"
        />
        <p v-if="channelObjects.length === 0" class="agents-hint">No channels yet — add a Telegram, Slack, Discord or email channel under <button type="button" class="k-dashboard-action" @click="emit('navigate', { kind: 'menu', menu: 'channels' })">Channels</button>.</p>
        <div class="agents-chan-editor" role="group" aria-label="Bound channels" :aria-describedby="channelError ? domID('agent-channels-error') : undefined">
          <div v-for="row in channels" :key="row.key" class="agents-chan-row">
            <input class="k-input agents-chan-name" placeholder="primary" aria-label="Channel role name" :value="row.name || ''" @input="patchChannelRow(row.key, { name: ($event.target as HTMLInputElement).value })" />
            <FormSelect class="agents-chan-conn" :model-value="row.channelRef.name" :options="channelOptions" :labelledby="domID(`agent-channel-${row.key}-label`)" @update:model-value="patchChannelRow(row.key, { channel: $event })" />
            <span :id="domID(`agent-channel-${row.key}-label`)" class="sr-only">Channel</span>
            <label class="agents-chan-primary k-checkbox-hit" title="Default channel for output with no channel set"><input class="k-checkbox" type="radio" :name="domID('console-chan-primary')" :checked="Boolean(row.primary)" @change="setPrimaryChannel(row.key)" /> primary</label>
            <button class="k-icon-action agents-iconbtn-danger" type="button" :aria-label="`Remove channel ${row.name || ''}`" title="Remove channel" @click="removeChannel(row.key)"><Trash2 :stroke-width="1.75" aria-hidden="true" /></button>
          </div>
        </div>
        <div v-if="channelError" :id="domID('agent-channels-error')" class="agents-fielderr" role="alert">{{ channelError }}</div>
        <p v-if="channelsDirty" class="agents-hint">Channel changes will be saved when you click Save changes.</p>
        <div v-if="agent.spec?.channels?.length" class="agents-chan-inbound">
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
      </template>
    </ResourceSectionCard>

    <AgentDelegationConfig :store="store" :api="api" :name="name" surface="console" />

    <ResourceSectionCard
      eyebrow="Diagnostics"
      title="Health"
      description="What the agent reconciler last reported."
    >
      <ConditionsPanel :conditions="conditionList" :generation="agent.metadata.generation" :observed-generation="agent.status?.observedGeneration" :show-title="false" empty-text="The agent has not been reconciled yet." />
    </ResourceSectionCard>

    <div
      v-if="hasDirtySpec || specSaving || specSaveError"
      class="agents-console-savebar k-card"
      role="region"
      aria-label="Pending configuration changes"
    >
      <InlineNotification
        v-if="specSaveError"
        tone="error"
        :message="specSaveError"
        dismissible
        @dismiss="specSaveError = ''"
      />
      <div class="agents-console-savebar__row">
        <div class="agents-console-savebar__copy">
          <StatusBadge status="Unsaved changes" tone="warning" />
          <span v-if="specDirtySections.length" class="muted">{{ specDirtySections.join(' · ') }}</span>
        </div>
        <div class="agents-console-savebar__actions">
          <button
            class="k-btn k-btn--ghost"
            type="button"
            :disabled="specSaving || !hasDirtySpec"
            @click="discardSpecChanges"
          >
            <RotateCcw :size="14" :stroke-width="1.75" aria-hidden="true" />
            Discard
          </button>
          <button
            class="k-btn k-btn--primary"
            type="button"
            :disabled="specSaving || policyInvalid || !hasDirtySpec"
            :aria-busy="specSaving ? 'true' : undefined"
            @click="saveAllDirtySpec"
          >
            <Check :size="14" :stroke-width="1.75" aria-hidden="true" />
            {{ specSaving ? 'Saving changes…' : 'Save changes' }}
          </button>
        </div>
      </div>
    </div>
  </div>
</template>
