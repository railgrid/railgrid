<!-- Ported from v1's ProviderConnectionEditor.vue in its "Add model" mode:
     choose a saved provider connection, pick one of the models it lists (or
     type the exact id), refresh the list from the provider, and save the
     Model with its display name, reasoning effort and call details. -->
<script setup lang="ts">
import CreateGuidance from '@portal/portalkit/CreateGuidance.vue'
import FormSelect from '@portal/portalkit/FormSelect.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { ArrowLeft, Loader2, RefreshCw } from 'lucide-vue-next'
import { computed, ref, watch } from 'vue'
import { api, errorMessage } from '../api'
import { presetFor } from '../conn-defs'
import ModelIDSelector from '../components/ModelIDSelector.vue'
import ModelSettingsFields from '../components/ModelSettingsFields.vue'
import TechnicalDetails from '../components/TechnicalDetails.vue'
import { addonHref } from '../links'
import { emptyDraft, settingsOf, type DraftErrors, type ModelSettingsDraft } from '../model-settings'
import { failedProbe, presentModelProbeResult } from '../model-probe-result'
import { modelName, uniqueName } from '../reasoning'
import { isHarness, type ProbeResult } from '../types'
import { useRead } from '../useRead'

const props = defineProps<{ provider?: string; model?: string }>()
const emit = defineEmits<{ cancel: []; saved: [name: string]; navigate: [subPath: string] }>()

const providers = useRead(() => api.listProviders(), undefined, ['modelproviders'])
const models = useRead(() => api.listModels(), undefined, ['models'])
const selected = ref(props.provider ?? '')
const model = ref(props.model ?? '')
const settings = ref<ModelSettingsDraft>(emptyDraft(props.model ?? ''))
const displayTouched = ref(false)
const name = ref('')
const nameTouched = ref(false)
const makeDefault = ref(false)
const refreshed = ref<string[] | null>(null)
const refreshing = ref(false)
const refreshFailure = ref<ProbeResult | null>(null)
const busy = ref(false)
const fieldError = ref('')
const fieldErrorTarget = ref<'connection' | 'model' | 'name' | null>(null)
const settingsErrors = ref<DraftErrors>({})
const saveError = ref('')

// Harness identities are connections too: a Model of claude-code names the
// alias the harness runs.
const connections = computed(() => providers.value.value ?? [])
const connection = computed(() => connections.value.find(p => p.name === selected.value))
const harness = computed(() => isHarness(connection.value?.type))
// The first connection is chosen when there is one and none was named.
watch(connections, list => { if (!selected.value && list.length === 1) selected.value = list[0].name }, { immediate: true })
watch(selected, () => { refreshed.value = null; refreshFailure.value = null; if (!props.model) model.value = '' })
watch(model, value => {
  if (!displayTouched.value) settings.value = { ...settings.value, displayName: value }
  if (!nameTouched.value) name.value = uniqueName(modelName(value), (models.value.value ?? []).map(m => m.name))
}, { immediate: true })
watch(() => models.value.value, () => { if (!nameTouched.value && model.value) name.value = uniqueName(modelName(model.value), (models.value.value ?? []).map(m => m.name)) })
watch(() => settings.value.displayName, (value, previous) => { if (previous !== undefined && value !== model.value) displayTouched.value = true })

const modelOptions = computed(() => (refreshed.value ?? connection.value?.models ?? []).map(id => ({ id, name: id, compatibility: 'available' as const })))
const alreadyConfigured = computed(() => (models.value.value ?? []).find(m => m.provider === selected.value && m.model === model.value.trim()))
const noDefaultYet = computed(() => models.loaded.value && !(models.value.value ?? []).some(m => m.markedDefault))
watch(noDefaultYet, value => { if (value) makeDefault.value = true }, { immediate: true })

async function refreshModels() {
  if (!connection.value || refreshing.value) return
  refreshing.value = true
  refreshFailure.value = null
  const name = connection.value.name
  try {
    const result = await api.testProvider(name)
    if (selected.value !== name) return
    if (result.ok) refreshed.value = result.models
    else refreshFailure.value = presentModelProbeResult(result, 'discover')
  } catch (e) {
    if (selected.value === name) refreshFailure.value = presentModelProbeResult(failedProbe(e), 'discover')
  } finally {
    refreshing.value = false
  }
}

