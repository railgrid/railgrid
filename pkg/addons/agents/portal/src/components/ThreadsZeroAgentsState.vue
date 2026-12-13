<script setup lang="ts">
import { computed, nextTick, ref } from 'vue'
import { ArrowRight, Bot, Cpu, Sparkles } from 'lucide-vue-next'
import { addonTargetHref } from '@portal/addons/addonLinks'
import AIComposer from '@portal/agentkit/AIComposer.vue'
import AIPrimaryAction from '@portal/agentkit/AIPrimaryAction.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { modelLabel } from '../agent-config'
import type { ApiClient } from '../api'
import type { AppStore } from '../store'
import { useStoreRevision } from '../vue/runtime'
import {
  aiModelSetupAction,
  hasChatModelProvider,
  modelsLoadError,
  noConfirmedChatModels,
  pickDefaultChatModel,
} from '../workspaceBootstrap'

const STARTER_CHIPS = [
  'Inspect connected clusters',
  'Summarize open workspace tasks',
  'Scaffold a new web app',
]

const props = withDefaults(defineProps<{
  store: AppStore
  api: ApiClient
  compact?: boolean
  submitting?: boolean
  error?: string
}>(), {
  compact: false,
  submitting: false,
  error: '',
})

const emit = defineEmits<{
  send: [prompt: string]
  'create-agent': []
  'open-models': [path: string, event?: MouseEvent]
}>()

const revision = useStoreRevision(() => props.store)
const draft = ref('')
const textareaRef = ref<HTMLTextAreaElement | null>(null)
const primaryCtaRef = ref<HTMLElement | null>(null)

const hasChatProvider = computed(() => { revision.value; return hasChatModelProvider(props.store) })
const setupAction = computed(() => { revision.value; return aiModelSetupAction(props.store) })
const aiModelsHref = computed(() => addonTargetHref(props.api.ctx, { addon: 'ai', path: setupAction.value.path }))
const modelsError = computed(() => { revision.value; return modelsLoadError(props.store) })
const defaultModel = computed(() => { revision.value; return pickDefaultChatModel(props.store) })
const noChatModels = computed(() => { revision.value; return noConfirmedChatModels(props.store) })
const defaultModelName = computed(() => (defaultModel.value ? modelLabel(defaultModel.value) : ''))

const canSend = computed(() => Boolean(draft.value.trim()) && !props.submitting)

function retryModels(): void {
  if (props.store.refreshAll) {
    void props.store.refreshAll(['models', 'modelProviders'])
    return
  }
  void props.store.refresh('models')
}

function autoGrow(): void {
  const el = textareaRef.value
  if (!el) return
  el.style.height = 'auto'
  el.style.height = `${Math.min(el.scrollHeight, 160)}px`
}

function submit(): void {
  const prompt = draft.value.trim()
  if (!prompt || props.submitting) return
  emit('send', prompt)
}

function handleKeydown(event: KeyboardEvent): void {
  if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) {
    event.preventDefault()
    submit()
  }
}

async function applyChip(chip: string): Promise<void> {
  draft.value = chip
  await nextTick()
  autoGrow()
  textareaRef.value?.focus()
}

function focusComposer(): void {
  if (textareaRef.value) {
    textareaRef.value.focus()
    return
  }
  primaryCtaRef.value?.focus()
}

defineExpose({ focusComposer })
</script>

