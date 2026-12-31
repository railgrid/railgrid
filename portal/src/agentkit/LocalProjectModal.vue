<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  ChevronLeft,
  ChevronRight,
  Cloud,
  Folder,
  FolderGit2,
  FolderUp,
  GitBranch,
  Loader2,
  Monitor,
  Plus,
  RefreshCw,
  Search,
  Upload,
  X,
} from 'lucide-vue-next'
import FolderPathPickerModal from '../portalkit/FolderPathPickerModal.vue'
import FormSelect from '../portalkit/FormSelect.vue'
import InlineNotification from '../portalkit/InlineNotification.vue'
import ModalDialog from '../portalkit/ModalDialog.vue'
import { dragCarriesFiles } from './attachmentDrag'
import {
  deriveFolderSlug,
  deriveProjectSlug,
  EDGE_CONFLICT_RETRY_MESSAGE,
  formatEdgeMutationError,
  removeLocalProjectFromSpec,
  type CodeConnectionOption,
  type DevelopmentTemplateOption,
  type EdgeFolderCatalog,
  type EdgeFolderSetSpec,
  type EdgeFolderSpec,
  type EdgeWorkspaceClient,
  type EdgeWorkspaceSetting,
  type ImportRepositoryOption,
  type LocalProjectEntry,
  type MonorepoCandidateProject,
  type MonorepoDiscoveryResult,
  type ProjectUploadConflictError,
} from './edgeWorkspace'
import {
  chunkProjectUploadFiles,
  deriveDisplayNameFromSource,
  encodeProjectUploadFile,
  extractDroppedProjectFiles,
  formatOversizedUploadError,
  formatUploadByteSize,
  parseGitHubRepoInput,
  prepareProjectUploadFiles,
  validatePreparedProjectUpload,
  type PreparedProjectUpload,
} from './projectUpload'

interface DraftDirectory {
  id: string
  displayName: string
  path: string
  allowDirect: boolean
  isGitRepo?: boolean
  description?: string
}

type CloudStep = 'main' | 'blank' | 'chooser' | 'git' | 'upload'

type AttachedCloudSource =
  | {
    kind: 'git'
    existingRef?: string
    fullName: string
    owner?: string
    repo?: string
    connectionRef?: string
    displayName: string
    meta: string
    inlineRegister?: boolean
  }
  | {
    kind: 'upload'
    prepared: PreparedProjectUpload
    displayName: string
    title: string
    meta: string
  }

const props = defineProps<{
  open: boolean
  client: EdgeWorkspaceClient
  agentName: string
  catalog?: EdgeFolderCatalog | null
  canCreateHosted?: boolean
  initialCloudStep?: 'main' | 'chooser' | 'blank'
  connectEdgeHref?: string
  connectCodeHref?: string
  hasConnectedEdge?: boolean
  editingProject?: LocalProjectEntry | null
}>()

export interface RemovedLocalProjectEvent {
  kind: 'set' | 'folder'
  id: string
  cascadeRemovedSetIds?: string[]
}

const emit = defineEmits<{
  close: []
  created: [setting: EdgeWorkspaceSetting]
  'created-hosted': [projectName: string, meta?: { imported?: boolean; batchCount?: number; partialFailure?: boolean }]
  removed: [payload: RemovedLocalProjectEvent]
  'connect-edge': [event: MouseEvent]
  'connect-code': [event: MouseEvent]
}>()

const cloudNameInputRef = ref<HTMLInputElement | null>(null)
const gitSearchInputRef = ref<HTMLInputElement | null>(null)
const uploadFilesInputRef = ref<HTMLInputElement | null>(null)
const uploadFolderInputRef = ref<HTMLInputElement | null>(null)

const createMode = ref<'cloud' | 'local'>('cloud')
const cloudStep = ref<CloudStep>('main')
const cloudDisplayName = ref('')
const attachedSource = ref<AttachedCloudSource | null>(null)

const importRepos = ref<ImportRepositoryOption[]>([])
const codeConnections = ref<CodeConnectionOption[]>([])
const devTemplates = ref<DevelopmentTemplateOption[]>([])
const templatesLoading = ref(false)
const templateMode = ref<string>('auto')
const gitLoaded = ref(false)
const gitLoading = ref(false)
const gitError = ref('')
const gitSearch = ref('')
const selectedConnectionRef = ref('')

type GitImportMode = 'discover' | 'manual' | 'scaffold'
const gitImportMode = ref<GitImportMode>('discover')
const gitBranch = ref('')
const gitPath = ref('')
const gitIncludePathsText = ref('')
const gitPublishMode = ref<'direct' | 'pullRequest'>('direct')
const gitBaseBranch = ref('')
const gitWorkflowFile = ref('')
const gitPackagePrefix = ref('')
const discoveryLoading = ref(false)
const discoveryError = ref('')
const discoveryResult = ref<MonorepoDiscoveryResult | null>(null)
const selectedCandidatePaths = ref<string[]>([])
const scaffoldPathEdited = ref(false)
const gitAdvancedOpen = ref(false)
let discoverySerial = 0

const uploadDragActive = ref(false)
const uploadInfoOpen = ref(false)
let uploadDragDepth = 0

const progressHeading = ref('')
const progressSteps = ref<string[]>([])

const projectName = ref('')
const dirs = ref<DraftDirectory[]>([])
const pickerOpen = ref(false)
const saving = ref(false)
const removing = ref(false)
const formError = ref('')
const closingForNavigate = ref(false)
let gitLoadSerial = 0
let templateLoadSerial = 0
let uploadSelectionSerial = 0

const isEditing = computed(() => Boolean(props.editingProject))
const showTargetSwitch = computed(() => !isEditing.value && Boolean(props.canCreateHosted))
const effectiveMode = computed<'cloud' | 'local'>(() => {
  if (isEditing.value) return 'local'
  if (props.canCreateHosted) return createMode.value
  return 'local'
})
const canImportHosted = computed(() =>
  Boolean(props.client.listImportRepositories || props.client.uploadHostedProjectFiles),
)
const isCloudSubView = computed(() =>
  effectiveMode.value === 'cloud' && !saving.value && (cloudStep.value === 'chooser' || cloudStep.value === 'git' || cloudStep.value === 'upload'),
)
const modalTitle = computed(() => {
  if (isEditing.value) return 'Edit Project'
  if (isCloudSubView.value) {
    if (cloudStep.value === 'chooser') return 'Add Source'
    if (cloudStep.value === 'git') return 'Import Git Repository'
    if (cloudStep.value === 'upload') return 'Upload Code'
  }
  return 'Create Project'
})
const cloudSlugPreview = computed(() => {
  const clean = cloudDisplayName.value.trim()
  return clean ? deriveProjectSlug(clean) : ''
})
const showCloudNameInput = computed(() =>
  effectiveMode.value === 'cloud' && (
    !canImportHosted.value
    || cloudStep.value === 'blank'
    || (Boolean(attachedSource.value) && !(attachedSource.value?.kind === 'git' && isMultiCandidateSelection.value))
  ),
)
const discoveredCandidates = computed<MonorepoCandidateProject[]>(() => discoveryResult.value?.candidates ?? [])
const hasMultipleDiscoveredApps = computed(() =>
  discoveredCandidates.value.length > 1
  || discoveredCandidates.value.some(c => c.path && c.path !== '.'),
)
const activeSelectedCandidates = computed<MonorepoCandidateProject[]>(() => {
  if (attachedSource.value?.kind !== 'git' || gitImportMode.value !== 'discover') return []
  const picked = new Set(selectedCandidatePaths.value)
  return discoveredCandidates.value.filter(c => !c.existingProject && picked.has(c.path))
})
const isMultiCandidateSelection = computed(() => activeSelectedCandidates.value.length > 1)
const showMonorepoPanel = computed(() =>
  effectiveMode.value === 'cloud'
  && !isCloudSubView.value
  && !saving.value
  && attachedSource.value?.kind === 'git',
)
const publishModeOptions = [
  { value: 'direct', label: 'Direct push (default)' },
  { value: 'pullRequest', label: 'Pull request' },
]
const canSubmitCloud = computed(() => {
  if (busy.value || discoveryLoading.value) return false
  if (attachedSource.value?.kind === 'git' && gitImportMode.value === 'discover' && discoveredCandidates.value.length > 0 && props.client.discoverMonorepo) {
    if (activeSelectedCandidates.value.length > 1) return true
    if (activeSelectedCandidates.value.length === 1) return Boolean(cloudDisplayName.value.trim())
    return false
  }
  if (attachedSource.value?.kind === 'git' && gitImportMode.value === 'scaffold') {
    if (templatesLoading.value) return false
    return Boolean(cloudDisplayName.value.trim() && gitPath.value.trim() && gitPath.value.trim() !== '.')
  }
  return Boolean(cloudDisplayName.value.trim())
})
function pickScaffoldTemplate(): string {
  return devTemplates.value.find(t => t.name === 'simple-webapp')?.name
    ?? devTemplates.value.find(t => !t.name.startsWith('addon') && t.browserPreview)?.name
    ?? devTemplates.value[0]?.name
    ?? ''
}
const showTemplateSelector = computed(() =>
  effectiveMode.value === 'cloud'
  && !isCloudSubView.value
  && showCloudNameInput.value
  && Boolean(props.client.setHostedProjectTemplate || props.client.listDevelopmentTemplates),
)
const templateOptions = computed(() => {
  const catalogOptions = devTemplates.value.map(t => ({
    value: t.name,
    label: t.displayName ? `${t.displayName} (${t.name})` : t.name,
  }))
  if (attachedSource.value?.kind === 'git' && gitImportMode.value === 'scaffold') {
    if (!catalogOptions.length && templateMode.value && templateMode.value !== 'auto') {
      return [{ value: templateMode.value, label: templateMode.value }]
    }
    return catalogOptions
  }
  if (attachedSource.value) {
    return [
      { value: 'auto', label: 'Auto-detect from code (recommended)' },
      ...catalogOptions,
      { value: '', label: 'Skip for now (no runtime)' },
    ]
  }
  return [
    { value: '', label: 'None (decide later)' },
    ...catalogOptions,
  ]
})
const selectedTemplateHint = computed(() => {
  if (attachedSource.value?.kind === 'git' && gitImportMode.value === 'scaffold') {
    const match = devTemplates.value.find(t => t.name === templateMode.value)
    return match?.description?.trim() || 'Scaffolds a new project using this template into the chosen subpath.'
  }
  if (attachedSource.value) {
    if (templateMode.value === 'auto') {
      return 'Assesses your imported files after import and falls back to simple-webapp if needed.'
    }
    if (!templateMode.value) {
      return 'You can pick a template anytime in Preview, Project Settings, or via an Agent.'
    }
  } else if (!templateMode.value) {
    return 'Pick a runtime now or select one later in Preview or Project Settings.'
  }
  const match = devTemplates.value.find(t => t.name === templateMode.value)
  return match?.description?.trim() || 'Configures the development sandbox with this template.'
})
const cloudSubmitLabel = computed(() => {
  if (saving.value) {
    if (attachedSource.value?.kind === 'git') return 'Importing…'
    if (attachedSource.value?.kind === 'upload') return 'Uploading…'
    return 'Creating…'
  }
  if (attachedSource.value?.kind === 'git') {
    if (gitImportMode.value === 'scaffold') return 'Create in Subpath'
    const count = activeSelectedCandidates.value.length
    if (count > 1) return `Import ${count} Projects`
    return 'Import Project'
  }
  if (attachedSource.value?.kind === 'upload') return 'Create & Upload'
  return 'Create Project'
})
const showStartBlank = computed(() =>
  effectiveMode.value === 'cloud'
  && canImportHosted.value
  && !saving.value
  && cloudStep.value === 'main'
  && !attachedSource.value,
)
const cloudFootHint = computed(() => {
  if (saving.value) return 'Working…'
  if (isCloudSubView.value) {
    return cloudStep.value === 'git'
      ? 'Remote repositories are never deleted'
      : cloudStep.value === 'upload'
        ? 'Skips .git and node_modules'
        : ''
  }
  if (attachedSource.value?.kind === 'git') {
    if (gitImportMode.value === 'scaffold') return 'Scaffolds a new app into the subpath'
    const branchLabel = gitBranch.value.trim() || discoveryResult.value?.branch || 'default branch'
    const count = activeSelectedCandidates.value.length
    if (count > 1) return `Imports ${count} paths from ${branchLabel}`
    if (gitImportMode.value === 'manual' && gitPath.value.trim()) return `Imports ${gitPath.value.trim()} (${branchLabel})`
    return `Imports from ${branchLabel}`
  }
  if (attachedSource.value?.kind === 'upload') return 'Uploads into project workspace'
  if (cloudStep.value === 'blank') return ''
  return ''
})

