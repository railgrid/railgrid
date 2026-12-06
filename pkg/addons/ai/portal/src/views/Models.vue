<!-- Ported from v1's Models.vue (providers/agents/portal/src/views): the
     available models as cards or a table, each with its provider, the
     default, reasoning effort and status; first-run guides while there is no
     provider or no model yet. The provider connections are their own tab
     (ProviderConnections.vue). -->
<script setup lang="ts">
import FirstRunGuide from '@portal/portalkit/FirstRunGuide.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourceTableActionButton from '@portal/portalkit/ResourceTableActionButton.vue'
import ResourceTableDeleteButton from '@portal/portalkit/ResourceTableDeleteButton.vue'
import ResourceTableEditButton from '@portal/portalkit/ResourceTableEditButton.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { ArrowRight, Cpu, Loader2, Plus, Star, Trash2 } from 'lucide-vue-next'
import { computed, ref } from 'vue'
import { api, errorMessage } from '../api'
import ModelCollection from '../components/ModelCollection.vue'
import ModelConnectionCard from '../components/ModelConnectionCard.vue'
import { addonHref } from '../links'
import { reasoningEffortLabel } from '../reasoning'
import type { Model, ModelProvider } from '../types'
import { useRead } from '../useRead'

const emit = defineEmits<{ navigate: [subPath: string] }>()

const models = useRead(() => api.listModels(), list => list.some(m => m.ready === undefined), ['models'])
const providers = useRead(() => api.listProviders(), list => list.some(p => p.ready === undefined), ['modelproviders'])
const busy = ref<string | null>(null)
const actionError = ref<string | null>(null)

const providerByName = computed(() => new Map((providers.value.value ?? []).map(p => [p.name, p])))
const showFirstRun = computed(() => providers.loaded.value && models.loaded.value && !(providers.value.value ?? []).length && !(models.value.value ?? []).length)
const showFirstModel = computed(() => models.loaded.value && !(models.value.value ?? []).length && (providers.value.value ?? []).length > 0)

// statusLabel is what a model says before anyone looks closer: its
// reconciler's verdict. Undefined is "not looked yet", not a failure.
function statusLabel(model: Model): string {
  if (model.ready === true) return 'Ready'
  if (model.ready === false) {
    if (model.reason === 'ModelNotServed') return 'Not served'
    if (model.reason === 'ProviderNotFound') return 'No provider'
    return 'Provider not ready'
  }
  return 'Checking…'
}
function statusTone(model: Model): 'success' | 'danger' | 'muted' {
  return model.ready === true ? 'success' : model.ready === false ? 'danger' : 'muted'
}
function providerReady(provider: ModelProvider | undefined): boolean {
  return provider?.ready !== false
}

const rows = computed(() => (models.value.value ?? []).map(model => ({
  id: model.name,
  name: model.displayName || model.name,
  model: model.model,
  endpoint: model.provider,
  status: statusLabel(model),
  tone: statusTone(model),
  configured: providerReady(providerByName.value.get(model.provider)),
  default: model.isDefault,
  reasoning: reasoningEffortLabel(model.reasoningEffort),
  item: model,
})).sort((a, b) => Number(b.default) - Number(a.default) || a.name.localeCompare(b.name)))

function follow(event: MouseEvent, subPath: string) {
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  emit('navigate', subPath)
}

async function makeDefault(model: Model) {
  busy.value = model.name
  try {
    await api.setDefault(model.name, models.value.value ?? [])
    actionError.value = null
    toast('info', `${model.displayName || model.name} is now the workspace’s default model.`)
    await models.reload()
  } catch (e) {
    actionError.value = `Could not make ${model.name} the default: ${errorMessage(e)}`
  } finally {
    busy.value = null
  }
}

async function remove(model: Model) {
  const label = model.displayName || model.name
  const ok = await confirmDialog({
    title: `Delete model “${label}”?`,
    message: 'Agents and apps that select it will need reassigning.',
    confirmLabel: 'Delete',
    danger: true,
  })
  if (!ok) return
  busy.value = model.name
  try {
    await api.deleteModel(model.name)
    actionError.value = null
    toast('info', 'Model deletion requested.')
    await models.reload()
  } catch (e) {
    actionError.value = `Could not delete ${label}: ${errorMessage(e)}`
  } finally {
    busy.value = null
  }
}
</script>

