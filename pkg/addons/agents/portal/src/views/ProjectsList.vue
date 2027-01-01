<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch, type Component } from 'vue'
import { AppWindow, ArrowRight, ClipboardList, LayoutGrid, Loader2, Plus, Search, Trash2, TrendingUp, Upload, X } from 'lucide-vue-next'
import LocalProjectModal from '@portal/agentkit/LocalProjectModal.vue'
import type { EdgeWorkspaceClient } from '@portal/agentkit/edgeWorkspace'
import FirstRunGuide from '@portal/portalkit/FirstRunGuide.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LayoutSelector from '@portal/portalkit/LayoutSelector.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@portal/portalkit/ResourceTableDeleteButton.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { readLayoutPreference, writeLayoutPreference, type LayoutMode } from '@portal/portalkit/layoutPreference'
import { trackAddon } from '@portal/portalkit/telemetry'
import { toast } from '@portal/portalkit/toast'
import { codePageHref, followAddonLink, type ApiClient } from '../api'
import {
  createProject,
  createProjectStream,
  deleteProject,
  discoverMonorepo,
  getProjectThumbnail,
  getProjectView,
  listCodeConnections,
  listDevelopmentTemplates,
  listImportRepositories,
  registerExistingRepository,
  setProjectTemplate,
  uploadProjectFiles,
  type DevelopmentTemplate,
  type ProjectDevelopmentAddon,
  type ProjectSummary,
} from '../projectsApi'
import {
  classifyProjectThumbnail,
  tintTokenStyles,
  type ProjectThumbnailDescriptor,
  type ProjectThumbnailTint,
} from '../projectThumbnailArchetype'
import ProjectCardThumbnail from '../components/ProjectCardThumbnail.vue'
import { offerNewProjectDraftHandoff, offerPendingProjectHandoff } from '../projectAffinity'
import { pathFor, type Route } from '../routes'
import type { AppStore } from '../store'
import { useAuthorityGuard, useStoreRevision } from '../vue/runtime'
import ProjectAddonDialog from './projects/ProjectAddonDialog.vue'
import { addonPreviewStatus } from './projects/addonPreview'

const props = defineProps<{ store: AppStore; api: ApiClient }>()
const emit = defineEmits<{ navigate: [route: Route] }>()
const { captureAuthority, authorityIsCurrent } = useAuthorityGuard(() => props.store, () => props.api)

const PROJECTS_LAYOUT_PREFERENCE_KEY = 'railgrid:portal:agents:projects-layout'
const THUMBNAIL_CONCURRENCY = 4
const THUMBNAIL_REFRESH_INITIAL_DELAY_MS = 3_000
const THUMBNAIL_REFRESH_MAX_DELAY_MS = 30_000
const THUMBNAIL_REFRESH_MAX_WINDOW_MS = 5 * 60_000

const revision = useStoreRevision(() => props.store)
const projectsSlice = computed(() => { revision.value; return props.store.projects })
const projects = computed(() => projectsSlice.value.data)
const projectsAvailable = computed(() => { revision.value; return props.store.projectsAvailable })
const isFirstRun = computed(() =>
  projectsAvailable.value && projectsSlice.value.hasSnapshot && projects.value.length === 0,
)

interface ProjectStarter {
  id: string
  title: string
  description: string
  badge: string
  tint: 'violet' | 'sky' | 'emerald'
  motif: 'columns' | 'chart' | 'table'
  icon: Component
  prompt: string
}

const PROJECT_STARTERS: readonly ProjectStarter[] = [
  {
    id: 'team-tracker',
    title: 'Team tracker',
    description: 'Track tasks, owners, and status with filters and quick inline updates.',
    badge: 'Kanban + Filters',
    tint: 'violet',
    motif: 'columns',
    icon: LayoutGrid,
    prompt: 'Create a new project for a team task tracker with status columns (Backlog, In Progress, Review, Done), owner assignment, priority tags, search, and quick inline status updates.',
  },
  {
    id: 'metrics-dashboard',
    title: 'Metrics dashboard',
    description: 'Visualize KPIs, weekly trends, and interactive filters in one view.',
    badge: 'Charts + KPIs',
    tint: 'sky',
    motif: 'chart',
    icon: TrendingUp,
    prompt: 'Create a new project for an operations metrics dashboard with summary KPI cards, a weekly trend chart, date-range and team filters, and a sortable breakdown table.',
  },
  {
    id: 'intake-queue',
    title: 'Intake form & queue',
    description: 'Collect structured requests and triage them in a live table.',
    badge: 'Form + Triage',
    tint: 'emerald',
    motif: 'table',
    icon: ClipboardList,
    prompt: 'Create a new project for a request intake portal with a structured submission form, validation, automatic status tagging, and a triage queue where reviewers can approve or comment.',
  },
]

const projectQuery = ref('')
const projectLayout = ref<LayoutMode>(readLayoutPreference(PROJECTS_LAYOUT_PREFERENCE_KEY))
watch(projectLayout, mode => writeLayoutPreference(PROJECTS_LAYOUT_PREFERENCE_KEY, mode))

