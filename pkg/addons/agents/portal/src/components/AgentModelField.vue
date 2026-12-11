<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ExternalLink, Info, Loader2, Plus, RefreshCw, TriangleAlert } from 'lucide-vue-next'
import FormSelect, { type FormSelectOption } from '@portal/portalkit/FormSelect.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { toast } from '@portal/portalkit/toast'
import { aiPageHref, errorMessage, type ApiClient } from '../api'
import {
  chatModelProviders,
  chatModels,
  modelLabel,
  modelReady,
  providerDiscoveredModels,
  uniqueModelName,
} from '../agent-config'
import type { AppStore } from '../store'
import { useStoreRevision } from '../vue/runtime'

const CUSTOM_MODEL_OPTION = '__custom__'

const props = withDefaults(defineProps<{
  store: AppStore
  api: ApiClient
  modelValue: string
  disabled?: boolean
  error?: string
  checking?: boolean
}>(), {
  disabled: false,
  error: '',
  checking: false,
})

const emit = defineEmits<{
  'update:modelValue': [value: string]
  openExternalSetup: []
  refresh: []
}>()

const revision = useStoreRevision(() => props.store)

const chatModelList = computed(() => { revision.value; return chatModels(props.store) })
const credentialOptions = computed<FormSelectOption[]>(() => chatModelList.value.map(model => ({
  value: model.metadata.name,
  label: modelLabel(model),
})))
const selectedModel = computed(() => chatModelList.value.find(model => model.metadata.name === props.modelValue))
const selectedModelReady = computed(() => modelReady(selectedModel.value))

const chatProviders = computed(() => { revision.value; return chatModelProviders(props.store) })
const soleProvider = computed(() => chatProviders.value.length === 1 ? chatProviders.value[0] : null)
const providerOptions = computed<FormSelectOption[]>(() => chatProviders.value.map(provider => ({
  value: provider.metadata.name,
  label: provider.spec.type ? `${provider.metadata.name} · ${provider.spec.type}` : provider.metadata.name,
})))

const isChecking = computed(() => {
  revision.value
  return credentialOptions.value.length === 0 && Boolean(props.checking || props.store.models.loading)
})

// ---- Inline quick-add drawer (when a workspace already has a provider) -----

const quickAddOpen = ref(false)
const quickAddBusy = ref(false)
const quickAddError = ref('')
const selectedProviderName = ref('')
const selectedModelChoice = ref('')
const customModelId = ref('')

watch(chatProviders, providers => {
  if (providers.length === 0) {
    selectedProviderName.value = ''
    quickAddOpen.value = false
    return
  }
  if (!providers.some(p => p.metadata.name === selectedProviderName.value)) {
    selectedProviderName.value = providers[0].metadata.name
  }
}, { immediate: true })

const selectedProvider = computed(() => chatProviders.value.find(p => p.metadata.name === selectedProviderName.value))
const discoveredModels = computed(() => providerDiscoveredModels(selectedProvider.value))
const discoveredModelOptions = computed<FormSelectOption[]>(() => [
  ...discoveredModels.value.map(id => ({ value: id, label: id })),
  { value: CUSTOM_MODEL_OPTION, label: 'Enter a custom model ID…' },
])

watch(discoveredModels, models => {
  quickAddError.value = ''
  if (models.length > 0) {
    if (!models.includes(selectedModelChoice.value) && selectedModelChoice.value !== CUSTOM_MODEL_OPTION) {
      selectedModelChoice.value = models[0]
    }
  } else {
    selectedModelChoice.value = CUSTOM_MODEL_OPTION
  }
}, { immediate: true })

const showCustomInput = computed(() => discoveredModels.value.length === 0 || selectedModelChoice.value === CUSTOM_MODEL_OPTION)
const resolvedModelId = computed(() => (
  discoveredModels.value.length > 0 && selectedModelChoice.value !== CUSTOM_MODEL_OPTION
    ? selectedModelChoice.value
    : customModelId.value
).trim())

function toggleQuickAdd(): void {
  quickAddError.value = ''
  quickAddOpen.value = !quickAddOpen.value
}

