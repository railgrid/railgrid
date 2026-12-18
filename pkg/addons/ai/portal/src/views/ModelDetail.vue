<!-- One Model: v1's "Edit model" (display name, a different model id of the
     same connection) with v2's settings (reasoning effort, wire, context
     window, max output, price), the workspace default, who may use it, and
     its health. -->
<script setup lang="ts">
import ConditionsPanel from '@portal/portalkit/ConditionsPanel.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { Check, Loader2, Star, Trash2 } from 'lucide-vue-next'
import { computed, ref, watch } from 'vue'
import { api, errorMessage } from '../api'
import AccessSection from '../components/AccessSection.vue'
import ModelIDSelector from '@portal/agentkit/ModelIDSelector.vue'
import ModelSettingsFields from '../components/ModelSettingsFields.vue'
import { addonHref } from '../links'
import { draftOf, settingsOf, type DraftErrors, type ModelSettingsDraft } from '../model-settings'
import { reasoningEffortLabel } from '../reasoning'
import { isHarness } from '../types'
import { useRead } from '../useRead'

const props = defineProps<{ name: string }>()
const emit = defineEmits<{ navigate: [subPath: string, replace?: boolean] }>()

const read = useRead(() => api.getModel(props.name), m => m.ready === undefined, ['models'])
const models = useRead(() => api.listModels(), undefined, ['models'])
const providers = useRead(() => api.listProviders(), undefined, ['modelproviders'])
const m = computed(() => read.value.value)
const provider = computed(() => (providers.value.value ?? []).find(p => p.name === m.value?.provider))
const harness = computed(() => isHarness(provider.value?.type))
const edgeHarnessModels = useRead(
  () => api.listEdgeHarnessModels(),
  catalog => {
    const type = provider.value?.type ?? ''
    return harness.value && (catalog.models[type]?.length ?? 0) === 0 && catalog.settlingProviders.includes(type)
  },
)
const notFound = computed(() => !!read.error.value && /not found/i.test(read.error.value))
const label = computed(() => m.value?.displayName || props.name)

const draft = ref<ModelSettingsDraft | null>(null)
const modelID = ref('')
const errors = ref<DraftErrors>({})
const saving = ref(false)
const busy = ref(false)
const actionError = ref('')
const hydrated = ref('')
watch(m, value => {
  if (!value || hydrated.value === value.resourceVersion) return
  if (draft.value && hydrated.value) return
  hydrated.value = value.resourceVersion ?? value.name
  draft.value = draftOf(value)
  modelID.value = value.model
})
const changed = computed(() => !!m.value && !!draft.value && (modelID.value.trim() !== m.value.model || JSON.stringify(draft.value) !== JSON.stringify(draftOf(m.value))))
const edgeEntries = computed(() => {
  if (!harness.value || !provider.value) return []
  return edgeHarnessModels.value.value?.models[provider.value.type] ?? []
})
const edgeEffortOptions = computed(() => edgeEntries.value.find(entry => entry.id === modelID.value.trim())?.reasoningEfforts)
const options = computed(() => {
  const base = provider.value?.models ?? []
  const ids = harness.value ? Array.from(new Set([...base, ...edgeEntries.value.map(entry => entry.id)])) : base
  return ids.map(id => ({ id, name: id, compatibility: 'available' as const }))
})

const statusLabel = computed(() => {
  const value = m.value
  if (!value) return ''
  if (value.ready === true) return 'Ready'
  if (value.ready === false) return value.reason === 'ModelNotServed' ? 'Not served' : value.reason === 'ProviderNotFound' ? 'No provider' : 'Provider not ready'
  return 'Checking…'
})

async function save() {
  const value = m.value
  if (!value || !draft.value || saving.value) return
  const { settings, errors: problems } = settingsOf(draft.value)
  errors.value = problems
  if (!settings) return
  if (!modelID.value.trim()) { actionError.value = 'Choose a model or enter its exact ID.'; return }
  saving.value = true
  actionError.value = ''
  try {
    await api.updateModel(value.name, modelID.value.trim(), settings)
    toast('info', 'Model updated.')
    hydrated.value = ''
    draft.value = null
    await read.reload()
  } catch (e) {
    actionError.value = errorMessage(e)
  } finally {
    saving.value = false
  }
}

async function toggleDefault() {
  const value = m.value
  if (!value) return
  busy.value = true
  actionError.value = ''
  try {
    if (value.isDefault || value.markedDefault) await api.unsetDefault(value.name)
    else await api.setDefault(value.name, models.value.value ?? [])
    toast('info', value.isDefault || value.markedDefault ? `${label.value} is no longer marked default.` : `${label.value} is now the workspace’s default model.`)
    await Promise.all([read.reload(), models.reload()])
  } catch (e) {
    actionError.value = errorMessage(e)
  } finally {
    busy.value = false
  }
}

