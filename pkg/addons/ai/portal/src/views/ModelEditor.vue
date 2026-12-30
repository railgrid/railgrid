<!-- Full-width Add models workbench (Screen 12): saved-provider switcher bar
     with explicit verification state, single-column model catalog with Refresh,
     and stripped-down staging queue on the right. -->
<script setup lang="ts">
import AIProviderBrandIcon from '@portal/agentkit/AIProviderBrandIcon.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { Check, Loader2, Server } from 'lucide-vue-next'
import { computed, ref, watch } from 'vue'
import { api, errorMessage, trackEvent } from '../api'
import ModelPickerList from '../components/ModelPickerList.vue'
import ModelSelectionQueue from '../components/ModelSelectionQueue.vue'
import ProviderSwitcher from '../components/ProviderSwitcher.vue'
import TechnicalDetails from '../components/TechnicalDetails.vue'
import { presetFor } from '../conn-defs'
import { addonHref } from '../links'
import { runModelCreationBatch } from '../model-batch'
import { brandForPreset, providerReadinessLabel } from '../model-picker'
import { failedProbe, presentModelProbeResult } from '../model-probe-result'
import { isHarness, type ProbeResult } from '../types'
import { useRead } from '../useRead'

const props = defineProps<{ provider?: string; model?: string }>()
const emit = defineEmits<{ cancel: []; saved: [names: string[]]; navigate: [subPath: string] }>()

const providers = useRead(() => api.listProviders(), undefined, ['modelproviders'])
const models = useRead(() => api.listModels(), undefined, ['models'])

const selected = ref(props.provider ?? '')
const selectedModels = ref<string[]>(props.model ? [props.model] : [])
const defaultModelID = ref(props.model ?? '')
const makeDefault = ref(false)
const defaultTouched = ref(false)

const refreshed = ref<string[] | null>(null)
const refreshing = ref(false)
const refreshFailure = ref<ProbeResult | null>(null)
const busy = ref(false)
const createdModelNames = ref<string[]>([])
const createdDefault = ref(false)
const fieldError = ref('')
const saveError = ref('')
let refreshSerial = 0

const connections = computed(() => (providers.value.value ?? []).filter(p => !isHarness(p.type)))
const requestedHarnessProvider = computed(() =>
  props.provider ? (providers.value.value ?? []).find(p => p.name === props.provider && isHarness(p.type)) : undefined,
)
const connection = computed(() => connections.value.find(p => p.name === selected.value))

watch(requestedHarnessProvider, hp => {
  if (!hp) return
  if (selected.value === hp.name) {
    selected.value = connections.value.length === 1 ? connections.value[0].name : ''
    selectedModels.value = []
  }
}, { immediate: true })

watch(connections, list => {
  if (!selected.value && list.length >= 1) selected.value = list[0].name
}, { immediate: true })

watch(selected, (_next, prev) => {
  refreshSerial++
  refreshing.value = false
  refreshed.value = null
  refreshFailure.value = null
  fieldError.value = ''
  saveError.value = ''
  createdModelNames.value = []
  createdDefault.value = false
  if (prev) {
    selectedModels.value = []
    defaultTouched.value = false
  }
})

watch(selectedModels, ids => {
  if (!ids.includes(defaultModelID.value)) defaultModelID.value = ids[0] ?? ''
}, { immediate: true })

const noDefaultYet = computed(() => models.loaded.value && !(models.value.value ?? []).some(m => m.markedDefault))
watch([noDefaultYet, () => providers.loaded.value], ([noDefault, providersLoaded]) => {
  if (defaultTouched.value) return
  makeDefault.value = Boolean(noDefault && providersLoaded)
}, { immediate: true })

const catalog = computed(() => refreshed.value ?? connection.value?.models ?? [])
const alreadyAddedIds = computed(() => (models.value.value ?? []).filter(m => m.provider === selected.value).map(m => m.model))

const connectionStatusText = computed(() => (connection.value ? providerReadinessLabel(connection.value.ready) : ''))

function toggleDefaultFor(id: string) {
  defaultTouched.value = true
  if (makeDefault.value && defaultModelID.value === id) {
    makeDefault.value = false
  } else {
    makeDefault.value = true
    defaultModelID.value = id
  }
}

