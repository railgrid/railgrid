<script setup lang="ts">
import { computed, ref } from 'vue'
import { ArrowRight } from 'lucide-vue-next'
import { addonTargetHref } from '@portal/addons/addonLinks'
import AIComposer from '@portal/agentkit/AIComposer.vue'
import AIConversationComposer from '@portal/agentkit/AIConversationComposer.vue'
import AINoModelsSetupCard from '@portal/agentkit/AINoModelsSetupCard.vue'
import { resolveNoModelsSetup } from '@portal/agentkit/noModelsSetup'
import AIPrimaryAction from '@portal/agentkit/AIPrimaryAction.vue'
import AIWelcomeCanvas from '@portal/agentkit/AIWelcomeCanvas.vue'
import { welcomeFirstName, welcomeGreeting } from '@portal/agentkit/welcome'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import WorkspaceActionsNav from './WorkspaceActionsNav.vue'
import type { ApiClient } from '../api'
import type { AppStore } from '../store'
import { useAgentsRuntime, useStoreRevision } from '../vue/runtime'
import {
  chatProviderSummary,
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
const draft = ref('')
const composerRef = ref<InstanceType<typeof AIConversationComposer> | null>(null)
const primaryCtaRef = ref<HTMLElement | null>(null)

const providerSummary = computed(() => { revision.value; return chatProviderSummary(props.store) })
const modelsError = computed(() => { revision.value; return modelsLoadError(props.store) })
const noChatModels = computed(() => { revision.value; return noConfirmedChatModels(props.store) })
const isReady = computed(() => !modelsError.value && !noChatModels.value)
const setupMode = computed(() => !isReady.value)

const userName = computed(() => welcomeFirstName(null, liveCtx.value?.user?.email))
const greeting = computed(() => welcomeGreeting(userName.value))
const noModelsSetup = computed(() => resolveNoModelsSetup({
  hasChatProvider: providerSummary.value.hasChatProvider,
  hasReadyChatProvider: providerSummary.value.hasReadyChatProvider,
  providerLabel: providerSummary.value.providerLabel,
  providerCount: providerSummary.value.providerCount,
}))
const aiModelsHref = computed(() => addonTargetHref(liveCtx.value, { addon: 'ai', path: noModelsSetup.value.path }))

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
  <AIWelcomeCanvas
    :class="{ 'agents-zero-welcome-haze': !compact }"
    :heading="greeting"
    :heading-tag="compact ? 'h2' : 'h1'"
    :setup-mode="setupMode"
    :compact="compact"
    :aria-label="compact ? 'Workspace Assistant' : 'Start a thread'"
  >
    <template v-if="!compact && isReady" #actions>
      <WorkspaceActionsNav :ctx="liveCtx" />
    </template>

    <template #dock>
      <div v-if="modelsError" class="agents-zero-error-block">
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

      <AINoModelsSetupCard
        v-else-if="noChatModels"
        :compact="compact"
        :title="noModelsSetup.title"
        :placeholder="noModelsSetup.placeholder"
        :status-text="noModelsSetup.statusText"
        :provider-state="providerSummary.providerState"
        :provider-label="providerSummary.providerLabel"
        :provider-brand="providerSummary.providerBrand"
      >
        <template #primary>
          <a
            v-if="aiModelsHref"
            ref="primaryCtaRef"
            :href="aiModelsHref"
            class="k-btn k-btn--primary"
            @click="emit('open-models', noModelsSetup.path, $event)"
          >
            <span>{{ noModelsSetup.ctaLabel }}</span>
            <ArrowRight :size="14" :stroke-width="1.75" aria-hidden="true" />
          </a>
          <button
            v-else
            ref="primaryCtaRef"
            type="button"
            class="k-btn k-btn--primary"
            @click="emit('open-models', noModelsSetup.path)"
          >
            <span>{{ noModelsSetup.ctaLabel }}</span>
            <ArrowRight :size="14" :stroke-width="1.75" aria-hidden="true" />
          </button>
        </template>
        <template #secondary>
          <template v-if="compact">
            Or
            <button
              type="button"
              class="k-ai-model-setup__link"
              @click="emit('create-agent')"
            >
              create an edge CLI agent
            </button>.
          </template>
          <template v-else>
            Or
            <button
              type="button"
              class="k-ai-model-setup__link"
              @click="emit('create-agent')"
            >
              create an edge CLI agent
            </button>
            to use Claude Code, Codex, or Antigravity on your machine.
          </template>
        </template>
      </AINoModelsSetupCard>

      <form v-else class="agents-zero-composer-form" @submit.prevent="submit">
        <AIComposer :compact="compact" class="k-ai-composer--adaptive" :disabled="submitting">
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
              :placeholder="compact ? 'Ask about this page…' : 'Ask about apps, edges, or infrastructure…'"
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
    </template>

    <template v-if="isReady" #caption>
      <p v-if="error" role="alert" class="agents-zero-error">{{ error }}</p>
      <div v-else class="agents-zero-caption" role="status">
        <span>
          {{ compact
            ? 'Your first message creates a Workspace Assistant,'
            : 'Your first message automatically creates a Workspace Assistant.' }}
        </span>
        <button type="button" class="agents-zero-status-link" @click="emit('create-agent')">
          {{ compact ? 'or create a custom agent' : 'Create custom agent' }}
        </button>
      </div>
    </template>
  </AIWelcomeCanvas>
</template>