async function remove() {
  const ok = await confirmDialog({ title: `Delete model “${label.value}”?`, message: 'Agents and apps that select it will need reassigning.', confirmLabel: 'Delete', danger: true })
  if (!ok) return
  busy.value = true
  try {
    await api.deleteModel(props.name)
    toast('info', 'Model deletion requested.')
    emit('navigate', 'models', true)
  } catch (e) {
    actionError.value = errorMessage(e)
  } finally {
    busy.value = false
  }
}

function follow(event: MouseEvent, subPath: string) {
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  emit('navigate', subPath)
}
</script>

<template>
  <div class="ai-detail">
    <ResourceBackLink :href="addonHref('models')" @back="emit('navigate', 'models')">Models</ResourceBackLink>
    <ResourcePage :title="label" kind="Model" :loaded="!!m || notFound" :loading="read.loading.value" :error="notFound ? null : read.error.value" :stale="!!m && !!read.error.value" retryable @retry="read.reload">
      <template v-if="m && m.displayName" #meta><code>{{ m.name }}</code></template>
      <template v-if="m" #status>
        <StatusBadge :status="statusLabel" :tone="m.ready === true ? 'success' : m.ready === false ? 'danger' : 'muted'" />
        <span v-if="m.isDefault" class="k-badge k-badge--muted k-badge--label ai-default-badge">Default</span>
      </template>
      <template v-if="m" #actions>
        <button type="button" class="k-btn k-btn--ghost" :disabled="busy" @click="toggleDefault"><Star :size="14" :stroke-width="1.75" aria-hidden="true" /> {{ m.isDefault || m.markedDefault ? 'Remove default' : 'Make default' }}</button>
        <button type="button" class="k-icon-action ai-danger" :disabled="busy" :aria-label="`Delete ${label}`" :title="`Delete ${label}`" @click="remove"><Trash2 :stroke-width="1.75" aria-hidden="true" /></button>
      </template>
      <template #body>
        <div v-if="notFound" class="k-card ai-state" role="status">Model “{{ name }}” was not found in this workspace.</div>
        <div v-else-if="m && draft" class="ai-detail__sections">
          <InlineNotification v-if="actionError" tone="error" :message="actionError" dismissible @dismiss="actionError = ''" />
          <InlineNotification v-if="m.ready === false" tone="warning" title="Needs attention" :message="m.message" />
          <InlineNotification v-if="m.defaultMessage" tone="info" :message="m.defaultMessage" />

          <ResourceSectionCard eyebrow="Overview" title="Model" description="The provider connection it is served from, and the id sent to it.">
            <dl class="ai-facts">
              <div><dt>Provider connection</dt><dd><a class="ai-link" :href="addonHref(`providers/${encodeURIComponent(m.provider)}`)" @click="follow($event, `providers/${encodeURIComponent(m.provider)}`)">{{ m.provider }}</a></dd></div>
              <div><dt>Model ID</dt><dd><code>{{ m.model }}</code></dd></div>
              <div><dt>Reasoning effort</dt><dd>{{ reasoningEffortLabel(m.reasoningEffort) }}</dd></div>
              <div><dt>Default</dt><dd>{{ m.isDefault ? 'The workspace’s default model' : m.markedDefault ? 'Marked default, not honoured' : 'No' }}</dd></div>
            </dl>
          </ResourceSectionCard>

          <ResourceSectionCard eyebrow="Configuration" title="Settings" description="Update the display name, choose a different model of the same connection, or set how it is called.">
            <form class="k-model-form ai-settings-form" novalidate :aria-busy="saving" @submit.prevent="save">
              <label for="model-id" class="k-model-form-field">Model ID
                <ModelIDSelector required :model-value="modelID" :models="options" :disabled="saving" @update:model-value="modelID = $event" />
                <span class="k-model-form-hint">Choose an available model or enter its exact ID.</span>
              </label>
              <ModelSettingsFields v-model="draft" :provider-type="provider?.type" :effort-options="edgeEffortOptions" :disabled="saving" :errors="errors" />
              <div class="ai-form-actions">
                <button type="submit" class="k-btn k-btn--primary" :disabled="saving || !changed"><Loader2 v-if="saving" :size="14" class="k-spin" aria-hidden="true" /><Check v-else :size="14" aria-hidden="true" /> {{ saving ? 'Saving changes…' : 'Save changes' }}</button>
              </div>
            </form>
          </ResourceSectionCard>

          <AccessSection resource="models" :name="m.name" :label="label" />

          <ResourceSectionCard eyebrow="Diagnostics" title="Health" description="Whether its provider is there and ready and lists the model id, and whether it is the default.">
            <ConditionsPanel :conditions="m.conditions" :generation="m.generation" :observed-generation="m.observedGeneration" :show-title="false" empty-text="The add-on has not checked this model yet." />
          </ResourceSectionCard>
        </div>
      </template>
    </ResourcePage>
  </div>
</template>