function follow(event: MouseEvent, subPath: string) {
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  if (model.value) {
    void confirmDialog({ title: 'Discard model selection?', message: 'Your unsaved model selection will be lost.', confirmLabel: 'Discard changes' }).then(ok => { if (ok) emit('navigate', subPath) })
    return
  }
  emit('navigate', subPath)
}

async function save() {
  if (busy.value) return
  fieldError.value = ''
  fieldErrorTarget.value = null
  if (!connection.value) { fieldErrorTarget.value = 'connection'; fieldError.value = 'Choose a provider connection.'; return }
  if (!model.value.trim()) { fieldErrorTarget.value = 'model'; fieldError.value = 'Choose a model or enter its exact ID.'; return }
  if (!/^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$/.test(name.value) || name.value.length > 253) { fieldErrorTarget.value = 'name'; fieldError.value = 'Use lowercase letters, numbers, dots and hyphens for the name.'; return }
  if ((models.value.value ?? []).some(m => m.name === name.value)) { fieldErrorTarget.value = 'name'; fieldError.value = 'A model with this name already exists. Choose another name.'; return }
  const { settings: values, errors } = settingsOf(settings.value)
  settingsErrors.value = errors
  if (!values) return
  busy.value = true
  saveError.value = ''
  try {
    await api.createModel(name.value, connection.value.name, model.value.trim(), { ...values, default: makeDefault.value })
    if (makeDefault.value) {
      // The newest marked default is not the one honoured; unmark the rest.
      const others = (models.value.value ?? []).filter(m => m.markedDefault)
      for (const other of others) await api.unsetDefault(other.name)
    }
    toast('info', 'Model connected.')
    emit('saved', name.value)
  } catch (e) {
    saveError.value = errorMessage(e)
  } finally {
    busy.value = false
  }
}

async function cancel() {
  if (busy.value) return
  if (model.value && model.value !== (props.model ?? '') && !(await confirmDialog({ title: 'Discard model changes?', message: 'Your unsaved model changes will be lost.', confirmLabel: 'Discard changes' }))) return
  emit('cancel')
}
</script>