function removeSelected(id: string) {
  if (busy.value) return
  selectedModels.value = selectedModels.value.filter(item => item !== id)
}

async function refreshModels() {
  if (!connection.value || refreshing.value) return
  const serial = ++refreshSerial
  refreshing.value = true
  refreshFailure.value = null
  const connName = connection.value.name
  try {
    const result = await api.testProvider(connName)
    if (serial !== refreshSerial || selected.value !== connName) return
    if (result.ok) refreshed.value = result.models
    else refreshFailure.value = presentModelProbeResult(result, 'discover')
  } catch (e) {
    if (serial === refreshSerial && selected.value === connName) {
      refreshFailure.value = presentModelProbeResult(failedProbe(e), 'discover')
    }
  } finally {
    if (serial === refreshSerial) refreshing.value = false
  }
}

async function confirmDiscard(): Promise<boolean> {
  const hasEdits = selectedModels.value.length > 0 && !(selectedModels.value.length === 1 && selectedModels.value[0] === (props.model ?? ''))
  if (!hasEdits) return true
  return confirmDialog({ title: 'Discard model selection?', message: 'Your unsaved model selection will be lost.', confirmLabel: 'Discard changes' })
}

async function goBack() {
  if (busy.value) return
  if (await confirmDiscard()) emit('navigate', 'models')
}

function follow(event: MouseEvent, subPath: string) {
  if (busy.value) {
    event.preventDefault()
    return
  }
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  void confirmDiscard().then(ok => {
    if (ok) emit('navigate', subPath)
  })
}

async function save() {
  if (busy.value) return
  fieldError.value = ''
  if (!connection.value) {
    fieldError.value = 'Choose a provider connection.'
    return
  }
  if (!selectedModels.value.length) {
    fieldError.value = 'Select at least one model or enter an exact ID.'
    return
  }

  busy.value = true
  saveError.value = ''
  try {
    const batch = await runModelCreationBatch(
      {
        createModel: (name, provider, id, settings) => api.createModel(name, provider, id, settings),
        unsetDefault: name => api.unsetDefault(name),
        onModelCreated: providerType => trackEvent('model_created', { provider_type: providerType }),
      },
      {
        providerName: connection.value.name,
        providerType: connection.value.type,
        selectedIDs: selectedModels.value,
        existingModels: models.value.value ?? [],
        createdModelNames: createdModelNames.value,
        makeDefault: makeDefault.value,
        defaultID: defaultModelID.value,
        createdDefault: createdDefault.value,
        onItemCreated: (plan, createdName) => {
          createdModelNames.value.push(createdName)
          if (plan.isDefault) {
            createdDefault.value = true
            makeDefault.value = false
            defaultTouched.value = true
          }
          selectedModels.value = selectedModels.value.filter(id => id !== plan.id)
        },
      },
    )
    const { savedNames, unsetDefaultError } = batch
    if (unsetDefaultError) {
      toast('info', `${savedNames.length === 1 ? 'Model connected' : `Added ${savedNames.length} models`}, but could not clear the previous workspace default: ${errorMessage(unsetDefaultError)}`)
    } else {
      toast('info', savedNames.length === 1 ? 'Model connected.' : `Added ${savedNames.length} models.`)
    }
    emit('saved', savedNames)
  } catch (e) {
    const createdCount = createdModelNames.value.length
    saveError.value = createdCount
      ? `Added ${createdCount} model${createdCount === 1 ? '' : 's'} before this error: ${errorMessage(e)}. Remaining models are still selected to retry.`
      : errorMessage(e)
  } finally {
    busy.value = false
  }
}

async function cancel() {
  if (busy.value) return
  if (await confirmDiscard()) emit('cancel')
}

const submitLabel = computed(() => {
  if (busy.value) return selectedModels.value.length > 1 ? 'Adding models…' : 'Adding model…'
  const count = selectedModels.value.length
  return count ? `Add ${count} model${count === 1 ? '' : 's'}` : 'Add model'
})
</script>