const activeConnection = computed<CodeConnectionOption | null>(() => {
  if (!codeConnections.value.length) return null
  return codeConnections.value.find(c => c.name === selectedConnectionRef.value) ?? codeConnections.value[0]
})

const connectionSelectOptions = computed(() =>
  codeConnections.value.map(conn => ({
    value: conn.name,
    label: conn.owner ? `${conn.name} (${conn.owner})` : conn.name,
  })),
)

const parsedGitSearch = computed(() => parseGitHubRepoInput(gitSearch.value))

function repoMatchesParsedGit(
  repo: ImportRepositoryOption,
  parsed: { fullName: string; owner?: string; repo?: string } | null | undefined,
  connectionOwner?: string,
): boolean {
  if (!parsed) return false
  const parsedFull = parsed.fullName.trim().toLowerCase().replace(/\/+$/, '')
  const repoName = (repo.name ?? '').trim().toLowerCase().replace(/\/+$/, '')
  const htmlURL = (repo.htmlURL ?? '')
    .trim()
    .toLowerCase()
    .replace(/[?#].*$/, '')
    .replace(/\/+$/, '')
    .replace(/\.git$/i, '')
  if (repoName === parsedFull) return true
  if (htmlURL && htmlURL.endsWith(`/${parsedFull}`)) return true
  if (
    !htmlURL
    && parsed.owner
    && parsed.repo
    && repoName === parsed.repo.trim().toLowerCase()
    && connectionOwner
    && connectionOwner.trim().toLowerCase() === parsed.owner.trim().toLowerCase()
  ) {
    return true
  }
  return false
}

const filteredImportRepos = computed(() => {
  const q = gitSearch.value.trim().toLowerCase()
  if (!q) return importRepos.value
  return importRepos.value.filter(repo => {
    const hay = `${repo.ref} ${repo.name ?? ''} ${repo.connectionRef ?? ''} ${repo.htmlURL ?? ''}`.toLowerCase()
    const connOwner = codeConnections.value.find(c => c.name === repo.connectionRef)?.owner
    return hay.includes(q) || repoMatchesParsedGit(repo, parsedGitSearch.value, connOwner)
  })
})

const inlineGitCandidate = computed(() => {
  if (!activeConnection.value || !props.client.registerExistingRepository) return null
  const parsed = parsedGitSearch.value
  if (!parsed) return null
  const duplicate = importRepos.value.some((repo) => {
    const connOwner = codeConnections.value.find(c => c.name === repo.connectionRef)?.owner
    return repoMatchesParsedGit(repo, parsed, connOwner)
  })
  return duplicate ? null : parsed
})

function repoUsageBadge(repo: ImportRepositoryOption): { label: string; title: string; used: boolean } {
  const count = typeof repo.projectCount === 'number'
    ? repo.projectCount
    : (repo.projects?.length ?? 0)
  if (count <= 0) {
    return { label: 'Available', title: 'No Projects currently reference this repository', used: false }
  }
  const names = (repo.projects ?? []).map(p => (p.path && p.path !== '.' ? `${p.name} (${p.path})` : p.name)).join(', ')
  return {
    label: `${count} ${count === 1 ? 'project' : 'projects'}`,
    title: names ? `Used by: ${names}` : `Shared by ${count} Projects`,
    used: true,
  }
}

const showGitEmptyState = computed(() =>
  gitLoaded.value && !gitLoading.value && !gitError.value && !importRepos.value.length && !codeConnections.value.length,
)

const showNameInput = computed(() => dirs.value.length > 1 || isEditing.value)
const busy = computed(() => saving.value || removing.value)
const emptyCopyLead = computed(() =>
  props.hasConnectedEdge
    ? 'Local projects run through a Harness agent on a connected Edge. '
    : 'Local projects run on folders from your own machine. ',
)
const emptyLinkPrefix = computed(() =>
  props.hasConnectedEdge ? 'Use a Harness agent, or ' : '',
)
const emptyLinkLabel = computed(() =>
  props.hasConnectedEdge ? 'connect a new Edge' : 'Connect an Edge',
)
const emptyLinkSuffix = computed(() =>
  props.hasConnectedEdge ? '.' : ' to get started.',
)
const emptyFallbackText = computed(() =>
  props.hasConnectedEdge
    ? 'Use a Harness agent to get started.'
    : 'Connect an Edge from your workspace to get started.',
)

function normalizePath(raw: string): string {
  const trimmed = raw.trim()
  if (!trimmed) return ''
  if (trimmed === '/') return '/'
  return trimmed.replace(/\/+$/, '')
}

function uniqueClampedId(baseSlug: string, used: ReadonlySet<string>): string {
  const cleanBase = baseSlug || 'project'
  const initial = cleanBase.slice(0, 63)
  if (!used.has(initial)) return initial
  let n = 2
  for (;;) {
    const suffix = `-${n}`
    const candidate = `${cleanBase.slice(0, Math.max(1, 63 - suffix.length))}${suffix}`
    if (!used.has(candidate)) return candidate
    n++
  }
}

function requestClose() {
  if (busy.value) return
  emit('close')
}

function stepBackFromCloudSubView() {
  if (busy.value) return
  formError.value = ''
  uploadDragActive.value = false
  uploadDragDepth = 0
  if (cloudStep.value === 'git' || cloudStep.value === 'upload') {
    cloudStep.value = 'chooser'
  } else {
    cloudStep.value = 'main'
  }
}

function onConnectEdgeClick(event: MouseEvent) {
  if (busy.value) {
    event.preventDefault()
    return
  }
  emit('connect-edge', event)
  if (event.defaultPrevented) {
    closingForNavigate.value = true
    emit('close')
  }
}

function onConnectCodeClick(event: MouseEvent) {
  if (busy.value) {
    event.preventDefault()
    return
  }
  emit('connect-code', event)
  if (event.defaultPrevented) {
    closingForNavigate.value = true
    emit('close')
  }
}

function openAddSource() {
  if (busy.value) return
  formError.value = ''
  cloudStep.value = 'chooser'
}

function startBlankCloud() {
  if (busy.value) return
  uploadSelectionSerial += 1
  resetGitDiscoveryState()
  formError.value = ''
  attachedSource.value = null
  templateMode.value = ''
  cloudStep.value = 'blank'
  void nextTick(() => cloudNameInputRef.value?.focus())
}

async function loadDevTemplates() {
  if (!props.client.listDevelopmentTemplates) return
  const serial = ++templateLoadSerial
  templatesLoading.value = true
  try {
    const list = await props.client.listDevelopmentTemplates()
    if (serial !== templateLoadSerial) return
    devTemplates.value = Array.isArray(list) ? list : []
    if (
      attachedSource.value?.kind === 'git'
      && gitImportMode.value === 'scaffold'
      && (
        !templateMode.value
        || templateMode.value === 'auto'
        || (devTemplates.value.length > 0 && !devTemplates.value.some(t => t.name === templateMode.value))
      )
    ) {
      templateMode.value = pickScaffoldTemplate()
    }
  } catch {
    if (serial === templateLoadSerial) devTemplates.value = []
  } finally {
    if (serial === templateLoadSerial) templatesLoading.value = false
  }
}

function openGitPicker() {
  formError.value = ''
  cloudStep.value = 'git'
  void loadGitImportOptions()
  void nextTick(() => gitSearchInputRef.value?.focus())
}

function openUploadPicker() {
  formError.value = ''
  uploadDragActive.value = false
  uploadDragDepth = 0
  cloudStep.value = 'upload'
}

async function loadGitImportOptions() {
  const serial = ++gitLoadSerial
  gitLoading.value = true
  gitError.value = ''
  try {
    const [reposRes, connsRes] = await Promise.allSettled([
      props.client.listImportRepositories ? props.client.listImportRepositories() : Promise.resolve([]),
      props.client.listCodeConnections ? props.client.listCodeConnections() : Promise.resolve([]),
    ])
    if (serial !== gitLoadSerial) return
    if (reposRes.status === 'fulfilled') importRepos.value = reposRes.value
    else importRepos.value = []
    if (connsRes.status === 'fulfilled') {
      codeConnections.value = connsRes.value
      if (!selectedConnectionRef.value || !connsRes.value.some(c => c.name === selectedConnectionRef.value)) {
        selectedConnectionRef.value = connsRes.value[0]?.name ?? ''
      }
    } else {
      codeConnections.value = []
    }
    if (reposRes.status === 'rejected' && connsRes.status === 'rejected') {
      const err = reposRes.reason ?? connsRes.reason
      gitError.value = err instanceof Error ? err.message : 'Could not load repositories.'
    } else if (reposRes.status === 'rejected' && !codeConnections.value.length) {
      const err = reposRes.reason
      gitError.value = err instanceof Error ? err.message : 'Could not load repositories.'
    }
    gitLoaded.value = true
  } finally {
    if (serial === gitLoadSerial) gitLoading.value = false
  }
}

function parseIncludePathsList(raw: string): string[] {
  return Array.from(new Set(
    raw
      .split(/[\n,]+/)
      .map(item => item.trim())
      .filter(Boolean),
  ))
}

function resetGitDiscoveryState(branch = '', path = '') {
  discoverySerial += 1
  discoveryLoading.value = false
  discoveryError.value = ''
  discoveryResult.value = null
  selectedCandidatePaths.value = []
  gitBranch.value = branch
  gitPath.value = path
  gitIncludePathsText.value = ''
  gitPublishMode.value = 'direct'
  gitBaseBranch.value = ''
  gitWorkflowFile.value = ''
  gitPackagePrefix.value = ''
  scaffoldPathEdited.value = false
  gitImportMode.value = path && path !== '.' ? 'manual' : 'discover'
  gitAdvancedOpen.value = Boolean(path && path !== '.')
}

function applyDiscoveredCandidates(res: MonorepoDiscoveryResult, preferredPath = '') {
  discoveryResult.value = res
  if (!gitBranch.value.trim() && res.branch) {
    gitBranch.value = res.branch
  }
  const available = (res.candidates ?? []).filter(c => !c.existingProject)
  const cleanPreferred = preferredPath.trim().replace(/^\/+|\/+$/g, '')
  if (cleanPreferred) {
    const match = available.find(c => c.path === cleanPreferred)
    if (match) {
      selectedCandidatePaths.value = [match.path]
      gitImportMode.value = 'discover'
      if (match.displayName) cloudDisplayName.value = match.displayName
      if (match.includePaths?.length) gitIncludePathsText.value = match.includePaths.join('\n')
      gitAdvancedOpen.value = true
      return
    }
    gitPath.value = cleanPreferred
    gitImportMode.value = 'manual'
    gitAdvancedOpen.value = true
    return
  }
  if (res.candidates.length === 1 && res.candidates[0].path === '.' && !res.candidates[0].existingProject) {
    selectedCandidatePaths.value = ['.']
    gitImportMode.value = 'discover'
    gitIncludePathsText.value = (res.candidates[0].includePaths ?? []).join('\n')
    gitAdvancedOpen.value = false
    return
  }
  if (res.candidates.length > 0) {
    gitImportMode.value = 'discover'
    gitAdvancedOpen.value = true
    const first = available[0]
    selectedCandidatePaths.value = first ? [first.path] : []
    if (first) {
      cloudDisplayName.value = first.displayName?.trim() || deriveDisplayNameFromSource(first.path) || first.suggestedName
      gitIncludePathsText.value = (first.includePaths ?? []).join('\n')
    } else {
      gitIncludePathsText.value = ''
    }
  } else {
    gitImportMode.value = 'manual'
    gitAdvancedOpen.value = true
  }
}

async function runMonorepoDiscovery(opts?: { ensureRegistered?: boolean; preferredPath?: string }) {
  const source = attachedSource.value
  if (source?.kind !== 'git' || !props.client.discoverMonorepo) return
  const serial = ++discoverySerial
  discoveryLoading.value = true
  discoveryError.value = ''
  discoveryResult.value = null
  selectedCandidatePaths.value = []
  gitIncludePathsText.value = ''
  if (!opts?.preferredPath) {
    gitPath.value = ''
    cloudDisplayName.value = source.displayName
  }
  try {
    let repoRef = source.existingRef || ''
    if (!repoRef && opts?.ensureRegistered && source.inlineRegister && props.client.registerExistingRepository && source.connectionRef && source.owner && source.repo) {
      const connOwner = codeConnections.value.find(c => c.name === source.connectionRef)?.owner
      const registered = await props.client.registerExistingRepository({
        connectionRef: source.connectionRef,
        owner: source.owner,
        repo: source.repo,
        ...(connOwner ? { connectionOwner: connOwner } : {}),
      })
      if (serial !== discoverySerial) return
      repoRef = registered.ref
      attachedSource.value = {
        ...source,
        existingRef: repoRef,
        inlineRegister: false,
        meta: `${source.connectionRef} · ${gitBranch.value.trim() || 'default branch'}`,
      }
    }
    if (!repoRef) return
    const res = await props.client.discoverMonorepo({
      existingRepositoryRef: repoRef,
      ...(gitBranch.value.trim() ? { branch: gitBranch.value.trim() } : {}),
    })
    if (serial !== discoverySerial) return
    applyDiscoveredCandidates(res, opts?.preferredPath ?? '')
  } catch (err) {
    if (serial !== discoverySerial) return
    discoveryResult.value = null
    selectedCandidatePaths.value = []
    discoveryError.value = err instanceof Error ? err.message : 'Could not inspect repository layout.'
    gitImportMode.value = 'manual'
    gitAdvancedOpen.value = true
  } finally {
    if (serial === discoverySerial) discoveryLoading.value = false
  }
}

function toggleCandidatePath(candidate: MonorepoCandidateProject) {
  if (candidate.existingProject || busy.value) return
  const current = new Set(selectedCandidatePaths.value)
  if (current.has(candidate.path)) current.delete(candidate.path)
  else current.add(candidate.path)
  selectedCandidatePaths.value = Array.from(current)
  if (selectedCandidatePaths.value.length === 1) {
    const only = discoveredCandidates.value.find(c => c.path === selectedCandidatePaths.value[0])
    if (only) {
      cloudDisplayName.value = only.displayName || deriveDisplayNameFromSource(only.path) || only.suggestedName
      gitIncludePathsText.value = (only.includePaths ?? []).join('\n')
    }
  }
}

function setGitImportMode(mode: GitImportMode) {
  gitImportMode.value = mode
  formError.value = ''
  if (mode === 'scaffold') {
    gitAdvancedOpen.value = true
    if (
      !templateMode.value
      || templateMode.value === 'auto'
      || (devTemplates.value.length > 0 && !devTemplates.value.some(t => t.name === templateMode.value))
    ) {
      templateMode.value = pickScaffoldTemplate()
    }
    if (!scaffoldPathEdited.value && cloudDisplayName.value.trim() && (!gitPath.value.trim() || gitPath.value.trim() === '.')) {
      gitPath.value = `apps/${deriveProjectSlug(cloudDisplayName.value) || 'app'}`
    }
  } else if (mode === 'manual') {
    gitAdvancedOpen.value = true
  }
}

function onLocationTabKeydown(event: KeyboardEvent) {
  if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight' && event.key !== 'Home' && event.key !== 'End') return
  event.preventDefault()
  const next: 'cloud' | 'local' = event.key === 'Home'
    ? 'cloud'
    : event.key === 'End'
      ? 'local'
      : (createMode.value === 'cloud' ? 'local' : 'cloud')
  createMode.value = next
  formError.value = ''
  if (next === 'cloud') {
    cloudStep.value = canImportHosted.value && !attachedSource.value ? (props.initialCloudStep ?? 'main') : cloudStep.value
    if (!attachedSource.value && cloudStep.value === 'blank' && templateMode.value === 'auto') templateMode.value = ''
  }
  const target = event.currentTarget as HTMLElement | null
  const sel = next === 'cloud' ? '[data-create-target-cloud]' : '[data-create-target-local]'
  target?.querySelector<HTMLButtonElement>(sel)?.focus()
}

function onMonorepoTabKeydown(event: KeyboardEvent) {
  if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight' && event.key !== 'Home' && event.key !== 'End') return
  const modes: GitImportMode[] = discoveredCandidates.value.length
    ? ['discover', 'manual', 'scaffold']
    : ['manual', 'scaffold']
  const idx = Math.max(0, modes.indexOf(gitImportMode.value))
  event.preventDefault()
  let nextIdx = idx
  if (event.key === 'Home') nextIdx = 0
  else if (event.key === 'End') nextIdx = modes.length - 1
  else if (event.key === 'ArrowRight') nextIdx = (idx + 1) % modes.length
  else if (event.key === 'ArrowLeft') nextIdx = (idx - 1 + modes.length) % modes.length
  const next = modes[nextIdx]
  setGitImportMode(next)
  const target = event.currentTarget as HTMLElement | null
  target?.querySelector<HTMLButtonElement>(`[data-monorepo-mode-${next}]`)?.focus()
}

function selectWorkspaceRepo(repo: ImportRepositoryOption, parsedHint?: { branch?: string; path?: string }) {
  const fullName = repo.name?.trim() || repo.ref
  const branch = parsedHint?.branch || repo.defaultBranch || ''
  const subPath = parsedHint?.path || ''
  const displayName = deriveDisplayNameFromSource(subPath || fullName) || repo.ref
  resetGitDiscoveryState(branch, subPath)
  const metaParts = [repo.connectionRef || 'workspace repository']
  metaParts.push(branch || 'default branch')
  if (subPath) metaParts.push(subPath)
  attachedSource.value = {
    kind: 'git',
    existingRef: repo.ref,
    fullName,
    connectionRef: repo.connectionRef,
    displayName,
    meta: metaParts.join(' · '),
  }
  cloudDisplayName.value = displayName
  if (!templateMode.value) templateMode.value = 'auto'
  formError.value = ''
  cloudStep.value = 'main'
  if (props.client.discoverMonorepo) {
    void runMonorepoDiscovery({ preferredPath: subPath })
  }
  void nextTick(() => cloudNameInputRef.value?.focus())
}

function selectInlineGitRepo() {
  const candidate = inlineGitCandidate.value
  const conn = activeConnection.value
  if (!candidate || !conn) return
  const branch = candidate.branch || ''
  const subPath = candidate.path || ''
  const displayName = deriveDisplayNameFromSource(subPath || candidate.repo) || candidate.repo
  resetGitDiscoveryState(branch, subPath)
  const metaParts = [`will register via ${conn.name}`, branch || 'default branch']
  if (subPath) metaParts.push(subPath)
  attachedSource.value = {
    kind: 'git',
    fullName: candidate.fullName,
    owner: candidate.owner,
    repo: candidate.repo,
    connectionRef: conn.name,
    displayName,
    meta: metaParts.join(' · '),
    inlineRegister: true,
  }
  cloudDisplayName.value = displayName
  if (!templateMode.value) templateMode.value = 'auto'
  formError.value = ''
  cloudStep.value = 'main'
  void nextTick(() => cloudNameInputRef.value?.focus())
}

async function acceptUploadSelection(candidates: ReadonlyArray<{ file: File; relativePath?: string }>, isFolder: boolean) {
  const serial = ++uploadSelectionSerial
  const prepared = await validatePreparedProjectUpload(
    prepareProjectUploadFiles(candidates, { stripSingleRootDir: isFolder }),
  )
  if (serial !== uploadSelectionSerial) return
  if (prepared.oversized.length > 0) {
    formError.value = formatOversizedUploadError(prepared.oversized)
    return
  }
  if (prepared.files.length === 0) {
    formError.value = prepared.skippedIgnored > 0
      ? 'No source files remained after skipping ignored folders (.git, node_modules, dist).'
      : 'Select at least one file to upload.'
    return
  }
  const sourceLabel = prepared.rootFolderName
    ? `${prepared.rootFolderName}/`
    : prepared.files.length === 1
      ? prepared.files[0].path
      : `${prepared.files.length} files`
  const displayName = prepared.rootFolderName
    ? deriveDisplayNameFromSource(prepared.rootFolderName)
    : prepared.files.length === 1
      ? deriveDisplayNameFromSource(prepared.files[0].path.replace(/\.[^.]+$/, ''))
      : ''
  const metaParts = [
    `${prepared.files.length} ${prepared.files.length === 1 ? 'file' : 'files'}`,
    formatUploadByteSize(prepared.totalBytes),
  ]
  if (prepared.skippedIgnored > 0) {
    metaParts.push(`skipped ${prepared.skippedIgnored}`)
  }
  if (prepared.batchCount > 1) {
    metaParts.push(`${prepared.batchCount} batches`)
  }
  resetGitDiscoveryState()
  attachedSource.value = {
    kind: 'upload',
    prepared,
    displayName,
    title: sourceLabel,
    meta: metaParts.join(' · '),
  }
  if (!cloudDisplayName.value.trim() && displayName) {
    cloudDisplayName.value = displayName
  }
  if (!templateMode.value) templateMode.value = 'auto'
  formError.value = ''
  uploadDragActive.value = false
  uploadDragDepth = 0
  cloudStep.value = 'main'
  void nextTick(() => cloudNameInputRef.value?.focus())
}

function triggerUploadFiles() {
  if (busy.value) return
  uploadFilesInputRef.value?.click()
}

function triggerUploadFolder() {
  if (busy.value) return
  uploadFolderInputRef.value?.click()
}

function onUploadInputChange(event: Event, isFolder: boolean) {
  const input = event.target as HTMLInputElement | null
  const fileList = input?.files
  if (!fileList || !fileList.length) return
  const candidates = Array.from(fileList).map(file => ({
    file,
    relativePath: (file as File & { webkitRelativePath?: string }).webkitRelativePath || file.name,
  }))
  void acceptUploadSelection(candidates, isFolder)
  if (input) input.value = ''
}

function onUploadDragEnter(event: DragEvent) {
  if (!dragCarriesFiles(event)) return
  event.preventDefault()
  uploadDragDepth += 1
  uploadDragActive.value = true
}

function onUploadDragOver(event: DragEvent) {
  if (!dragCarriesFiles(event)) return
  event.preventDefault()
  if (event.dataTransfer) event.dataTransfer.dropEffect = 'copy'
}

function onUploadDragLeave() {
  uploadDragDepth = Math.max(0, uploadDragDepth - 1)
  if (uploadDragDepth === 0) uploadDragActive.value = false
}

async function onUploadDrop(event: DragEvent) {
  if (!dragCarriesFiles(event)) return
  event.preventDefault()
  uploadDragDepth = 0
  uploadDragActive.value = false
  const { files, hasDirectories } = await extractDroppedProjectFiles(event.dataTransfer)
  await acceptUploadSelection(files, hasDirectories)
}

function removeAttachedSource() {
  if (busy.value) return
  uploadSelectionSerial += 1
  resetGitDiscoveryState()
  attachedSource.value = null
  templateMode.value = 'auto'
  formError.value = ''
  cloudStep.value = 'main'
}

function openPicker() {
  formError.value = ''
  pickerOpen.value = true
}

function addDirectory(rawPath: string, isGitRepo?: boolean): boolean {
  const cat = props.catalog
  if (!cat) return false
  const path = normalizePath(rawPath)
  if (!path.startsWith('/')) {
    formError.value = 'Directory path must be an absolute path on the edge host.'
    return false
  }
  if (dirs.value.some(d => normalizePath(d.path) === path)) {
    formError.value = ''
    pickerOpen.value = false
    return true
  }
  const existingSpec = cat.allSpecFolders.find(f => normalizePath(f.path) === path)
  const baseSlug = deriveFolderSlug(path) || 'project'
  let id = existingSpec?.id ?? baseSlug
  if (!existingSpec) {
    const used = new Set([
      ...cat.allSpecFolders.map(f => f.id),
      ...cat.allSpecFolderSets.map(s => s.id),
      ...dirs.value.map(d => d.id),
    ])
    id = uniqueClampedId(baseSlug, used)
  }
  const nonGit = isGitRepo === false
  dirs.value = [
    ...dirs.value,
    {
      id,
      displayName: existingSpec?.displayName || deriveFolderSlug(path) || id,
      path,
      allowDirect: existingSpec ? Boolean(existingSpec.allowDirect) : nonGit,
      isGitRepo,
      ...(existingSpec?.description ? { description: existingSpec.description } : {}),
    },
  ]
  if (dirs.value.length > 1 && !projectName.value.trim()) {
    projectName.value = dirs.value.map(d => d.displayName || d.id).join(' + ')
  }
  formError.value = ''
  pickerOpen.value = false
  return true
}

function onPickFolder(path: string, isGitRepo?: boolean) {
  addDirectory(path, isGitRepo)
}

function removeDir(path: string) {
  dirs.value = dirs.value.filter(d => d.path !== path)
}

async function saveHosted() {
  if (busy.value) return
  const source = attachedSource.value
  const cleanName = cloudDisplayName.value.trim()
  const isBatchGit = source?.kind === 'git'
    && gitImportMode.value === 'discover'
    && activeSelectedCandidates.value.length > 1
  if (!canSubmitCloud.value) {
    if (discoveryLoading.value) return
    if (source?.kind === 'git' && gitImportMode.value === 'discover' && discoveredCandidates.value.length > 0 && props.client.discoverMonorepo && activeSelectedCandidates.value.length === 0) {
      formError.value = 'Select at least one project to import.'
      return
    }
    if (source?.kind === 'git' && gitImportMode.value === 'scaffold') {
      const cleanSubpath = gitPath.value.trim()
      if (!cleanSubpath || cleanSubpath === '.') {
        formError.value = 'Enter a subpath (for example apps/my-app) for the new project.'
        return
      }
    }
    if (!isBatchGit && !cleanName) {
      formError.value = 'Enter a project name.'
    }
    return
  }
  if (!isBatchGit && !cleanName) {
    formError.value = 'Enter a project name.'
    return
  }
  if (source?.kind === 'git' && gitImportMode.value === 'scaffold') {
    const cleanSubpath = gitPath.value.trim()
    if (!cleanSubpath || cleanSubpath === '.') {
      formError.value = 'Enter a subpath (for example apps/my-app) for the new project.'
      return
    }
  }
  if (!props.client.createHostedProject) {
    formError.value = 'Railgrid Cloud project creation is unavailable in this workspace.'
    return
  }

  saving.value = true
  formError.value = ''
  progressSteps.value = []

  const pushStep = (msg: string) => {
    const clean = msg.trim()
    if (!clean) return
    if (progressSteps.value[progressSteps.value.length - 1] !== clean) {
      progressSteps.value = [...progressSteps.value, clean]
    }
  }

  try {
    const chosenTemplate = templateMode.value
    if (!source) {
      const created = chosenTemplate && chosenTemplate !== 'auto'
        ? await props.client.createHostedProject({ displayName: cleanName, templateName: chosenTemplate })
        : await props.client.createHostedProject(cleanName)
      await props.client.refreshProjects?.()
      emit('created-hosted', created.name, { imported: false })
      emit('close')
      return
    }

    if (source.kind === 'git') {
      let repoRef = source.existingRef || ''
      if (source.inlineRegister) {
        if (!props.client.registerExistingRepository || !source.connectionRef || !source.owner || !source.repo) {
          throw new Error('Inline GitHub repository registration is unavailable in this workspace.')
        }
        progressHeading.value = `Importing ${source.fullName}…`
        pushStep(`Registering ${source.fullName} via ${source.connectionRef}`)
        const connOwner = codeConnections.value.find(c => c.name === source.connectionRef)?.owner
        const registered = await props.client.registerExistingRepository({
          connectionRef: source.connectionRef,
          owner: source.owner,
          repo: source.repo,
          ...(connOwner ? { connectionOwner: connOwner } : {}),
        })
        repoRef = registered.ref
        attachedSource.value = {
          ...source,
          existingRef: repoRef,
          inlineRegister: false,
          meta: `${source.connectionRef} · ${gitBranch.value.trim() || 'default branch'}`,
        }
      }

      const branch = gitBranch.value.trim()
      const isDiscoverMode = gitImportMode.value === 'discover' && discoveredCandidates.value.length > 0
      const publishMode = !isDiscoverMode && gitPublishMode.value === 'pullRequest' ? 'pullRequest' : undefined
      const baseBranch = publishMode === 'pullRequest' ? gitBaseBranch.value.trim() : ''
      const workflowFile = isDiscoverMode ? '' : gitWorkflowFile.value.trim()
      const packagePrefix = isDiscoverMode ? '' : gitPackagePrefix.value.trim()
      const includePaths = parseIncludePathsList(gitIncludePathsText.value)
      const explicitTemplate = gitImportMode.value === 'scaffold'
        ? (
            chosenTemplate && chosenTemplate !== 'auto' && (!devTemplates.value.length || devTemplates.value.some(t => t.name === chosenTemplate))
              ? chosenTemplate
              : (pickScaffoldTemplate() || undefined)
          )
        : (chosenTemplate && chosenTemplate !== 'auto' ? chosenTemplate : undefined)

      if (isBatchGit) {
        const candidates = activeSelectedCandidates.value
        progressHeading.value = `Importing ${candidates.length} projects from ${source.fullName}…`
        const createdNames: string[] = []
        const createdByPath = new Map<string, string>()
        const failures: string[] = []
        for (let i = 0; i < candidates.length; i++) {
          const cand = candidates[i]
          const candName = cand.displayName?.trim() || deriveDisplayNameFromSource(cand.path) || cand.suggestedName
          pushStep(`[${i + 1}/${candidates.length}] Importing ${candName} (${cand.path})`)
          try {
            const candTemplate = cand.suggestedTemplate || undefined
            const candIncludes = cand.includePaths?.length ? cand.includePaths : undefined
            const created = await props.client.createHostedProject({
              displayName: candName,
              existingRepositoryRef: repoRef,
              ...(branch ? { branch } : {}),
              path: cand.path,
              ...(candIncludes ? { includePaths: candIncludes } : {}),
              ...(candTemplate ? { templateName: candTemplate } : {}),
              onStatus: pushStep,
            })
            createdNames.push(created.name)
            createdByPath.set(cand.path, created.name)
            if (!cand.suggestedTemplate && props.client.setHostedProjectTemplate) {
              try {
                await props.client.setHostedProjectTemplate(created.name, { auto: true })
              } catch {
                // Non-fatal: template can be picked later.
              }
            }
          } catch (candErr) {
            const detail = candErr instanceof Error ? candErr.message : 'import failed'
            failures.push(`${cand.path}: ${detail}`)
          }
        }
        await props.client.refreshProjects?.()
        if (failures.length && !createdNames.length) {
          throw new Error(`Could not import selected projects: ${failures.join('; ')}`)
        }
        if (failures.length) {
          if (discoveryResult.value) {
            discoveryResult.value = {
              ...discoveryResult.value,
              candidates: discoveryResult.value.candidates.map(cand =>
                createdByPath.has(cand.path)
                  ? { ...cand, existingProject: createdByPath.get(cand.path) }
                  : cand,
              ),
            }
          }
          selectedCandidatePaths.value = selectedCandidatePaths.value.filter(p => !createdByPath.has(p))
          if (selectedCandidatePaths.value.length === 1) {
            const remaining = discoveryResult.value?.candidates.find(c => c.path === selectedCandidatePaths.value[0])
            if (remaining) {
              cloudDisplayName.value = remaining.displayName?.trim() || deriveDisplayNameFromSource(remaining.path) || remaining.suggestedName
              gitIncludePathsText.value = (remaining.includePaths ?? []).join('\n')
            }
          }
          formError.value = `Imported ${createdNames.length}/${candidates.length} projects. Failed: ${failures.join('; ')}`
          emit('created-hosted', createdNames[0], { imported: true, batchCount: createdNames.length, partialFailure: true })
          return
        }
        emit('created-hosted', createdNames[0], { imported: true, batchCount: createdNames.length })
        emit('close')
        return
      }

      const selectedSingle = gitImportMode.value === 'discover' && activeSelectedCandidates.value.length === 1
        ? activeSelectedCandidates.value[0]
        : null
      const resolvedPath = selectedSingle
        ? selectedSingle.path
        : gitPath.value.trim()
      const resolvedIncludes = selectedSingle
        ? (selectedSingle.includePaths ?? [])
        : includePaths

      progressHeading.value = gitImportMode.value === 'scaffold'
        ? `Creating ${cleanName} in ${source.fullName} (${resolvedPath})…`
        : `Importing ${source.fullName}${resolvedPath && resolvedPath !== '.' ? ` · ${resolvedPath}` : ''}…`
      pushStep(gitImportMode.value === 'scaffold'
        ? `Scaffolding project into ${resolvedPath}`
        : 'Creating project and importing repository')
      const created = await props.client.createHostedProject({
        displayName: cleanName,
        ...(explicitTemplate ? { templateName: explicitTemplate } : {}),
        existingRepositoryRef: repoRef,
        ...(branch ? { branch } : {}),
        ...(resolvedPath ? { path: resolvedPath } : {}),
        ...(resolvedIncludes.length ? { includePaths: resolvedIncludes } : {}),
        ...(workflowFile ? { workflowFile } : {}),
        ...(packagePrefix ? { packagePrefix } : {}),
        ...(publishMode ? { publishMode } : {}),
        ...(baseBranch ? { baseBranch } : {}),
        onStatus: pushStep,
      })
      if (chosenTemplate === 'auto' && gitImportMode.value !== 'scaffold' && props.client.setHostedProjectTemplate) {
        pushStep('Assessing project files for runtime template…')
        try {
          const res = await props.client.setHostedProjectTemplate(created.name, { auto: true })
          if (res?.template) {
            pushStep(res.source === 'fallback'
              ? `Selected fallback template: ${res.template}`
              : `Selected template: ${res.template}`)
          }
        } catch {
          // Non-fatal: project is imported; Preview/Settings lets the user pick.
        }
      }
      await props.client.refreshProjects?.()
      emit('created-hosted', created.name, { imported: true })
      emit('close')
      return
    }

    if (!props.client.uploadHostedProjectFiles) {
      throw new Error('File upload is unavailable in this workspace.')
    }
    progressHeading.value = `Creating & uploading ${cleanName}…`
    pushStep(`Creating project "${cleanName}"`)
    // Never pass templateName before upload: seeding scaffold files first
    // would conflict with uploaded files.
    const created = await props.client.createHostedProject({ displayName: cleanName })
    const batches = chunkProjectUploadFiles(source.prepared.files)
    let uploadedFiles = 0
    try {
      for (let i = 0; i < batches.length; i++) {
        const batch = batches[i]
        pushStep(`Uploading batch ${i + 1}/${batches.length} (${batch.length} ${batch.length === 1 ? 'file' : 'files'})`)
        const encoded = await Promise.all(batch.map(encodeProjectUploadFile))
        const expectedVersions: Record<string, string> = {}
        let overwrite = false
        for (let attempt = 0; ; attempt++) {
          try {
            await props.client.uploadHostedProjectFiles(
              created.name,
              encoded,
              overwrite ? { overwrite: true, expectedVersions } : undefined,
            )
            break
          } catch (batchErr) {
            const conflict = (batchErr as ProjectUploadConflictError)?.conflict
            const paths = conflict?.code === 'target_exists'
              ? (conflict.changedFiles?.length ? conflict.changedFiles : (conflict.path ? [conflict.path] : []))
              : []
            if (attempt >= 2 || !paths.length || !props.client.readHostedProjectFileVersion) {
              throw batchErr
            }
            const fetched = await Promise.all(paths.map(async (p: string) => {
              const ver = await props.client.readHostedProjectFileVersion!(created.name, p)
              return [p, ver] as const
            }))
            let resolvedAll = true
            for (const [p, ver] of fetched) {
              if (!ver) {
                resolvedAll = false
                break
              }
              expectedVersions[p] = ver
            }
            if (!resolvedAll) throw batchErr
            overwrite = true
            pushStep(`Resolved ${paths.length} existing ${paths.length === 1 ? 'file' : 'files'} in batch ${i + 1}/${batches.length}, retrying…`)
          }
        }
        uploadedFiles += batch.length
      }
    } catch (uploadErr) {
      await props.client.refreshProjects?.()
      const detail = uploadErr instanceof Error ? uploadErr.message : 'Upload failed.'
      throw new Error(`Project "${created.name}" was created, but upload stopped after ${uploadedFiles}/${source.prepared.files.length} files: ${detail}`)
    }
    pushStep(`Uploaded ${uploadedFiles} ${uploadedFiles === 1 ? 'file' : 'files'}`)
    if (props.client.setHostedProjectTemplate) {
      if (chosenTemplate === 'auto') {
        pushStep('Assessing uploaded files for runtime template…')
        try {
          const res = await props.client.setHostedProjectTemplate(created.name, { auto: true })
          if (res?.template) {
            pushStep(res.source === 'fallback'
              ? `Selected fallback template: ${res.template}`
              : `Selected template: ${res.template}`)
          }
        } catch {
          // Non-fatal: project is uploaded; Preview/Settings lets the user pick.
        }
      } else if (chosenTemplate) {
        pushStep(`Configuring runtime template (${chosenTemplate})`)
        try {
          await props.client.setHostedProjectTemplate(created.name, { template: chosenTemplate })
        } catch {
          // Non-fatal: project is uploaded; Preview/Settings lets the user pick.
        }
      }
    }
    await props.client.refreshProjects?.()
    emit('created-hosted', created.name, { imported: true })
    emit('close')
  } catch (e) {
    formError.value = e instanceof Error ? e.message : 'Could not create project.'
  } finally {
    saving.value = false
  }
}

async function save() {
  const cat = props.catalog
  if (busy.value || !cat) return
  if (!dirs.value.length) {
    formError.value = 'Add at least one folder to create a project.'
    return
  }
  for (const d of dirs.value) {
    if (!/^[a-z0-9][a-z0-9._-]{0,62}$/.test(d.id.trim())) {
      formError.value = `Folder ID "${d.id}" must start with a lowercase letter or digit and contain only a-z, 0-9, ., _, or -.`
      return
    }
    if (!d.path.trim().startsWith('/')) {
      formError.value = `Path "${d.path}" must be an absolute path on the edge host.`
      return
    }
  }

  saving.value = true
  formError.value = ''
  const dirsSnapshot = dirs.value.map(d => ({ ...d }))
  const projectNameSnapshot = projectName.value.trim()
  const editingSnapshot = props.editingProject
  if (dirsSnapshot[0]?.isGitRepo === false && !dirsSnapshot.every(d => d.isGitRepo === false || d.allowDirect)) {
    formError.value = 'Non-git primary projects require "Allow direct checkout editing" on every member folder.'
    saving.value = false
    return
  }
  try {
    let createdSetting!: EdgeWorkspaceSetting
    await props.client.updateLocalProjects(cat.edgeKind, cat.edgeName, ({ folders, folderSets }) => {
      const nextFolders: EdgeFolderSpec[] = [...(folders ?? [])]
      let nextSets: EdgeFolderSetSpec[] = [...(folderSets ?? [])]
      if (editingSnapshot) {
        const stillExists = editingSnapshot.kind === 'set'
          ? nextSets.some(s => s.id === editingSnapshot.id)
          : nextFolders.some(f => f.id === editingSnapshot.id)
        if (!stillExists) {
          const conflict = new Error('This project was modified or removed elsewhere. Close and reopen to reload.') as Error & { status?: number }
          conflict.status = 409
          throw conflict
        }
      }
      const resolvedIDs: string[] = []
      for (let i = 0; i < dirsSnapshot.length; i++) {
        const d = dirsSnapshot[i]
        const id = d.id.trim()
        const normPath = normalizePath(d.path)
        const idx = nextFolders.findIndex(f => f.id === id)
        if (idx >= 0 && normalizePath(nextFolders[idx].path) !== normPath) {
          const conflict = new Error(`Folder ID "${id}" was modified elsewhere for a different path. Close and reopen to reload.`) as Error & { status?: number }
          conflict.status = 409
          throw conflict
        }
        if (idx < 0 && nextSets.some(s => s.id === id)) {
          const conflict = new Error(`Folder ID "${id}" conflicts with an existing project set. Close and reopen to reload.`) as Error & { status?: number }
          conflict.status = 409
          throw conflict
        }
        const singleRename = dirsSnapshot.length === 1 && editingSnapshot?.kind === 'folder' && projectNameSnapshot
          ? projectNameSnapshot
          : ''
        const displayName = singleRename || d.displayName.trim()
        const allowDirect = d.isGitRepo === false ? true : d.allowDirect
        const defaultMode = d.isGitRepo === false
          ? 'direct'
          : (idx >= 0 && nextFolders[idx].defaultMode === 'direct' && allowDirect ? 'direct' : 'worktree')
        const entry: EdgeFolderSpec = {
          id,
          path: normPath,
          defaultMode,
          allowDirect,
          ...(displayName ? { displayName } : {}),
          ...(d.description?.trim() ? { description: d.description.trim() } : idx >= 0 && nextFolders[idx].description ? { description: nextFolders[idx].description } : {}),
        }
        if (idx >= 0) nextFolders[idx] = entry
        else nextFolders.push(entry)
        resolvedIDs.push(id)
      }

      const primaryDraft = dirsSnapshot[0]
      const allDirect = dirsSnapshot.every(d => d.isGitRepo === false || d.allowDirect)
      const primaryFolderSpec = nextFolders.find(f => f.id === resolvedIDs[0])
      const resolvedMode: 'direct' | 'worktree' = allDirect && (primaryDraft.isGitRepo === false || primaryFolderSpec?.defaultMode === 'direct')
        ? 'direct'
        : 'worktree'

      if (resolvedIDs.length > 1) {
        const displayName = projectNameSnapshot || dirsSnapshot.map(d => d.displayName || d.id).join(' + ')
        let setID = editingSnapshot?.kind === 'set'
          ? editingSnapshot.id
          : (deriveProjectSlug(displayName) || `${resolvedIDs[0]}-set`)
        if (editingSnapshot?.kind !== 'set') {
          const usedIDs = new Set([
            ...nextSets.map(s => s.id),
            ...nextFolders.map(f => f.id),
          ])
          setID = uniqueClampedId(setID, usedIDs)
        }
        const newSet: EdgeFolderSetSpec = {
          id: setID,
          displayName,
          primaryFolderId: resolvedIDs[0],
          additionalFolderIds: resolvedIDs.slice(1),
        }
        nextSets = [...nextSets.filter(s => s.id !== setID), newSet]
        createdSetting = {
          folderSetId: setID,
          primaryFolderId: resolvedIDs[0],
          additionalFolderIds: resolvedIDs.slice(1),
          mode: resolvedMode,
        }
      } else {
        if (editingSnapshot?.kind === 'set') {
          nextSets = nextSets.filter(s => s.id !== editingSnapshot.id)
        }
        createdSetting = {
          primaryFolderId: resolvedIDs[0],
          mode: resolvedMode,
        }
      }
      return {
        folders: nextFolders,
        folderSets: nextSets,
      }
    })
    await props.client.refreshEdges()
    emit('created', createdSetting)
    emit('close')
  } catch (e) {
    const err = e as (Error & { status?: number; name?: string }) | null
    if (err?.status === 409) {
      formError.value = err.name === 'Error' && err.message && err.message.includes('Close and reopen')
        ? err.message
        : EDGE_CONFLICT_RETRY_MESSAGE
    } else {
      formError.value = e instanceof Error ? e.message : 'Could not save project.'
    }
  } finally {
    saving.value = false
  }
}

async function removeProject() {
  const editing = props.editingProject
  const cat = props.catalog
  if (!editing || !cat || busy.value) return
  removing.value = true
  formError.value = ''
  try {
    let cascadeRemovedSetIds: string[] = []
    await props.client.updateLocalProjects(cat.edgeKind, cat.edgeName, ({ folders, folderSets }) => {
      const result = removeLocalProjectFromSpec(
        { folders, folderSets },
        { kind: editing.kind, id: editing.id },
      )
      cascadeRemovedSetIds = result.cascadeRemovedSetIds
      return {
        folders: result.folders,
        folderSets: result.folderSets,
      }
    })
    await props.client.refreshEdges()
    emit('removed', {
      kind: editing.kind,
      id: editing.id,
      ...(cascadeRemovedSetIds.length ? { cascadeRemovedSetIds } : {}),
    })
    emit('close')
  } catch (e) {
    formError.value = formatEdgeMutationError(e, 'Could not remove project.')
  } finally {
    removing.value = false
  }
}

function onKeydown(e: KeyboardEvent) {
  if (!props.open || pickerOpen.value || !isCloudSubView.value || e.key !== 'Escape') return
  e.preventDefault()
  e.stopPropagation()
  stepBackFromCloudSubView()
}

watch(() => props.open, (isOpen) => {
  uploadSelectionSerial += 1
  if (!isOpen) {
    pickerOpen.value = false
    uploadDragActive.value = false
    uploadDragDepth = 0
    return
  }
  closingForNavigate.value = false
  pickerOpen.value = false
  formError.value = ''
  cloudDisplayName.value = ''
  resetGitDiscoveryState()
  attachedSource.value = null
  progressHeading.value = ''
  progressSteps.value = []
  gitSearch.value = ''
  gitError.value = ''
  uploadInfoOpen.value = false
  uploadDragActive.value = false
  uploadDragDepth = 0
  const editing = props.editingProject
  if (editing && props.catalog) {
    createMode.value = 'local'
    cloudStep.value = 'main'
    templateMode.value = 'auto'
    projectName.value = editing.displayName
    dirs.value = editing.folders.map(f => {
      const sp = props.catalog!.allSpecFolders.find(x => x.id === f.id)
      return {
        id: f.id,
        displayName: sp?.displayName || f.displayName || f.id,
        path: sp?.path || f.path || '',
        allowDirect: Boolean(sp?.allowDirect ?? f.allowDirect),
        isGitRepo: f.isGitRepo,
        ...(sp?.description ? { description: sp.description } : {}),
      }
    })
  } else {
    createMode.value = props.canCreateHosted ? 'cloud' : 'local'
    cloudStep.value = canImportHosted.value ? (props.initialCloudStep ?? 'main') : 'blank'
    templateMode.value = cloudStep.value === 'blank' ? '' : 'auto'
    projectName.value = ''
    dirs.value = []
    if (createMode.value === 'cloud') {
      void loadDevTemplates()
    }
  }
  void nextTick(() => {
    void nextTick(() => {
      if (props.open && effectiveMode.value === 'cloud' && showCloudNameInput.value) cloudNameInputRef.value?.focus()
    })
  })
}, { immediate: true })

watch([() => props.open, effectiveMode], ([isOpen, mode]) => {
  if (isOpen && mode === 'cloud' && !devTemplates.value.length && !templatesLoading.value) {
    void loadDevTemplates()
  }
})

watch(cloudDisplayName, (nextName) => {
  if (attachedSource.value?.kind === 'git' && gitImportMode.value === 'scaffold' && !scaffoldPathEdited.value) {
    const slug = deriveProjectSlug(nextName)
    gitPath.value = slug ? `apps/${slug}` : 'apps/'
  }
})

onMounted(() => window.addEventListener('keydown', onKeydown, true))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown, true))
</script>

