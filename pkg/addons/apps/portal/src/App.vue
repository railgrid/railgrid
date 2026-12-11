<script setup lang="ts">
// App Studio's shell on the v2 console: v1 App.vue's routing and its top
// sections (Projects, and Settings where v1 had Setup), the create page, and
// the project workspace. Routing is the console's: the page reads
// ctx.subPath and moves with ctx.navigate (routes.ts).
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Folder, Settings } from 'lucide-vue-next'
import ConfirmDialog from '@portal/portalkit/ConfirmDialog.vue'
import { provideAgentThreadReturn } from '@portal/portalkit/agentThreadReturn'
import { resolveConfirm } from '@portal/portalkit/confirm'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import Tabs, { type PortalTabItem } from '@portal/portalkit/Tabs.vue'
import ToastHost from '@portal/portalkit/ToastHost.vue'
import { contextFingerprint } from './format'
import { parseRoute, pathFor, type Route, type WorkbenchRouteTab } from './routes'
import type { Project, RailgridContext } from './types'
import CreateProject from './views/CreateProject.vue'
import ProjectList from './views/ProjectList.vue'
import ProjectWorkspace from './views/ProjectWorkspace.vue'
import StudioSettings from './views/StudioSettings.vue'

const props = defineProps<{ ctx: RailgridContext | null; host?: HTMLElement }>()
provideAgentThreadReturn(() => props.ctx?.agentThreadReturn)

const contextUsable = computed(() => !!props.ctx?.cluster && typeof props.ctx.fetch === 'function')
const route = computed<Route>(() => parseRoute(props.ctx?.subPath))
const ctx = computed(() => props.ctx as RailgridContext)
const hasFullBleed = computed(() => typeof props.ctx?.setFullBleed === 'function')
const workspaceActive = computed(() => contextUsable.value && route.value.kind === 'project')

watch(
  [() => props.ctx, () => workspaceActive.value] as const,
  ([currentCtx, active]) => { currentCtx?.setFullBleed?.(active) },
  { immediate: true, flush: 'sync' },
)
onBeforeUnmount(() => { props.ctx?.setFullBleed?.(false) })

// A change of workspace or user is a new authority: every page remounts and
// an open confirmation is refused.
const authorityEpoch = ref(0)
const hasProjects = ref<boolean | undefined>(undefined)
watch(() => contextFingerprint(props.ctx), () => {
  resolveConfirm(false)
  hasProjects.value = undefined
  authorityEpoch.value += 1
})

function go(next: Route, mode: 'push' | 'replace' = 'push') {
  props.ctx?.navigate(pathFor(next), mode === 'replace' ? { replace: true } : undefined)
}

function href(next: Route): string {
  const base = (props.ctx?.basePath ?? '').replace(/\/+$/, '')
  const path = pathFor(next)
  return path ? `${base}/${path}` : base
}

const sectionTabs = computed<PortalTabItem[]>(() => [
  { id: 'projects', label: 'Projects', icon: Folder, href: href({ kind: 'projects' }) },
  { id: 'settings', label: 'Settings', icon: Settings, href: href({ kind: 'studio-settings' }) },
])

function selectSection(id: string) {
  go(id === 'settings' ? { kind: 'studio-settings' } : { kind: 'projects' })
}

// v1 sent the request a project was created from as its first assistant
// turn: the project opens, and its assistant sends it on a new thread
// (AssistantWorkbench's initialMessage). It is held for that project only,
// and dropped once the workbench took it.
const firstMessage = ref<{ project: string; content: string } | null>(null)

function onCreated(project: Project, prompt: string) {
  hasProjects.value = true
  const content = prompt.trim()
  firstMessage.value = content ? { project: project.name, content } : null
  go({ kind: 'project', name: project.name })
}

function initialMessageFor(name: string): string | undefined {
  return firstMessage.value?.project === name ? firstMessage.value.content : undefined
}

function onTabChange(name: string, tab: WorkbenchRouteTab | undefined) {
  go(tab ? { kind: 'project', name, tab } : { kind: 'project', name }, 'replace')
}

const surfaceKey = computed(() => {
  const r = route.value
  return r.kind === 'project' ? `${authorityEpoch.value}:project:${r.name}` : `${authorityEpoch.value}:${r.kind}`
})
</script>

<template>
  <LoadingSkeleton v-if="!ctx" label="Connecting…" />
  <div v-else-if="!contextUsable" class="k-card">
    <p class="muted" role="status">Select an organization and workspace to use App Studio.</p>
  </div>
  <div v-else class="app-studio-root min-h-0 bg-surface text-text-primary" :class="{ 'flex h-full flex-col': workspaceActive && hasFullBleed }">
    <ProjectWorkspace
      v-if="route.kind === 'project'"
      :key="surfaceKey"
      :class="hasFullBleed ? 'h-full min-h-0 flex-1' : 'app-studio-workspace-surface'"
      :ctx="ctx"
      :name="route.name"
      :tab="route.tab"
      :initial-message="initialMessageFor(route.name)"
      @initial-message="firstMessage = null"
      @back="go({ kind: 'projects' })"
      @deleted="go({ kind: 'projects' }, 'replace')"
      @tab-change="onTabChange(route.name, $event)"
    />
    <div v-else class="flex min-h-full w-full flex-col gap-4">
      <Tabs
        v-if="route.kind !== 'create' || hasProjects === false"
        :tabs="sectionTabs"
        :active="route.kind === 'studio-settings' ? 'settings' : 'projects'"
        aria-label="App Studio sections"
        @select="selectSection"
      />
      <ProjectList v-if="route.kind === 'projects'" :key="surfaceKey" :ctx="ctx" @open="go({ kind: 'project', name: $event })" @create="go({ kind: 'create' })" @loaded="(count) => { hasProjects = count > 0 }" />
      <CreateProject v-else-if="route.kind === 'create'" :key="surfaceKey" :ctx="ctx" :has-projects="hasProjects" @back="go({ kind: 'projects' })" @created="onCreated" />
      <StudioSettings v-else-if="route.kind === 'studio-settings'" :key="surfaceKey" :ctx="ctx" />
    </div>
    <ConfirmDialog />
    <ToastHost owner="fallback" />
  </div>
</template>

<style scoped>
/* The console gives an add-on's page no height of its own; the workspace is
   a bounded app surface, so it takes the viewport below the console's chrome. */
.app-studio-workspace-surface {
  height: clamp(520px, calc(100dvh - 7.5rem), 2400px);
}
</style>