const deletingName = ref('')
const deletingUID = ref('')
const thumbnailURLs = ref<Record<string, string>>({})
const thumbnailRevisions = new Map<string, string>()
const refreshingThumbnails = ref<Record<string, boolean>>({})
const templatesByName = ref<Record<string, DevelopmentTemplate>>({})
const templatesLoadedCluster = ref('')
const templatesUnknownChecked = new Set<string>()
const nonAddonKeys = new Set<string>()
const developmentAddons = ref<Record<string, ProjectDevelopmentAddon>>({})
const addonDialogProject = ref<ProjectSummary | null>(null)
const openingProjectKey = ref('')
const importModalOpen = ref(false)

let hydrateGeneration = 0
let hydrateController: AbortController | null = null
let thumbnailTimer: number | undefined
let thumbnailDelay = THUMBNAIL_REFRESH_INITIAL_DELAY_MS
let thumbnailWindowStart = 0
let openingSerial = 0
let unmounted = false

function thumbKey(project: Pick<ProjectSummary, 'name' | 'uid'>): string {
  return `${project.name}:${project.uid ?? ''}`
}

function nonAddonKey(project: Pick<ProjectSummary, 'name' | 'uid' | 'template'>): string {
  const template = project.template?.trim() || ''
  return template ? `${thumbKey(project)}:${template}` : ''
}

function deleteThumbnail(key: string): void {
  const existing = thumbnailURLs.value[key]
  if (existing) {
    URL.revokeObjectURL(existing)
    const next = { ...thumbnailURLs.value }
    delete next[key]
    thumbnailURLs.value = next
  }
  thumbnailRevisions.delete(key)
  setThumbnailRefreshing(key, false)
}

function setThumbnailRefreshing(key: string, active: boolean): void {
  if (active) {
    if (!refreshingThumbnails.value[key]) {
      refreshingThumbnails.value = { ...refreshingThumbnails.value, [key]: true }
    }
    return
  }
  if (refreshingThumbnails.value[key]) {
    const next = { ...refreshingThumbnails.value }
    delete next[key]
    refreshingThumbnails.value = next
  }
}

function onThumbnailError(project: Pick<ProjectSummary, 'name' | 'uid'>): void {
  deleteThumbnail(thumbKey(project))
}

function templateFor(project: Pick<ProjectSummary, 'template'>): DevelopmentTemplate | null {
  return project.template ? (templatesByName.value[project.template] ?? null) : null
}

function descriptorFor(project: Pick<ProjectSummary, 'name' | 'uid' | 'template'>): ProjectThumbnailDescriptor {
  return classifyProjectThumbnail(project, templateFor(project), {
    isAddon: Boolean(developmentAddons.value[thumbKey(project)]),
  })
}

const filteredProjects = computed(() => {
  const q = projectQuery.value.trim().toLowerCase()
  if (!q) return projects.value
  return projects.value.filter((project) => {
    const badge = descriptorFor(project).badgeLabel ?? ''
    return `${project.displayName} ${project.description ?? ''} ${project.name} ${project.phase ?? ''} ${badge}`.toLowerCase().includes(q)
  })
})

const filteredProjectEntries = computed<Array<{ project: ProjectSummary; descriptor: ProjectThumbnailDescriptor }>>(() =>
  filteredProjects.value.map(project => ({ project, descriptor: descriptorFor(project) })),
)

const projectTableColumns = [
  { key: 'name', label: 'Project', primary: true, fullValue: (row: Record<string, unknown>) => String(row.displayName || row.name) },
  { key: 'phase', label: 'Phase' },
  { key: 'updated', label: 'Updated' },
  { key: 'actions', label: 'Actions', ariaLabel: 'Actions' },
]

function isProjectDeleting(project: ProjectSummary): boolean {
  const localMatches = deletingName.value === project.name
    && (!deletingUID.value || !project.uid || deletingUID.value === project.uid)
  return Boolean(project.deleting || localMatches)
}

function formatRelativeTime(iso?: string): string {
  if (!iso) return ''
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return ''
  const elapsedSeconds = Math.round((date.getTime() - Date.now()) / 1000)
  if (Math.abs(elapsedSeconds) < 45) return 'just now'
  const units: Array<[Intl.RelativeTimeFormatUnit, number]> = [
    ['year', 60 * 60 * 24 * 365],
    ['month', 60 * 60 * 24 * 30],
    ['week', 60 * 60 * 24 * 7],
    ['day', 60 * 60 * 24],
    ['hour', 60 * 60],
    ['minute', 60],
    ['second', 1],
  ]
  const formatter = new Intl.RelativeTimeFormat(undefined, { numeric: 'auto' })
  for (const [unit, secondsInUnit] of units) {
    if (Math.abs(elapsedSeconds) >= secondsInUnit || unit === 'second') {
      return formatter.format(Math.round(elapsedSeconds / secondsInUnit), unit)
    }
  }
  return ''
}

