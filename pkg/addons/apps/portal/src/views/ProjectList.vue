<script setup lang="ts">
// The project gallery: v1 App.vue's project index (cards with thumbnails, or
// a table), its search, layout switch and deletion, on the v2 api.
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Loader2, MessageSquare, Plus, Search, Trash2, X } from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LayoutSelector from '@portal/portalkit/LayoutSelector.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourceDeleteFailure from '@portal/portalkit/ResourceDeleteFailure.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@portal/portalkit/ResourceTableDeleteButton.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { readLayoutPreference, writeLayoutPreference, type LayoutMode } from '@portal/portalkit/layoutPreference'
import { toast } from '@portal/portalkit/toast'
import { api } from '../api'
import { addonPageHref, followAddonLink, projectsWatch } from '../api/client'
import { useWatchRefresh } from '@portal/portalkit/useWatch'
import { contextFingerprint, errorText, formatRelativeTime, isMissingCodeConnectionError } from '../format'
import { createProjectDeletionController, sameProjectIdentity } from '../projectDeletion'
import { hydrateProjectThumbnailGallery } from '../projectThumbnailViews'
import { pathFor } from '../routes'
import type { Project, RailgridContext } from '../types'

const props = defineProps<{ ctx: RailgridContext }>()
const emit = defineEmits<{ open: [name: string]; create: []; loaded: [count: number] }>()

const PROJECTS_LAYOUT_PREFERENCE_KEY = 'railgrid:portal:app-studio:projects-layout'
const THUMBNAIL_REFRESH_INITIAL_DELAY_MS = 3_000
const THUMBNAIL_REFRESH_MAX_DELAY_MS = 30_000
const THUMBNAIL_REFRESH_MAX_WINDOW_MS = 5 * 60_000
const LIST_POLL_MS = 30_000

const projects = ref<Project[]>([])
const projectsLoaded = ref(false)
const loading = ref(false)
const error = ref<string | null>(null)
const projectListStale = ref(false)
const projectQuery = ref('')
const projectLayout = ref<LayoutMode>(readLayoutPreference(PROJECTS_LAYOUT_PREFERENCE_KEY))
watch(projectLayout, (mode) => writeLayoutPreference(PROJECTS_LAYOUT_PREFERENCE_KEY, mode))
const projectThumbnailURLs = ref<Record<string, string>>({})
const projectThumbnailRevisions = new Map<string, string>()
const projectCollectionHeading = ref<HTMLElement | null>(null)
const deletingProjectName = ref('')
const deletingProjectUID = ref('')
const projectDeletionError = ref<string | null>(null)
const projectDeletionRetry = ref<(() => void) | null>(null)
const projectDeletion = createProjectDeletionController()
const CODE_CONNECTIONS_URL = computed(() => addonPageHref(props.ctx, 'code', 'connections'))

let listGeneration = 0
let thumbnailTimer: number | undefined
let thumbnailDelay = THUMBNAIL_REFRESH_INITIAL_DELAY_MS
let thumbnailWindowStart = 0
let pollTimer: number | undefined
let unmounted = false

const fingerprint = () => contextFingerprint(props.ctx)

const filteredProjects = computed(() => {
  const q = projectQuery.value.trim().toLowerCase()
  if (!q) return projects.value
  return projects.value.filter((project) =>
    `${project.displayName} ${project.description ?? ''} ${project.name} ${project.phase ?? ''}`.toLowerCase().includes(q),
  )
})

const projectTableColumns = [
  { key: 'name', label: 'Project', primary: true, fullValue: (row: Record<string, unknown>) => String(row.displayName || row.name) },
  { key: 'phase', label: 'Phase' },
  { key: 'updated', label: 'Updated' },
  { key: 'actions', label: 'Actions', ariaLabel: 'Actions' },
]

function isProjectDeleting(project: Project): boolean {
  const localOperationMatches = deletingProjectName.value === project.name &&
    (!deletingProjectUID.value || !project.uid || deletingProjectUID.value === project.uid)
  return Boolean(project.deleting || localOperationMatches || projectDeletion.isDeleting(fingerprint(), project))
}

