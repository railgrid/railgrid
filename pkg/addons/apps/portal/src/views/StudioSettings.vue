<script setup lang="ts">
// App Studio's workspace settings: the Studio's shared services (web search,
// the headless browser previews are inspected with) and the model a
// project's assistant uses by default. v1's Setup section managed models and
// provider connections here; in v2 they are the ai add-on's (Models), so the
// default is picked from its Models and the page links there.
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Check, ExternalLink, Loader2, RefreshCw } from 'lucide-vue-next'
import AIWorkbenchSection from '@portal/agentkit/AIWorkbenchSection.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { api, type ModelCR, type StudioCR, type StudioService } from '../api'
import { addonPageHref, collectionsWatch, followAddonLink } from '../api/client'
import { useWatchRefresh } from '@portal/portalkit/useWatch'
import { contextFingerprint, errorText } from '../format'
import { modelLabel, modelReady } from '../models'
import { studioDraftFromSpec, studioSpecFromDraft, type StudioDraft, STUDIO_SIZES } from '../studio'
import type { RailgridContext } from '../types'

const props = defineProps<{ ctx: RailgridContext }>()

const studio = ref<StudioCR | null>(null)
const models = ref<ModelCR[]>([])
const loaded = ref(false)
const loading = ref(false)
const loadError = ref<string | null>(null)
const modelsError = ref<string | null>(null)
const draft = ref<StudioDraft>(studioDraftFromSpec(undefined))
const saving = ref(false)
const saveError = ref<string | null>(null)
const saveStatus = ref<string | null>(null)
let serial = 0
let unmounted = false
let pollTimer: number | undefined

const dirty = computed(() => JSON.stringify(studioSpecFromDraft(draft.value)) !== JSON.stringify(studioSpecFromDraft(studioDraftFromSpec(studio.value?.spec))))
const defaultModelMissing = computed(() => Boolean(draft.value.defaultModel) && loaded.value && !models.value.some((model) => model.metadata.name === draft.value.defaultModel))
const modelsHref = computed(() => addonPageHref(props.ctx, 'ai', 'models'))

function serviceStatus(service: 'search' | 'browser') {
  const status = studio.value?.status?.[service]
  if (draft.value[service].disabled) return { label: 'Off', tone: 'muted' as const, detail: '' }
  if (!status) return { label: studio.value ? 'Pending' : 'Not created', tone: 'muted' as const, detail: '' }
  const phase = status.phase || 'Pending'
  const tone = /ready|running/i.test(phase) ? 'success' as const : /fail|error/i.test(phase) ? 'danger' as const : 'warning' as const
  return { label: phase, tone, detail: status.reason ?? '' }
}

async function load(options: { quiet?: boolean } = {}) {
  const current = ++serial
  const owner = contextFingerprint(props.ctx)
  if (!options.quiet) loading.value = true
  const [studioResult, modelsResult] = await Promise.allSettled([api.getStudio(props.ctx), api.listModels(props.ctx)])
  if (current !== serial || unmounted || owner !== contextFingerprint(props.ctx)) return
  if (studioResult.status === 'fulfilled') {
    const wasDirty = dirty.value
    studio.value = studioResult.value
    if (!wasDirty || !loaded.value) draft.value = studioDraftFromSpec(studioResult.value?.spec)
    loadError.value = null
  } else {
    loadError.value = errorText(studioResult.reason, 'Could not read the Studio.')
  }
  if (modelsResult.status === 'fulfilled') {
    models.value = modelsResult.value
    modelsError.value = null
  } else {
    modelsError.value = errorText(modelsResult.reason, 'Could not list models.')
  }
  loaded.value = true
  loading.value = false
}

async function save() {
  if (saving.value) return
  saving.value = true
  saveError.value = null
  saveStatus.value = null
  try {
    studio.value = await api.saveStudio(props.ctx, studio.value, studioSpecFromDraft(draft.value))
    draft.value = studioDraftFromSpec(studio.value.spec)
    saveStatus.value = 'Studio settings saved.'
  } catch (e) {
    saveError.value = errorText(e, 'Could not save the Studio settings.')
    // A conflict means someone else saved: read theirs back.
    void load({ quiet: true })
  } finally {
    saving.value = false
  }
}

function resetDraft() {
  draft.value = studioDraftFromSpec(studio.value?.spec)
  saveError.value = null
  saveStatus.value = null
}

function setService(service: 'search' | 'browser', patch: Partial<StudioService>) {
  draft.value = { ...draft.value, [service]: { ...draft.value[service], ...patch } }
}

watch(() => contextFingerprint(props.ctx), () => {
  loaded.value = false
  studio.value = null
  void load()
}, { immediate: true })

// The Studio and the models are followed by watch; only while that watch is
// failing, or a read failed, are they read on the timer.
let watchFailing = false
useWatchRefresh(() => collectionsWatch(props.ctx, ['studios', 'models']), () => void load({ quiet: true }), {
  onError: failing => { watchFailing = failing },
})
pollTimer = window.setInterval(() => { if (document.visibilityState === 'visible' && (watchFailing || !!modelsError.value)) void load({ quiet: true }) }, 20_000)
onBeforeUnmount(() => {
  unmounted = true
  window.clearInterval(pollTimer)
})
</script>