function projectTimestamp(project: ProjectSummary): string {
  return formatRelativeTime(project.updatedAt || project.createdAt)
}

// cardStatus is what a project's badge says. An add-on project's own phase
// is Ready as soon as its sandbox is, which says nothing about whether its
// add-on is served: its development add-on's status does.
function cardStatus(project: ProjectSummary): { label: string; tone: 'success' | 'warning' | 'danger' | 'muted' | null } {
  if (isProjectDeleting(project)) return { label: 'Deleting…', tone: 'warning' }
  const addon = developmentAddons.value[thumbKey(project)]
  if (addon) {
    const status = addonPreviewStatus(addon)
    return { label: status.label, tone: status.tone }
  }
  return { label: project.phase || 'Pending', tone: null }
}

const projectTableRows = computed<Array<Record<string, unknown>>>(() => filteredProjectEntries.value.map(({ project, descriptor }) => ({
  name: project.name,
  uid: project.uid ?? '',
  rowKey: `${project.name}:${project.uid ?? ''}`,
  displayName: project.displayName,
  description: project.description || project.name,
  badgeLabel: descriptor.badgeLabel,
  badgeTint: descriptor.tint,
  phase: cardStatus(project).label,
  phaseTone: cardStatus(project).tone,
  updated: projectTimestamp(project),
  deleting: isProjectDeleting(project),
  actions: '',
  _project: project,
})))

function projectFromTableRow(row: Record<string, unknown>): ProjectSummary | null {
  const project = row._project
  return project && typeof project === 'object' ? project as ProjectSummary : null
}

function projectHref(name: string): string {
  const base = (props.api.ctx.basePath ?? '').replace(/\/+$/, '')
  const path = pathFor({ kind: 'project', name })
  return base ? `${base}/${path}` : path
}

async function openProject(project: ProjectSummary): Promise<void> {
  if (isProjectDeleting(project)) return
  const key = thumbKey(project)
  const cachedAddon = developmentAddons.value[key]
  if (cachedAddon) {
    openingSerial += 1
    openingProjectKey.value = ''
    addonDialogProject.value = project
    return
  }
  const negKey = nonAddonKey(project)
  if (negKey && nonAddonKeys.has(negKey)) {
    openingSerial += 1
    openingProjectKey.value = ''
    emit('navigate', { kind: 'project', name: project.name })
    return
  }
  if (openingProjectKey.value === key) return
  const serial = ++openingSerial
  openingProjectKey.value = key
  const authority = captureAuthority()
  try {
    const view = await getProjectView(authority.api.ctx, project.name)
    if (serial !== openingSerial || !authorityIsCurrent(authority) || unmounted || isProjectDeleting(project)) return
    if (view.developmentAddon) {
      if (negKey) nonAddonKeys.delete(negKey)
      developmentAddons.value = { ...developmentAddons.value, [key]: view.developmentAddon }
      addonDialogProject.value = project
      return
    }
    const resolvedNegKey = nonAddonKey({ name: project.name, uid: project.uid, template: view.template || project.template })
    if (resolvedNegKey) nonAddonKeys.add(resolvedNegKey)
  } catch {
    // Fall back to the project route if view metadata cannot be read here.
  } finally {
    if (serial === openingSerial && openingProjectKey.value === key) openingProjectKey.value = ''
  }
  if (serial !== openingSerial || !authorityIsCurrent(authority) || unmounted || isProjectDeleting(project)) return
  emit('navigate', { kind: 'project', name: project.name })
}

function closeAddonDialog(): void {
  openingSerial += 1
  openingProjectKey.value = ''
  addonDialogProject.value = null
}

function onAddonDialogUpdated(updated: ProjectDevelopmentAddon): void {
  if (!addonDialogProject.value) return
  const key = thumbKey(addonDialogProject.value)
  developmentAddons.value = { ...developmentAddons.value, [key]: updated }
}

function openAddonProjectInThread(projectName: string): void {
  openingSerial += 1
  openingProjectKey.value = ''
  addonDialogProject.value = null
  offerPendingProjectHandoff(props.api.cluster, projectName)
  emit('navigate', { kind: 'threads' })
}

function followProjectLink(event: MouseEvent, project: ProjectSummary | null): void {
  if (!project || isProjectDeleting(project)) {
    event.preventDefault()
    return
  }
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  void openProject(project)
}

function enterProjectTableRow(row: Record<string, unknown>): void {
  const project = projectFromTableRow(row)
  if (project && !isProjectDeleting(project)) void openProject(project)
}

function startCreateProject(draft?: string): void {
  offerNewProjectDraftHandoff(props.api.cluster, draft)
  emit('navigate', { kind: 'threads' })
}

const connectCodeHref = computed(() => codePageHref(props.api.ctx, 'connections'))
function openConnectCode(event: MouseEvent): void {
  followAddonLink(props.api.ctx, 'code', 'connections', event)
}

