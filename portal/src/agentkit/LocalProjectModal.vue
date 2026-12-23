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
  'created-hosted': [projectName: string, meta?: { imported?: boolean }]
  removed: [payload: RemovedLocalProjectEvent]
  'connect-edge': [event: MouseEvent]
  'connect-code': [event: MouseEvent]
}>()

const cardRef = ref<HTMLElement | null>(null)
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
let previousFocus: HTMLElement | null = null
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
    || Boolean(attachedSource.value)
  ),
)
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
  if (attachedSource.value?.kind === 'git') return 'Import Project'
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
  if (attachedSource.value?.kind === 'git') return 'Imports default branch'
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

const filteredImportRepos = computed(() => {
  const q = gitSearch.value.trim().toLowerCase()
  if (!q) return importRepos.value
  return importRepos.value.filter(repo =>
    `${repo.ref} ${repo.name ?? ''} ${repo.connectionRef ?? ''} ${repo.htmlURL ?? ''}`.toLowerCase().includes(q),
  )
})

const inlineGitCandidate = computed(() => {
  if (!activeConnection.value || !props.client.registerExistingRepository) return null
  const parsed = parseGitHubRepoInput(gitSearch.value)
  if (!parsed) return null
  const duplicate = importRepos.value.some((repo) => {
    const repoName = (repo.name || repo.ref).toLowerCase()
    const html = (repo.htmlURL ?? '').toLowerCase()
    return repoName === parsed.fullName.toLowerCase()
      || repoName === parsed.repo.toLowerCase() && html.endsWith(`/${parsed.fullName.toLowerCase()}`)
  })
  return duplicate ? null : parsed
})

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
    previousFocus = null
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
    previousFocus = null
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

function selectWorkspaceRepo(repo: ImportRepositoryOption) {
  const fullName = repo.name?.trim() || repo.ref
  const displayName = deriveDisplayNameFromSource(fullName) || repo.ref
  attachedSource.value = {
    kind: 'git',
    existingRef: repo.ref,
    fullName,
    connectionRef: repo.connectionRef,
    displayName,
    meta: repo.connectionRef ? `${repo.connectionRef} · default branch` : 'default branch',
  }
  cloudDisplayName.value = displayName
  if (!templateMode.value) templateMode.value = 'auto'
  formError.value = ''
  cloudStep.value = 'main'
  void nextTick(() => cloudNameInputRef.value?.focus())
}

function selectInlineGitRepo() {
  const candidate = inlineGitCandidate.value
  const conn = activeConnection.value
  if (!candidate || !conn) return
  const displayName = deriveDisplayNameFromSource(candidate.repo) || candidate.repo
  attachedSource.value = {
    kind: 'git',
    fullName: candidate.fullName,
    owner: candidate.owner,
    repo: candidate.repo,
    connectionRef: conn.name,
    displayName,
    meta: `will register via ${conn.name} · default branch`,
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
  const cleanName = cloudDisplayName.value.trim()
  if (!cleanName) {
    formError.value = 'Enter a project name.'
    return
  }
  if (!props.client.createHostedProject) {
    formError.value = 'Railgrid Cloud project creation is unavailable in this workspace.'
    return
  }

  const source = attachedSource.value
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
      progressHeading.value = `Importing ${source.fullName}…`
      let repoRef = source.existingRef || ''
      if (source.inlineRegister) {
        if (!props.client.registerExistingRepository || !source.connectionRef || !source.owner || !source.repo) {
          throw new Error('Inline GitHub repository registration is unavailable in this workspace.')
        }
        pushStep(`Registering ${source.fullName} via ${source.connectionRef}`)
        const registered = await props.client.registerExistingRepository({
          connectionRef: source.connectionRef,
          owner: source.owner,
          repo: source.repo,
        })
        repoRef = registered.ref
      }
      pushStep('Creating project and importing repository')
      const explicitTemplate = chosenTemplate && chosenTemplate !== 'auto' ? chosenTemplate : undefined
      const created = await props.client.createHostedProject({
        displayName: cleanName,
        ...(explicitTemplate ? { templateName: explicitTemplate } : {}),
        existingRepositoryRef: repoRef,
        onStatus: pushStep,
      })
      if (chosenTemplate === 'auto' && props.client.setHostedProjectTemplate) {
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
        await props.client.uploadHostedProjectFiles(created.name, encoded)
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
  if (!props.open || pickerOpen.value || e.key !== 'Escape') return
  e.preventDefault()
  e.stopPropagation()
  if (isCloudSubView.value) {
    stepBackFromCloudSubView()
    return
  }
  requestClose()
}

watch(() => props.open, (isOpen) => {
  uploadSelectionSerial += 1
  if (!isOpen) {
    pickerOpen.value = false
    uploadDragActive.value = false
    uploadDragDepth = 0
    if (previousFocus && typeof previousFocus.focus === 'function') {
      previousFocus.focus()
    }
    previousFocus = null
    return
  }
  previousFocus = typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
    ? document.activeElement
    : null
  pickerOpen.value = false
  formError.value = ''
  cloudDisplayName.value = ''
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
    if (effectiveMode.value === 'cloud' && showCloudNameInput.value) cloudNameInputRef.value?.focus()
    else cardRef.value?.focus()
  })
}, { immediate: true })