function projectTimestamp(project: Project): string {
  return formatRelativeTime(project.updatedAt ?? project.createdAt)
}

const projectTableRows = computed<Array<Record<string, unknown>>>(() => filteredProjects.value.map((project) => ({
  name: project.name,
  uid: project.uid ?? '',
  rowKey: `${project.name}:${project.uid ?? ''}`,
  displayName: project.displayName,
  description: project.description || project.name,
  phase: isProjectDeleting(project) ? 'Deleting…' : project.phase || 'Pending',
  updated: projectTimestamp(project),
  deleting: isProjectDeleting(project),
  actions: '',
  _project: project,
})))

function projectFromTableRow(row: Record<string, unknown>): Project | null {
  const project = row._project
  return project && typeof project === 'object' ? project as Project : null
}

function projectHref(name: string): string {
  const base = (props.ctx.basePath ?? '').replace(/\/+$/, '')
  return `${base}/${pathFor({ kind: 'project', name })}`
}

function followProjectLink(event: MouseEvent, project: Project | null): void {
  if (!project || isProjectDeleting(project)) { event.preventDefault(); return }
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  emit('open', project.name)
}

function enterProjectTableRow(row: Record<string, unknown>) {
  const project = projectFromTableRow(row)
  if (project && !isProjectDeleting(project)) emit('open', project.name)
}

function clearProjectSearch() {
  projectQuery.value = ''
}

// ---- loading ------------------------------------------------------------------

async function load(options: { quiet?: boolean } = {}) {
  const generation = ++listGeneration
  const owner = fingerprint()
  if (!options.quiet) loading.value = true
  try {
    const listed = await api.listProjects(props.ctx)
    if (generation !== listGeneration || owner !== fingerprint() || unmounted) return
    listed.sort((a, b) => (b.updatedAt ?? b.createdAt).localeCompare(a.updatedAt ?? a.createdAt))
    projects.value = projectDeletion.reconcile(owner, listed)
    projectsLoaded.value = true
    emit('loaded', projects.value.length)
    projectListStale.value = false
    error.value = null
    pruneThumbnails()
    void hydrateThumbnails(generation, owner)
  } catch (e) {
    if (generation !== listGeneration || owner !== fingerprint() || unmounted) return
    if (projectsLoaded.value) projectListStale.value = true
    else error.value = errorText(e, 'Could not load projects.')
  } finally {
    if (generation === listGeneration) loading.value = false
  }
}

function pruneThumbnails() {
  const live = new Set(projects.value.map((project) => project.name))
  const next = { ...projectThumbnailURLs.value }
  let changed = false
  for (const name of Object.keys(next)) {
    if (live.has(name)) continue
    URL.revokeObjectURL(next[name])
    delete next[name]
    projectThumbnailRevisions.delete(name)
    changed = true
  }
  if (changed) projectThumbnailURLs.value = next
}

async function hydrateThumbnails(generation: number, owner: string) {
  const isCurrent = () => generation === listGeneration && owner === fingerprint() && !unmounted
  const result = await hydrateProjectThumbnailGallery(projects.value, {
    isCurrent,
    getProjectView: (name) => api.getProject(props.ctx, name, { timeoutMS: 15_000 }),
    getThumbnail: (project, revision) => api.getProjectThumbnail(props.ctx, project.name, revision),
    shouldLoad: (project, revision) => projectThumbnailRevisions.get(project.name) !== revision || !projectThumbnailURLs.value[project.name],
    onPublish: (project, revision, blob) => {
      const previous = projectThumbnailURLs.value[project.name]
      const url = URL.createObjectURL(blob)
      projectThumbnailRevisions.set(project.name, revision)
      projectThumbnailURLs.value = { ...projectThumbnailURLs.value, [project.name]: url }
      if (previous) URL.revokeObjectURL(previous)
    },
  })
  if (!isCurrent()) return
  // A thumbnail being taken, or a view that failed, is asked again on a
  // growing delay, for a bounded window (v1's refresh window).
  if (result.retryNames.length === 0) {
    thumbnailDelay = THUMBNAIL_REFRESH_INITIAL_DELAY_MS
    thumbnailWindowStart = 0
    return
  }
  if (!thumbnailWindowStart) thumbnailWindowStart = Date.now()
  if (Date.now() - thumbnailWindowStart > THUMBNAIL_REFRESH_MAX_WINDOW_MS) return
  window.clearTimeout(thumbnailTimer)
  thumbnailTimer = window.setTimeout(() => { void hydrateThumbnails(listGeneration, fingerprint()) }, thumbnailDelay)
  thumbnailDelay = Math.min(thumbnailDelay * 2, THUMBNAIL_REFRESH_MAX_DELAY_MS)
}