<template>
  <ModalDialog
    :open="open"
    :title="modalTitle"
    size="md"
    panel-class="k-local-project-modal"
    :busy="busy"
    :restore-focus-on-close="!closingForNavigate"
    @close="requestClose"
  >
    <template #header="{ titleId }">
      <div class="lp-head__title-row">
        <button
          v-if="isCloudSubView"
          type="button"
          class="k-icon-action"
          aria-label="Back"
          :disabled="busy"
          @click="stepBackFromCloudSubView"
        >
          <ChevronLeft :size="16" aria-hidden="true" />
        </button>
        <h2 :id="titleId" class="k-modal__title">{{ modalTitle }}</h2>
        <span v-if="catalog && (!showTargetSwitch || isEditing)" class="k-badge k-badge--muted">{{ catalog.edgeName }}</span>
      </div>
      <button type="button" class="k-icon-action" aria-label="Close" :disabled="busy" @click="requestClose">
        <X :size="15" aria-hidden="true" />
      </button>
    </template>

    <div class="lp-body" data-local-project-modal>
          <div
            v-if="showTargetSwitch"
            v-show="!isCloudSubView && !saving"
            class="lp-seg"
            role="tablist"
            aria-label="Project location"
            @keydown="onLocationTabKeydown"
          >
            <button
              id="lp-tab-cloud"
              type="button"
              role="tab"
              aria-controls="lp-panel-cloud"
              :aria-selected="createMode === 'cloud' ? 'true' : 'false'"
              :tabindex="createMode === 'cloud' ? 0 : -1"
              class="lp-seg__btn"
              :class="{ 'is-active': createMode === 'cloud' }"
              :disabled="busy"
              data-create-target-cloud
              @click="createMode = 'cloud'; formError = ''; cloudStep = canImportHosted && !attachedSource ? (props.initialCloudStep ?? 'main') : cloudStep; if (!attachedSource && cloudStep === 'blank' && templateMode === 'auto') templateMode = ''"
            >
              <Cloud :size="13" aria-hidden="true" />
              <span>Railgrid Cloud</span>
            </button>
            <button
              id="lp-tab-local"
              type="button"
              role="tab"
              aria-controls="lp-panel-local"
              :aria-selected="createMode === 'local' ? 'true' : 'false'"
              :tabindex="createMode === 'local' ? 0 : -1"
              class="lp-seg__btn"
              :class="{ 'is-active': createMode === 'local' }"
              :disabled="busy"
              data-create-target-local
              @click="createMode = 'local'; formError = ''"
            >
              <Monitor :size="13" aria-hidden="true" />
              <span>{{ catalog ? `Local · ${catalog.edgeName}` : 'Local' }}</span>
            </button>
          </div>

          <InlineNotification v-if="formError" tone="error" :message="formError" />

          <div
            v-if="effectiveMode === 'cloud'"
            id="lp-panel-cloud"
            class="lp-tabpanel"
            :role="showTargetSwitch ? 'tabpanel' : undefined"
            :aria-labelledby="showTargetSwitch ? 'lp-tab-cloud' : undefined"
          >
            <!-- Progress view while importing or uploading -->
            <div v-if="saving && progressSteps.length" class="lp-progress" role="status" aria-live="polite">
              <div class="lp-progress__head">
                <Loader2 :size="14" class="k-spin" aria-hidden="true" />
                <span>{{ progressHeading }}</span>
              </div>
              <ol class="lp-progress__steps">
                <li v-for="(step, idx) in progressSteps" :key="`${idx}:${step}`" class="lp-progress__step">
                  <span class="lp-progress__dot" aria-hidden="true" />
                  <span>{{ step }}</span>
                </li>
              </ol>
            </div>

            <!-- Add Source chooser sub-view -->
            <div v-else-if="cloudStep === 'chooser'" class="lp-field">
              <p class="lp-sub-lead">Choose where to bring your existing project code from:</p>
              <div class="lp-choice-list">
                <button
                  type="button"
                  class="lp-choice"
                  data-source-choose-git
                  @click="openGitPicker"
                >
                  <span class="lp-choice__icon lp-choice__icon--git" aria-hidden="true">
                    <GitBranch :size="16" />
                  </span>
                  <span class="lp-choice__copy">
                    <span class="lp-choice__title">Import Git repository</span>
                    <span class="lp-choice__desc">Select a workspace repo or paste <span class="mono">owner/repo</span> (or a GitHub <span class="mono">/tree/branch/path</span> URL).</span>
                  </span>
                </button>
                <button
                  type="button"
                  class="lp-choice"
                  data-source-choose-upload
                  @click="openUploadPicker"
                >
                  <span class="lp-choice__icon lp-choice__icon--upload" aria-hidden="true">
                    <Upload :size="16" />
                  </span>
                  <span class="lp-choice__copy">
                    <span class="lp-choice__title">Upload folder or code files</span>
                    <span class="lp-choice__desc">Drop files or pick a folder. Automatically skips <span class="mono">.git</span>, <span class="mono">node_modules</span>, and build output.</span>
                  </span>
                </button>
              </div>
            </div>

            <!-- Git repository picker sub-view -->
            <div v-else-if="cloudStep === 'git'" class="lp-field">
              <div v-if="gitLoading && !gitLoaded" class="lp-state">
                <Loader2 :size="15" class="k-spin" aria-hidden="true" />
                <span>Loading repositories…</span>
              </div>

              <InlineNotification
                v-else-if="gitError"
                tone="error"
                :message="gitError"
                action-label="Retry"
                @action="loadGitImportOptions"
              />

              <div v-else-if="showGitEmptyState" class="lp-empty" data-git-connection-empty>
                <div class="lp-empty__icon" aria-hidden="true">
                  <GitBranch :size="18" />
                </div>
                <p class="lp-empty__title">No GitHub account connected</p>
                <p class="lp-empty__copy">
                  Connect a GitHub account in Code to import existing repositories.
                  <template v-if="connectCodeHref">
                    <a
                      :href="connectCodeHref"
                      class="lp-empty__link"
                      data-connect-code-link
                      @click="onConnectCodeClick"
                    >Connect GitHub</a>
                  </template>
                </p>
                <button type="button" class="lp-pill lp-empty__action" @click="loadGitImportOptions">
                  <RefreshCw :size="13" aria-hidden="true" />
                  <span>Refresh</span>
                </button>
              </div>

              <template v-else>
                <div v-if="codeConnections.length > 1" class="lp-field">
                  <span class="lp-label">GitHub connection</span>
                  <FormSelect
                    v-model="selectedConnectionRef"
                    :options="connectionSelectOptions"
                    aria-label="GitHub connection"
                    over-fullscreen
                  />
                </div>

                <div class="lp-search">
                  <Search :size="14" class="lp-search__icon" aria-hidden="true" />
                  <input
                    ref="gitSearchInputRef"
                    v-model="gitSearch"
                    type="text"
                    class="k-input lp-search__input"
                    placeholder="Filter repos or paste owner/repo…"
                    aria-label="Filter repositories or paste owner/repo"
                    data-git-repo-search
                  />
                </div>

                <div v-if="filteredImportRepos.length || inlineGitCandidate" class="lp-list lp-repo-list">
                  <button
                    v-for="repo in filteredImportRepos"
                    :key="repo.ref"
                    type="button"
                    class="lp-repo-row"
                    :data-import-repo-ref="repo.ref"
                    @click="selectWorkspaceRepo(repo, repoMatchesParsedGit(repo, parsedGitSearch, codeConnections.find(c => c.name === repo.connectionRef)?.owner) ? { branch: parsedGitSearch?.branch, path: parsedGitSearch?.path } : undefined)"
                  >
                    <GitBranch :size="14" class="lp-row__icon lp-row__icon--accent" aria-hidden="true" />
                    <span class="lp-row__text">
                      <span class="lp-row__name mono">{{ repo.name || repo.ref }}</span>
                      <span class="lp-row__path">
                        {{ [repo.connectionRef || 'workspace repository', repo.defaultBranch].filter(Boolean).join(' · ') }}
                      </span>
                    </span>
                    <span
                      class="lp-tag"
                      :class="{ 'lp-tag--accent': repoUsageBadge(repo).used }"
                      :title="repoUsageBadge(repo).title"
                      data-repo-usage-badge
                    >{{ repoUsageBadge(repo).label }}</span>
                  </button>

                  <button
                    v-if="inlineGitCandidate"
                    type="button"
                    class="lp-repo-row"
                    data-inline-git-register
                    @click="selectInlineGitRepo"
                  >
                    <Plus :size="14" class="lp-row__icon lp-row__icon--accent" aria-hidden="true" />
                    <span class="lp-row__text">
                      <span class="lp-row__name">
                        Register &amp; import <span class="mono">{{ inlineGitCandidate.fullName }}</span>
                        <span v-if="inlineGitCandidate.path" class="mono"> · {{ inlineGitCandidate.path }}</span>
                      </span>
                      <span class="lp-row__path">
                        Creates existing-only repo via {{ activeConnection?.name }}<template v-if="inlineGitCandidate.branch"> · {{ inlineGitCandidate.branch }}</template>
                      </span>
                    </span>
                  </button>
                </div>

                <p v-else class="lp-sub-hint">
                  No workspace repositories match.
                  <template v-if="activeConnection">Paste <span class="mono">owner/repo</span> or a GitHub <span class="mono">/tree/&lt;branch&gt;/&lt;path&gt;</span> URL above.</template>
                </p>
              </template>
            </div>

            <!-- Upload folder/files sub-view -->
            <div v-else-if="cloudStep === 'upload'" class="lp-field">
              <div
                class="lp-dropzone"
                :class="{ 'is-dragover': uploadDragActive }"
                data-upload-dropzone
                @dragenter="onUploadDragEnter"
                @dragover="onUploadDragOver"
                @dragleave="onUploadDragLeave"
                @drop="onUploadDrop"
              >
                <div class="lp-empty__icon" aria-hidden="true">
                  <FolderUp :size="18" />
                </div>
                <p class="lp-empty__title">Drop a project folder or code files</p>
                <p class="lp-empty__copy">Preserves folder structure. Auto-skips <span class="mono">.git</span>, <span class="mono">node_modules</span>, and <span class="mono">dist</span>.</p>
                <div class="lp-dropzone__actions">
                  <button type="button" class="lp-pill lp-pill--primary" data-upload-folder-btn @click="triggerUploadFolder">
                    Choose folder
                  </button>
                  <button type="button" class="lp-pill" data-upload-files-btn @click="triggerUploadFiles">
                    Choose files
                  </button>
                </div>
              </div>
              <input
                ref="uploadFilesInputRef"
                type="file"
                multiple
                hidden
                @change="onUploadInputChange($event, false)"
              />
              <input
                ref="uploadFolderInputRef"
                type="file"
                webkitdirectory
                multiple
                hidden
                @change="onUploadInputChange($event, true)"
              />
            </div>

            <!-- Main Cloud view (Variant B: Source-first + Start blank) -->
            <template v-else>
              <label v-if="showCloudNameInput" class="lp-field">
                <span class="lp-label-row">
                  <span class="lp-label">Project name</span>
                  <span v-if="cloudSlugPreview" class="lp-slug mono">{{ cloudSlugPreview }}</span>
                </span>
                <input
                  ref="cloudNameInputRef"
                  v-model="cloudDisplayName"
                  type="text"
                  class="k-input lp-name-input"
                  autofocus
                  maxlength="128"
                  :disabled="busy"
                  placeholder="e.g. Expense Hub"
                  data-cloud-project-name
                  @keydown.enter.prevent="saveHosted"
                />
              </label>

              <div v-if="canImportHosted && (cloudStep === 'main' || attachedSource)" class="lp-field">
                <div class="lp-label-row">
                  <span class="lp-label">{{ attachedSource ? 'Starting Source' : 'Select Source' }}</span>
                  <button
                    v-if="attachedSource"
                    type="button"
                    class="lp-link-btn"
                    :disabled="busy"
                    @click="openAddSource"
                  >
                    Change
                  </button>
                </div>

                <div v-if="attachedSource" class="lp-list">
                  <div class="lp-row">
                    <GitBranch v-if="attachedSource.kind === 'git'" :size="15" class="lp-row__icon lp-row__icon--accent" aria-hidden="true" />
                    <FolderUp v-else :size="15" class="lp-row__icon lp-row__icon--git" aria-hidden="true" />
                    <div class="lp-row__text">
                      <span class="lp-row__name mono">{{ attachedSource.kind === 'git' ? attachedSource.fullName : attachedSource.title }}</span>
                      <span class="lp-row__path">{{ attachedSource.meta }}</span>
                    </div>
                    <span class="lp-tag">{{ attachedSource.kind === 'git' ? 'Git' : 'Upload' }}</span>
                    <button
                      type="button"
                      class="lp-row__remove"
                      aria-label="Remove source"
                      :disabled="busy"
                      @click="removeAttachedSource"
                    >
                      <X :size="13" aria-hidden="true" />
                    </button>
                  </div>
                </div>

                <div v-else class="lp-resource-box">
                  <button
                    type="button"
                    class="lp-add-btn lp-add-btn--flat"
                    data-add-source-trigger
                    :disabled="busy"
                    @click="openAddSource"
                  >
                    <Plus :size="15" aria-hidden="true" />
                    <span>Add Source</span>
                  </button>
                  <p class="lp-resource-caption">
                    Imported repositories and uploaded files are loaded into your Railgrid Cloud project workspace.
                    <button
                      type="button"
                      class="lp-link-btn lp-link-btn--inline"
                      @click="uploadInfoOpen = !uploadInfoOpen"
                    >
                      {{ uploadInfoOpen ? 'Hide details' : 'Learn more' }}
                    </button>
                  </p>
                </div>

                <p v-if="uploadInfoOpen && !attachedSource" class="lp-info-note">
                  Import a GitHub repository (or reuse an existing monorepo across multiple Projects by subpath), paste <span class="mono">owner/repo/tree/&lt;branch&gt;/&lt;path&gt;</span>, or upload a local folder in automatic 100-file batches (2 MiB per text file, 25 MiB per binary file).
                </p>
              </div>

              <!-- Monorepo discovery / subpath configuration panel -->
              <div v-if="showMonorepoPanel" class="lp-field" data-monorepo-panel>
                <div v-if="discoveryLoading" class="lp-state" style="padding: 12px 0;">
                  <Loader2 :size="14" class="k-spin" aria-hidden="true" />
                  <span>Scanning repository for apps and packages…</span>
                </div>

                <div v-else-if="hasMultipleDiscoveredApps || gitAdvancedOpen || discoveryError" class="lp-monorepo">
                  <div class="lp-monorepo__head">
                    <div class="lp-monorepo__branch">
                      <input
                        v-model="gitBranch"
                        type="text"
                        class="k-input mono"
                        placeholder="Branch (default)"
                        aria-label="Repository branch"
                        data-monorepo-branch
                      />
                      <button
                        v-if="props.client.discoverMonorepo"
                        type="button"
                        class="lp-pill"
                        :disabled="discoveryLoading || busy"
                        data-monorepo-rescan
                        @click="runMonorepoDiscovery({ ensureRegistered: true })"
                      >
                        <RefreshCw :size="12" aria-hidden="true" />
                        <span>Scan</span>
                      </button>
                    </div>
                    <div class="lp-monorepo__modes" role="tablist" aria-label="Import mode" @keydown="onMonorepoTabKeydown">
                      <button
                        v-if="discoveredCandidates.length"
                        id="lp-monorepo-tab-discover"
                        type="button"
                        role="tab"
                        aria-controls="lp-monorepo-panel-discover"
                        :aria-selected="gitImportMode === 'discover'"
                        :tabindex="gitImportMode === 'discover' ? 0 : -1"
                        class="lp-pill"
                        :class="{ 'lp-pill--primary': gitImportMode === 'discover' }"
                        data-monorepo-mode-discover
                        @click="setGitImportMode('discover')"
                      >Detected ({{ discoveredCandidates.length }})</button>
                      <button
                        id="lp-monorepo-tab-manual"
                        type="button"
                        role="tab"
                        aria-controls="lp-monorepo-panel-manual"
                        :aria-selected="gitImportMode === 'manual'"
                        :tabindex="gitImportMode === 'manual' ? 0 : -1"
                        class="lp-pill"
                        :class="{ 'lp-pill--primary': gitImportMode === 'manual' }"
                        data-monorepo-mode-manual
                        @click="setGitImportMode('manual')"
                      >Manual path</button>
                      <button
                        id="lp-monorepo-tab-scaffold"
                        type="button"
                        role="tab"
                        aria-controls="lp-monorepo-panel-manual"
                        :aria-selected="gitImportMode === 'scaffold'"
                        :tabindex="gitImportMode === 'scaffold' ? 0 : -1"
                        class="lp-pill"
                        :class="{ 'lp-pill--primary': gitImportMode === 'scaffold' }"
                        data-monorepo-mode-scaffold
                        @click="setGitImportMode('scaffold')"
                      >New in subpath</button>
                    </div>
                  </div>

                  <InlineNotification
                    v-if="discoveryError"
                    tone="warning"
                    :message="discoveryError"
                    action-label="Retry"
                    @action="runMonorepoDiscovery({ ensureRegistered: true })"
                  />

                  <div
                    v-if="gitImportMode === 'discover' && discoveredCandidates.length"
                    id="lp-monorepo-panel-discover"
                    role="tabpanel"
                    aria-labelledby="lp-monorepo-tab-discover"
                    class="lp-candidate-list"
                    data-monorepo-candidates
                  >
                    <label
                      v-for="cand in discoveredCandidates"
                      :key="cand.path"
                      class="lp-candidate"
                      :class="{ 'is-disabled': Boolean(cand.existingProject) }"
                      :data-monorepo-candidate="cand.path"
                    >
                      <input
                        type="checkbox"
                        class="k-checkbox"
                        :checked="!cand.existingProject && selectedCandidatePaths.includes(cand.path)"
                        :disabled="Boolean(cand.existingProject) || busy"
                        @change="toggleCandidatePath(cand)"
                      />
                      <span class="lp-candidate__body">
                        <span class="lp-candidate__top">
                          <span class="lp-candidate__name">{{ cand.displayName || cand.suggestedName }}</span>
                          <code class="lp-tag">{{ cand.path }}</code>
                          <span v-if="cand.suggestedTemplate" class="lp-tag">{{ cand.suggestedTemplate }}</span>
                          <span v-if="cand.existingProject" class="lp-tag lp-tag--accent">Imported: {{ cand.existingProject }}</span>
                        </span>
                        <span v-if="cand.includePaths?.length || cand.markers?.length" class="lp-candidate__meta">
                          <template v-if="cand.includePaths?.length">Shared: {{ cand.includePaths.join(', ') }}</template>
                          <template v-if="cand.includePaths?.length && cand.markers?.length"> · </template>
                          <template v-if="cand.markers?.length">{{ cand.markers.join(', ') }}</template>
                        </span>
                      </span>
                    </label>
                  </div>

                  <div
                    v-else
                    id="lp-monorepo-panel-manual"
                    role="tabpanel"
                    :aria-labelledby="gitImportMode === 'scaffold' ? 'lp-monorepo-tab-scaffold' : 'lp-monorepo-tab-manual'"
                    class="lp-manual-grid"
                  >
                    <label class="lp-field">
                      <span class="lp-label">{{ gitImportMode === 'scaffold' ? 'Target subpath' : 'Path' }}</span>
                      <input
                        v-model="gitPath"
                        type="text"
                        class="k-input mono"
                        :placeholder="gitImportMode === 'scaffold' ? 'apps/my-app' : '. or apps/web'"
                        aria-label="Project path in repository"
                        data-monorepo-path
                        @input="scaffoldPathEdited = true"
                      />
                    </label>
                    <div class="lp-field">
                      <span class="lp-label">Publish mode</span>
                      <FormSelect
                        v-model="gitPublishMode"
                        :options="publishModeOptions"
                        :disabled="busy"
                        aria-label="Publish mode"
                        over-fullscreen
                      />
                    </div>
                    <label class="lp-field lp-manual-grid__full">
                      <span class="lp-label">Shared includePaths (optional)</span>
                      <textarea
                        v-model="gitIncludePathsText"
                        rows="2"
                        class="k-input mono"
                        placeholder="pnpm-workspace.yaml, package.json, pnpm-lock.yaml, packages/ui/**"
                        aria-label="Shared includePaths"
                        data-monorepo-include-paths
                      />
                    </label>
                    <label v-if="gitPublishMode === 'pullRequest'" class="lp-field">
                      <span class="lp-label">Base branch</span>
                      <input
                        v-model="gitBaseBranch"
                        type="text"
                        class="k-input mono"
                        placeholder="main"
                        aria-label="Pull request base branch"
                      />
                    </label>
                    <label class="lp-field">
                      <span class="lp-label">Workflow file (optional)</span>
                      <input
                        v-model="gitWorkflowFile"
                        type="text"
                        class="k-input mono"
                        placeholder=".github/workflows/build-app.yaml"
                        aria-label="CI workflow file"
                      />
                    </label>
                    <label class="lp-field">
                      <span class="lp-label">Package prefix (optional)</span>
                      <input
                        v-model="gitPackagePrefix"
                        type="text"
                        class="k-input mono"
                        placeholder="repo/app"
                        aria-label="Container package prefix"
                      />
                    </label>
                  </div>
                </div>

                <div v-else class="lp-label-row">
                  <button
                    type="button"
                    class="lp-link-btn lp-link-btn--left"
                    data-monorepo-toggle
                    @click="gitAdvancedOpen = true"
                  >
                    Monorepo / subpath options
                  </button>
                  <button
                    v-if="attachedSource?.kind === 'git' && attachedSource.inlineRegister && props.client.discoverMonorepo"
                    type="button"
                    class="lp-link-btn"
                    @click="gitAdvancedOpen = true; runMonorepoDiscovery({ ensureRegistered: true })"
                  >
                    Scan repository
                  </button>
                </div>
              </div>

              <div v-if="showTemplateSelector" class="lp-field" data-cloud-template-field>
                <span class="lp-label">Runtime template</span>
                <FormSelect
                  v-model="templateMode"
                  :options="templateOptions"
                  :disabled="busy"
                  :placeholder="templatesLoading ? 'Loading templates…' : 'Select a template'"
                  aria-label="Runtime template"
                  over-fullscreen
                />
                <p class="lp-sub-hint">{{ selectedTemplateHint }}</p>
              </div>

              <button
                v-if="canImportHosted && cloudStep === 'blank' && !attachedSource"
                type="button"
                class="lp-link-btn lp-link-btn--left"
                :disabled="busy"
                @click="openAddSource"
              >
                Import a Git repository or upload code instead
              </button>
            </template>
          </div>

          <div
            v-else-if="catalog"
            id="lp-panel-local"
            class="lp-tabpanel"
            :role="showTargetSwitch ? 'tabpanel' : undefined"
            :aria-labelledby="showTargetSwitch ? 'lp-tab-local' : undefined"
          >
            <!-- Optional project name (multi-folder or edit mode) -->
            <label v-if="showNameInput" class="lp-field">
              <span class="lp-label">Project Name</span>
              <input
                v-model="projectName"
                type="text"
                class="k-input lp-name-input"
                :disabled="busy"
                placeholder="e.g. Railgrid + Providers"
              />
            </label>

            <div class="lp-field">
              <span class="lp-label">Select Folder(s)</span>

              <!-- Selected folders grouped list -->
              <div v-if="dirs.length" class="lp-list">
                <div v-for="d in dirs" :key="d.path" class="lp-row">
                  <FolderGit2 v-if="d.isGitRepo" :size="15" class="lp-row__icon lp-row__icon--git" aria-hidden="true" />
                  <Folder v-else :size="15" class="lp-row__icon" aria-hidden="true" />
                  <div class="lp-row__text">
                    <span class="lp-row__name">{{ d.displayName || d.id }}</span>
                    <span class="lp-row__path mono">{{ d.path }}</span>
                  </div>
                  <button
                    type="button"
                    class="lp-row__remove"
                    aria-label="Remove folder"
                    :disabled="busy"
                    @click="removeDir(d.path)"
                  >
                    <X :size="13" aria-hidden="true" />
                  </button>
                </div>
              </div>

              <!-- Progressive-disclosure "+ Add Folder" button -->
              <button
                type="button"
                class="lp-add-btn"
                data-add-folder-trigger
                :disabled="busy"
                @click="openPicker"
              >
                <Plus :size="15" aria-hidden="true" />
                <span>Add Folder</span>
              </button>
            </div>

            <!-- Collapsed advanced options -->
            <details v-if="dirs.length" class="lp-options">
              <summary class="lp-options__summary">
                <ChevronRight :size="13" class="lp-options__chev" aria-hidden="true" />
                <span>Options</span>
              </summary>
              <div class="lp-options__body">
                <label v-for="d in dirs" :key="d.path" class="lp-check">
                  <input
                    :checked="d.isGitRepo === false ? true : d.allowDirect"
                    type="checkbox"
                    class="k-checkbox"
                    :disabled="busy || d.isGitRepo === false"
                    @change="d.allowDirect = ($event.target as HTMLInputElement).checked"
                  />
                  <span>
                    Allow direct checkout editing for <span class="mono">{{ d.id }}/</span>
                    <template v-if="d.isGitRepo === false"> (required for non-git folder)</template>
                  </span>
                </label>
              </div>
            </details>
          </div>

          <div
            v-else
            id="lp-panel-local"
            :role="showTargetSwitch ? 'tabpanel' : undefined"
            :aria-labelledby="showTargetSwitch ? 'lp-tab-local' : undefined"
            class="lp-empty"
            data-local-edge-empty
          >
            <div class="lp-empty__icon" aria-hidden="true">
              <Monitor :size="18" />
            </div>
            <p class="lp-empty__title">
              {{ hasConnectedEdge ? 'No Edge attached to this agent' : 'No Edge connected' }}
            </p>
            <p class="lp-empty__copy">{{ emptyCopyLead }}<template v-if="connectEdgeHref">{{ emptyLinkPrefix }}<a
              :href="connectEdgeHref"
              class="lp-empty__link"
              :aria-disabled="busy ? 'true' : undefined"
              :tabindex="busy ? -1 : undefined"
              data-connect-edge-link
              @click="onConnectEdgeClick"
            >{{ emptyLinkLabel }}</a>{{ emptyLinkSuffix }}</template><template v-else>{{ emptyFallbackText }}</template></p>
          </div>
    </div>

    <template #footer>
      <div class="lp-foot" :class="{ 'lp-foot--split': isEditing || Boolean(cloudFootHint) }">
        <button
          v-if="isEditing"
          type="button"
          class="k-btn k-btn--danger"
          :disabled="busy"
          @click="removeProject"
        >
          {{ removing ? 'Removing…' : 'Remove' }}
        </button>
        <span v-else-if="effectiveMode === 'cloud' && cloudFootHint" class="lp-foot__hint">{{ cloudFootHint }}</span>

        <div class="lp-foot__right">
          <button
            v-if="isCloudSubView"
            type="button"
            class="k-btn k-btn--ghost"
            :disabled="busy"
            @click="stepBackFromCloudSubView"
          >
            Back
          </button>
          <button
            v-else
            type="button"
            class="k-btn k-btn--ghost"
            :disabled="busy"
            @click="requestClose"
          >
            Cancel
          </button>

          <button
            v-if="showStartBlank"
            type="button"
            class="k-btn k-btn--ghost"
            :disabled="busy"
            data-start-blank-trigger
            @click="startBlankCloud"
          >
            Start blank
          </button>
          <button
            v-else-if="effectiveMode === 'cloud' && !isCloudSubView"
            type="button"
            class="k-btn k-btn--primary"
            :disabled="!canSubmitCloud"
            data-cloud-project-submit
            @click="saveHosted"
          >
            <Loader2 v-if="saving" :size="13" class="k-spin" aria-hidden="true" />
            <span>{{ cloudSubmitLabel }}</span>
          </button>
          <button
            v-else-if="effectiveMode === 'local' && (dirs.length || isEditing)"
            type="button"
            class="k-btn k-btn--primary"
            :disabled="busy || !dirs.length"
            @click="save"
          >
            <Loader2 v-if="saving" :size="13" class="k-spin" aria-hidden="true" />
            <span>{{ saving ? 'Saving…' : (isEditing ? 'Save' : 'Create Project') }}</span>
          </button>
        </div>
      </div>
    </template>
  </ModalDialog>

  <FolderPathPickerModal
    v-if="catalog"
    :open="pickerOpen"
    :browse-supported="true"
    :browse="(path) => client.browseFolders(agentName, path)"
    :existing-paths="dirs.map(d => d.path)"
    @select="onPickFolder"
    @close="pickerOpen = false"
  />
</template>
