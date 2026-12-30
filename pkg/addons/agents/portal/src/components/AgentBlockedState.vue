<script setup lang="ts">
import { computed, ref, useId, watch } from 'vue'
import {
  ArrowRight,
  Check,
  ChevronRight,
  Circle,
  Cpu,
  Loader2,
  TriangleAlert,
  Wrench,
} from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { aiPageHref } from '../api'
import type { BlockedAgentRecovery } from '../blockedRecovery'
import type { SetupStep } from '../readiness'
import type { RailgridContext } from '../types'

const props = withDefaults(defineProps<{
  agentName: string
  recovery: BlockedAgentRecovery
  setupSteps: readonly SetupStep[]
  ctx?: RailgridContext | null
  compact?: boolean
  switching?: boolean
  switchError?: string
}>(), {
  ctx: null,
  compact: false,
  switching: false,
  switchError: '',
})

const emit = defineEmits<{
  'switch-model': [modelName: string]
  'open-config': []
  'open-ai': [path: string, event?: MouseEvent]
}>()

const headingId = `agents-blocked-${useId()}`
const selectedModel = ref('')

watch(
  () => props.recovery,
  next => {
    if (next.kind !== 'missing-model-switch') return
    if (!next.availableModels.some(m => m.name === selectedModel.value)) {
      selectedModel.value = next.availableModels[0]?.name ?? ''
    }
  },
  { immediate: true },
)

const doneCount = computed(() => props.setupSteps.filter(s => s.state === 'done').length)
const diagSummary = computed(() => `${doneCount.value}/${props.setupSteps.length} ready`)
const failingDiagnosticNote = computed(() => {
  if (props.recovery.kind === 'no-workspace-models') {
    return 'No chat models are configured in this workspace yet.'
  }
  if (props.recovery.kind === 'missing-model-switch' && !props.recovery.missingModelName) {
    return 'No workspace model is assigned to this agent yet.'
  }
  if (props.recovery.kind === 'other-blocker') {
    return props.recovery.detail
  }
  return props.setupSteps.find(s => s.state === 'blocked')?.message?.trim() || ''
})
const primaryAiPath = computed(() => {
  if (props.recovery.kind === 'no-workspace-models') return props.recovery.setup.path
  if (props.recovery.kind === 'model-not-ready') return props.recovery.settingsPath
  return 'models'
})
const primaryAiHref = computed(() => aiPageHref(props.ctx, primaryAiPath.value))
const manageModelsHref = computed(() => aiPageHref(props.ctx, 'models'))

function applySelectedModel(): void {
  if (!selectedModel.value || props.switching) return
  emit('switch-model', selectedModel.value)
}

function switchToModel(modelName: string): void {
  if (!modelName || props.switching) return
  emit('switch-model', modelName)
}

function stepSelectedModel(delta: number, event?: KeyboardEvent): void {
  if (props.recovery.kind !== 'missing-model-switch' || props.switching) return
  const list = props.recovery.availableModels
  if (!list.length) return
  const idx = list.findIndex(m => m.name === selectedModel.value)
  const nextIndex = (idx < 0 ? 0 : idx + delta + list.length) % list.length
  selectedModel.value = list[nextIndex].name
  const parent = (event?.currentTarget as HTMLElement | null)?.parentElement
  const target = parent?.children.item(nextIndex) as HTMLElement | null
  target?.focus?.()
}
</script>

