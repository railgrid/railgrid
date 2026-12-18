<!-- Two-column add-model workbench: spacious model catalog on the left, live
     selected-models queue, default toggle, and inline settings on the right. -->
<script setup lang="ts">
import AIProviderBrandIcon from '@portal/agentkit/AIProviderBrandIcon.vue'
import CreateGuidance from '@portal/portalkit/CreateGuidance.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { ArrowLeft, Loader2, Server, Star, X } from 'lucide-vue-next'
import { computed, ref, watch } from 'vue'
import { api, errorMessage } from '../api'
import ModelPickerList from '../components/ModelPickerList.vue'
import ModelSettingsFields from '../components/ModelSettingsFields.vue'
import TechnicalDetails from '../components/TechnicalDetails.vue'
import { presetFor } from '../conn-defs'
import { addonHref } from '../links'
import { failedProbe, presentModelProbeResult } from '../model-probe-result'
import { brandForPreset, planModelCreations } from '../model-picker'
import { emptyDraft, settingsOf, type DraftErrors, type ModelSettingsDraft } from '../model-settings'
import { modelName, uniqueName } from '../reasoning'
import { isHarness, type ModelProvider, type ProbeResult } from '../types'
import { useRead } from '../useRead'

const props = defineProps<{ provider?: string; model?: string }>()
const emit = defineEmits<{ cancel: []; saved: [names: string[]]; navigate: [subPath: string] }>()

const providers = useRead(() => api.listProviders(), undefined, ['modelproviders'])
const models = useRead(() => api.listModels(), undefined, ['models'])
const edgeHarnessModels = useRead(
  () => api.listEdgeHarnessModels(),
  catalog => {
    const type = connection.value?.type ?? ''
    return harness.value && (catalog.models[type]?.length ?? 0) === 0 && catalog.settlingProviders.includes(type)
  },
)

const selected = ref(props.provider ?? '')
const selectedModels = ref<string[]>(props.model ? [props.model] : [])
const defaultModelID = ref(props.model ?? '')
const settings = ref<ModelSettingsDraft>(emptyDraft(props.model ?? ''))
const displayTouched = ref(false)
const name = ref('')
const nameTouched = ref(false)
const makeDefault = ref(false)
const defaultTouched = ref(false)

const refreshed = ref<string[] | null>(null)
const refreshing = ref(false)
const refreshFailure = ref<ProbeResult | null>(null)
const busy = ref(false)
const createdModelNames = ref<string[]>([])
const createdDefault = ref(false)
const fieldError = ref('')
const fieldErrorTarget = ref<'connection' | 'model' | 'name' | null>(null)
const settingsErrors = ref<DraftErrors>({})
const saveError = ref('')
let refreshSerial = 0

const connections = computed(() => providers.value.value ?? [])
const connection = computed(() => connections.value.find(p => p.name === selected.value))
const harness = computed(() => isHarness(connection.value?.type))

watch(connections, list => {
  if (!selected.value && list.length === 1) selected.value = list[0].name
}, { immediate: true })

watch(selected, (_next, prev) => {
  refreshSerial++
  refreshing.value = false
  refreshed.value = null
  refreshFailure.value = null
  fieldError.value = ''
  fieldErrorTarget.value = null
  saveError.value = ''
  settingsErrors.value = {}
  createdModelNames.value = []
  createdDefault.value = false
  if (prev) {
    selectedModels.value = []
    settings.value = emptyDraft('')
    defaultTouched.value = false
  }
})

const edgeCatalogEntries = computed(() => {
  if (!harness.value || !connection.value) return []
  return edgeHarnessModels.value.value?.models[connection.value.type] ?? []
})
const edgeCatalogById = computed(() => new Map(edgeCatalogEntries.value.map(entry => [entry.id, entry])))
function defaultDisplayNameFor(id: string): string {
  return edgeCatalogById.value.get(id)?.displayName || id
}

watch(selectedModels, ids => {
  if (!ids.includes(defaultModelID.value)) defaultModelID.value = ids[0] ?? ''
  if (ids.length === 1) {
    const single = ids[0]
    if (!displayTouched.value) settings.value = { ...settings.value, displayName: defaultDisplayNameFor(single) }
    if (!nameTouched.value) name.value = uniqueName(modelName(single), (models.value.value ?? []).map(m => m.name))
  } else {
    settings.value = { ...settings.value, displayName: '' }
    displayTouched.value = false
    nameTouched.value = false
    name.value = ''
  }
}, { immediate: true })