const importClient = computed<EdgeWorkspaceClient>(() => ({
  listWorktrees: async () => ({ worktrees: [] }),
  listBranches: async () => ({ folderId: '', branches: [] }),
  browseFolders: async () => ({ roots: [], path: '', entries: [] }),
  updateLocalProjects: async () => {},
  refreshEdges: async () => {},
  createHostedProject: async (input) => {
    const opts = typeof input === 'string' ? { displayName: input } : input
    const body = {
      ...(opts.displayName ? { displayName: opts.displayName } : {}),
      ...(opts.templateName ? { templateName: opts.templateName } : {}),
      ...(opts.existingRepositoryRef ? { existingRepositoryRef: opts.existingRepositoryRef } : {}),
      ...(opts.branch ? { branch: opts.branch } : {}),
      ...(opts.path ? { path: opts.path } : {}),
      ...(opts.includePaths?.length ? { includePaths: opts.includePaths } : {}),
      ...(opts.workflowFile ? { workflowFile: opts.workflowFile } : {}),
      ...(opts.packagePrefix ? { packagePrefix: opts.packagePrefix } : {}),
      ...(opts.publishMode ? { publishMode: opts.publishMode } : {}),
      ...(opts.baseBranch ? { baseBranch: opts.baseBranch } : {}),
      ...(opts.development ? { development: opts.development } : {}),
    }
    const view = opts.onStatus
      ? await createProjectStream(
        props.api.ctx,
        body,
        opts.onStatus,
        opts.signal,
      )
      : await createProject(props.api.ctx, body)
    trackAddon(props.api.ctx, 'project_created', {
      kind: 'hosted',
      source: opts.existingRepositoryRef ? 'import' : (opts.templateName ? 'template' : 'prompt'),
    })
    return { name: view.name, displayName: view.displayName || opts.displayName || view.name }
  },
  listDevelopmentTemplates: () => listDevelopmentTemplates(props.api.ctx),
  setHostedProjectTemplate: (projectName, input) => setProjectTemplate(props.api.ctx, projectName, input),
  listImportRepositories: () => listImportRepositories(props.api.ctx),
  discoverMonorepo: (input) => discoverMonorepo(props.api.ctx, input),
  listCodeConnections: () => listCodeConnections(props.api.ctx),
  registerExistingRepository: (input) => registerExistingRepository(props.api.ctx, input),
  uploadHostedProjectFiles: (projectName, files, opts) =>
    uploadProjectFiles(props.api.ctx, projectName, { files, ...opts }),
  refreshProjects: () => props.store.refresh('projects'),
}))

function openImportModal(): void {
  importModalOpen.value = true
}

function onProjectImported(projectName: string, meta?: { imported?: boolean; batchCount?: number; partialFailure?: boolean }): void {
  if (meta?.partialFailure) return
  importModalOpen.value = false
  offerPendingProjectHandoff(props.api.cluster, projectName, {
    initialTab: meta?.imported ? 'code' : undefined,
  })
  emit('navigate', { kind: 'threads' })
}

function revokeAllThumbnails(): void {
  for (const url of Object.values(thumbnailURLs.value)) URL.revokeObjectURL(url)
  thumbnailURLs.value = {}
  thumbnailRevisions.clear()
  refreshingThumbnails.value = {}
}

function pruneThumbnails(): void {
  const live = new Set(projects.value.map(thumbKey))
  const screenshotLive = new Set(
    projects.value.filter(p => descriptorFor(p).supportsScreenshot).map(thumbKey),
  )
  const next = { ...thumbnailURLs.value }
  let changed = false
  for (const key of Object.keys(next)) {
    if (screenshotLive.has(key)) continue
    URL.revokeObjectURL(next[key])
    delete next[key]
    thumbnailRevisions.delete(key)
    changed = true
  }
  if (changed) thumbnailURLs.value = next

  const nextRefreshing: Record<string, boolean> = {}
  for (const [key, active] of Object.entries(refreshingThumbnails.value)) {
    if (screenshotLive.has(key) && active) nextRefreshing[key] = true
  }
  refreshingThumbnails.value = nextRefreshing

  const nextAddons = { ...developmentAddons.value }
  let addonsChanged = false
  for (const key of Object.keys(nextAddons)) {
    if (live.has(key)) continue
    delete nextAddons[key]
    addonsChanged = true
  }
  if (addonsChanged) developmentAddons.value = nextAddons

  const liveNonAddon = new Set(projects.value.map(nonAddonKey).filter(Boolean))
  for (const key of [...nonAddonKeys]) {
    if (!liveNonAddon.has(key)) nonAddonKeys.delete(key)
  }
}