async function submitQuickAdd(): Promise<void> {
  if (props.disabled || quickAddBusy.value) return
  const provider = selectedProvider.value
  const modelId = resolvedModelId.value
  if (!provider || !modelId) return
  quickAddBusy.value = true
  quickAddError.value = ''
  try {
    const resourceName = uniqueModelName(modelId, props.store.models.data)
    const created = await props.api.createModel(resourceName, provider.metadata.name, modelId, {
      displayName: modelId,
      default: chatModelList.value.length === 0,
    })
    await props.store.refresh('models')
    emit('update:modelValue', created.metadata.name)
    quickAddOpen.value = false
    customModelId.value = ''
    toast('info', 'Model connected.')
  } catch (e) {
    quickAddError.value = errorMessage(e)
  } finally {
    quickAddBusy.value = false
  }
}
</script>

<template>
  <div class="agents-template-parameter">
    <div class="agents-field-header">
      <span id="agent-create-model-label" class="agents-field-label">Model *</span>
      <a
        v-if="credentialOptions.length > 0"
        class="k-dashboard-action agents-setup-link"
        :href="aiPageHref(api.ctx, 'models')"
        target="_blank"
        rel="noopener noreferrer"
        @click="emit('openExternalSetup')"
        @auxclick.middle="emit('openExternalSetup')"
      >
        Manage models in AI <ExternalLink :size="14" aria-hidden="true" />
      </a>
    </div>

    <!-- Checking state (auto-refresh on return or explicit refresh) -->
    <div
      v-if="credentialOptions.length === 0 && isChecking"
      id="agent-create-model-empty"
      class="k-card k-card--flat agents-model-setup"
      role="status"
      aria-live="polite"
    >
      <div class="agents-model-setup__head">
        <Loader2 :size="16" class="k-spin agents-model-setup__icon agents-model-setup__icon--accent" aria-hidden="true" />
        <div class="agents-model-setup__copy">
          <p class="agents-model-setup__title">Checking workspace for new models…</p>
          <p class="agents-model-setup__desc">New models will be selected automatically.</p>
        </div>
      </div>
    </div>

    <!-- Empty state: no chat provider in workspace -->
    <div
      v-else-if="credentialOptions.length === 0 && chatProviders.length === 0"
      id="agent-create-model-empty"
      class="k-card k-card--flat agents-model-setup"
    >
      <div class="agents-model-setup__head">
        <TriangleAlert :size="16" class="agents-model-setup__icon agents-model-setup__icon--warning" aria-hidden="true" />
        <div class="agents-model-setup__copy">
          <p class="agents-model-setup__title">No chat model in this workspace</p>
          <p class="agents-model-setup__desc">
            Connect a model provider in AI first. Keep this tab open and your model will appear here automatically when you return.
          </p>
        </div>
      </div>
      <div class="agents-model-setup__actions">
        <a
          class="k-btn k-btn--primary agents-model-setup__cta"
          :href="aiPageHref(api.ctx, 'create/provider')"
          target="_blank"
          rel="noopener noreferrer"
          @click="emit('openExternalSetup')"
          @auxclick.middle="emit('openExternalSetup')"
        >
          Connect a provider in AI <ExternalLink :size="14" aria-hidden="true" />
        </a>
        <button
          type="button"
          class="k-btn k-btn--text agents-model-setup__refresh"
          :disabled="disabled || store.models.loading"
          @click="emit('refresh')"
        >
          <RefreshCw :size="14" aria-hidden="true" /> Refresh
        </button>
      </div>
    </div>

    <!-- Empty state: workspace has at least one chat provider, no chat model yet -->
    <div
      v-else-if="credentialOptions.length === 0"
      id="agent-create-model-empty"
      class="k-card k-card--flat agents-model-setup"
    >
      <div class="agents-model-setup__head">
        <Info :size="16" class="agents-model-setup__icon agents-model-setup__icon--warning" aria-hidden="true" />
        <div class="agents-model-setup__copy">
          <p class="agents-model-setup__title">Add a chat model to continue</p>
          <p v-if="soleProvider" class="agents-model-setup__desc">
            Your workspace is connected to <code>{{ soleProvider.metadata.name }}</code>, but no chat model is added yet.
          </p>
          <p v-else class="agents-model-setup__desc">
            Your workspace has {{ chatProviders.length }} connected providers, but no chat model is added yet.
          </p>
        </div>
      </div>
      <div class="agents-model-setup__actions">
        <div class="agents-model-setup__cta-group">
          <button
            type="button"
            class="k-btn k-btn--primary agents-model-setup__cta"
            :aria-expanded="quickAddOpen"
            :disabled="disabled || quickAddBusy"
            @click="toggleQuickAdd"
          >
            <Plus :size="14" aria-hidden="true" />
            {{ soleProvider ? `Quick-add from ${soleProvider.metadata.name}` : 'Quick-add a model' }}
          </button>
          <a
            class="k-btn k-btn--ghost agents-model-setup__cta"
            :href="aiPageHref(api.ctx, 'create/model')"
            target="_blank"
            rel="noopener noreferrer"
            @click="emit('openExternalSetup')"
            @auxclick.middle="emit('openExternalSetup')"
          >
            Open AI add-on <ExternalLink :size="14" aria-hidden="true" />
          </a>
        </div>
        <button
          type="button"
          class="k-btn k-btn--text agents-model-setup__refresh"
          :disabled="disabled || store.models.loading || quickAddBusy"
          @click="emit('refresh')"
        >
          <RefreshCw :size="14" aria-hidden="true" /> Refresh
        </button>
      </div>

      <div v-if="quickAddOpen" class="agents-model-setup__drawer">
        <label v-if="chatProviders.length > 1" class="agents-template-parameter">
          <span id="agent-create-quickadd-provider-label" class="agents-hint">Provider</span>
          <FormSelect
            id="agent-create-quickadd-provider"
            v-model="selectedProviderName"
            :options="providerOptions"
            :disabled="disabled || quickAddBusy"
            labelledby="agent-create-quickadd-provider-label"
          />
        </label>

        <div class="agents-model-setup__drawer-row">
          <div v-if="discoveredModels.length > 0" class="agents-model-setup__drawer-control">
            <span id="agent-create-quickadd-model-label" class="sr-only">Model ID</span>
            <FormSelect
              id="agent-create-quickadd-model"
              v-model="selectedModelChoice"
              :options="discoveredModelOptions"
              :disabled="disabled || quickAddBusy"
              labelledby="agent-create-quickadd-model-label"
            />
          </div>
          <input
            v-if="showCustomInput"
            id="agent-create-quickadd-custom"
            v-model="customModelId"
            type="text"
            class="k-input agents-model-setup__drawer-control"
            placeholder="e.g. claude-sonnet-4-5"
            aria-label="Model ID"
            :disabled="disabled || quickAddBusy"
            @keydown.enter.prevent="submitQuickAdd"
          />
          <button
            type="button"
            class="k-btn k-btn--primary agents-model-setup__cta"
            :disabled="disabled || quickAddBusy || !resolvedModelId"
            @click="submitQuickAdd"
          >
            <Loader2 v-if="quickAddBusy" :size="14" class="k-spin" aria-hidden="true" />
            {{ quickAddBusy ? 'Adding…' : 'Add & select' }}
          </button>
        </div>

        <InlineNotification v-if="quickAddError" tone="error" :message="quickAddError" />
      </div>
    </div>

    <!-- Model ready selector -->
    <template v-else>
      <FormSelect
        id="agent-create-model"
        :model-value="modelValue"
        name="modelRef"
        :options="credentialOptions"
        placeholder="Select a model"
        :required="true"
        :disabled="disabled"
        :invalid="Boolean(error)"
        labelledby="agent-create-model-label"
        :describedby="['agent-create-model-hint', error ? 'agent-create-model-error' : ''].filter(Boolean).join(' ')"
        @update:model-value="emit('update:modelValue', $event)"
      />
      <span v-if="error" id="agent-create-model-error" class="agents-fielderr" role="alert">{{ error }}</span>
      <span id="agent-create-model-hint" class="agents-hint agents-model-helper">
        <span v-if="selectedModelReady" class="agents-model-ready-dot" aria-hidden="true" />
        {{ selectedModelReady ? 'Ready to use — default model for this agent.' : 'Choose the default model for this agent.' }}
      </span>
    </template>
  </div>
</template>