watch([() => props.open, effectiveMode], ([isOpen, mode]) => {
  if (isOpen && mode === 'cloud' && !devTemplates.value.length && !templatesLoading.value) {
    void loadDevTemplates()
  }
})

onMounted(() => window.addEventListener('keydown', onKeydown, true))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown, true))
</script>

<template>
  <Teleport to="body">
    <div
      v-if="open"
      class="lp-backdrop"
      role="dialog"
      aria-modal="true"
      :aria-label="modalTitle"
      data-local-project-modal
      @click.self="requestClose"
    >
      <div ref="cardRef" class="lp-card" tabindex="-1">
        <header class="lp-head">
          <div class="lp-head__title-row">
            <button
              v-if="isCloudSubView"
              type="button"
              class="lp-close"
              aria-label="Back"
              :disabled="busy"
              @click="stepBackFromCloudSubView"
            >
              <ChevronLeft :size="16" aria-hidden="true" />
            </button>
            <h2 class="lp-title">{{ modalTitle }}</h2>
            <span v-if="catalog && (!showTargetSwitch || isEditing)" class="lp-edge-pill mono">{{ catalog.edgeName }}</span>
          </div>
          <button type="button" class="lp-close" aria-label="Close" :disabled="busy" @click="requestClose">
            <X :size="15" aria-hidden="true" />
          </button>
        </header>

        <div class="lp-body">
          <div v-if="showTargetSwitch" v-show="!isCloudSubView && !saving" class="lp-seg" role="tablist" aria-label="Project location">
            <button
              type="button"
              role="tab"
              :aria-selected="createMode === 'cloud' ? 'true' : 'false'"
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
              type="button"
              role="tab"
              :aria-selected="createMode === 'local' ? 'true' : 'false'"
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

          <template v-if="effectiveMode === 'cloud'">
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
                    <span class="lp-choice__desc">Select an unclaimed workspace repo or enter <span class="mono">owner/repo</span> from GitHub.</span>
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
                    @click="selectWorkspaceRepo(repo)"
                  >
                    <GitBranch :size="14" class="lp-row__icon lp-row__icon--accent" aria-hidden="true" />
                    <span class="lp-row__text">
                      <span class="lp-row__name mono">{{ repo.name || repo.ref }}</span>
                      <span class="lp-row__path">{{ repo.connectionRef || 'workspace repository' }}</span>
                    </span>
                    <span class="lp-tag">Unclaimed</span>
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
                      <span class="lp-row__name">Register &amp; import <span class="mono">{{ inlineGitCandidate.fullName }}</span></span>
                      <span class="lp-row__path">Creates existing-only repo via {{ activeConnection?.name }}</span>
                    </span>
                  </button>
                </div>

                <p v-else class="lp-sub-hint">
                  No unclaimed repositories match.
                  <template v-if="activeConnection">Paste <span class="mono">owner/repo</span> or a GitHub URL above to import directly.</template>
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
                  Import an unclaimed GitHub repository (or paste <span class="mono">owner/repo</span> to register it inline), or upload a local folder / code files in automatic 100-file batches (256 KiB per text file, 25 MiB per binary file).
                </p>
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
          </template>

          <template v-else-if="catalog">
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
          </template>

          <div v-else class="lp-empty" data-local-edge-empty>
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

        <footer class="lp-foot" :class="{ 'lp-foot--split': isEditing || Boolean(cloudFootHint) }">
          <button
            v-if="isEditing"
            type="button"
            class="lp-pill lp-pill--danger"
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
              class="lp-pill"
              :disabled="busy"
              @click="stepBackFromCloudSubView"
            >
              Back
            </button>
            <button
              v-else
              type="button"
              class="lp-pill"
              :disabled="busy"
              @click="requestClose"
            >
              Cancel
            </button>

            <button
              v-if="showStartBlank"
              type="button"
              class="lp-pill"
              :disabled="busy"
              data-start-blank-trigger
              @click="startBlankCloud"
            >
              Start blank
            </button>
            <button
              v-else-if="effectiveMode === 'cloud' && !isCloudSubView"
              type="button"
              class="lp-pill lp-pill--primary"
              :disabled="busy || !cloudDisplayName.trim()"
              data-cloud-project-submit
              @click="saveHosted"
            >
              <Loader2 v-if="saving" :size="13" class="k-spin" aria-hidden="true" />
              <span>{{ cloudSubmitLabel }}</span>
            </button>
            <button
              v-else-if="effectiveMode === 'local' && (dirs.length || isEditing)"
              type="button"
              class="lp-pill lp-pill--primary"
              :disabled="busy || !dirs.length"
              @click="save"
            >
              <Loader2 v-if="saving" :size="13" class="k-spin" aria-hidden="true" />
              <span>{{ saving ? 'Saving…' : (isEditing ? 'Save' : 'Create Project') }}</span>
            </button>
          </div>
        </footer>
      </div>
    </div>

    <FolderPathPickerModal
      v-if="catalog"
      :open="pickerOpen"
      :browse-supported="true"
      :browse="(path) => client.browseFolders(agentName, path)"
      :existing-paths="dirs.map(d => d.path)"
      @select="onPickFolder"
      @close="pickerOpen = false"
    />
  </Teleport>
</template>
