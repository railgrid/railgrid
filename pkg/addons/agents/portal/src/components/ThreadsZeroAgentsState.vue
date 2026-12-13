<script setup lang="ts">
import { computed, ref, useId } from 'vue'
import { ArrowRight, Cpu } from 'lucide-vue-next'
import { addonTargetHref } from '@portal/addons/addonLinks'
import AIComposer from '@portal/agentkit/AIComposer.vue'
import AIConversationComposer from '@portal/agentkit/AIConversationComposer.vue'
import AIPrimaryAction from '@portal/agentkit/AIPrimaryAction.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import WorkspaceActionsNav from './WorkspaceActionsNav.vue'
import type { ApiClient } from '../api'
import type { AppStore } from '../store'
import { useAgentsRuntime, useStoreRevision } from '../vue/runtime'
import {
  aiModelSetupAction,
  hasChatModelProvider,
  modelsLoadError,
  noConfirmedChatModels,
} from '../workspaceBootstrap'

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
const agentsRuntime = useAgentsRuntime()
const liveCtx = computed(() => agentsRuntime?.ctx.value ?? props.api.ctx)
const markGradientId = `rg-threads-zero-mark-${useId()}`
const draft = ref('')
const composerRef = ref<InstanceType<typeof AIConversationComposer> | null>(null)
const primaryCtaRef = ref<HTMLElement | null>(null)

const hasChatProvider = computed(() => { revision.value; return hasChatModelProvider(props.store) })
const setupAction = computed(() => { revision.value; return aiModelSetupAction(props.store) })
const aiModelsHref = computed(() => addonTargetHref(liveCtx.value, { addon: 'ai', path: setupAction.value.path }))
const modelsError = computed(() => { revision.value; return modelsLoadError(props.store) })
const noChatModels = computed(() => { revision.value; return noConfirmedChatModels(props.store) })
const isReady = computed(() => !modelsError.value && !noChatModels.value)

const firstName = computed(() => {
  const email = liveCtx.value?.user?.email?.trim() ?? ''
  const at = email.indexOf('@')
  if (at > 0) {
    const segment = email.slice(0, at).split(/[._+-]/)[0]
    if (segment && /[a-zA-Z]/.test(segment)) {
      return segment.charAt(0).toUpperCase() + segment.slice(1)
    }
  }
  return ''
})

const greeting = computed(() =>
  firstName.value ? `Good to see you, ${firstName.value}. What's next?` : "Good to see you. What's next?")

const canSend = computed(() => Boolean(draft.value.trim()) && !props.submitting)

function retryModels(): void {
  if (props.store.refreshAll) {
    void props.store.refreshAll(['models', 'modelProviders'])
    return
  }
  void props.store.refresh('models')
}

function submit(): void {
  const prompt = draft.value.trim()
  if (!prompt || props.submitting) return
  emit('send', prompt)
}

function focusComposer(): void {
  if (composerRef.value) {
    composerRef.value.focus()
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
        <svg class="agents-chat-welcome__mark agents-zero-mark--compact" viewBox="0 0 24 24" fill="none" aria-hidden="true">
          <defs>
            <linearGradient :id="markGradientId" x1="12" y1="2" x2="12" y2="22" gradientUnits="userSpaceOnUse">
              <stop offset="0%" stop-color="var(--color-accent)" stop-opacity="0.9" />
              <stop offset="100%" stop-color="var(--color-accent)" stop-opacity="0.22" />
            </linearGradient>
          </defs>
          <path
            d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"
            fill="none"
            :stroke="`url(#${markGradientId})`"
            stroke-width="2.5"
            stroke-linecap="round"
            stroke-linejoin="round"
          />
        </svg>
        <h2 class="agents-zero-hero__heading agents-zero-hero__heading--compact">{{ greeting }}</h2>
      </div>

      <div class="agents-zero-compact-form">
        <form class="agents-zero-composer-form" @submit.prevent="submit">
          <AIComposer compact class="k-ai-composer--adaptive" :disabled="submitting">
            <template #editor>
              <AIConversationComposer
                ref="composerRef"
                :model-value="draft"
                :skills="[]"
                :commands="[]"
                :attachments-available="false"
                :disabled="submitting"
                :submitting="false"
                :queueing-enabled="false"
                placeholder="Ask about this page…"
                @update:model-value="draft = $event"
                @submit="submit"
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
          </AIComposer>
        </form>
        <p v-if="error" role="alert" class="agents-zero-error">{{ error }}</p>
        <p v-else role="status" class="agents-zero-status">
          Your first message creates a Workspace Assistant, or
          <button type="button" class="agents-zero-status-link" @click="emit('create-agent')">create a custom agent</button>.
        </p>
      </div>
    </template>
  </div>

  <!-- Full Threads workspace variant -->
  <div v-else class="agents-zero-state" :class="{ 'agents-zero-state--ready': isReady }">
    <div v-if="!isReady" class="agents-zero-contour" aria-hidden="true" />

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

    <template v-else>
      <div class="agents-zero-hero">
        <svg class="agents-chat-welcome__mark" viewBox="0 0 24 24" fill="none" aria-hidden="true">
          <defs>
            <linearGradient :id="markGradientId" x1="12" y1="2" x2="12" y2="22" gradientUnits="userSpaceOnUse">
              <stop offset="0%" stop-color="var(--color-accent)" stop-opacity="0.9" />
              <stop offset="100%" stop-color="var(--color-accent)" stop-opacity="0.22" />
            </linearGradient>
          </defs>
          <path
            d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"
            fill="none"
            :stroke="`url(#${markGradientId})`"
            stroke-width="2.5"
            stroke-linecap="round"
            stroke-linejoin="round"
          />
        </svg>
        <h1 class="agents-zero-hero__heading">{{ greeting }}</h1>
      </div>

      <div class="agents-zero-dock">
        <WorkspaceActionsNav :ctx="liveCtx" />

        <div class="agents-zero-composer-shell">
          <div class="agents-zero-composer-wrap">
            <form class="agents-zero-composer-form" @submit.prevent="submit">
              <AIComposer class="k-ai-composer--adaptive" :disabled="submitting">
                <template #editor>
                  <AIConversationComposer
                    ref="composerRef"
                    :model-value="draft"
                    :skills="[]"
                    :commands="[]"
                    :attachments-available="false"
                    :disabled="submitting"
                    :submitting="false"
                    :queueing-enabled="false"
                    placeholder="Ask about apps, edges, or infrastructure…"
                    @update:model-value="draft = $event"
                    @submit="submit"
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
              </AIComposer>
            </form>
            <p v-if="error" role="alert" class="agents-zero-error">{{ error }}</p>
            <p v-else role="status" class="agents-zero-status">
              Your first message automatically creates a Workspace Assistant.
            </p>
          </div>
        </div>
      </div>
    </template>
  </div>
</template>