watch(() => models.value.value, () => {
  if (!nameTouched.value && selectedModels.value.length === 1) {
    name.value = uniqueName(modelName(selectedModels.value[0]), (models.value.value ?? []).map(m => m.name))
  }
})

watch(() => settings.value.displayName, (value, previous) => {
  if (previous !== undefined && selectedModels.value.length === 1 && value !== defaultDisplayNameFor(selectedModels.value[0])) {
    displayTouched.value = true
  }
})

const noDefaultYet = computed(() => models.loaded.value && !(models.value.value ?? []).some(m => m.markedDefault))
watch([noDefaultYet, harness, () => providers.loaded.value], ([noDefault, isHarnessProvider, providersLoaded]) => {
  if (defaultTouched.value) return
  makeDefault.value = Boolean(noDefault && providersLoaded && !isHarnessProvider)
}, { immediate: true })

const selectedEffortOptions = computed(() =>
  harness.value && selectedModels.value.length === 1
    ? edgeCatalogById.value.get(selectedModels.value[0])?.reasoningEfforts
    : undefined,
)

const catalog = computed(() => {
  const base = refreshed.value ?? connection.value?.models ?? []
  if (!harness.value) return base
  return Array.from(new Set([...base, ...edgeCatalogEntries.value.map(entry => entry.id)]))
})
const alreadyAddedIds = computed(() => (models.value.value ?? []).filter(m => m.provider === selected.value).map(m => m.model))

function statusDotClass(p: ModelProvider): string {
  if (p.ready === true) return 'ai-status-dot--ok'
  if (p.ready === false) return 'ai-status-dot--danger'
  return 'ai-status-dot--muted'
}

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

function follow(event: MouseEvent, subPath: string) {
  if (busy.value) {
    event.preventDefault()
    return
  }
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  const hasEdits = selectedModels.value.length > 0 && !(selectedModels.value.length === 1 && selectedModels.value[0] === (props.model ?? ''))
  if (hasEdits) {
    void confirmDialog({ title: 'Discard model selection?', message: 'Your unsaved model selection will be lost.', confirmLabel: 'Discard changes' }).then(ok => {
      if (ok) emit('navigate', subPath)
    })
    return
  }
  emit('navigate', subPath)
}