<template>
  <div class="k-create-page ai-create-page">
    <ResourceBackLink :href="addonHref('models')" :disabled="busy" :before-thread-return="confirmDiscard" @back="goBack">Models</ResourceBackLink>
    <header class="k-create-header">
      <h2 class="k-create-title">Add models</h2>
      <p class="k-create-description">Enable additional models from a saved provider connection in this workspace.</p>
    </header>

    <form class="ai-surface" aria-label="Model configuration form" novalidate :aria-busy="busy" @submit.prevent="save">
      <!-- Top saved-provider bar -->
      <div class="ai-summary-bar">
        <div class="ai-summary-bar__left">
          <span class="ai-label-sm">Provider</span>
          <ProviderSwitcher v-if="connections.length > 1" v-model="selected" :connections="connections" :disabled="busy" />
          <span v-else-if="connection" class="ai-provider-switcher ai-provider-switcher--static">
            <AIProviderBrandIcon v-if="brandForPreset(presetFor(connection).id)" :brand="brandForPreset(presetFor(connection).id)" :size="14" />
            <Server v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span class="ai-provider-switcher__name">{{ connection.name }}</span>
          </span>
          <span v-else-if="providers.loaded.value" class="ai-hint">No saved providers yet</span>

          <span
            v-if="connection"
            :class="connection.ready === true ? 'ai-status-ok' : connection.ready === false ? 'ai-status-danger' : 'ai-status-muted'"
          >
            <Check v-if="connection.ready === true" :size="13" :stroke-width="2.4" aria-hidden="true" />
            <span>{{ connectionStatusText }}</span>
          </span>
        </div>

        <div class="ai-summary-bar__right">
          <a class="ai-quiet-link" :href="addonHref('create/provider')" :aria-disabled="busy ? 'true' : undefined" @click="follow($event, 'create/provider')">Connect new provider</a>
        </div>
      </div>

      <div v-if="requestedHarnessProvider || (connection && connection.ready === false) || (!connections.length && providers.loaded.value)" class="ai-bar-notices">
        <InlineNotification
          v-if="requestedHarnessProvider"
          tone="info"
          title="Harness models are discovered automatically"
          :message="`${requestedHarnessProvider.name} is a coding harness provider. Its models are reported live by connected edge machines and do not need Model entries here.`"
        />
        <InlineNotification
          v-if="connection && connection.ready === false"
          tone="warning"
          :message="`This provider is not ready: ${connection.message}`"
        />
        <p v-if="!connections.length && providers.loaded.value" class="ai-hint">No saved provider connections yet. Connect a provider to add your first model.</p>
      </div>

      <!-- 2-column workbench -->
      <div v-if="connection" class="ai-wb-split">
        <div class="ai-wb-left">
          <div class="ai-row-between">
            <span class="ai-section-label">Models</span>
            <span class="ai-count">{{ catalog.length }} available</span>
          </div>
          <ModelPickerList
            v-model="selectedModels"
            :models="catalog"
            :provider-type="connection.type"
            :added-ids="alreadyAddedIds"
            show-refresh
            :refreshing="refreshing"
            :disabled="busy"
            @refresh="refreshModels"
          />
          <template v-if="refreshFailure">
            <InlineNotification tone="warning" :message="`${refreshFailure.error} You can still enter a model ID manually.`" />
            <TechnicalDetails compact :diagnostic="refreshFailure.technicalDiagnostic" />
          </template>
        </div>

        <ModelSelectionQueue
          :selected="selectedModels"
          title="To add"
          aria-label="Models to add"
          empty-hint="Select one or more models from the list on the left to enable them in this workspace."
          footer-hint="Display names, reasoning effort, and pricing can be edited per model after adding."
          :make-default="makeDefault"
          :default-model-id="defaultModelID"
          :disabled="busy"
          @toggle-default="toggleDefaultFor"
          @remove="removeSelected"
        />
      </div>

      <footer class="ai-surface__footer">
        <div v-if="fieldError || saveError" class="ai-surface__footer-left">
          <InlineNotification v-if="fieldError" tone="error" :message="fieldError" />
          <InlineNotification v-if="saveError" tone="error" :message="saveError" />
        </div>
        <div class="ai-surface__footer-right">
          <button type="button" class="k-btn k-btn--ghost" :disabled="busy" @click="cancel">Cancel</button>
          <button type="submit" class="k-btn k-btn--primary ai-btn-primary" :disabled="busy || !connection || !selectedModels.length">
            <Loader2 v-if="busy" :size="14" class="k-spin" aria-hidden="true" />
            {{ submitLabel }}
          </button>
        </div>
      </footer>
    </form>
  </div>
</template>