async function loadTemplates(cluster: string, neededTemplates: string[]): Promise<void> {
  if (!neededTemplates.length || !projectsAvailable.value) return
  const needsRefresh = templatesLoadedCluster.value !== cluster
    || neededTemplates.some(name => !templatesByName.value[name] && !templatesUnknownChecked.has(name))
  if (!needsRefresh) return
  try {
    const list = await listDevelopmentTemplates(props.api.ctx)
    if (props.api.cluster !== cluster || unmounted) return
    const next: Record<string, DevelopmentTemplate> = {}
    for (const tmpl of list) next[tmpl.name] = tmpl
    templatesByName.value = next
    templatesLoadedCluster.value = cluster
    for (const name of neededTemplates) {
      if (next[name]) templatesUnknownChecked.delete(name)
      else templatesUnknownChecked.add(name)
    }
  } catch {
    if (props.api.cluster !== cluster || unmounted) return
    for (const name of neededTemplates) templatesUnknownChecked.add(name)
  }
}

async function hydrateThumbnails(generation: number, cluster: string): Promise<void> {
  const list = [...projects.value]
  if (!list.length || !projectsAvailable.value || projectLayout.value !== 'grid') return
  hydrateController?.abort()
  const controller = new AbortController()
  hydrateController = controller
  const isCurrent = () =>
    generation === hydrateGeneration &&
    !controller.signal.aborted &&
    props.api.cluster === cluster &&
    projectLayout.value === 'grid' &&
    !unmounted
  const neededTemplates = [...new Set(list.map(p => p.template?.trim() ?? '').filter(Boolean))]
  await loadTemplates(cluster, neededTemplates)
  if (!isCurrent()) return
  const retryNames = new Set<string>()
  let nextIndex = 0

  const worker = async () => {
    while (isCurrent()) {
      const idx = nextIndex++
      if (idx >= list.length) return
      const project = list[idx]
      const key = thumbKey(project)
      if (isProjectDeleting(project)) continue
      try {
        const view = await getProjectView(props.api.ctx, project.name)
        if (!isCurrent()) return
        if (project.uid && view.uid && project.uid !== view.uid) {
          retryNames.add(project.name)
          continue
        }
        if (view.developmentAddon) {
          const negKey = nonAddonKey(project)
          if (negKey) nonAddonKeys.delete(negKey)
          developmentAddons.value = { ...developmentAddons.value, [key]: view.developmentAddon }
          deleteThumbnail(key)
          continue
        }
        const resolvedTemplate = view.template || project.template
        const resolvedNegKey = nonAddonKey({ name: project.name, uid: project.uid, template: resolvedTemplate })
        if (resolvedNegKey) nonAddonKeys.add(resolvedNegKey)
        const resolvedDescriptor = classifyProjectThumbnail(
          { template: resolvedTemplate },
          resolvedTemplate ? (templatesByName.value[resolvedTemplate] ?? null) : null,
        )
        if (!resolvedDescriptor.supportsScreenshot) {
          deleteThumbnail(key)
          continue
        }
        const isRefreshing = Boolean(view.thumbnail?.refreshing)
        if (isRefreshing) retryNames.add(project.name)
        const rev = view.thumbnail?.revision ?? ''
        if (!view.thumbnail?.available || !rev) {
          setThumbnailRefreshing(key, isRefreshing)
          const existing = thumbnailURLs.value[key]
          if (existing) {
            URL.revokeObjectURL(existing)
            const next = { ...thumbnailURLs.value }
            delete next[key]
            thumbnailURLs.value = next
          }
          thumbnailRevisions.delete(key)
          continue
        }
        if (thumbnailRevisions.get(key) === rev && thumbnailURLs.value[key]) {
          setThumbnailRefreshing(key, false)
          continue
        }
        setThumbnailRefreshing(key, isRefreshing)
        const blob = await getProjectThumbnail(props.api.ctx, project.name, rev, controller.signal)
        if (!isCurrent()) return
        const previous = thumbnailURLs.value[key]
        const url = URL.createObjectURL(blob)
        thumbnailRevisions.set(key, rev)
        thumbnailURLs.value = { ...thumbnailURLs.value, [key]: url }
        setThumbnailRefreshing(key, false)
        if (previous) URL.revokeObjectURL(previous)
      } catch {
        if (isCurrent()) retryNames.add(project.name)
      }
    }
  }

  const workerCount = Math.min(THUMBNAIL_CONCURRENCY, list.length)
  await Promise.all(Array.from({ length: workerCount }, () => worker()))
  if (hydrateController === controller) hydrateController = null
  if (!isCurrent()) return

  if (retryNames.size === 0) {
    window.clearTimeout(thumbnailTimer)
    thumbnailDelay = THUMBNAIL_REFRESH_INITIAL_DELAY_MS
    thumbnailWindowStart = 0
    refreshingThumbnails.value = {}
    return
  }
  if (!thumbnailWindowStart) thumbnailWindowStart = Date.now()
  if (Date.now() - thumbnailWindowStart > THUMBNAIL_REFRESH_MAX_WINDOW_MS) {
    window.clearTimeout(thumbnailTimer)
    refreshingThumbnails.value = {}
    return
  }
  window.clearTimeout(thumbnailTimer)
  thumbnailTimer = window.setTimeout(() => {
    void hydrateThumbnails(generation, cluster)
  }, thumbnailDelay)
  thumbnailDelay = Math.min(thumbnailDelay * 2, THUMBNAIL_REFRESH_MAX_DELAY_MS)
}