<template>
  <!-- Compact docked side-panel variant -->
  <div v-if="compact" class="agents-zero-state agents-zero-state--compact">
    <template v-if="modelsError">
      <div class="agents-zero-compact-center agents-zero-error-block">
        <InlineNotification
          tone="error"
          title="Could not load workspace models"
          :message="modelsError"
          action-label="Retry"
          :action-busy="store.models.loading || store.modelProviders.loading"
          @action="retryModels"
        />
        <button
          type="button"
          class="k-btn k-btn--ghost"
          @click="emit('create-agent')"
        >
          Create custom agent
        </button>
      </div>
    </template>

    <template v-else-if="noChatModels">
      <div class="agents-zero-compact-center">
        <span class="agents-zero-badge agents-zero-badge--warning" aria-hidden="true">
          <Cpu :size="18" :stroke-width="1.75" />
        </span>
        <h2 class="agents-zero-title">{{ hasChatProvider ? 'Add a model to chat' : 'Connect a model to chat' }}</h2>
        <p class="agents-zero-desc">
          {{ hasChatProvider
            ? 'Add a workspace model or create a Harness agent to start using this panel.'
            : 'Add a workspace model provider or create a Harness agent to start using this panel.' }}
        </p>
        <div class="agents-zero-compact-actions">
          <a
            v-if="aiModelsHref"
            :href="aiModelsHref"
            class="k-btn k-btn--primary"
            @click="emit('open-models', setupAction.path, $event)"
          >
            {{ setupAction.label }}
          </a>
          <button
            v-else
            type="button"
            class="k-btn k-btn--primary"
            @click="emit('open-models', setupAction.path)"
          >
            {{ setupAction.label }}
          </button>
          <button
            type="button"
            class="k-btn k-btn--ghost"
            @click="emit('create-agent')"
          >
            Create Harness agent
          </button>
        </div>
      </div>
    </template>

    <template v-else>
      <div class="agents-zero-compact-center">
        <span class="agents-zero-badge agents-zero-badge--accent" aria-hidden="true">
          <Bot :size="18" :stroke-width="1.75" />
        </span>
        <h2 class="agents-zero-title">Ready to help</h2>
        <p class="agents-zero-desc">
          Your first message automatically creates a <strong>Workspace Assistant</strong> with page context.
        </p>
        <button
          type="button"
          class="agents-zero-link"
          @click="emit('create-agent')"
        >
          Create custom agent
        </button>
      </div>

      <form class="agents-zero-compact-form" @submit.prevent="submit">
        <AIComposer compact :disabled="submitting">
          <template #editor>
            <textarea
              ref="textareaRef"
              v-model="draft"
              rows="2"
              class="agents-zero-textarea"
              placeholder="Ask about this page…"
              aria-label="Message Workspace Assistant"
              :disabled="submitting"
              @input="autoGrow"
              @keydown="handleKeydown"
            />
          </template>
          <template #primary>
            <AIPrimaryAction
              state="send"
              type="submit"
              aria-label="Send"
              title="Send"
              :disabled="!canSend"
              :loading="submitting"
            />
          </template>
          <template #footer>
            <div class="agents-zero-composer-meta">
              <span class="agents-zero-tag">Auto-create assistant</span>
              <span v-if="defaultModelName" class="agents-zero-model-name">· {{ defaultModelName }}</span>
            </div>
          </template>
        </AIComposer>
        <p v-if="error" role="alert" class="agents-zero-error">{{ error }}</p>
      </form>
    </template>
  </div>

  <!-- Full Threads workspace variant -->
  <div v-else class="agents-zero-state">
    <div class="agents-zero-contour" aria-hidden="true" />

    <div v-if="modelsError" class="agents-zero-stack agents-zero-stack--models agents-zero-error-block">
      <InlineNotification
        tone="error"
        title="Could not load workspace models"
        :message="modelsError"
        action-label="Retry"
        :action-busy="store.models.loading || store.modelProviders.loading"
        @action="retryModels"
      />
      <button
        type="button"
        class="k-btn k-btn--ghost"
        @click="emit('create-agent')"
      >
        Create custom agent
      </button>
    </div>

    <div v-else-if="noChatModels" class="agents-zero-stack agents-zero-stack--models">
      <span class="agents-zero-badge agents-zero-badge--warning" aria-hidden="true">
        <Cpu :size="20" :stroke-width="1.75" />
      </span>
      <h1 class="agents-zero-heading">{{ hasChatProvider ? 'Add a model to start chatting' : 'Connect a model to start chatting' }}</h1>
      <p class="agents-zero-subtitle">
        {{ hasChatProvider
          ? 'Your provider connection is ready, but Threads needs at least one model in this workspace before Workspace Assistant can reply.'
          : 'Threads needs at least one model provider in this workspace before Workspace Assistant can reply.' }}
      </p>

      <div class="k-card k-card--flat agents-zero-card">
        <div class="agents-zero-step">
          <div class="agents-zero-step-lead">
            <span class="agents-zero-step-num agents-zero-step-num--primary" aria-hidden="true">1</span>
            <div class="agents-zero-step-copy">
              <div class="agents-zero-step-title-row">
                <span class="agents-zero-step-title">{{ hasChatProvider ? 'Add a workspace model' : 'Configure a model provider' }}</span>
                <span class="agents-zero-tag agents-zero-tag--accent">Recommended</span>
              </div>
              <p class="agents-zero-step-desc">
                {{ hasChatProvider
                  ? 'Select a model from your connected provider in AI settings.'
                  : 'Add OpenAI, Anthropic, OpenRouter, or a local Ollama endpoint in AI settings.' }}
              </p>
            </div>
          </div>
          <a
            v-if="aiModelsHref"
            ref="primaryCtaRef"
            :href="aiModelsHref"
            class="k-btn k-btn--primary agents-zero-step-cta"
            @click="emit('open-models', setupAction.path, $event)"
          >
            <span>{{ setupAction.label }}</span>
            <ArrowRight :size="14" :stroke-width="1.75" aria-hidden="true" />
          </a>
          <button
            v-else
            ref="primaryCtaRef"
            type="button"
            class="k-btn k-btn--primary agents-zero-step-cta"
            @click="emit('open-models', setupAction.path)"
          >
            <span>{{ setupAction.label }}</span>
            <ArrowRight :size="14" :stroke-width="1.75" aria-hidden="true" />
          </button>
        </div>

        <div class="agents-zero-step">
          <div class="agents-zero-step-lead">
            <span class="agents-zero-step-num" aria-hidden="true">2</span>
            <div class="agents-zero-step-copy">
              <span class="agents-zero-step-title">Create a Harness agent</span>
              <p class="agents-zero-step-desc">
                Run Claude Code, Codex, or Antigravity directly — brings its own model runtime without workspace AI setup.
              </p>
            </div>
          </div>
          <button
            type="button"
            class="k-btn k-btn--ghost agents-zero-step-cta"
            @click="emit('create-agent')"
          >
            <span>Create Harness agent</span>
            <ArrowRight :size="14" :stroke-width="1.75" aria-hidden="true" />
          </button>
        </div>
      </div>
    </div>

    <div v-else class="agents-zero-stack">
      <span class="agents-zero-badge agents-zero-badge--accent" aria-hidden="true">
        <Sparkles :size="20" :stroke-width="1.75" />
      </span>
      <h1 class="agents-zero-heading">Start your first thread</h1>
      <p class="agents-zero-subtitle">
        Send a message below to automatically create a Workspace Assistant, or set up a custom agent.
      </p>

      <form class="agents-zero-form" @submit.prevent="submit">
        <AIComposer :disabled="submitting">
          <template #editor>
            <textarea
              ref="textareaRef"
              v-model="draft"
              rows="3"
              class="agents-zero-textarea"
              placeholder="Ask Workspace Assistant to inspect edges, check repos, or build an app…"
              aria-label="Start your first thread"
              :disabled="submitting"
              @input="autoGrow"
              @keydown="handleKeydown"
            />
          </template>
          <template #primary>
            <AIPrimaryAction
              state="send"
              type="submit"
              aria-label="Send"
              title="Send"
              :disabled="!canSend"
              :loading="submitting"
            />
          </template>
          <template #footer>
            <div class="agents-zero-composer-meta">
              <span class="agents-zero-tag">
                <Bot :size="12" :stroke-width="1.75" aria-hidden="true" />
                <span>Workspace Assistant (auto)</span>
              </span>
              <span v-if="defaultModelName" class="agents-zero-model-name">· {{ defaultModelName }}</span>
            </div>
          </template>
        </AIComposer>
        <p v-if="error" role="alert" class="agents-zero-error">{{ error }}</p>
      </form>

      <div class="agents-zero-chips" role="group" aria-label="Starter prompts">
        <button
          v-for="chip in STARTER_CHIPS"
          :key="chip"
          type="button"
          class="agents-zero-chip"
          :disabled="submitting"
          @click="applyChip(chip)"
        >
          {{ chip }}
        </button>
      </div>

      <p class="agents-zero-footer">
        Need custom instructions, restricted tools, or a Harness runtime?
        <button type="button" class="agents-zero-link" @click="emit('create-agent')">
          Create custom agent →
        </button>
      </p>
    </div>
  </div>
</template>