<template>
  <section class="grid max-w-[860px] gap-4 pb-6" aria-labelledby="studio-settings-title">
    <header class="flex flex-wrap items-start justify-between gap-3">
      <div class="min-w-0">
        <h2 id="studio-settings-title" class="text-[14px] font-medium text-text-primary">Settings</h2>
        <p class="mt-1 text-[12px] leading-5 text-text-secondary">Services every project in this workspace shares, and the model their assistants use by default.</p>
      </div>
      <button type="button" class="k-btn k-btn--ghost" :disabled="loading" @click="load()">
        <Loader2 v-if="loading" class="h-3.5 w-3.5 animate-spin" :stroke-width="1.75" aria-hidden="true" />
        <RefreshCw v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
        Refresh
      </button>
    </header>

    <LoadingSkeleton v-if="!loaded" label="Loading Studio settings…" />
    <template v-else>
      <InlineNotification v-if="loadError" tone="error" :message="loadError" action-label="Retry" @action="load()" />
      <InlineNotification v-if="!studio && !loadError" tone="info" message="This workspace has no Studio yet. Saving these settings creates it; creating a project does too." />

      <form class="grid gap-4" @submit.prevent="save">
        <AIWorkbenchSection title="Default model" description="The model a project's assistant runs on unless a conversation picks another. Each project needs access to it: grant it in the project's settings, under Identity.">
          <label class="grid max-w-md gap-1.5">
            <span class="text-[12px] font-medium text-text-secondary">Model</span>
            <select v-model="draft.defaultModel" class="k-input" :disabled="saving">
              <option value="">No default</option>
              <option v-if="defaultModelMissing" :value="draft.defaultModel">{{ draft.defaultModel }} (not found)</option>
              <option v-for="model in models" :key="model.metadata.name" :value="model.metadata.name">
                {{ modelLabel(model) }}{{ modelReady(model) ? '' : ' · not ready' }}
              </option>
            </select>
          </label>
          <p v-if="modelsError" class="text-[12px] text-danger" role="alert">{{ modelsError }}</p>
          <p v-else-if="!models.length" class="text-[12px] text-text-secondary">No models in this workspace yet.</p>
          <p v-if="defaultModelMissing" class="text-[12px] text-warning" role="status">The Studio names a model that is not in this workspace.</p>
          <a :href="modelsHref" class="k-btn k-btn--ghost w-fit no-underline" @click="followAddonLink(props.ctx, 'ai', 'models', $event)">Manage models in the AI add-on <ExternalLink class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" /></a>
        </AIWorkbenchSection>

        <AIWorkbenchSection
          v-for="service in (['search', 'browser'] as const)"
          :key="service"
          :title="service === 'search' ? 'Web search' : 'Browser'"
          :description="service === 'search'
            ? 'A search service the assistants use to look things up on the web.'
            : 'A headless browser the assistants use to open and inspect a project\'s preview, and to take its thumbnail.'"
        >
          <template #actions>
            <StatusBadge :status="serviceStatus(service).label" :tone="serviceStatus(service).tone" />
          </template>
          <label class="k-checkbox-hit flex items-center gap-2 text-[12px] text-text-primary">
            <input type="checkbox" class="k-checkbox" :checked="!draft[service].disabled" :disabled="saving" @change="setService(service, { disabled: !($event.target as HTMLInputElement).checked })" />
            Run {{ service === 'search' ? 'web search' : 'the browser' }} for this workspace
          </label>
          <label class="grid max-w-xs gap-1.5">
            <span class="text-[12px] font-medium text-text-secondary">Size</span>
            <select :value="draft[service].size || ''" class="k-input" :disabled="saving || draft[service].disabled" @change="setService(service, { size: ($event.target as HTMLSelectElement).value })">
              <option value="">Default</option>
              <option v-for="size in STUDIO_SIZES" :key="size" :value="size">{{ size }}</option>
            </select>
          </label>
          <p v-if="serviceStatus(service).detail" class="text-[12px] text-text-secondary">{{ serviceStatus(service).detail }}</p>
          <p v-if="studio?.status?.[service]?.instance" class="text-[11px] text-text-muted">Instance <code class="font-mono">{{ studio.status[service]!.instance }}</code></p>
        </AIWorkbenchSection>

        <InlineNotification v-if="saveError || saveStatus" :tone="saveError ? 'error' : 'success'" :message="saveError || saveStatus || ''" />
        <div class="flex flex-wrap justify-end gap-2">
          <button type="button" class="k-btn k-btn--ghost" :disabled="saving || !dirty" @click="resetDraft">Discard changes</button>
          <button type="submit" class="k-btn k-btn--primary" :disabled="saving || !!loadError || (!dirty && !!studio)">
            <Loader2 v-if="saving" class="h-4 w-4 animate-spin" :stroke-width="1.75" />
            <Check v-else class="h-4 w-4" :stroke-width="1.75" />
            {{ studio ? 'Save settings' : 'Create Studio' }}
          </button>
        </div>
      </form>
    </template>
  </section>
</template>