<template>
  <div class="k-create-page">
    <button type="button" class="k-btn k-btn--ghost k-back-action" :disabled="busy" @click="cancel"><ArrowLeft :stroke-width="1.75" aria-hidden="true" /> Models</button>
    <header class="k-create-header">
      <h1 class="k-create-title">Add model</h1>
      <p class="k-create-description">Choose a saved provider connection and the model to add.</p>
    </header>
    <form class="k-create-surface k-create-surface--wide k-create-surface--guided k-model-form ai-provider-connect" aria-label="Model configuration form" novalidate :aria-busy="busy" @submit.prevent="save">
      <div class="k-create-body k-create-body--guided">
        <div class="k-create-fields ai-provider-connect__fields">
          <section class="ai-provider-connect__section" aria-labelledby="model-connection-heading">
            <h2 id="model-connection-heading" class="k-model-form-heading">Provider connection</h2>
            <label v-if="connections.length" class="k-model-form-field"><span id="saved-provider-connection-label">Saved provider connection</span>
              <FormSelect id="saved-provider-connection" v-model="selected" labelledby="saved-provider-connection-label" placeholder="Select a provider connection" :options="connections.map(p => ({ value: p.name, label: `${p.name} · ${presetFor(p).label}` }))" :disabled="busy" :invalid="fieldErrorTarget === 'connection'" />
            </label>
            <p v-else-if="providers.loaded.value" class="k-model-form-hint">No saved provider connections yet. Connect a provider to add your first model.</p>
            <p v-if="connection" class="k-model-form-hint">{{ presetFor(connection).label }}{{ connection.endpoint ? ` · ${connection.endpoint}` : '' }}<br>Uses the key stored with {{ connection.name }}.</p>
            <InlineNotification v-if="connection && connection.ready === false" tone="warning" :message="`This provider is not ready: ${connection.message}`" />
            <p class="k-model-form-hint">Need another provider? <a class="ai-link" :href="addonHref('create/provider')" @click="follow($event, 'create/provider')">Connect provider</a></p>
          </section>

          <section v-if="connection" class="k-model-form-section" aria-labelledby="provider-model-heading">
            <h2 id="provider-model-heading" class="k-model-form-heading">Choose a model</h2>
            <label for="model-id" class="k-model-form-field">Model ID
              <ModelIDSelector required :model-value="model" :invalid="fieldErrorTarget === 'model'" :models="modelOptions" :disabled="busy" described-by="provider-model-help" @update:model-value="model = $event">
                <template v-if="!harness" #search-action>
                  <button type="button" class="k-icon-action" aria-label="Refresh models" title="Refresh models" :disabled="busy" :aria-disabled="refreshing || undefined" @click="refreshModels">
                    <Loader2 v-if="refreshing" class="k-spin" aria-hidden="true" />
                    <RefreshCw v-else :stroke-width="1.75" aria-hidden="true" />
                  </button>
                </template>
                <template #status>
                  <span class="ai-sr-only" role="status">{{ refreshing ? 'Refreshing models…' : refreshed && !refreshFailure ? `${refreshed.length} models found` : '' }}</span>
                </template>
              </ModelIDSelector>
            </label>
            <p id="provider-model-help" class="k-model-form-hint">{{ refreshing ? 'Loading models…' : harness ? (connection.type === 'codex' ? 'Codex cannot be asked which models it serves; enter the id the harness should use.' : 'Choose one of the aliases Claude Code accepts, or enter a full model id.') : 'Choose an available model or enter its exact ID.' }}</p>
            <template v-if="refreshFailure">
              <InlineNotification tone="warning" :message="`${refreshFailure.error} You can still enter a model ID manually.`" />
              <TechnicalDetails compact :diagnostic="refreshFailure.technicalDiagnostic" />
            </template>
            <p v-if="alreadyConfigured" class="k-model-form-hint" role="status">This model is already configured for this connection as {{ alreadyConfigured.displayName || alreadyConfigured.name }}. Choose another model to add, or add it again under another name.</p>
          </section>

          <section v-if="connection" class="k-model-form-section" aria-labelledby="model-settings-heading">
            <h2 id="model-settings-heading" class="k-model-form-heading">Settings</h2>
            <ModelSettingsFields v-model="settings" :provider-type="connection.type" :disabled="busy" :errors="settingsErrors" />
            <label for="model-name" class="k-model-form-field">Name
              <input id="model-name" v-model="name" class="k-input ai-mono" maxlength="253" autocomplete="off" :disabled="busy" :aria-invalid="fieldErrorTarget === 'name'" @input="nameTouched = true">
              <span class="k-model-form-hint">How agents, apps and grants name this model. Derived from the model ID.</span>
            </label>
            <label class="ai-check">
              <input v-model="makeDefault" type="checkbox" class="k-checkbox" :disabled="busy">
              <span>Make it the workspace’s default model<span class="k-model-form-hint ai-check__hint">Used wherever an agent or app names no model.</span></span>
            </label>
          </section>
          <InlineNotification v-if="fieldError" tone="error" :message="fieldError" />
          <InlineNotification v-if="saveError" tone="error" :message="saveError" />
        </div>
        <CreateGuidance title="Who may use it" description="Using a model is a permission on the Model, not on the provider’s key: grant an agent or a project use of this Model on its page and it uses the provider without ever reading the key." />
      </div>
      <footer class="k-create-actions">
        <button type="button" class="k-btn k-btn--ghost" :disabled="busy" @click="cancel">Cancel</button>
        <button type="submit" class="k-btn k-btn--primary" :disabled="busy || !connection || !model.trim()">
          <Loader2 v-if="busy" :size="14" class="k-spin" aria-hidden="true" />
          {{ busy ? 'Connecting model…' : 'Add model' }}
        </button>
      </footer>
    </form>
  </div>
</template>
