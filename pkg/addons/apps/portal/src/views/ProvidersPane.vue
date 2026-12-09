<script setup lang="ts">
// The workbench's Providers tab: v1's list of the workspace's tools, for the
// add-ons bound in the workspace that bring pages of their own (the action
// catalog's providers with a ui). v2's console mounts no add-on inside
// another, so opening one goes to its page in the console.
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ExternalLink, Search, Wrench, X } from 'lucide-vue-next'
import AIWorkbenchPane from '@portal/agentkit/AIWorkbenchPane.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import { addonPageHref, followAddonLink } from '../api/client'
import { integrationsApi } from '../api/integrations'
import { projectIntegrationErrorMessage, projectIntegrationsAuthorityKey, providerTools, type ProviderItem } from '../integrations'
import type { RailgridContext } from '../types'

const props = defineProps<{ ctx: RailgridContext | null; projectName: string; providers?: ProviderItem[] }>()

const loaded = ref<ProviderItem[]>([])
const catalogLoaded = ref(false)
const loading = ref(false)
const error = ref<string | null>(null)
const query = ref('')
const searchInput = ref<HTMLInputElement | null>(null)
let serial = 0

const authority = computed(() => projectIntegrationsAuthorityKey(props.ctx, props.projectName))
const tools = computed(() => providerTools(props.providers?.length ? props.providers : loaded.value, query.value))

watch(authority, () => {
  serial += 1
  loading.value = false
  loaded.value = []
  catalogLoaded.value = false
  error.value = null
  query.value = ''
  void load()
}, { immediate: true })

async function load() {
  const name = props.projectName
  if (!name || loading.value) return
  const current = ++serial
  const scope = authority.value
  loading.value = true
  try {
    const providers = await integrationsApi.listProviders(props.ctx, name)
    if (current !== serial || scope !== authority.value) return
    loaded.value = providers
    catalogLoaded.value = true
    error.value = null
  } catch (err) {
    if (current !== serial || scope !== authority.value) return
    error.value = projectIntegrationErrorMessage(err, 'The add-ons could not be listed. Retry to check again.')
  } finally {
    if (current === serial) loading.value = false
  }
}

function clearSearch() {
  query.value = ''
  searchInput.value?.focus()
}

onBeforeUnmount(() => { serial += 1 })
</script>

<template>
  <AIWorkbenchPane title="Providers" description="Open the workspace's add-ons.">
    <label class="k-ai-search k-ai-search--clearable">
      <Search class="k-ai-search__icon" :stroke-width="1.75" aria-hidden="true" />
      <input
        ref="searchInput"
        v-model="query"
        type="search"
        class="k-input k-ai-search__input"
        placeholder="Search add-ons"
        aria-label="Search add-ons"
      />
      <button v-if="query" type="button" class="app-studio-touch-target k-ai-search__clear" aria-label="Clear add-on search" @click="clearSearch">
        <X :stroke-width="1.75" aria-hidden="true" />
      </button>
    </label>
    <InlineNotification
      v-if="error"
      :tone="catalogLoaded ? 'warning' : 'error'"
      :message="error"
      action-label="Retry"
      :action-busy="loading"
      @action="load"
    />
    <LoadingSkeleton v-if="loading && !catalogLoaded && !error" label="Loading add-ons…" compact />
    <span class="sr-only" role="status">{{ loading && catalogLoaded ? 'Refreshing add-ons…' : '' }}</span>
    <ul v-if="tools.length" class="k-ai-launcher--rows" aria-label="Add-ons">
      <li v-for="tool in tools" :key="tool.id">
        <a
          class="app-studio-touch-target k-ai-launcher__card"
          :href="addonPageHref(ctx, tool.name)"
          @click="followAddonLink(ctx, tool.name, '', $event)"
        >
          <span class="k-ai-launcher__icon"><Wrench :stroke-width="1.75" aria-hidden="true" /></span>
          <span class="k-ai-launcher__copy">
            <strong>{{ tool.title }}</strong>
            <small>{{ tool.subtitle }}</small>
          </span>
          <ExternalLink :stroke-width="1.75" aria-hidden="true" />
        </a>
      </li>
    </ul>
    <p v-else-if="(catalogLoaded || providers?.length) && !error" class="border-t border-border-subtle py-4 text-[12px] text-text-muted" role="status">
      {{ query.trim() ? 'No add-ons match your search.' : 'No add-on with pages of its own is bound in this workspace.' }}
    </p>
  </AIWorkbenchPane>
</template>