watch(
  () => props.api.cluster,
  () => {
    hydrateGeneration++
    hydrateController?.abort()
    hydrateController = null
    window.clearTimeout(thumbnailTimer)
    thumbnailDelay = THUMBNAIL_REFRESH_INITIAL_DELAY_MS
    thumbnailWindowStart = 0
    revokeAllThumbnails()
    templatesByName.value = {}
    templatesLoadedCluster.value = ''
    templatesUnknownChecked.clear()
    nonAddonKeys.clear()
    developmentAddons.value = {}
    addonDialogProject.value = null
    openingSerial += 1
    openingProjectKey.value = ''
  },
)

watch(
  [
    () => props.api.cluster,
    projectLayout,
    projectsAvailable,
    () => projects.value.map(p => `${p.name}:${p.uid ?? ''}:${p.template ?? ''}:${p.updatedAt ?? ''}:${p.phase ?? ''}:${p.deleting ? '1' : '0'}`).join(','),
  ],
  ([cluster, layout, available]) => {
    hydrateGeneration++
    hydrateController?.abort()
    hydrateController = null
    window.clearTimeout(thumbnailTimer)
    thumbnailDelay = THUMBNAIL_REFRESH_INITIAL_DELAY_MS
    thumbnailWindowStart = 0
    pruneThumbnails()
    if (projects.value.length && available) {
      if (layout === 'grid') {
        void hydrateThumbnails(hydrateGeneration, cluster)
      } else {
        const neededTemplates = [...new Set(projects.value.map(p => p.template?.trim() ?? '').filter(Boolean))]
        void loadTemplates(cluster, neededTemplates)
      }
    }
  },
  { immediate: true },
)

let deleteOperation = 0
watch([() => props.store, () => props.api], () => {
  deleteOperation += 1
  deletingName.value = ''
  deletingUID.value = ''
}, { flush: 'sync' })

async function removeProject(project: ProjectSummary): Promise<void> {
  if (deletingName.value) return
  const authority = captureAuthority()
  const ok = await confirmDialog({
    title: `Delete project “${project.displayName}”?`,
    message: 'This deletes the Project resource and its development deployment.',
    danger: true,
    confirmLabel: 'Delete project',
  })
  if (!ok || !authorityIsCurrent(authority) || deletingName.value) return
  const operation = ++deleteOperation
  deletingName.value = project.name
  deletingUID.value = project.uid ?? ''
  try {
    await deleteProject(authority.api.ctx, project.name, project.uid)
    if (!authorityIsCurrent(authority)) return
    await authority.store.refresh('projects')
    if (!authorityIsCurrent(authority)) return
    pruneThumbnails()
    toast('ok', `Deleted project ${project.displayName || project.name}.`)
  } catch (err) {
    if (authorityIsCurrent(authority)) {
      toast('error', err instanceof Error ? err.message : 'Delete failed.')
    }
  } finally {
    if (operation === deleteOperation) {
      deletingName.value = ''
      deletingUID.value = ''
    }
  }
}

function removeProjectTableRow(row: Record<string, unknown>): void {
  const project = projectFromTableRow(row)
  if (project) void removeProject(project)
}

onBeforeUnmount(() => {
  unmounted = true
  openingSerial += 1
  hydrateController?.abort()
  hydrateController = null
  window.clearTimeout(thumbnailTimer)
  revokeAllThumbnails()
})
</script>

