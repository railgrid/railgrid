<script setup lang="ts">
import { computed, ref } from 'vue'
import { AppWindow, ExternalLink, Loader2, MessageSquare, Plus, Rocket, Trash2 } from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import type { ApiClient } from '../api'
import { createProject, deleteProject, projectStatusTag, type ProjectSummary } from '../projectsApi'
import { listAffinityEntries, offerProjectPromptHandoff } from '../projectAffinity'
import type { Route } from '../routes'
import type { AppStore } from '../store'
import { useStoreRevision } from '../vue/runtime'

const props = defineProps<{ store: AppStore; api: ApiClient }>()
const emit = defineEmits<{ navigate: [route: Route] }>()

const revision = useStoreRevision(() => props.store)
const projectsSlice = computed(() => { revision.value; return props.store.projects })
const projects = computed(() => projectsSlice.value.data)
const projectsAvailable = computed(() => { revision.value; return props.store.projectsAvailable })
const defaultAgentName = computed(() => {
  revision.value
  const list = props.store.agents.data
  return list.find(a => a.metadata.name === 'workspace-assistant')?.metadata.name || list[0]?.metadata.name || 'workspace-assistant'
})

const createOpen = ref(false)
const createDisplayName = ref('')
const createPrompt = ref('')
const createBusy = ref(false)
const createError = ref('')
const deletingName = ref('')

function threadCountFor(projectName: string): number {
  const entries = listAffinityEntries(props.api.cluster, defaultAgentName.value)
  return Object.values(entries).filter(name => name === projectName).length
}

function badgeTone(p: ProjectSummary): 'success' | 'warning' | 'muted' {
  const t = projectStatusTag(p).tone
  return t === 'neutral' ? 'muted' : t
}

function openProject(name: string, tab?: 'preview' | 'publishing'): void {
  emit('navigate', { kind: 'project', name, ...(tab ? { tab } : {}) })
}

async function submitCreate(): Promise<void> {
  if (createBusy.value) return
  const displayName = createDisplayName.value.trim()
  const prompt = createPrompt.value.trim()
  if (!displayName && !prompt) {
    createError.value = 'Enter a project name or describe what to build.'
    return
  }
  createBusy.value = true
  createError.value = ''
  try {
    const slug = (displayName || prompt)
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, '-')
      .replace(/^-+|-+$/g, '')
      .slice(0, 28) || 'studio-project'
    const created = await createProject(props.api.ctx, {
      name: slug,
      ...(displayName ? { displayName } : {}),
      ...(prompt ? { prompt } : {}),
    })
    if (prompt) offerProjectPromptHandoff(props.api.cluster, created.name, prompt)
    await props.store.refresh('projects')
    createOpen.value = false
    createDisplayName.value = ''
    createPrompt.value = ''
    toast('ok', `Created project "${created.displayName || created.name}".`)
    emit('navigate', { kind: 'project', name: created.name, tab: 'preview' })
  } catch (err) {
    createError.value = err instanceof Error ? err.message : 'Could not create project.'
  } finally {
    createBusy.value = false
  }
}

async function removeProject(project: ProjectSummary): Promise<void> {
  if (deletingName.value) return
  const ok = await confirmDialog({
    title: `Delete project “${project.displayName}”?`,
    message: 'This deletes the Project resource and its development deployment.',
    danger: true,
    confirmLabel: 'Delete project',
  })
  if (!ok) return
  deletingName.value = project.name
  try {
    await deleteProject(props.api.ctx, project.name, project.uid)
    await props.store.refresh('projects')
    toast('ok', `Deleted project ${project.name}.`)
  } catch (err) {
    toast('error', err instanceof Error ? err.message : 'Delete failed.')
  } finally {
    deletingName.value = ''
  }
}
</script>