// ---- deleting ------------------------------------------------------------------

function deleteProjectMessage(project: Project): string {
  const projectName = project.displayName || project.name
  return `Delete ${projectName}? This removes the App Studio project, its development and production instances, and its conversation history. A Git repository connected to it is released, not deleted.`
}

async function requestDeleteProject(project: Project) {
  if (deletingProjectName.value) return
  const current = projects.value.find((item) => item.name === project.name)
  if (!current || !sameProjectIdentity(project, current)) return
  const context = { fingerprint: fingerprint(), routePath: '' }
  const operation = projectDeletion.begin(project, context)
  const confirmed = await confirmDialog({
    title: 'Delete project?',
    message: deleteProjectMessage(project),
    confirmLabel: 'Delete project',
    danger: true,
  })
  const visible = projects.value.find((item) => item.name === project.name)
  if (!confirmed || unmounted || !projectDeletion.matchesCurrent(operation, { fingerprint: fingerprint(), routePath: '' }, visible)) return
  deletingProjectName.value = project.name
  deletingProjectUID.value = project.uid ?? ''
  projectDeletionError.value = null
  projectDeletionRetry.value = null
  const owner = fingerprint()
  try {
    await api.deleteProject(props.ctx, project.name, project.uid ?? '')
    if (unmounted || owner !== fingerprint()) return
    projectDeletion.acknowledge(operation)
    projects.value = projects.value.filter((item) => !sameProjectIdentity(project, item))
    emit('loaded', projects.value.length)
    pruneThumbnails()
    toast('ok', `Deleted ${project.displayName || project.name}. Cleanup continues in the background.`)
    void api.awaitProjectDeleted(props.ctx, project.name, project.uid ?? '').then(() => {
      if (!unmounted && owner === fingerprint()) void load({ quiet: true })
    }).catch(() => {})
  } catch (e) {
    if (unmounted || owner !== fingerprint()) return
    projectDeletionError.value = `Could not delete ${project.displayName || project.name}: ${errorText(e)}`
    projectDeletionRetry.value = () => { void requestDeleteProject(project) }
  } finally {
    if (!unmounted && owner === fingerprint()) {
      deletingProjectName.value = ''
      deletingProjectUID.value = ''
    }
  }
}

function requestDeleteProjectTableRow(row: Record<string, unknown>) {
  const project = projectFromTableRow(row)
  if (project) void requestDeleteProject(project)
}

watch(() => fingerprint(), () => {
  projects.value = []
  projectsLoaded.value = false
  error.value = null
  for (const url of Object.values(projectThumbnailURLs.value)) URL.revokeObjectURL(url)
  projectThumbnailURLs.value = {}
  projectThumbnailRevisions.clear()
  void load()
}, { immediate: true })

// The list follows the workspace's Projects by watch: a project created,
// changed or deleted reads it again. Only while that watch is failing does it
// poll.
let listWatchFailing = false
useWatchRefresh(() => projectsWatch(props.ctx), () => void load({ quiet: true }), {
  onError: failing => { listWatchFailing = failing },
})
pollTimer = window.setInterval(() => {
  if (document.visibilityState === 'visible' && (listWatchFailing || !!error.value)) void load({ quiet: true })
}, LIST_POLL_MS)