<template>
  <ResourcePage
    title="Projects"
    subtitle="Interactive apps built, previewed, and published from Threads."
    variant="collection"
    :loaded="projectsSlice.hasSnapshot"
    :loading="projectsSlice.loading"
    :error="projectsSlice.error"
    :stale="projectsSlice.hasSnapshot && !!projectsSlice.error"
    retryable
    @retry="store.refresh('projects')"
  >
    <template #actions>
      <button
        v-if="projectsAvailable && (projectsSlice.hasSnapshot || !!projectsSlice.error) && !isFirstRun"
        type="button"
        class="k-btn k-btn--ghost"
        data-import-project-trigger
        @click="openImportModal()"
      >
        <Upload :size="14" :stroke-width="2" aria-hidden="true" />
        Import project
      </button>
      <button
        v-if="projectsAvailable && (projectsSlice.hasSnapshot || !!projectsSlice.error) && !isFirstRun"
        type="button"
        class="k-btn k-btn--primary"
        @click="startCreateProject()"
      >
        <Plus :size="14" :stroke-width="2" aria-hidden="true" />
        New project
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

        <div v-if="projectsAvailable && projects.length > 0" class="agents-layout-toolbar agents-projects-toolbar">
          <label class="agents-layout-search agents-projects-search">
            <Search :size="16" :stroke-width="1.75" aria-hidden="true" />
            <input
              v-model="projectQuery"
              type="text"
              class="k-input"
              placeholder="Search"
              aria-label="Search projects"
              :disabled="projectsSlice.loading && !projectsSlice.loaded"
            />
            <button
              v-if="projectQuery"
              type="button"
              class="agents-projects-search__clear"
              aria-label="Clear project search"
              title="Clear search"
              @click="projectQuery = ''"
            >
              <X :size="14" :stroke-width="1.75" aria-hidden="true" />
            </button>
          </label>
          <span class="agents-layout-count" role="status" aria-live="polite">
            <template v-if="projectsSlice.loaded">
              {{ projects.length }} {{ projects.length === 1 ? 'project' : 'projects' }}
            </template>
            <template v-else>Loading…</template>
          </span>
          <LayoutSelector v-model="projectLayout" class="agents-projects-layout-switch" aria-label="Project layout" grid-label="Cards" />
        </div>

        <template v-if="projectsAvailable">
          <LoadingSkeleton v-if="!projectsSlice.loaded && !projectsSlice.error" label="Loading projects…" />

          <div v-else-if="isFirstRun" class="agents-projects-first-run">
            <FirstRunGuide
              title="Build your first project"
              description="Describe an interactive app in Threads. Railgrid generates the code, runs a live preview in your workspace, and lets you publish it with one click."
              primary-label="Start a project"
              secondary-label="Import existing project"
              :steps="[]"
              @primary="startCreateProject()"
              @secondary="openImportModal()"
            >
              <template #icon><AppWindow :stroke-width="1.75" aria-hidden="true" /></template>
            </FirstRunGuide>

            <section class="agents-project-starters" aria-labelledby="agents-project-starters-heading">
              <div class="agents-project-starters__header">
                <h2 id="agents-project-starters-heading">Start from an idea</h2>
                <p class="agents-project-starters__hint">Opens Threads with an editable draft — nothing sends until you press Enter.</p>
              </div>
              <div class="agents-project-starters__grid">
                <button
                  v-for="starter in PROJECT_STARTERS"
                  :key="starter.id"
                  type="button"
                  class="k-card agents-project-starter-card"
                  :data-starter-id="starter.id"
                  @click="startCreateProject(starter.prompt)"
                >
                  <span class="agents-project-starter-card__top">
                    <span :class="['agents-project-starter-card__glyph', `is-${starter.tint}`]" aria-hidden="true">
                      <component :is="starter.icon" :size="18" :stroke-width="1.8" />
                    </span>
                    <span class="agents-project-starter-card__badge">{{ starter.badge }}</span>
                  </span>

                  <span v-if="starter.motif === 'columns'" class="agents-project-starter-card__motif is-columns" aria-hidden="true">
                    <span class="is-col"><span class="is-bar is-violet" /><span class="is-box" /></span>
                    <span class="is-col"><span class="is-bar is-sky" /><span class="is-box" /></span>
                    <span class="is-col"><span class="is-bar is-emerald" /><span class="is-box" /></span>
                  </span>
                  <span v-else-if="starter.motif === 'chart'" class="agents-project-starter-card__motif is-chart" aria-hidden="true">
                    <span class="is-b1" /><span class="is-b2" /><span class="is-b3" /><span class="is-b4" /><span class="is-b5" />
                  </span>
                  <span v-else class="agents-project-starter-card__motif is-table" aria-hidden="true">
                    <span class="is-row"><span class="is-dot is-active" /><span class="is-line" /></span>
                    <span class="is-row"><span class="is-dot" /><span class="is-line is-short" /></span>
                  </span>

                  <span class="agents-project-starter-card__copy">
                    <span class="agents-project-starter-card__title">{{ starter.title }}</span>
                    <span class="agents-project-starter-card__desc">{{ starter.description }}</span>
                  </span>
                  <span class="agents-project-starter-card__cta">
                    Draft in Threads
                    <ArrowRight :size="14" :stroke-width="1.75" aria-hidden="true" />
                  </span>
                </button>
              </div>
            </section>
          </div>

          <template v-else-if="projectLayout === 'grid'">
            <div v-if="filteredProjectEntries.length" class="agents-projects-grid">
              <article
                v-for="{ project, descriptor } in filteredProjectEntries"
                :key="`${project.name}:${project.uid ?? ''}`"
                class="agents-project-thumb-card"
                :aria-busy="isProjectDeleting(project) || undefined"
              >
                <component
                  :is="isProjectDeleting(project) ? 'div' : 'a'"
                  class="agents-project-thumb-card__link"
                  :href="isProjectDeleting(project) ? undefined : projectHref(project.name)"
                  @click="followProjectLink($event, project)"
                >
                  <ProjectCardThumbnail
                    :project="project"
                    :template="templateFor(project)"
                    :is-addon="Boolean(developmentAddons[thumbKey(project)])"
                    :thumbnail-url="thumbnailURLs[thumbKey(project)]"
                    :refreshing="Boolean(refreshingThumbnails[thumbKey(project)])"
                    @image-error="onThumbnailError(project)"
                  />
                  <div class="agents-project-thumb-card__body">
                    <div class="agents-project-thumb-card__title">
                      <span class="agents-project-thumb-card__title-text">{{ project.displayName }}</span>
                      <span
                        v-if="descriptor.badgeLabel"
                        class="agents-project-addon-tag"
                        :style="tintTokenStyles(descriptor.tint)"
                      >{{ descriptor.badgeLabel }}</span>
                    </div>
                    <div class="agents-project-thumb-card__desc">{{ project.description || project.name }}</div>
                    <div class="agents-project-thumb-card__footer">
                      <StatusBadge
                        :status="cardStatus(project).label"
                        :tone="cardStatus(project).tone"
                      />
                      <span class="agents-project-thumb-card__time">{{ projectTimestamp(project) }}</span>
                    </div>
                  </div>
                </component>

                <button
                  type="button"
                  class="agents-project-thumb-card__delete"
                  title="Delete project"
                  :aria-label="`Delete project ${project.displayName}`"
                  :disabled="!!deletingName || isProjectDeleting(project)"
                  @click.stop.prevent="removeProject(project)"
                >
                  <Trash2 :size="15" :stroke-width="1.75" aria-hidden="true" />
                </button>

                <div
                  v-if="isProjectDeleting(project)"
                  class="agents-project-thumb-card__deleting"
                  role="status"
                  aria-live="polite"
                  aria-atomic="true"
                >
                  <Loader2 class="k-spin" :size="18" :stroke-width="1.75" aria-hidden="true" />
                  <span class="is-label">Deleting…</span>
                  <span class="is-sub">Cleanup continues in the background.</span>
                </div>
              </article>
            </div>

            <div v-else-if="projects.length > 0" class="agents-projects-empty-filter">
              No projects match this search.
            </div>
          </template>

          <ResourceTable
            v-else
            :columns="projectTableColumns"
            :rows="projectTableRows"
            aria-label="Projects"
            row-key="rowKey"
            :loaded="projectsSlice.hasSnapshot"
            :loading="projectsSlice.loading"
            :row-interactive="(row: Record<string, unknown>) => !row.deleting"
            :row-aria-label="(row: Record<string, unknown>) => `Open project ${String(row.displayName || row.name)}`"
            :inline-empty="!!projectsSlice.error || !!projectQuery.trim()"
            :empty-text="projectsSlice.error ? 'Projects are unavailable.' : projectQuery.trim() ? 'No projects match this search.' : 'No projects yet.'"
            @row-click="enterProjectTableRow"
          >
            <template #name="{ row }">
              <div class="agents-project-table-name">
                <component
                  :is="row.deleting ? 'span' : 'a'"
                  class="agents-project-thumb-card__title-text"
                  :class="{ 'k-table-resource-link': !row.deleting }"
                  :href="row.deleting ? undefined : projectHref(String(row.name))"
                  @click.stop="followProjectLink($event, projectFromTableRow(row))"
                >
                  <strong>{{ String(row.displayName || row.name) }}</strong>
                </component>
                <span
                  v-if="row.badgeLabel"
                  class="agents-project-addon-tag"
                  :style="tintTokenStyles(row.badgeTint as ProjectThumbnailTint)"
                >{{ String(row.badgeLabel) }}</span>
              </div>
              <span class="agents-project-table-desc">{{ String(row.description || row.name) }}</span>
            </template>
            <template #phase="{ value, row }">
              <StatusBadge :status="String(value)" :tone="(row.phaseTone as 'success' | 'warning' | 'danger' | 'muted' | null) ?? null" />
            </template>
            <template #updated="{ value }">
              <span class="agents-project-thumb-card__time">{{ String(value) }}</span>
            </template>
            <template #actions="{ row }">
              <ResourceTableDeleteButton
                :label="`Delete project ${String(row.displayName || row.name)}`"
                :busy-label="`Deleting project ${String(row.displayName || row.name)}…`"
                :busy="deletingName === String(row.name) && deletingUID === String(row.uid || '')"
                :disabled="!!deletingName || Boolean(row.deleting)"
                @click="removeProjectTableRow(row)"
              />
            </template>
          </ResourceTable>
        </template>
      </div>

      <ProjectAddonDialog
        :open="!!addonDialogProject"
        :api="api"
        :project-name="addonDialogProject?.name || ''"
        :project-display-name="addonDialogProject?.displayName"
        :template-name="addonDialogProject?.template"
        :initial-addon="addonDialogProject ? developmentAddons[thumbKey(addonDialogProject)] ?? null : null"
        @close="closeAddonDialog"
        @open-thread="openAddonProjectInThread"
        @updated="onAddonDialogUpdated"
      />

      <LocalProjectModal
        :open="importModalOpen"
        :client="importClient"
        agent-name=""
        :catalog="null"
        :can-create-hosted="true"
        initial-cloud-step="chooser"
        :connect-code-href="connectCodeHref"
        @connect-code="openConnectCode"
        @created-hosted="onProjectImported"
        @close="importModalOpen = false"
      />
    </template>
  </ResourcePage>
</template>