<template>
  <div class="agents-blocked-stage" :class="{ 'agents-blocked-stage--compact': compact }">
    <div class="agents-blocked-contour" aria-hidden="true" />
    <section
      class="k-card k-card--flat agents-blocked-card"
      :class="{ 'agents-blocked-card--compact': compact }"
      :aria-labelledby="headingId"
      data-agent-blocked-card
    >
      <!-- Case 1: 0 chat models in workspace -->
      <template v-if="recovery.kind === 'no-workspace-models'">
        <div class="agents-blocked-lead">
          <span class="agents-blocked-badge agents-blocked-badge--warning" aria-hidden="true">
            <Cpu :size="18" :stroke-width="1.75" />
          </span>
          <div class="agents-blocked-copy">
            <h2 :id="headingId" class="agents-blocked-title">Connect a model to wake up {{ agentName }}</h2>
            <p class="agents-blocked-desc">
              {{ recovery.hasProvider && recovery.hasReadyProvider
                ? 'Your provider connection is ready, but no workspace models exist yet. Add one and this agent will recover once configured. Your draft below is kept.'
                : recovery.hasProvider
                  ? 'A provider connection is saved, but none is ready yet. Check its connection or add a model so this agent can recover. Your draft below is kept.'
                  : 'This workspace does not have an AI model provider connected yet. Add one in AI settings to start chatting. Your draft below is kept.' }}
            </p>
          </div>
        </div>
        <div class="agents-blocked-actions">
          <a
            v-if="primaryAiHref"
            :href="primaryAiHref"
            class="k-btn k-btn--primary"
            @click="emit('open-ai', recovery.setup.path, $event)"
          >
            <span>{{ recovery.setup.label }}</span>
            <ArrowRight :size="14" :stroke-width="1.75" aria-hidden="true" />
          </a>
          <button
            v-else
            type="button"
            class="k-btn k-btn--primary"
            @click="emit('open-ai', recovery.setup.path)"
          >
            <span>{{ recovery.setup.label }}</span>
            <ArrowRight :size="14" :stroke-width="1.75" aria-hidden="true" />
          </button>
        </div>
      </template>

      <!-- Case 2: Missing model, other workspace chat models exist -->
      <template v-else-if="recovery.kind === 'missing-model-switch'">
        <div class="agents-blocked-lead">
          <span class="agents-blocked-badge agents-blocked-badge--warning" aria-hidden="true">
            <TriangleAlert :size="18" :stroke-width="1.75" />
          </span>
          <div class="agents-blocked-copy">
            <h2 :id="headingId" class="agents-blocked-title">
              {{ recovery.missingModelName ? `${agentName}’s model isn’t available` : `Choose a model for ${agentName}` }}
            </h2>
            <p class="agents-blocked-desc">
              <template v-if="recovery.missingModelName">
                Configured model <code class="agents-blocked-code">{{ recovery.missingModelName }}</code> is no longer available. Pick another workspace model to continue.
              </template>
              <template v-else>
                Pick a workspace model below to finish setting up {{ agentName }}. Your draft below is kept.
              </template>
            </p>
          </div>
        </div>

        <div class="agents-blocked-model-list" role="radiogroup" :aria-label="`Select model for ${agentName}`">
          <button
            v-for="choice in recovery.availableModels"
            :key="choice.name"
            type="button"
            class="agents-blocked-model-option"
            :class="{ 'is-selected': selectedModel === choice.name }"
            role="radio"
            :aria-checked="selectedModel === choice.name"
            :disabled="switching"
            @click="selectedModel = choice.name"
            @keydown.down.prevent="stepSelectedModel(1, $event)"
            @keydown.up.prevent="stepSelectedModel(-1, $event)"
          >
            <span class="agents-blocked-radio" aria-hidden="true">
              <span v-if="selectedModel === choice.name" class="agents-blocked-radio-dot" />
            </span>
            <span class="agents-blocked-model-meta">
              <span class="agents-blocked-model-name">{{ choice.label }}</span>
              <span class="agents-blocked-model-sub">{{ choice.name }}{{ choice.providerName ? ` · ${choice.providerName}` : '' }}</span>
            </span>
            <span class="agents-blocked-tags">
              <span v-if="choice.isDefault" class="agents-blocked-tag agents-blocked-tag--accent">Default</span>
              <span v-if="!choice.ready" class="agents-blocked-tag agents-blocked-tag--warning">Not ready</span>
            </span>
          </button>
        </div>

        <InlineNotification
          v-if="switchError"
          tone="error"
          title="Could not switch model"
          :message="switchError"
        />

        <div class="agents-blocked-actions agents-blocked-actions--split">
          <button
            type="button"
            class="k-btn k-btn--primary"
            :disabled="switching || !selectedModel"
            @click="applySelectedModel"
          >
            <Loader2 v-if="switching" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span>{{ switching ? 'Updating…' : `Use ${selectedModel}` }}</span>
            <Check v-if="!switching" :size="14" :stroke-width="2" aria-hidden="true" />
          </button>
          <a
            v-if="manageModelsHref"
            :href="manageModelsHref"
            class="agents-blocked-link"
            @click="emit('open-ai', 'models', $event)"
          >
            Manage models
          </a>
          <button
            v-else
            type="button"
            class="agents-blocked-link"
            @click="emit('open-ai', 'models')"
          >
            Manage models
          </button>
        </div>
      </template>

      <!-- Case 3: Model exists, ModelNotReady -->
      <template v-else-if="recovery.kind === 'model-not-ready'">
        <div class="agents-blocked-lead">
          <span class="agents-blocked-badge agents-blocked-badge--danger" aria-hidden="true">
            <TriangleAlert :size="18" :stroke-width="1.75" />
          </span>
          <div class="agents-blocked-copy">
            <div class="agents-blocked-title-row">
              <h2 :id="headingId" class="agents-blocked-title">{{ recovery.modelName || 'Assigned model' }} is not responding</h2>
              <span class="agents-blocked-tag agents-blocked-tag--danger">ModelNotReady</span>
            </div>
            <p class="agents-blocked-desc">{{ recovery.detail }} Your draft below is kept.</p>
          </div>
        </div>

        <InlineNotification
          v-if="switchError"
          tone="error"
          title="Could not switch model"
          :message="switchError"
        />

        <div class="agents-blocked-actions">
          <a
            v-if="primaryAiHref"
            :href="primaryAiHref"
            class="k-btn k-btn--primary"
            @click="emit('open-ai', recovery.settingsPath, $event)"
          >
            <span>Check {{ recovery.modelName || 'model' }} settings</span>
            <ArrowRight :size="14" :stroke-width="1.75" aria-hidden="true" />
          </a>
          <button
            v-else
            type="button"
            class="k-btn k-btn--primary"
            @click="emit('open-ai', recovery.settingsPath)"
          >
            <span>Check {{ recovery.modelName || 'model' }} settings</span>
            <ArrowRight :size="14" :stroke-width="1.75" aria-hidden="true" />
          </button>
          <button
            v-if="recovery.alternateReadyModels.length"
            type="button"
            class="k-btn k-btn--ghost"
            :disabled="switching"
            @click="switchToModel(recovery.alternateReadyModels[0].name)"
          >
            <Loader2 v-if="switching" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span>Switch to {{ recovery.alternateReadyModels[0].name }}</span>
          </button>
        </div>
      </template>

      <!-- Case 4: Non-model blocker / fallback -->
      <template v-else>
        <div class="agents-blocked-lead">
          <span class="agents-blocked-badge agents-blocked-badge--warning" aria-hidden="true">
            <Wrench :size="18" :stroke-width="1.75" />
          </span>
          <div class="agents-blocked-copy">
            <div class="agents-blocked-title-row">
              <h2 :id="headingId" class="agents-blocked-title">{{ recovery.stepLabel }} needs attention</h2>
              <span class="agents-blocked-tag agents-blocked-tag--warning">{{ recovery.stepLabel }}</span>
            </div>
            <p class="agents-blocked-desc">{{ recovery.detail }} Your draft below is kept.</p>
          </div>
        </div>

        <div class="agents-blocked-actions">
          <template v-if="recovery.fix === 'models'">
            <a
              v-if="manageModelsHref"
              :href="manageModelsHref"
              class="k-btn k-btn--primary"
              @click="emit('open-ai', 'models', $event)"
            >
              <span>{{ recovery.fixLabel }}</span>
              <ArrowRight :size="14" :stroke-width="1.75" aria-hidden="true" />
            </a>
            <button
              v-else
              type="button"
              class="k-btn k-btn--primary"
              @click="emit('open-ai', 'models')"
            >
              <span>{{ recovery.fixLabel }}</span>
              <ArrowRight :size="14" :stroke-width="1.75" aria-hidden="true" />
            </button>
          </template>
          <button
            v-else
            type="button"
            class="k-btn k-btn--primary"
            @click="emit('open-config')"
          >
            <span>{{ recovery.fixLabel }}</span>
            <ArrowRight :size="14" :stroke-width="1.75" aria-hidden="true" />
          </button>
        </div>
      </template>

      <!-- Collapsible internal readiness matrix -->
      <details v-if="setupSteps.length" class="agents-blocked-diag">
        <summary class="agents-blocked-diag__summary">
          <span class="agents-blocked-diag__label">
            <ChevronRight class="agents-blocked-diag__chevron" :size="14" :stroke-width="2" aria-hidden="true" />
            <span>Diagnostics</span>
          </span>
          <span class="agents-blocked-tag">{{ diagSummary }}</span>
        </summary>
        <ol
          class="agents-setup-steps agents-blocked-diag__steps"
          :class="{ 'is-compact': compact }"
          aria-label="Setup steps"
        >
          <li v-for="step in setupSteps" :key="step.type" :class="`is-${step.state}`">
            <Check v-if="step.state === 'done'" :size="14" :stroke-width="2" aria-hidden="true" />
            <Loader2 v-else-if="step.state === 'current'" class="k-spin" :size="14" :stroke-width="2" aria-hidden="true" />
            <TriangleAlert v-else-if="step.state === 'blocked'" :size="14" :stroke-width="2" aria-hidden="true" />
            <Circle v-else :size="14" :stroke-width="2" aria-hidden="true" />
            <span class="agents-setup-step-label">{{ step.label }}</span>
            <span class="sr-only">{{ step.state === 'done' ? 'done' : step.state === 'current' ? 'in progress' : step.state === 'blocked' ? 'needs attention' : 'not started' }}</span>
          </li>
        </ol>
        <p v-if="failingDiagnosticNote" class="agents-blocked-diag__note">{{ failingDiagnosticNote }}</p>
      </details>
    </section>
  </div>
</template>