<template>
  <ResourcePage
    title="Projects"
    subtitle="App projects bound to conversations — edit with your agent, preview live, and deploy to production."
    kind="Studio Projects"
    :loaded="projectsSlice.loaded"
    :loading="projectsSlice.loading"
    :error="projectsSlice.error"
    retryable
    @retry="store.refresh('projects')"
  >
    <template #actions>
      <button
        type="button"
        class="k-btn k-btn--primary"
        :disabled="!projectsAvailable"
        @click="createOpen = !createOpen"
      >
        <Plus :size="14" :stroke-width="2" aria-hidden="true" />
        New Project
      </button>
    </template>

    <template #body>
      <div class="agents-projects-page">
        <InlineNotification
          v-if="projectsSlice.loaded && !projectsAvailable"
          tone="info"
          title="App Projects capability is not bound in this workspace"
          message="Core Agent chat works without App Projects. Bind the apps capability in your workspace to create, preview, and publish interactive applications."
        />

        <form v-if="createOpen" class="k-card agents-project-create" @submit.prevent="submitCreate">
          <div class="agents-project-create__head">
            <div>
              <h3>New Studio Project</h3>
              <p class="muted">Creates an apps.ai.railgrid.ai Project and opens its bound conversation &amp; Preview workbench.</p>
            </div>
            <button type="button" class="k-btn k-btn--ghost" @click="createOpen = false">Cancel</button>
          </div>
          <div class="agents-project-create__fields">
            <label class="agents-field">
              <span>Project name</span>
              <input v-model="createDisplayName" type="text" placeholder="e.g. PTO Tracker" />
            </label>
            <label class="agents-field">
              <span>Initial prompt (optional)</span>
              <input v-model="createPrompt" type="text" placeholder="e.g. Team leave calendar with manager approvals" />
            </label>
          </div>
          <InlineNotification v-if="createError" tone="error" :title="createError" />
          <div class="agents-form-actions">
            <button type="submit" class="k-btn k-btn--primary" :disabled="createBusy">
              <Loader2 v-if="createBusy" class="k-spin" :size="14" aria-hidden="true" />
              <span>{{ createBusy ? 'Creating…' : 'Create & open chat' }}</span>
            </button>
          </div>
        </form>

        <div v-if="projectsAvailable && projectsSlice.loaded && projects.length === 0 && !createOpen" class="k-card agents-projects-empty">
          <AppWindow :size="24" :stroke-width="1.6" aria-hidden="true" />
          <h3>No projects yet</h3>
          <p class="muted">Ask Workspace assistant to build an app in any chat, or click New Project above to scaffold one directly.</p>
        </div>

        <div v-if="projects.length > 0" class="agents-projects-grid">
          <article v-for="project in projects" :key="project.name" class="k-card agents-project-card">
            <div class="agents-project-card__top">
              <div class="agents-project-card__identity">
                <span class="agents-project-card__icon">
                  <AppWindow :size="16" :stroke-width="1.75" aria-hidden="true" />
                </span>
                <div class="agents-project-card__titles">
                  <h3>{{ project.displayName }}</h3>
                  <code class="agents-project-card__slug">{{ project.name }}</code>
                </div>
              </div>
              <StatusBadge :status="projectStatusTag(project).label" :tone="badgeTone(project)" />
            </div>

            <div v-if="project.productionURL || project.previewURL" class="agents-project-card__url">
              <ExternalLink :size="12" :stroke-width="1.75" aria-hidden="true" />
              <span>{{ project.productionURL || project.previewURL }}</span>
            </div>

            <p v-if="project.description" class="agents-project-card__desc">{{ project.description }}</p>

            <div class="agents-project-card__meta">
              <span>{{ defaultAgentName }}</span>
              <span>·</span>
              <span>{{ threadCountFor(project.name) }} bound thread(s)</span>
            </div>

            <div class="agents-project-card__actions">
              <button type="button" class="k-btn k-btn--primary" @click="openProject(project.name)">
                <MessageSquare :size="14" :stroke-width="1.75" aria-hidden="true" />
                Open latest chat
              </button>
              <button
                type="button"
                class="k-btn k-btn--secondary"
                @click="openProject(project.name, project.productionURL ? 'publishing' : 'preview')"
              >
                <Rocket :size="14" :stroke-width="1.75" aria-hidden="true" />
                {{ project.productionURL ? 'Publishing' : 'Preview' }}
              </button>
              <button
                type="button"
                class="k-btn k-btn--ghost"
                :disabled="deletingName === project.name"
                title="Delete project"
                aria-label="Delete project"
                @click="removeProject(project)"
              >
                <Trash2 :size="14" :stroke-width="1.75" aria-hidden="true" />
              </button>
            </div>
          </article>
        </div>
      </div>
    </template>
  </ResourcePage>
</template>
