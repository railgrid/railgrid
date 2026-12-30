<script setup lang="ts">
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ConfirmDialog from '@portal/portalkit/ConfirmDialog.vue'
import Tabs from '@portal/portalkit/Tabs.vue'
import ToastHost from '@portal/portalkit/ToastHost.vue'
import { provideAgentThreadReturn } from '@portal/portalkit/agentThreadReturn'
import { resolveConfirm } from '@portal/portalkit/confirm'
import { ensureAgentUIStyles } from '@portal/agentkit/styles'
import { BookOpen, Cpu, KeyRound, Wrench } from 'lucide-vue-next'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import type { RailgridContext } from './types'
import { setBasePath, setContext } from './api'
import { addonHref } from './links'
import { parseRoute, type Section } from './routes'
import Connections from './views/Connections.vue'
import ModelDetail from './views/ModelDetail.vue'
import ModelEditor from './views/ModelEditor.vue'
import Models from './views/Models.vue'
import ProviderConnections from './views/ProviderConnections.vue'
import ProviderDetail from './views/ProviderDetail.vue'
import ProviderEditor from './views/ProviderEditor.vue'
import SkillsLibrary from './views/SkillsLibrary.vue'

const props = defineProps<{ ctx: RailgridContext | null }>()
provideAgentThreadReturn(() => props.ctx?.agentThreadReturn)
ensureAgentUIStyles()

const route = computed(() => parseRoute(props.ctx?.subPath))
// generation remounts every page when the workspace or the person changes, so
// nothing read for one is shown for the other.
const generation = ref(0)

watch(
  [() => props.ctx?.cluster, () => props.ctx?.user?.id || props.ctx?.user?.email, () => props.ctx?.fetch, () => props.ctx?.basePath, () => props.ctx?.track],
  ([cluster, user], previous) => {
    setContext(props.ctx?.fetch, cluster, props.ctx?.track)
    setBasePath(props.ctx?.basePath)
    if (!previous.length || cluster !== previous[0] || user !== previous[1]) {
      generation.value += 1
      resolveConfirm(false)
    }
  },
  { immediate: true, flush: 'sync' },
)

// The sections, as v1 had them: Models with its Provider connections tab,
// the Skills library, and Connections (the tool half).
const tabs = computed(() => ([
  { id: 'models', label: 'Models', icon: Cpu },
  { id: 'providers', label: 'Provider connections', icon: KeyRound },
  { id: 'skills', label: 'Skills library', icon: BookOpen },
  { id: 'tools', label: 'Tool connections', icon: Wrench },
] as Array<{ id: Section; label: string; icon: typeof Cpu }>).map(tab => ({ ...tab, href: addonHref(tab.id) })))
const showTabs = computed(() => route.value.view === 'list')
const providerReturnTarget = ref<'models' | 'providers'>(
  route.value.section === 'providers' && route.value.view === 'create' && route.value.family === 'harness'
    ? 'providers'
    : 'models',
)
watch(
  route,
  current => {
    if (current.section === 'providers' && current.view === 'create') return
    providerReturnTarget.value = current.section === 'providers' ? 'providers' : 'models'
  },
  { immediate: true },
)
const key = computed(() => `${generation.value}:${props.ctx?.subPath ?? ''}`)
const assistantAvailable = computed(() => Boolean(props.ctx?.assistantAvailable && props.ctx?.askAssistant))
const hideAssistantOverlay = computed(() =>
  route.value.view === 'create' && (route.value.section === 'providers' || route.value.section === 'models'),
)

function askAssistant(draft: string) {
  props.ctx?.askAssistant?.(draft)
}

watch(
  [() => props.ctx, () => route.value.section],
  ([ctx, section], _prev, onCleanup) => {
    if (!ctx?.onAssistantEvent || section !== 'skills') return
    const off = ctx.onAssistantEvent(event => {
      if (event.type !== 'resource' || event.resource !== 'skills') return false
      navigate(`skills/${encodeURIComponent(event.name)}`)
      return true
    })
    onCleanup(off)
  },
  { immediate: true },
)

watch(
  [() => props.ctx, () => route.value],
  ([ctx, currentRoute]) => {
    if (!ctx?.publishViewState) return
    if (currentRoute.section !== 'skills') {
      ctx.publishViewState(null)
      return
    }
    const tags = ctx.viewStateSkillTags ? { skillTags: ['planning', 'writing'] } : {}
    ctx.publishViewState({
      mode: currentRoute.view,
      ...(currentRoute.view !== 'create' && currentRoute.name ? { selected: [currentRoute.name] } : {}),
      ...tags,
    })
  },
  { immediate: true },
)

watch(
  [() => props.ctx, hideAssistantOverlay],
  ([ctx, hidden]) => {
    ctx?.setAssistantOverlay?.(hidden ? 'hidden' : 'default')
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  props.ctx?.setAssistantOverlay?.('default')
  props.ctx?.publishViewState?.(null)
})

// navigate moves the address bar through the console's router, so back and
// forward work across the add-on's pages.
function navigate(path: string, replace = false) {
  props.ctx?.navigate(path.replace(/^\/+/, ''), { replace })
}
</script>

<template>
  <div class="app">
    <LoadingSkeleton v-if="!ctx" class="page" label="Loading workspace context…" tabs />
    <p v-else-if="!ctx.cluster" class="ai-state">Select a workspace to manage its models.</p>
    <template v-else>
      <Tabs v-if="showTabs" :tabs="tabs" :active="route.section" aria-label="AI sections" @select="(id: string) => navigate(id)" />

      <template v-if="route.section === 'models'">
        <ModelEditor v-if="route.view === 'create'" :key="key" :provider="route.provider" :model="route.model"
          @cancel="navigate('models', true)"
          @saved="(names: string[]) => navigate(names.length === 1 ? `models/${encodeURIComponent(names[0])}` : 'models', true)"
          @navigate="(p: string) => navigate(p)" />
        <ModelDetail v-else-if="route.view === 'detail'" :key="key" :name="route.name" @navigate="navigate" />
        <Models v-else :key="key" @navigate="(p: string) => navigate(p)" />
      </template>

      <template v-else-if="route.section === 'providers'">
        <ProviderEditor v-if="route.view === 'create'" :key="`${generation}:create-provider`" :family="route.family" :return-to="providerReturnTarget"
          @cancel="navigate(providerReturnTarget, true)"
          @saved="(providerName: string, modelNames: string[]) => navigate(modelNames.length === 1 ? `models/${encodeURIComponent(modelNames[0])}` : modelNames.length > 1 ? 'models' : `providers/${encodeURIComponent(providerName)}`, true)"
          @navigate="(p: string) => navigate(p)" />
        <ProviderDetail v-else-if="route.view === 'detail'" :key="key" :name="route.name" @navigate="navigate" />
        <ProviderConnections v-else :key="key" @navigate="(p: string) => navigate(p)" />
      </template>

      <SkillsLibrary v-else-if="route.section === 'skills'" :key="`${generation}:skills:${route.view === 'list' ? 'list' : route.view}`"
        :mode="route.view" :name="route.view === 'create' ? undefined : route.name"
        :assistant-available="assistantAvailable" @ask-assistant="askAssistant" @navigate="navigate" />

      <Connections v-else :key="key" :view="route.view" :name="route.view === 'detail' ? route.name : undefined" :type="route.view === 'create' ? route.type : undefined" @navigate="navigate" />
    </template>

    <ConfirmDialog />
    <ToastHost owner="fallback" />
  </div>
</template>