async function save() {
  if (busy.value) return
  fieldError.value = ''
  fieldErrorTarget.value = null
  if (!connection.value) {
    fieldErrorTarget.value = 'connection'
    fieldError.value = 'Choose a provider connection.'
    return
  }
  if (!selectedModels.value.length) {
    fieldErrorTarget.value = 'model'
    fieldError.value = 'Select at least one model or enter an exact ID.'
    return
  }
  const single = selectedModels.value.length === 1
  if (single) {
    if (!/^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$/.test(name.value) || name.value.length > 253) {
      fieldErrorTarget.value = 'name'
      fieldError.value = 'Use lowercase letters, numbers, dots and hyphens for the name.'
      return
    }
    if ((models.value.value ?? []).some(m => m.name === name.value)) {
      fieldErrorTarget.value = 'name'
      fieldError.value = 'A model with this name already exists. Choose another name.'
      return
    }
  }

  const draftForSave = single ? settings.value : { ...settings.value, displayName: '' }
  const { settings: values, errors } = settingsOf(draftForSave)
  settingsErrors.value = errors
  if (!values) return

  busy.value = true
  saveError.value = ''
  try {
    const existingNames = [...(models.value.value ?? []).map(m => m.name), ...createdModelNames.value]
    const plans = planModelCreations(
      selectedModels.value,
      existingNames,
      { makeDefault: makeDefault.value && !createdDefault.value, defaultID: defaultModelID.value, customSingleName: single ? name.value : undefined },
    )
    for (const plan of plans) {
      const created = await api.createModel(plan.name, connection.value.name, plan.id, {
        ...values,
        displayName: single ? values.displayName : (edgeCatalogById.value.get(plan.id)?.displayName || undefined),
        default: plan.isDefault,
      })
      createdModelNames.value.push(created.name)
      if (plan.isDefault) {
        createdDefault.value = true
        makeDefault.value = false
        defaultTouched.value = true
      }
      selectedModels.value = selectedModels.value.filter(id => id !== plan.id)
    }
    if (createdDefault.value) {
      const others = (models.value.value ?? []).filter(m => m.markedDefault && !createdModelNames.value.includes(m.name))
      if (others.length) {
        try {
          for (const other of others) await api.unsetDefault(other.name)
        } catch (e) {
          const savedNames = [...createdModelNames.value]
          toast('info', `${savedNames.length === 1 ? 'Model connected' : `Added ${savedNames.length} models`}, but could not clear the previous workspace default: ${errorMessage(e)}`)
          emit('saved', savedNames)
          return
        }
      }
    }
    const savedNames = [...createdModelNames.value]
    toast('info', savedNames.length === 1 ? 'Model connected.' : `Added ${savedNames.length} models.`)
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
  const hasEdits = selectedModels.value.length > 0 && !(selectedModels.value.length === 1 && selectedModels.value[0] === (props.model ?? ''))
  if (hasEdits && !(await confirmDialog({ title: 'Discard model changes?', message: 'Your unsaved model changes will be lost.', confirmLabel: 'Discard changes' }))) return
  emit('cancel')
}

const submitLabel = computed(() => {
  if (busy.value) return selectedModels.value.length > 1 ? 'Adding models…' : 'Connecting model…'
  const count = selectedModels.value.length
  return count ? `Add ${count} model${count === 1 ? '' : 's'}` : 'Add model'
})
function connectionModelCountLabel(conn: ModelProvider): string {
  if (!isHarness(conn.type)) return `${conn.models.length} models`
  const discovered = new Set([...conn.models, ...(edgeHarnessModels.value.value?.models[conn.type] ?? []).map(m => m.id)])
  return discovered.size > 0 ? `${discovered.size} models` : 'Harness'
}
</script>

<template>
  <div class="k-create-page ai-create-page">
    <a class="k-btn k-btn--ghost k-back-action" :href="addonHref('models')" :aria-disabled="busy ? 'true' : undefined" @click="follow($event, 'models')">
      <ArrowLeft :stroke-width="1.75" aria-hidden="true" /> Models
    </a>
    <header class="k-create-header">
      <h2 class="k-create-title">Add models</h2>
      <p class="k-create-description">Choose a saved provider connection and pick the models to enable in this workspace.</p>
    </header>

    <form class="k-create-surface k-create-surface--guided ai-create-surface k-model-form" aria-label="Model configuration form" novalidate :aria-busy="busy" @submit.prevent="save">
      <div class="k-create-body k-create-body--guided">
        <div class="k-create-fields">
          <section class="k-model-form-section ai-section--first" aria-labelledby="model-connection-heading">
            <div class="k-model-form-row">
              <h2 id="model-connection-heading" class="k-model-form-heading">Provider connection</h2>
              <a class="ai-link" :href="addonHref('create/provider')" :aria-disabled="busy ? 'true' : undefined" @click="follow($event, 'create/provider')">Connect new provider</a>
            </div>

            <div v-if="connections.length" class="ai-choice-list" role="group" aria-label="Saved provider connections">
              <button
                v-for="conn in connections"
                :key="conn.name"
                type="button"
                class="ai-choice-pill"
                :aria-pressed="selected === conn.name"
                :disabled="busy"
                @click="selected = conn.name"
              >
                <span class="ai-status-dot" :class="statusDotClass(conn)" aria-hidden="true" />
                <AIProviderBrandIcon v-if="brandForPreset(presetFor(conn).id)" :brand="brandForPreset(presetFor(conn).id)" :size="14" />
                <Server v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
                <span class="ai-mono">{{ conn.name }}</span>
                <span class="ai-muted">{{ connectionModelCountLabel(conn) }}</span>
              </button>
            </div>
            <p v-else-if="providers.loaded.value" class="k-model-form-hint">No saved provider connections yet. Connect a provider to add your first model.</p>

            <div v-if="connection" class="k-model-form-hint ai-meta-line">
              <span>{{ presetFor(connection).label }}</span>
              <template v-if="connection.endpoint">
                <span aria-hidden="true">·</span>
                <code>{{ connection.endpoint }}</code>
              </template>
              <span aria-hidden="true">·</span>
              <span>Reuses the key stored with <code>{{ connection.name }}</code></span>
            </div>
            <InlineNotification v-if="connection && connection.ready === false" tone="warning" :message="`This provider is not ready: ${connection.message}`" />
          </section>

          <section v-if="connection" class="k-model-form-section" aria-labelledby="provider-model-heading">
            <div class="k-model-form-row">
              <h2 id="provider-model-heading" class="k-model-form-heading">Choose models</h2>
              <span class="k-model-form-hint">{{ catalog.length }} available</span>
            </div>

            <ModelPickerList
              v-model="selectedModels"
              :models="catalog"
              :provider-type="connection.type"
              :added-ids="alreadyAddedIds"
              :show-refresh="!harness"
              :refreshing="refreshing"
              :disabled="busy"
              :empty-text="harness ? (connection.type === 'codex' ? 'Codex cannot list models; enter the exact ID above.' : connection.type === 'antigravity' ? 'No connected Antigravity runner reported models yet; enter a base Gemini model ID above (e.g. gemini-4-hydrogen).' : 'Type a Claude alias or exact model ID above.') : undefined"
              @refresh="refreshModels"
            />
            <template v-if="refreshFailure">
              <InlineNotification tone="warning" :message="`${refreshFailure.error} You can still enter a model ID manually.`" />
              <TechnicalDetails compact :diagnostic="refreshFailure.technicalDiagnostic" />
            </template>
          </section>
        </div>

        <CreateGuidance
          v-if="!selectedModels.length"
          title="Selected models"
          description="Pick one or more models from the list to set the workspace default and configure how agents call them."
          values-heading="Staging summary"
          :values="[{ label: 'Provider', value: connection?.name || 'Not selected', technical: true }, { label: 'Selected', value: '0 models' }]"
        />
        <aside v-else class="k-create-guidance" aria-labelledby="selected-models-heading">
          <div class="k-model-form-row">
            <h2 id="selected-models-heading" class="k-model-form-heading">Selected models</h2>
            <span class="k-model-form-hint">{{ selectedModels.length }} selected</span>
          </div>

          <ul class="ai-selection-list" aria-label="Models staged to add">
              <li v-for="id in selectedModels" :key="id" class="ai-selection-item">
                <code class="ai-selection-id" :title="id">{{ id }}</code>
                <div class="ai-selection-actions">
                  <button
                    type="button"
                    class="ai-selection-default"
                    :class="{ 'is-default': makeDefault && defaultModelID === id }"
                    :aria-pressed="makeDefault && defaultModelID === id"
                    :title="makeDefault && defaultModelID === id ? 'Workspace default model (click to unset)' : `Make ${id} workspace default`"
                    :disabled="busy"
                    @click="toggleDefaultFor(id)"
                  >
                    <Star :size="13" :stroke-width="1.8" aria-hidden="true" />
                    <span>{{ makeDefault && defaultModelID === id ? 'Default' : 'Set default' }}</span>
                  </button>
                  <button
                    type="button"
                    class="ai-selection-remove"
                    :aria-label="`Remove ${id}`"
                    :title="`Remove ${id}`"
                    :disabled="busy"
                    @click="removeSelected(id)"
                  >
                    <X :size="14" :stroke-width="1.8" aria-hidden="true" />
                  </button>
                </div>
              </li>
            </ul>

            <div class="ai-aside-section ai-model-settings">
              <label v-if="selectedModels.length === 1" for="model-name" class="k-model-form-field">Resource name
                <input id="model-name" v-model="name" class="k-input ai-mono" maxlength="253" autocomplete="off" :disabled="busy" :aria-invalid="fieldErrorTarget === 'name'" @input="nameTouched = true">
                <span class="k-model-form-hint">How agents, apps, and grants name this model.</span>
              </label>
              <ModelSettingsFields v-model="settings" :provider-type="connection?.type" :effort-options="selectedEffortOptions" :disabled="busy" :errors="settingsErrors" :hide-display-name="selectedModels.length > 1" />
            </div>
        </aside>
      </div>

      <footer class="k-create-actions">
        <InlineNotification v-if="fieldError" tone="error" :message="fieldError" />
        <InlineNotification v-if="saveError" tone="error" :message="saveError" />
        <button type="button" class="k-btn k-btn--ghost" :disabled="busy" @click="cancel">Cancel</button>
        <button type="submit" class="k-btn k-btn--primary" :disabled="busy || !connection || !selectedModels.length">
          <Loader2 v-if="busy" :size="14" class="k-spin" aria-hidden="true" />
          {{ submitLabel }}
        </button>
      </footer>
    </form>
  </div>
</template>