<template>
  <div class="k-resource-page k-resource-page--collection ai-models-page">
    <header class="k-resource-page__header">
      <div class="k-resource-page__heading">
        <h2 class="k-resource-page__title">Models</h2>
        <p class="k-resource-page__subtitle">Connect and manage the models agents and apps in this workspace use.</p>
      </div>
    </header>

    <InlineNotification v-if="actionError" tone="error" :message="actionError" dismissible @dismiss="actionError = null" />
    <InlineNotification v-if="models.error.value" :tone="models.loaded.value ? 'warning' : 'error'" :message="models.loaded.value ? `Showing the last successful results. ${models.error.value}` : models.error.value" action-label="Retry" action-busy-label="Retrying…" :action-busy="models.loading.value" @action="models.reload" />

    <header class="k-resource-page__header" aria-labelledby="available-models-title">
      <div class="k-resource-page__heading">
        <h3 id="available-models-title" class="k-resource-page__title">Available models</h3>
        <p class="k-resource-page__subtitle">Assign models to agents. Each model shows the provider connection it is served from. The default is used where nothing names a model.</p>
      </div>
      <div v-if="!showFirstRun" class="k-resource-page__header-side">
        <div class="k-resource-page__actions">
          <a class="k-btn" :class="showFirstModel ? 'k-btn--ghost' : 'k-btn--primary'" :href="addonHref('create/model')" @click="follow($event, 'create/model')"><Plus :stroke-width="1.75" aria-hidden="true" /> Add model</a>
        </div>
      </div>
    </header>

    <FirstRunGuide v-if="showFirstRun" title="Connect a provider to add models" description="Bring an API key to connect a provider once, then reuse it across models for your agents." :steps="[]">
      <template #icon><Cpu :stroke-width="1.75" aria-hidden="true" /></template>
      <template #actions>
        <a class="k-btn k-btn--primary" :href="addonHref('create/provider')" @click="follow($event, 'create/provider')">Connect provider <ArrowRight :stroke-width="1.75" aria-hidden="true" /></a>
      </template>
    </FirstRunGuide>
    <LoadingSkeleton v-else-if="!models.loaded.value && !models.error.value" label="Loading models…" />

    <ModelCollection v-if="models.loaded.value && rows.length" :rows="rows" preference-key="railgrid:ai:models:layout">
      <template #name="{ row }">
        <a class="k-btn k-btn--ghost k-table-resource-link" :href="addonHref(`models/${encodeURIComponent(row.id)}`)" @click="follow($event, `models/${encodeURIComponent(row.id)}`)">{{ row.name }}</a>
      </template>
      <template #endpoint="{ row }">
        <a class="k-model-collection__connection" :href="addonHref(`providers/${encodeURIComponent(row.endpoint)}`)" @click="follow($event, `providers/${encodeURIComponent(row.endpoint)}`)">{{ row.endpoint }}</a>
      </template>
      <template #reasoning="{ row }"><span class="ai-muted">{{ row.reasoning }}</span></template>
      <template #cards="{ rows: cards }">
        <ModelConnectionCard v-for="row in cards" :key="row.id" :name="row.name" :model="row.model" :endpoint="row.endpoint" :configured="row.configured" :is-default="row.default" :test-state="row.status" :test-tone="row.tone" :busy="busy === row.id">
          <p class="k-model-form-hint">Reasoning effort: {{ row.reasoning }}</p>
          <InlineNotification v-if="row.item.ready === false && row.item.message" tone="error" :message="row.item.message" />
          <p v-else-if="row.item.defaultMessage" class="k-model-form-hint">{{ row.item.defaultMessage }}</p>
          <template #actions>
            <a class="k-btn k-btn--ghost" :href="addonHref(`models/${encodeURIComponent(row.id)}`)" @click="follow($event, `models/${encodeURIComponent(row.id)}`)">Edit</a>
            <button v-if="!row.default" type="button" class="k-btn k-btn--ghost" :disabled="busy !== null" @click="makeDefault(row.item)">Make default</button>
            <button class="k-icon-action" type="button" :disabled="busy !== null" :aria-label="busy === row.id ? `Deleting ${row.name}…` : `Delete ${row.name}`" :title="`Delete ${row.name}`" @click="remove(row.item)">
              <Loader2 v-if="busy === row.id" class="k-spin" :stroke-width="1.75" aria-hidden="true" /><Trash2 v-else :stroke-width="1.75" aria-hidden="true" />
            </button>
          </template>
        </ModelConnectionCard>
      </template>
      <template #actions="{ row }">
        <ResourceTableEditButton :label="`Edit ${row.name}`" :disabled="busy !== null" @click="emit('navigate', `models/${encodeURIComponent(row.id)}`)" />
        <ResourceTableActionButton v-if="!row.default" :icon="Star" :label="`Make ${row.name} the default`" :busy="busy === row.id" :disabled="busy !== null" @click="makeDefault(row.item)" />
        <ResourceTableDeleteButton :label="`Delete ${row.name}`" :disabled="busy !== null" @click="remove(row.item)" />
      </template>
    </ModelCollection>

    <FirstRunGuide v-if="showFirstModel" title="Add a model" description="Use a saved provider connection to add a model your agents can use." :steps="[]">
      <template #icon><Cpu :stroke-width="1.75" aria-hidden="true" /></template>
      <template #actions>
        <a class="k-btn k-btn--primary" :href="addonHref('create/model')" @click="follow($event, 'create/model')">Add model <ArrowRight :stroke-width="1.75" aria-hidden="true" /></a>
      </template>
    </FirstRunGuide>
  </div>
</template>