onBeforeUnmount(() => {
  unmounted = true
  window.clearTimeout(thumbnailTimer)
  window.clearInterval(pollTimer)
  for (const url of Object.values(projectThumbnailURLs.value)) URL.revokeObjectURL(url)
  projectDeletion.clear()
})
</script>

<template>
  <div class="flex flex-col gap-4">
    <header class="mb-4 flex items-center justify-between gap-3">
      <h2 ref="projectCollectionHeading" class="truncate text-[14px] font-medium text-text-primary" tabindex="-1">Projects</h2>
      <div class="flex shrink-0 items-center gap-2">
        <button type="button" class="k-btn k-btn--primary" :disabled="!!deletingProjectName" @click="emit('create')">
          <Plus class="h-4 w-4" :stroke-width="1.75" />
          New project
        </button>
      </div>
    </header>

    <section class="pb-6">
      <div v-if="projects.length > 0 || !projectsLoaded || loading" class="mb-4 flex flex-wrap items-center gap-3">
        <div class="relative w-full max-w-[260px]">
          <Search class="pointer-events-none absolute left-2.5 top-2.5 h-4 w-4 text-text-muted" :stroke-width="1.75" />
          <input
            v-model="projectQuery"
            class="k-input pl-8 pr-8"
            placeholder="Search"
            aria-label="Search projects"
            :disabled="loading && !projectsLoaded"
            :aria-busy="loading || !projectsLoaded"
          />
          <button
            v-if="projectQuery"
            type="button"
            class="app-studio-touch-target absolute right-1.5 top-1.5 flex h-6 w-6 items-center justify-center rounded-md text-text-muted hover:bg-surface-hover hover:text-text-primary"
            aria-label="Clear project search"
            title="Clear search"
            @click="clearProjectSearch"
          >
            <X class="h-3.5 w-3.5" :stroke-width="1.75" />
          </button>
        </div>
        <div class="min-w-[92px] rounded-lg border border-border-subtle bg-surface-raised px-3 py-2 text-center text-[12px] font-medium text-text-muted" aria-live="polite">
          <template v-if="projectsLoaded">
            {{ projects.length }} {{ projects.length === 1 ? 'project' : 'projects' }}
          </template>
          <span v-else>Loading…</span>
        </div>
        <LayoutSelector v-model="projectLayout" class="ml-auto" aria-label="Project layout" />
      </div>

      <InlineNotification v-if="projectListStale" tone="warning" message="Could not refresh projects. Showing the last loaded list." action-label="Retry" @action="load()" />
      <ResourceDeleteFailure
        v-if="projectDeletionError"
        class="mb-4 max-w-[720px]"
        :title="projectDeletionError"
        message="Confirm the deletion to try again."
        :return-focus="projectCollectionHeading"
        retry-label="Retry deletion"
        @retry="projectDeletionRetry?.()"
        @dismiss="projectDeletionError = null; projectDeletionRetry = null"
      />
      <div v-if="error && !projectDeletionError" class="mb-4 flex max-w-[720px] flex-wrap items-center gap-3 rounded-lg border border-danger/30 bg-danger-subtle p-3 text-[12px] text-danger" role="alert" aria-live="assertive" aria-atomic="true">
        <template v-if="isMissingCodeConnectionError(error)">
          You need to
          <a :href="CODE_CONNECTIONS_URL" class="app-studio-touch-target font-medium underline underline-offset-2 hover:text-danger/80" @click="followAddonLink(props.ctx, 'code', 'connections', $event)">connect to a Git account</a>
          before you can continue.
        </template>
        <template v-else>{{ error }}</template>
        <button type="button" class="app-studio-touch-target font-medium underline underline-offset-2" :disabled="loading" @click="load()">Retry</button>
      </div>

      <template v-if="projectLayout === 'grid'">
        <div v-if="filteredProjects.length" class="grid grid-cols-[repeat(auto-fill,minmax(min(100%,280px),360px))] justify-start gap-5 pb-8">
          <article
            v-for="project in filteredProjects"
            :key="`${project.name}:${project.uid ?? ''}`"
            class="group relative overflow-hidden rounded-lg border border-border-subtle bg-surface-raised transition hover:border-accent/40 hover:bg-surface-overlay"
            :aria-busy="isProjectDeleting(project) || undefined"
          >
            <component
              :is="isProjectDeleting(project) ? 'div' : 'a'"
              class="app-studio-touch-target block w-full text-left"
              :href="isProjectDeleting(project) ? undefined : projectHref(project.name)"
              @click="followProjectLink($event, project)"
            >
              <div class="relative aspect-[16/9] overflow-hidden border-b border-border-subtle bg-surface">
                <img
                  v-if="projectThumbnailURLs[project.name]"
                  :src="projectThumbnailURLs[project.name]"
                  :alt="`${project.displayName} app preview`"
                  class="absolute inset-0 z-10 h-full w-full object-cover object-top"
                />
                <template v-else>
                  <div class="absolute inset-0 grid grid-cols-4 gap-px bg-border-subtle/70 p-px">
                    <div class="col-span-1 bg-surface-raised" />
                    <div class="col-span-3 bg-surface" />
                    <div class="col-span-4 bg-surface" />
                  </div>
                  <div class="absolute inset-x-3 top-3 flex items-center gap-1.5">
                    <span class="h-1.5 w-1.5 rounded-full bg-danger/70" />
                    <span class="h-1.5 w-1.5 rounded-full bg-warning/70" />
                    <span class="h-1.5 w-1.5 rounded-full bg-success/70" />
                  </div>
                  <div class="absolute left-4 right-4 top-9 grid gap-2">
                    <div class="h-3 w-2/3 rounded bg-text-muted/15" />
                    <div class="grid grid-cols-3 gap-2">
                      <div class="h-10 rounded border border-border-subtle bg-surface-overlay/70" />
                      <div class="h-10 rounded border border-border-subtle bg-surface-overlay/70" />
                      <div class="h-10 rounded border border-border-subtle bg-surface-overlay/70" />
                    </div>
                    <div class="grid gap-1.5">
                      <div class="h-2 rounded bg-text-muted/15" />
                      <div class="h-2 w-4/5 rounded bg-text-muted/10" />
                      <div class="h-2 w-3/5 rounded bg-text-muted/10" />
                    </div>
                  </div>
                  <div class="absolute bottom-3 left-3 flex h-8 w-8 items-center justify-center rounded-md border border-border-subtle bg-surface-raised shadow-sm">
                    <MessageSquare class="h-4 w-4 text-accent" :stroke-width="1.75" />
                  </div>
                </template>
              </div>
              <div class="p-3">
                <div class="truncate text-[14px] font-semibold text-text-primary">{{ project.displayName }}</div>
                <div class="mt-1 line-clamp-2 min-h-[34px] text-[12px] leading-[17px] text-text-muted">
                  {{ project.description || project.name }}
                </div>
                <div class="mt-3 flex flex-wrap items-center justify-between gap-2">
                  <StatusBadge :status="isProjectDeleting(project) ? 'Deleting…' : project.phase || 'Pending'" :tone="isProjectDeleting(project) ? 'warning' : null" />
                  <span class="text-[12px] text-text-muted">{{ projectTimestamp(project) }}</span>
                </div>
              </div>
            </component>
            <button
              class="app-studio-touch-target app-studio-touch-visible absolute right-2 top-2 z-20 flex h-8 w-8 items-center justify-center rounded-md border border-border-subtle bg-surface-raised/90 text-text-muted opacity-0 transition hover:bg-danger-subtle hover:text-danger focus:opacity-100 group-hover:opacity-100 group-focus-within:opacity-100 disabled:cursor-not-allowed disabled:opacity-50"
              type="button"
              title="Delete project"
              :aria-label="`Delete project ${project.displayName}`"
              :disabled="!!deletingProjectName || isProjectDeleting(project)"
              @click.stop="requestDeleteProject(project)"
            >
              <Trash2 class="h-4 w-4" :stroke-width="1.75" />
            </button>
            <div
              v-if="isProjectDeleting(project)"
              class="absolute inset-0 z-30 grid place-content-center gap-1 bg-surface/90 p-4 text-center"
              role="status"
              aria-live="polite"
              aria-atomic="true"
            >
              <Loader2 class="mx-auto h-5 w-5 animate-spin text-warning" :stroke-width="1.75" aria-hidden="true" />
              <span class="text-[13px] font-semibold text-text-primary">Deleting…</span>
              <span class="text-[11px] text-text-muted">Cleanup continues in the background.</span>
            </div>
          </article>
        </div>

        <LoadingSkeleton v-else-if="!projectsLoaded && !error" label="Loading projects…" />
        <div v-else-if="error" class="flex min-h-[260px] max-w-[520px] items-center justify-center rounded-lg border border-dashed border-border-subtle bg-surface-raised/50 p-8 text-center text-[13px] text-text-muted" role="status">
          Projects are unavailable. Use Retry above to load them again.
        </div>
        <div v-else-if="projects.length === 0" class="flex min-h-[260px] max-w-[520px] flex-col items-center justify-center gap-3 rounded-lg border border-dashed border-border-subtle bg-surface-raised/50 p-8 text-center text-[13px] text-text-muted">
          <span>No projects yet. Describe an app to start your first one.</span>
          <button type="button" class="k-btn k-btn--primary" @click="emit('create')"><Plus class="h-4 w-4" :stroke-width="1.75" />New project</button>
        </div>
        <div v-else class="flex min-h-[260px] max-w-[520px] items-center justify-center rounded-lg border border-dashed border-border-subtle bg-surface-raised/50 p-8 text-center text-[13px] text-text-muted">
          No projects match this search.
        </div>
      </template>

      <ResourceTable
        v-else
        :columns="projectTableColumns"
        :rows="projectTableRows"
        aria-label="Projects"
        row-key="rowKey"
        :loaded="projectsLoaded"
        :loading="loading"
        :row-interactive="(row: Record<string, unknown>) => !row.deleting"
        :row-aria-label="(row: Record<string, unknown>) => `Open project ${String(row.displayName || row.name)}`"
        :inline-empty="!!error || !!projectQuery.trim()"
        :empty-text="error ? 'Projects are unavailable.' : projectQuery.trim() ? 'No projects match this search.' : 'No projects yet.'"
        @row-click="enterProjectTableRow"
      >
        <template #name="{ row }">
          <component
            :is="row.deleting ? 'span' : 'a'"
            class="focus-visible:underline"
            :class="{ 'k-table-resource-link': !row.deleting }"
            :href="row.deleting ? undefined : projectHref(String(row.name))"
            @click.stop="followProjectLink($event, projectFromTableRow(row))"
          >
            <span class="font-semibold">{{ String(row.displayName || row.name) }}</span>
          </component>
          <span class="mt-1 line-clamp-2 whitespace-normal wrap-anywhere text-xs text-text-muted">{{ String(row.description || row.name) }}</span>
        </template>
        <template #phase="{ value }"><StatusBadge :status="String(value)" :tone="String(value) === 'Deleting…' ? 'warning' : null" /></template>
        <template #updated="{ value }"><span class="whitespace-nowrap text-text-muted">{{ String(value) }}</span></template>
        <template #actions="{ row }">
          <ResourceTableDeleteButton
            :label="`Delete project ${String(row.displayName || row.name)}`"
            :busy-label="`Deleting project ${String(row.displayName || row.name)}…`"
            :busy="deletingProjectName === String(row.name) && deletingProjectUID === String(row.uid || '')"
            :disabled="!!deletingProjectName || Boolean(row.deleting)"
            @click="requestDeleteProjectTableRow(row)"
          />
        </template>
      </ResourceTable>
    </section>
  </div>
</template>
