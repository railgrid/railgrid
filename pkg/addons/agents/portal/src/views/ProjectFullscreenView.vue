<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { AppWindow, ExternalLink, MessageSquarePlus, RefreshCw, Share2 } from 'lucide-vue-next'
import AIConversationIdentity from '@portal/agentkit/AIConversationIdentity.vue'
import { ensureAgentUIStyles } from '@portal/agentkit/styles'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import type { ApiClient } from '../api'
import { projectStatusTag } from '../projectsApi'
import { offerPendingProjectHandoff } from '../projectAffinity'
import { pathFor, type ProjectRouteTab, type Route } from '../routes'
import type { AppStore } from '../store'
import { useStoreRevision } from '../vue/runtime'
import ProjectPreviewPane from './projects/ProjectPreviewPane.vue'
import ProjectShareDialog from './projects/ProjectShareDialog.vue'

const props = defineProps<{
  store: AppStore
  api: ApiClient
  name: string
  tab?: ProjectRouteTab
}>()
const emit = defineEmits<{ navigate: [route: Route, mode?: 'push' | 'replace'] }>()

ensureAgentUIStyles()

const revision = useStoreRevision(() => props.store)
const projectsSlice = computed(() => { revision.value; return props.store.projects })
const projectsAvailable = computed(() => { revision.value; return props.store.projectsAvailable })
const project = computed(() => { revision.value; return props.store.project(props.name) })
const projectLoading = computed(() => !project.value && !projectsSlice.value.loaded)
const projectUnavailable = computed(() => projectsSlice.value.loaded && !projectsAvailable.value)
const projectError = computed(() => (!project.value && !projectsSlice.value.hasSnapshot && projectsAvailable.value ? projectsSlice.value.error : null))
const projectMissing = computed(() => projectsSlice.value.hasSnapshot && projectsAvailable.value && !project.value)
const projectDeleting = computed(() => Boolean(project.value?.deleting))
const canShowPreview = computed(() => Boolean(
  !projectLoading.value && !projectUnavailable.value && !projectError.value && !projectMissing.value && !projectDeleting.value,
))
const statusTag = computed(() => project.value ? projectStatusTag(project.value) : null)
const statusTone = computed<'success' | 'warning' | 'muted'>(() => {
  if (!statusTag.value) return 'muted'
  return statusTag.value.tone === 'neutral' ? 'muted' : statusTag.value.tone
})
const backHref = computed(() => `${(props.api.ctx.basePath ?? '').replace(/\/+$/, '')}/${pathFor({ kind: 'projects-list' })}`)

const refreshTick = ref(0)
const previewStatus = ref<{ previewURL: string; loading: boolean; ready: boolean; latestSHA: string }>({
  previewURL: '',
  loading: false,
  ready: false,
  latestSHA: '',
})
const shareOpen = ref(false)
watch(canShowPreview, ok => {
  if (!ok) shareOpen.value = false
})

const openInNewTabURL = computed(() => (canShowPreview.value ? previewStatus.value.previewURL.trim() : ''))

function startConversation(): void {
  if (!canShowPreview.value) return
  offerPendingProjectHandoff(props.api.cluster, props.name)
  emit('navigate', { kind: 'threads' })
}

function reloadPreview(): void {
  refreshTick.value++
}

function onTemplateChanged(): void {
  void props.store.refresh('projects')
  refreshTick.value++
}

watch(
  () => props.api.ctx.onAssistantEvent,
  (subscribe, _prev, onCleanup) => {
    const detach = subscribe?.(event => {
      if (event.type === 'resource' && event.resource === 'projects' && event.name === props.name) {
        void props.store.refresh('projects')
        refreshTick.value++
        return true
      }
      return false
    })
    onCleanup(() => { detach?.() })
  },
  { immediate: true },
)
</script>

<template>
  <div class="agents-project-fullscreen">
    <header class="k-ai-conversation-header agents-project-header">
      <div class="agents-project-header__left">
        <ResourceBackLink
          class="k-ai-conversation-back"
          icon-only
          :href="backHref"
          aria-label="Back to projects"
          title="Back to projects"
          @back="emit('navigate', { kind: 'projects-list' })"
        />
        <span class="k-ai-conversation-header__divider" aria-hidden="true" />
        <AIConversationIdentity>
          <template #icon>
            <AppWindow :size="16" :stroke-width="1.75" aria-hidden="true" />
          </template>
          <template #title>
            <span class="agents-project-header__name">{{ project?.displayName || name }}</span>
          </template>
          <template #context>
            <StatusBadge v-if="statusTag" :status="statusTag.label" :tone="statusTone" />
          </template>
        </AIConversationIdentity>
      </div>

      <div class="agents-project-header__actions">
        <button
          type="button"
          class="agents-project-header__action-btn"
          :disabled="!canShowPreview"
          title="Start a conversation with Agents about this project"
          aria-label="Chat with Agents"
          @click="startConversation"
        >
          <MessageSquarePlus :size="14" :stroke-width="1.75" aria-hidden="true" />
          <span class="agents-project-header__action-label">Chat with Agents</span>
        </button>
        <a
          v-if="openInNewTabURL"
          :href="openInNewTabURL"
          target="_blank"
          rel="noopener noreferrer"
          class="agents-project-header__icon-btn"
          title="Open in new tab"
          aria-label="Open in new tab"
        >
          <ExternalLink :size="15" :stroke-width="1.75" aria-hidden="true" />
        </a>
        <button
          v-else
          type="button"
          class="agents-project-header__icon-btn"
          disabled
          title="Open in new tab"
          aria-label="Open in new tab"
        >
          <ExternalLink :size="15" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <button
          type="button"
          class="agents-project-header__icon-btn"
          :disabled="!canShowPreview || previewStatus.loading"
          title="Reload preview"
          aria-label="Reload preview"
          @click="reloadPreview"
        >
          <RefreshCw :size="15" :class="{ 'k-spin': canShowPreview && previewStatus.loading }" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <button
          type="button"
          class="k-btn k-btn--ghost k-btn--sm agents-share-btn"
          :disabled="!canShowPreview"
          title="Share project"
          aria-label="Share project"
          @click="shareOpen = true"
        >
          <Share2 :size="14" :stroke-width="1.75" aria-hidden="true" />
          <span class="agents-project-header__share-label">Share</span>
        </button>
      </div>
    </header>

    <div class="agents-project-fullscreen__body">
      <div v-if="projectLoading" class="agents-project-fullscreen__notice">
        <LoadingSkeleton label="Loading project…" />
      </div>
      <div v-else-if="projectUnavailable" class="agents-project-fullscreen__notice">
        <InlineNotification
          tone="info"
          title="App Projects capability is not bound in this workspace"
          message="Bind the apps capability in your workspace to open and preview App Projects."
          action-label="Back to Projects"
          @action="emit('navigate', { kind: 'projects-list' })"
        />
      </div>
      <div v-else-if="projectError" class="agents-project-fullscreen__notice">
        <InlineNotification
          tone="error"
          title="Could not load project"
          :message="projectError"
          action-label="Retry"
          :action-busy="projectsSlice.loading"
          @action="store.refresh('projects')"
        />
      </div>
      <div v-else-if="projectMissing" class="agents-project-fullscreen__notice">
        <InlineNotification
          tone="warning"
          title="Project not found"
          :message="`Project “${name}” does not exist or has been deleted.`"
          action-label="Back to Projects"
          @action="emit('navigate', { kind: 'projects-list' })"
        />
      </div>
      <div v-else-if="projectDeleting" class="agents-project-fullscreen__notice">
        <InlineNotification
          tone="warning"
          title="Project is being deleted"
          :message="`“${project?.displayName || name}” is deleting and its preview is unavailable.`"
          action-label="Back to Projects"
          @action="emit('navigate', { kind: 'projects-list' })"
        />
      </div>
      <ProjectPreviewPane
        v-else
        :api="api"
        :project-name="name"
        active
        :refresh-tick="refreshTick"
        hide-toolbar
        @template-changed="onTemplateChanged"
        @status="previewStatus = $event"
      />
    </div>

    <ProjectShareDialog
      :open="shareOpen"
      :api="api"
      :project-name="name"
      @close="shareOpen = false"
    />
  </div>
</template>
