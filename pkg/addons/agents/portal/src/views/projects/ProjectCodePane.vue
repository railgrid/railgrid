<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  Download,
  FileText,
  FolderOpen,
  FolderUp,
  ListTree,
  Loader2,
  Maximize2,
  Minimize2,
  MoreVertical,
  RefreshCw,
  Search,
  Upload,
  WrapText,
  X,
} from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import {
  acquireInertSiblings,
  isEscapeDismissEvent,
  restoreFocusTarget,
  trapTabInContainer,
} from '@portal/portalkit/focusTrap'
import { dragCarriesFiles } from '@portal/agentkit/attachmentDrag'
import {
  chunkProjectUploadFiles,
  encodeProjectUploadFile,
  extractDroppedProjectFiles,
  formatOversizedUploadError,
  prepareProjectUploadFiles,
  validatePreparedProjectUpload,
  type PreparedUploadFile,
} from '@portal/agentkit/projectUpload'
import type { ApiClient } from '../../api'
import type { CodeFileOpenRequest } from '../../types'
import {
  getProjectView,
  listProjectFiles,
  readProjectFile,
  readProjectFileBlob,
  readProjectFileVersion,
  uploadProjectFiles,
  type ProjectFileEntry,
  type ProjectFileOwnership,
} from '../../projectsApi'
import CodeFileIcon from './CodeFileIcon.vue'
import { highlightCodeLines } from './codeHighlight'
import {
  ancestorDirs,
  buildCodeTree,
  flattenCodeTree,
  pickDefaultCodeFile,
} from './codeTree'

const props = defineProps<{ api: ApiClient; projectName: string; active?: boolean; refreshTick?: number; openRequest?: CodeFileOpenRequest | null }>()

const loading = ref(false)
const fileLoading = ref(false)
const error = ref('')
const fileError = ref('')
const files = ref<ProjectFileEntry[]>([])
const filesTruncated = ref(false)
const filesLimit = ref<number | undefined>(undefined)
const workspaceScope = ref<'closure' | 'workspace'>('closure')
const projectPath = ref('.')
const projectHasIncludePaths = ref(false)
const viewLoadedForProject = ref('')
const selectedPath = ref('')
const IMAGE_PREVIEW_EXTS = new Set(['png', 'jpg', 'jpeg', 'gif', 'webp', 'avif', 'bmp', 'ico'])

function isImagePreviewPath(filePath: string): boolean {
  const dot = filePath.lastIndexOf('.')
  if (dot < 0 || dot === filePath.length - 1) return false
  return IMAGE_PREVIEW_EXTS.has(filePath.slice(dot + 1).toLowerCase())
}

const fileContent = ref('')
const fileBinary = ref(false)
const fileIsImage = ref(false)
const imageUrl = ref('')
const imageDimensions = ref<{ width: number; height: number } | null>(null)
const imageActualSize = ref(false)
const imageLoadFailed = ref(false)
const fileTruncated = ref(false)
const fileSize = ref<number | undefined>(undefined)

const sidebarOpen = ref(true)
const rootExpanded = ref(true)
const expandedDirs = ref<Set<string>>(new Set())
const focusedTreePath = ref('')
const wordWrap = ref(true)

const menuOpen = ref(false)
const copiedKind = ref<'' | 'content' | 'path'>('')
const quickOpen = ref(false)
const quickBackdropRef = ref<HTMLElement | null>(null)
const quickDialogRef = ref<HTMLElement | null>(null)
let previousQuickFocus: HTMLElement | null = null
let releaseQuickInert: (() => void) | null = null

function clearQuickInert(): void {
  releaseQuickInert?.()
  releaseQuickInert = null
}
const quickQuery = ref('')
const quickIndex = ref(0)

const headerActionsRef = ref<HTMLElement | null>(null)
const scrollerRef = ref<HTMLElement | null>(null)
const highlightRange = ref<{ path: string; startLine: number; endLine: number } | null>(null)
const pendingOpenRequest = ref<CodeFileOpenRequest | null>(null)
const pendingScrollLine = ref<number | null>(null)
let lastHandledOpenNonce = 0
const quickInputRef = ref<HTMLInputElement | null>(null)
const treeElRef = ref<HTMLElement | null>(null)
const uploadFilesInputRef = ref<HTMLInputElement | null>(null)
const uploadFolderInputRef = ref<HTMLInputElement | null>(null)

const uploadBusy = ref(false)
const uploadStatus = ref('')
const uploadNotice = ref<{ tone: 'ok' | 'error'; message: string } | null>(null)
const uploadMenuOpen = ref(false)
const dropTargetDir = ref<string | null>(null)
const uploadConflict = ref<{
  targetDir: string
  files: PreparedUploadFile[]
  existingPaths: string[]
  skippedIgnored: number
} | null>(null)
let dragDepth = 0
const uploadMenuRef = ref<HTMLElement | null>(null)

let listSerial = 0
let viewSerial = 0
let readSerial = 0
let imageAbortController: AbortController | null = null
let copyResetTimer: ReturnType<typeof setTimeout> | undefined

function clearImagePreview(): void {
  if (imageAbortController) {
    imageAbortController.abort()
    imageAbortController = null
  }
  if (imageUrl.value && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
    URL.revokeObjectURL(imageUrl.value)
  }
  imageUrl.value = ''
  imageDimensions.value = null
  imageActualSize.value = false
  imageLoadFailed.value = false
}

function onImageLoad(event: Event): void {
  const img = event.target as HTMLImageElement | null
  if (img && img.naturalWidth > 0 && img.naturalHeight > 0) {
    imageDimensions.value = { width: img.naturalWidth, height: img.naturalHeight }
  }
}

function onImageError(): void {
  imageLoadFailed.value = true
}

const tree = computed(() => buildCodeTree(files.value))
const treeRows = computed(() => rootExpanded.value ? flattenCodeTree(tree.value, expandedDirs.value) : [])
const highlightedLines = computed(() =>
  selectedPath.value && !fileBinary.value ? highlightCodeLines(fileContent.value, selectedPath.value) : [],
)

const showScopeToggle = computed(() =>
  workspaceScope.value === 'workspace'
  || (projectPath.value && projectPath.value !== '.')
  || projectHasIncludePaths.value
  || files.value.some(f => f.ownership === 'shared' || f.ownership === 'sibling' || f.ownership === 'workspace'),
)

const selectedFileEntry = computed(() =>
  selectedPath.value ? files.value.find(f => f.path === selectedPath.value) ?? null : null,
)

const selectedOwnership = computed<ProjectFileOwnership | ''>(() =>
  selectedFileEntry.value?.ownership ?? '',
)

function fileOwnershipLabel(entry?: { ownership?: ProjectFileOwnership; ownerProject?: string } | null): string {
  if (!entry?.ownership || entry.ownership === 'owned') return ''
  if (entry.ownership === 'shared') return 'shared'
  if (entry.ownership === 'sibling') return entry.ownerProject ? entry.ownerProject : 'sibling'
  if (entry.ownership === 'workspace') return 'repo'
  return ''
}

const defaultUploadDir = computed(() =>
  projectPath.value && projectPath.value !== '.' ? projectPath.value.replace(/^\/+|\/+$/g, '') : '',
)

function isReadOnlyEntry(entry?: { ownership?: ProjectFileOwnership } | null): boolean {
  return entry?.ownership === 'sibling' || entry?.ownership === 'workspace'
}

function isDirWritable(dirPath: string): boolean {
  const clean = dirPath.replace(/^\/+|\/+$/g, '')
  const own = defaultUploadDir.value
  if (!clean) return own === ''
  if (own && (clean === own || clean.startsWith(`${own}/`))) return true
  if (own && own.startsWith(`${clean}/`)) return false
  const prefix = `${clean}/`
  const descendants = files.value.filter(f => f.path.startsWith(prefix))
  if (descendants.length === 0) return own === ''
  return descendants.every(f => !isReadOnlyEntry(f))
}

function setWorkspaceScope(next: 'closure' | 'workspace'): void {
  if (workspaceScope.value === next) return
  workspaceScope.value = next
  void loadFiles({ skipView: true })
}

const breadcrumbDirs = computed(() => {
  if (!selectedPath.value) return [] as Array<{ name: string; path: string }>
  const parts = selectedPath.value.split('/').filter(Boolean)
  const out: Array<{ name: string; path: string }> = []
  let acc = ''
  for (let i = 0; i < parts.length - 1; i++) {
    acc = acc ? `${acc}/${parts[i]}` : parts[i]
    out.push({ name: parts[i], path: acc })
  }
  return out
})

const leafName = computed(() => {
  if (!selectedPath.value) return ''
  const parts = selectedPath.value.split('/').filter(Boolean)
  return parts[parts.length - 1] ?? selectedPath.value
})

const quickResults = computed(() => {
  const q = quickQuery.value.trim().toLowerCase()
  const sorted = [...files.value].sort((a, b) => a.path.localeCompare(b.path, undefined, { sensitivity: 'base' }))
  if (!q) return sorted
  return sorted.filter(f => f.path.toLowerCase().includes(q))
})

function expandAncestors(filePath: string): void {
  const dirs = ancestorDirs(filePath)
  if (dirs.length === 0) return
  const next = new Set(expandedDirs.value)
  for (const dir of dirs) next.add(dir)
  expandedDirs.value = next
}

function toggleDir(dirPath: string): void {
  const next = new Set(expandedDirs.value)
  if (next.has(dirPath)) next.delete(dirPath)
  else next.add(dirPath)
  expandedDirs.value = next
}

function revealInSidebar(dirPath = ''): void {
  sidebarOpen.value = true
  rootExpanded.value = true
  if (!dirPath) return
  const next = new Set(expandedDirs.value)
  for (const ancestor of ancestorDirs(dirPath)) next.add(ancestor)
  next.add(dirPath)
  expandedDirs.value = next
  focusedTreePath.value = dirPath
}

function isLineHighlighted(lineNum: number): boolean {
  const range = highlightRange.value
  if (!range || range.path !== selectedPath.value) return false
  return lineNum >= range.startLine && lineNum <= range.endLine
}

async function scrollToHighlightedLine(startLine: number): Promise<void> {
  await nextTick()
  const el = scrollerRef.value?.querySelector<HTMLElement>(`[data-line="${startLine}"]`)
  el?.scrollIntoView?.({ block: 'center', behavior: 'smooth' })
}

async function applyOpenRequest(req: CodeFileOpenRequest): Promise<void> {
  if (!req.path) return
  pendingOpenRequest.value = null
  const range = req.startLine && req.startLine > 0
    ? { path: req.path, startLine: req.startLine, endLine: req.endLine && req.endLine >= req.startLine ? req.endLine : req.startLine }
    : null
  highlightRange.value = range
  pendingScrollLine.value = range ? range.startLine : null
  await selectFile(req.path, { preserveMenu: false, preserveHighlight: true })
}

async function selectFile(path: string, opts: { preserveMenu?: boolean; preserveHighlight?: boolean } = {}): Promise<void> {
  if (!path || !props.projectName) return
  const targetProject = props.projectName
  const serial = ++readSerial
  const scrollTarget = opts.preserveHighlight && pendingScrollLine.value !== null && highlightRange.value?.path === path
    ? pendingScrollLine.value
    : null
  if (!opts.preserveHighlight) {
    highlightRange.value = null
    pendingScrollLine.value = null
  }
  if (!opts.preserveHighlight && !opts.preserveMenu) {
    pendingOpenRequest.value = null
  }
  selectedPath.value = path
  focusedTreePath.value = path
  fileError.value = ''
  fileLoading.value = true
  fileBinary.value = false
  fileIsImage.value = false
  fileTruncated.value = false
  clearImagePreview()
  fileSize.value = files.value.find(f => f.path === path)?.size
  rootExpanded.value = true
  expandAncestors(path)
  if (!opts.preserveMenu) menuOpen.value = false

  if (isImagePreviewPath(path)) {
    fileIsImage.value = true
    fileContent.value = ''
    const controller = new AbortController()
    imageAbortController = controller
    try {
      const res = await readProjectFileBlob(props.api.ctx, targetProject, path, controller.signal)
      if (serial !== readSerial || props.projectName !== targetProject) return
      if (imageAbortController === controller) imageAbortController = null
      fileSize.value = res.size
      imageUrl.value = URL.createObjectURL(res.blob)
    } catch (err) {
      if (imageAbortController === controller) imageAbortController = null
      if (serial !== readSerial || props.projectName !== targetProject) return
      if ((err as { name?: string } | null)?.name === 'AbortError') return
      fileError.value = err instanceof Error ? err.message : `Could not load ${path}.`
    } finally {
      if (serial === readSerial && props.projectName === targetProject) {
        fileLoading.value = false
      }
    }
    return
  }

  try {
    const res = await readProjectFile(props.api.ctx, targetProject, path)
    if (serial !== readSerial || props.projectName !== targetProject) return
    fileBinary.value = Boolean(res.binary)
    fileTruncated.value = Boolean(res.truncated)
    if (typeof res.size === 'number') fileSize.value = res.size
    fileContent.value = res.binary ? '' : (res.content ?? '')
    if (!res.binary && scrollTarget !== null && highlightRange.value?.path === path) {
      pendingScrollLine.value = null
      void scrollToHighlightedLine(scrollTarget)
    }
  } catch (err) {
    if (serial !== readSerial || props.projectName !== targetProject) return
    fileContent.value = ''
    fileError.value = err instanceof Error ? err.message : `Could not read ${path}.`
  } finally {
    if (serial === readSerial && props.projectName === targetProject) {
      fileLoading.value = false
    }
  }
}

async function loadFiles(opts: { skipView?: boolean } = {}): Promise<void> {
  if (!props.projectName) return
  const targetProject = props.projectName
  const serial = ++listSerial
  const startedPendingNonce = pendingOpenRequest.value?.nonce ?? 0
  loading.value = true
  error.value = ''

  try {
    const shouldFetchView = !opts.skipView
    const currentViewSerial = shouldFetchView ? ++viewSerial : 0
    const scopeOpt = workspaceScope.value === 'workspace' ? { scope: 'workspace' as const } : undefined
    const [res, viewRes] = await Promise.all([
      scopeOpt ? listProjectFiles(props.api.ctx, targetProject, scopeOpt) : listProjectFiles(props.api.ctx, targetProject),
      shouldFetchView ? getProjectView(props.api.ctx, targetProject).catch(() => null) : Promise.resolve(null),
    ])
    if (shouldFetchView && currentViewSerial === viewSerial && props.projectName === targetProject) {
      if (viewRes) {
        projectPath.value = viewRes.repository?.path?.trim() || '.'
        projectHasIncludePaths.value = Boolean(viewRes.repository?.includePaths?.length)
        viewLoadedForProject.value = targetProject
      } else {
        viewLoadedForProject.value = ''
      }
    }
    if (serial !== listSerial || props.projectName !== targetProject) return
    filesTruncated.value = Boolean(res.truncated)
    filesLimit.value = typeof res.limit === 'number' ? res.limit : undefined
    const nextFiles = (res.files ?? []).filter(f => !f.dir && f.path)
    files.value = nextFiles

    if (nextFiles.length === 0) {
      readSerial++
      selectedPath.value = ''
      fileContent.value = ''
      fileBinary.value = false
      fileIsImage.value = false
      clearImagePreview()
      fileTruncated.value = false
      fileError.value = ''
      return
    }

    const pending = pendingOpenRequest.value
    if (pending && nextFiles.some(f => f.path === pending.path)) {
      await applyOpenRequest(pending)
      return
    }
    if (pending && (workspaceScope.value === 'workspace' || !showScopeToggle.value)) {
      pendingOpenRequest.value = null
    }

    const currentStillExists = selectedPath.value && nextFiles.some(f => f.path === selectedPath.value)
    if (currentStillExists) {
      await selectFile(selectedPath.value, { preserveMenu: true, preserveHighlight: true })
    } else {
      const def = pickDefaultCodeFile(nextFiles, projectPath.value)
      if (def) await selectFile(def, { preserveMenu: true })
    }
  } catch (err) {
    if (serial !== listSerial || props.projectName !== targetProject) return
    error.value = err instanceof Error ? err.message : 'Code explorer unavailable.'
  } finally {
    if (serial === listSerial && props.projectName === targetProject) {
      loading.value = false
      const latePending = pendingOpenRequest.value
      if (latePending && props.active) {
        if (files.value.some(f => f.path === latePending.path)) {
          void applyOpenRequest(latePending)
        } else if (latePending.nonce !== startedPendingNonce) {
          void loadFiles({ skipView: true })
        } else if (workspaceScope.value === 'workspace' || !showScopeToggle.value) {
          pendingOpenRequest.value = null
        }
      }
    }
  }
}

function closeActiveFile(): void {
  readSerial++
  highlightRange.value = null
  pendingScrollLine.value = null
  selectedPath.value = ''
  fileContent.value = ''
  fileError.value = ''
  fileBinary.value = false
  fileIsImage.value = false
  clearImagePreview()
  fileTruncated.value = false
  fileLoading.value = false
  menuOpen.value = false
}

async function openQuickPicker(): Promise<void> {
  menuOpen.value = false
  quickQuery.value = ''
  quickIndex.value = 0
  if (quickOpen.value) return
  previousQuickFocus = typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
    ? document.activeElement
    : null
  quickOpen.value = true
  await nextTick()
  if (!quickOpen.value) return
  clearQuickInert()
  releaseQuickInert = acquireInertSiblings(quickBackdropRef.value)
  quickInputRef.value?.focus()
}

function closeQuickPicker(): void {
  quickOpen.value = false
  clearQuickInert()
  const target = previousQuickFocus
  previousQuickFocus = null
  void nextTick(() => restoreFocusTarget(target))
}

async function pickQuickFile(path: string): Promise<void> {
  closeQuickPicker()
  await selectFile(path)
}

function handleQuickKeydown(event: KeyboardEvent): void {
  if (event.key === 'Tab') {
    trapTabInContainer(event, quickDialogRef.value)
    return
  }
  const list = quickResults.value
  if (isEscapeDismissEvent(event)) {
    event.preventDefault()
    closeQuickPicker()
    return
  }
  if (list.length === 0) return
  if (event.key === 'ArrowDown') {
    event.preventDefault()
    quickIndex.value = (quickIndex.value + 1) % list.length
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    quickIndex.value = (quickIndex.value - 1 + list.length) % list.length
  } else if (event.key === 'Enter') {
    event.preventDefault()
    const item = list[Math.min(quickIndex.value, list.length - 1)]
    if (item) void pickQuickFile(item.path)
  }
}

function focusTreeRow(path: string): void {
  focusedTreePath.value = path
  void nextTick(() => {
    const buttons = treeElRef.value?.querySelectorAll<HTMLButtonElement>('[data-tree-path]')
    if (!buttons) return
    for (const btn of buttons) {
      if (btn.dataset.treePath === path) {
        btn.focus()
        break
      }
    }
  })
}

function handleTreeKeydown(event: KeyboardEvent): void {
  const rows = treeRows.value
  if (rows.length === 0) return
  const currentIdx = Math.max(0, rows.findIndex(r => r.node.path === (focusedTreePath.value || selectedPath.value)))
  const current = rows[currentIdx]
  if (!current) return

  if (event.key === 'ArrowDown') {
    event.preventDefault()
    const next = rows[Math.min(rows.length - 1, currentIdx + 1)]
    if (next) focusTreeRow(next.node.path)
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    const prev = rows[Math.max(0, currentIdx - 1)]
    if (prev) focusTreeRow(prev.node.path)
  } else if (event.key === 'ArrowRight' && current.node.dir) {
    event.preventDefault()
    if (!expandedDirs.value.has(current.node.path)) {
      toggleDir(current.node.path)
    } else if (current.node.children.length > 0) {
      focusTreeRow(current.node.children[0].path)
    }
  } else if (event.key === 'ArrowLeft') {
    event.preventDefault()
    if (current.node.dir && expandedDirs.value.has(current.node.path)) {
      toggleDir(current.node.path)
    } else if (current.parentPath) {
      focusTreeRow(current.parentPath)
    }
  } else if (event.key === 'Enter' || event.key === ' ') {
    event.preventDefault()
    if (current.node.dir) toggleDir(current.node.path)
    else void selectFile(current.node.path)
  }
}

function setCopiedFeedback(kind: 'content' | 'path'): void {
  copiedKind.value = kind
  if (copyResetTimer) clearTimeout(copyResetTimer)
  copyResetTimer = setTimeout(() => { copiedKind.value = '' }, 1600)
}

async function copyFileContents(): Promise<void> {
  if (!selectedPath.value || fileBinary.value || fileIsImage.value) return
  try {
    await navigator.clipboard.writeText(fileContent.value)
    setCopiedFeedback('content')
  } catch {
    // Ignore clipboard failure silently in restricted environments.
  } finally {
    menuOpen.value = false
  }
}

async function copyFilePath(): Promise<void> {
  if (!selectedPath.value) return
  try {
    await navigator.clipboard.writeText(selectedPath.value)
    setCopiedFeedback('path')
  } catch {
    // Ignore clipboard failure silently in restricted environments.
  } finally {
    menuOpen.value = false
  }
}

function formatBytes(size?: number): string {
  if (typeof size !== 'number' || !Number.isFinite(size) || size < 0) return ''
  if (size < 1024) return `${size} B`
  if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KiB`
  return `${(size / (1024 * 1024)).toFixed(1)} MiB`
}

function splitPathParts(path: string): { name: string; dir: string } {
  const idx = path.lastIndexOf('/')
  if (idx === -1) return { name: path, dir: '' }
  return { name: path.slice(idx + 1), dir: path.slice(0, idx) }
}

function joinTargetPath(dir: string, relPath: string): string {
  const cleanDir = dir.replace(/^\/+|\/+$/g, '')
  return cleanDir ? `${cleanDir}/${relPath}` : relPath
}

function triggerUploadFiles(): void {
  uploadMenuOpen.value = false
  if (uploadBusy.value) return
  uploadFilesInputRef.value?.click()
}

function triggerUploadFolder(): void {
  uploadMenuOpen.value = false
  if (uploadBusy.value) return
  uploadFolderInputRef.value?.click()
}

async function onUploadInputChange(event: Event, isFolder: boolean): Promise<void> {
  const input = event.target as HTMLInputElement | null
  const list = input?.files
  if (!list || !list.length) return
  const candidates = Array.from(list).map(file => ({
    file,
    relativePath: (file as File & { webkitRelativePath?: string }).webkitRelativePath || file.name,
  }))
  if (input) input.value = ''
  await runUploadCandidates(candidates, defaultUploadDir.value, isFolder)
}

function onDropzoneDragEnter(event: DragEvent, targetDir = defaultUploadDir.value): void {
  if (!dragCarriesFiles(event) || uploadBusy.value) return
  event.preventDefault()
  if (!isDirWritable(targetDir)) {
    if (event.dataTransfer) event.dataTransfer.dropEffect = 'none'
    dropTargetDir.value = null
    return
  }
  dragDepth += 1
  dropTargetDir.value = targetDir
}

function onDropzoneDragOver(event: DragEvent, targetDir = defaultUploadDir.value): void {
  if (!dragCarriesFiles(event) || uploadBusy.value) return
  event.preventDefault()
  if (!isDirWritable(targetDir)) {
    if (event.dataTransfer) event.dataTransfer.dropEffect = 'none'
    dropTargetDir.value = null
    return
  }
  if (event.dataTransfer) event.dataTransfer.dropEffect = 'copy'
  dropTargetDir.value = targetDir
}

function onDropzoneDragLeave(): void {
  dragDepth = Math.max(0, dragDepth - 1)
  if (dragDepth === 0) dropTargetDir.value = null
}

async function onDropzoneDrop(event: DragEvent, targetDir = defaultUploadDir.value): Promise<void> {
  if (!dragCarriesFiles(event) || uploadBusy.value) return
  event.preventDefault()
  dragDepth = 0
  dropTargetDir.value = null
  if (!isDirWritable(targetDir)) {
    uploadNotice.value = {
      tone: 'error',
      message: `Cannot upload into read-only directory ${targetDir || '/'}.`,
    }
    return
  }
  const { files: dropped, hasDirectories } = await extractDroppedProjectFiles(event.dataTransfer)
  await runUploadCandidates(dropped, targetDir, hasDirectories)
}

async function executeUploadBatches(
  entries: readonly PreparedUploadFile[],
  targetDir: string,
  overwrite: boolean,
  existingPaths: readonly string[],
  skippedIgnored: number,
): Promise<void> {
  const targetProject = props.projectName
  if (!targetProject || !entries.length) {
    uploadConflict.value = null
    return
  }
  uploadBusy.value = true
  uploadNotice.value = null
  uploadStatus.value = ''
  const batches = chunkProjectUploadFiles(entries)
  let failedBatchIndex = 0
  try {
    let expectedVersions: Record<string, string> | undefined
    if (overwrite && existingPaths.length > 0) {
      expectedVersions = {}
      const byPath = new Map(files.value.map(f => [f.path, f.version]))
      for (const fullPath of existingPaths) {
        const known = byPath.get(fullPath)
        if (known) {
          expectedVersions[fullPath] = known
        } else {
          const read = await readProjectFile(props.api.ctx, targetProject, fullPath)
          if (read.version) {
            expectedVersions[fullPath] = read.version
          } else {
            const rawVersion = await readProjectFileVersion(props.api.ctx, targetProject, fullPath)
            if (rawVersion) expectedVersions[fullPath] = rawVersion
          }
        }
      }
    }

    let uploaded = 0
    for (let i = 0; i < batches.length; i++) {
      failedBatchIndex = i
      const batch = batches[i]
      uploadStatus.value = batches.length > 1
        ? `Uploading batch ${i + 1}/${batches.length}…`
        : `Uploading ${batch.length} ${batch.length === 1 ? 'file' : 'files'}…`
      const encoded = await Promise.all(batch.map(encodeProjectUploadFile))
      const batchVersions: Record<string, string> = {}
      if (overwrite && expectedVersions) {
        for (const item of batch) {
          const fullPath = joinTargetPath(targetDir, item.path)
          if (expectedVersions[fullPath]) batchVersions[fullPath] = expectedVersions[fullPath]
        }
      }
      await uploadProjectFiles(props.api.ctx, targetProject, {
        ...(targetDir ? { dir: targetDir } : {}),
        ...(overwrite && Object.keys(batchVersions).length ? { overwrite: true, expectedVersions: batchVersions } : {}),
        files: encoded,
      })
      uploaded += batch.length
    }
    uploadConflict.value = null
    const skipNote = skippedIgnored > 0 ? ` · skipped ${skippedIgnored} ignored` : ''
    const whereNote = targetDir ? ` into ${targetDir}/` : ''
    uploadNotice.value = {
      tone: 'ok',
      message: `Uploaded ${uploaded} ${uploaded === 1 ? 'file' : 'files'}${whereNote}${skipNote}.`,
    }
    await loadFiles()
    if (!selectedPath.value && entries.length > 0) {
      await selectFile(joinTargetPath(targetDir, entries[0].path), { preserveMenu: true })
    }
  } catch (err) {
    const status = (err as { status?: number } | null)?.status
    const conflict = (err as { conflict?: { code?: string; changedFiles?: string[] } } | null)?.conflict
    if (!overwrite && status === 409 && conflict?.code === 'target_exists') {
      const remaining = batches.slice(failedBatchIndex).flat()
      await loadFiles()
      const existingSet = new Set(files.value.map(f => f.path))
      const refreshed = remaining
        .map(e => joinTargetPath(targetDir, e.path))
        .filter(p => existingSet.has(p))
      uploadConflict.value = {
        targetDir,
        files: remaining,
        existingPaths: refreshed.length
          ? refreshed
          : (conflict.changedFiles?.length ? conflict.changedFiles : remaining.map(e => joinTargetPath(targetDir, e.path))),
        skippedIgnored,
      }
      return
    }
    uploadNotice.value = {
      tone: 'error',
      message: err instanceof Error ? err.message : 'Upload failed.',
    }
  } finally {
    uploadBusy.value = false
    uploadStatus.value = ''
  }
}

async function runUploadCandidates(
  candidates: ReadonlyArray<{ file: File; relativePath?: string }>,
  targetDir = '',
  stripSingleRootDir = false,
): Promise<void> {
  if (!candidates.length || uploadBusy.value) return
  const prepared = await validatePreparedProjectUpload(
    prepareProjectUploadFiles(candidates, { stripSingleRootDir }),
  )
  if (prepared.oversized.length > 0) {
    uploadNotice.value = {
      tone: 'error',
      message: formatOversizedUploadError(prepared.oversized),
    }
    return
  }
  if (!prepared.files.length) {
    uploadNotice.value = {
      tone: 'error',
      message: prepared.skippedIgnored > 0
        ? 'No source files remained after skipping ignored folders (.git, node_modules, dist).'
        : 'Select at least one file to upload.',
    }
    return
  }
  const existingSet = new Set(files.value.map(f => f.path))
  const existingPaths = prepared.files
    .map(entry => joinTargetPath(targetDir, entry.path))
    .filter(fullPath => existingSet.has(fullPath))
  if (existingPaths.length > 0) {
    uploadConflict.value = {
      targetDir,
      files: prepared.files,
      existingPaths,
      skippedIgnored: prepared.skippedIgnored,
    }
    return
  }
  await executeUploadBatches(prepared.files, targetDir, false, [], prepared.skippedIgnored)
}

async function resolveConflictOverwrite(): Promise<void> {
  const pending = uploadConflict.value
  if (!pending || uploadBusy.value) return
  await executeUploadBatches(pending.files, pending.targetDir, true, pending.existingPaths, pending.skippedIgnored)
}

async function resolveConflictSkip(): Promise<void> {
  const pending = uploadConflict.value
  if (!pending || uploadBusy.value) return
  const existingSet = new Set(pending.existingPaths)
  const kept = pending.files.filter(entry => !existingSet.has(joinTargetPath(pending.targetDir, entry.path)))
  if (!kept.length) {
    uploadConflict.value = null
    uploadNotice.value = {
      tone: 'ok',
      message: 'Skipped all existing files; no changes uploaded.',
    }
    return
  }
  await executeUploadBatches(kept, pending.targetDir, false, [], pending.skippedIgnored)
}

function handleDocumentPointerDown(event: PointerEvent): void {
  const target = event.target as Node | null
  if (menuOpen.value && !(target && headerActionsRef.value?.contains(target))) {
    menuOpen.value = false
  }
  if (uploadMenuOpen.value && !(target && uploadMenuRef.value?.contains(target))) {
    uploadMenuOpen.value = false
  }
}

function handleDocumentKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape') {
    if (quickOpen.value) closeQuickPicker()
    else if (uploadMenuOpen.value) uploadMenuOpen.value = false
    else if (menuOpen.value) menuOpen.value = false
  }
}

watch(quickQuery, () => {
  quickIndex.value = 0
})

watch(() => props.projectName, () => {
  listSerial++
  viewSerial++
  readSerial++
  loading.value = false
  fileLoading.value = false
  files.value = []
  filesTruncated.value = false
  filesLimit.value = undefined
  workspaceScope.value = 'closure'
  projectPath.value = '.'
  projectHasIncludePaths.value = false
  viewLoadedForProject.value = ''
  selectedPath.value = ''
  fileContent.value = ''
  fileBinary.value = false
  fileIsImage.value = false
  clearImagePreview()
  fileTruncated.value = false
  fileSize.value = undefined
  fileError.value = ''
  error.value = ''
  expandedDirs.value = new Set()
  focusedTreePath.value = ''
  highlightRange.value = null
  pendingOpenRequest.value = null
  pendingScrollLine.value = null
  menuOpen.value = false
  uploadMenuOpen.value = false
  uploadConflict.value = null
  uploadNotice.value = null
  uploadStatus.value = ''
  dropTargetDir.value = null
  dragDepth = 0
  quickOpen.value = false
})

watch(() => props.openRequest, req => {
  if (!req || !req.path || req.nonce === lastHandledOpenNonce) return
  lastHandledOpenNonce = req.nonce
  pendingOpenRequest.value = req
  if (props.projectName && props.active && !loading.value) {
    if (files.value.some(f => f.path === req.path)) {
      void applyOpenRequest(req)
    } else {
      void loadFiles()
    }
  }
}, { immediate: true })

watch([() => props.projectName, () => props.active, () => props.refreshTick], ([name, active], prev) => {
  if (!name || !active) return
  if (!prev?.length && loading.value) return
  void loadFiles()
}, { immediate: true })

onMounted(() => {
  document.addEventListener('pointerdown', handleDocumentPointerDown, true)
  document.addEventListener('keydown', handleDocumentKeydown)
})

onBeforeUnmount(() => {
  clearQuickInert()
  clearImagePreview()
  if (copyResetTimer) clearTimeout(copyResetTimer)
  document.removeEventListener('pointerdown', handleDocumentPointerDown, true)
  document.removeEventListener('keydown', handleDocumentKeydown)
})
</script>

<template>
  <div class="agents-project-pane agents-code-workbench">
    <header class="agents-code-header">
      <nav v-if="selectedPath" class="agents-code-breadcrumb" aria-label="Open file path">
        <button
          type="button"
          class="agents-code-crumb"
          :title="projectName"
          @click="revealInSidebar()"
        >{{ projectName }}</button>
        <template v-for="dir in breadcrumbDirs" :key="dir.path">
          <ChevronRight :size="13" class="agents-code-crumb__sep" aria-hidden="true" />
          <button
            type="button"
            class="agents-code-crumb"
            :title="dir.path"
            @click="revealInSidebar(dir.path)"
          >{{ dir.name }}</button>
        </template>
        <ChevronRight :size="13" class="agents-code-crumb__sep" aria-hidden="true" />
        <span class="agents-code-breadcrumb__leaf" :title="selectedPath">
          <CodeFileIcon :name="leafName" :size="14" />
          <span>{{ leafName }}</span>
          <span
            v-if="fileOwnershipLabel(selectedFileEntry)"
            class="agents-code-owner-tag"
            :class="`is-${selectedOwnership}`"
            data-code-file-ownership
          >{{ fileOwnershipLabel(selectedFileEntry) }}</span>
          <span
            v-if="isReadOnlyEntry(selectedFileEntry)"
            class="agents-code-owner-tag"
            title="Read-only in this project view. Switch to the owning project to edit."
            data-code-file-readonly
          >read-only</span>
        </span>
      </nav>
      <div v-else class="agents-code-breadcrumb agents-code-breadcrumb--empty" />

      <div ref="headerActionsRef" class="agents-code-header__actions">
        <div ref="uploadMenuRef" class="agents-code-menu-wrap">
          <button
            type="button"
            class="agents-code-iconbtn agents-code-upload-btn"
            :class="{ 'is-active': uploadMenuOpen }"
            :disabled="uploadBusy || !projectName"
            title="Upload files or folder"
            aria-label="Upload files or folder"
            aria-haspopup="menu"
            :aria-expanded="uploadMenuOpen"
            data-code-upload-trigger
            @click="uploadMenuOpen = !uploadMenuOpen"
          >
            <Loader2 v-if="uploadBusy" :size="14" class="k-spin" aria-hidden="true" />
            <Upload v-else :size="14" :stroke-width="1.8" aria-hidden="true" />
            <span>{{ uploadBusy ? (uploadStatus || 'Uploading…') : 'Upload' }}</span>
          </button>

          <div v-if="uploadMenuOpen" class="agents-code-menu" role="menu">
            <button type="button" class="agents-code-menu__item" role="menuitem" @click="triggerUploadFiles">
              <Upload :size="14" aria-hidden="true" />
              <span>Upload files…</span>
            </button>
            <button type="button" class="agents-code-menu__item" role="menuitem" @click="triggerUploadFolder">
              <FolderUp :size="14" aria-hidden="true" />
              <span>Upload folder…</span>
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

        <div class="agents-code-menu-wrap">
          <button
            type="button"
            class="agents-code-iconbtn"
            :class="{ 'is-active': menuOpen }"
            title="File actions"
            aria-label="File actions"
            aria-haspopup="menu"
            :aria-expanded="menuOpen"
            @click="menuOpen = !menuOpen"
          >
            <MoreVertical :size="15" :stroke-width="1.8" aria-hidden="true" />
          </button>

          <div v-if="menuOpen" class="agents-code-menu" role="menu">
            <button
              type="button"
              class="agents-code-menu__item"
              role="menuitem"
              :disabled="!selectedPath || fileBinary || fileIsImage"
              @click="copyFileContents"
            >
              <Check v-if="copiedKind === 'content'" :size="14" aria-hidden="true" />
              <Copy v-else :size="14" aria-hidden="true" />
              <span>{{ copiedKind === 'content' ? 'Copied contents' : 'Copy file contents' }}</span>
            </button>
            <button
              type="button"
              class="agents-code-menu__item"
              role="menuitem"
              :disabled="!selectedPath"
              @click="copyFilePath"
            >
              <Check v-if="copiedKind === 'path'" :size="14" aria-hidden="true" />
              <Copy v-else :size="14" aria-hidden="true" />
              <span>{{ copiedKind === 'path' ? 'Copied path' : 'Copy file path' }}</span>
            </button>
            <button
              type="button"
              class="agents-code-menu__item"
              role="menuitem"
              @click="wordWrap = !wordWrap; menuOpen = false"
            >
              <WrapText :size="14" aria-hidden="true" />
              <span>Word wrap</span>
              <span class="agents-code-menu__meta">{{ wordWrap ? 'On' : 'Off' }}</span>
            </button>
            <button
              type="button"
              class="agents-code-menu__item"
              role="menuitem"
              :disabled="files.length === 0"
              @click="openQuickPicker"
            >
              <FileText :size="14" aria-hidden="true" />
              <span>Open file…</span>
            </button>
            <button
              v-if="selectedPath"
              type="button"
              class="agents-code-menu__item"
              role="menuitem"
              @click="closeActiveFile"
            >
              <X :size="14" aria-hidden="true" />
              <span>Close file</span>
            </button>
          </div>
        </div>

        <button
          type="button"
          class="agents-code-iconbtn"
          :disabled="loading"
          title="Refresh files"
          aria-label="Refresh files"
          @click="loadFiles()"
        >
          <RefreshCw :size="15" :class="{ 'k-spin': loading }" :stroke-width="1.8" aria-hidden="true" />
        </button>

        <button
          type="button"
          class="agents-code-iconbtn"
          :class="{ 'is-active': sidebarOpen }"
          title="Toggle sidebar"
          aria-label="Toggle sidebar"
          :aria-pressed="sidebarOpen"
          @click="sidebarOpen = !sidebarOpen"
        >
          <ListTree :size="15" :stroke-width="1.8" aria-hidden="true" />
        </button>
      </div>
    </header>

    <div v-if="uploadConflict" class="agents-code-conflict" role="alert" data-code-upload-conflict>
      <span class="agents-code-conflict__msg">
        <strong>{{ uploadConflict.existingPaths.length }} {{ uploadConflict.existingPaths.length === 1 ? 'file already exists' : 'files already exist' }}</strong>
        in {{ projectName }}. Replace using current versions?
      </span>
      <div class="agents-code-conflict__actions">
        <button type="button" class="k-btn k-btn--ghost" :disabled="uploadBusy" data-code-conflict-skip @click="resolveConflictSkip">
          Skip existing
        </button>
        <button type="button" class="k-btn k-btn--primary" :disabled="uploadBusy" data-code-conflict-overwrite @click="resolveConflictOverwrite">
          Overwrite ({{ uploadConflict.existingPaths.length }})
        </button>
      </div>
    </div>

    <div
      v-else-if="uploadNotice"
      class="agents-code-upload-notice"
      :class="`is-${uploadNotice.tone}`"
      role="status"
      aria-live="polite"
    >
      <span>{{ uploadNotice.message }}</span>
      <button type="button" class="agents-code-upload-notice__close" aria-label="Dismiss upload notice" @click="uploadNotice = null">
        <X :size="13" aria-hidden="true" />
      </button>
    </div>

    <div class="agents-code-split">
      <div class="agents-code-main">
        <div v-if="error && files.length === 0" class="agents-code-notice">
          <InlineNotification
            tone="warning"
            title="Code capability unavailable"
            :message="error"
            action-label="Retry"
            @action="loadFiles()"
          />
        </div>
        <div v-else-if="loading && files.length === 0" class="agents-project-state">
          <Loader2 class="k-spin" :size="18" aria-hidden="true" />
          <span>Loading workspace files…</span>
        </div>
        <div
          v-else-if="files.length === 0"
          class="agents-project-state agents-code-empty-drop"
          :class="{ 'is-dragover': dropTargetDir === defaultUploadDir }"
          data-code-empty-dropzone
          @dragenter="onDropzoneDragEnter($event, defaultUploadDir)"
          @dragover="onDropzoneDragOver($event, defaultUploadDir)"
          @dragleave="onDropzoneDragLeave"
          @drop="onDropzoneDrop($event, defaultUploadDir)"
        >
          <FolderUp :size="20" class="agents-code-empty-drop__icon" aria-hidden="true" />
          <span class="agents-code-empty-drop__title">No files in {{ projectName }} yet.</span>
          <span class="agents-code-empty-drop__desc">Drop a folder or code files here, upload directly, or ask the agent in chat.</span>
          <div class="agents-code-empty-drop__actions">
            <button type="button" class="k-btn k-btn--primary" :disabled="uploadBusy" @click="triggerUploadFolder">
              Upload folder
            </button>
            <button type="button" class="k-btn k-btn--ghost" :disabled="uploadBusy" @click="triggerUploadFiles">
              Upload files
            </button>
          </div>
        </div>
        <template v-else>
          <div v-if="error" class="agents-code-notice">
            <InlineNotification
              tone="warning"
              title="Could not refresh workspace files"
              :message="error"
              action-label="Retry"
              @action="loadFiles()"
            />
          </div>
          <div v-if="filesTruncated" class="agents-code-notice" data-code-files-truncated>
            <InlineNotification
              tone="warning"
              :message="filesLimit ? `File list truncated at ${filesLimit} entries.` : 'File list truncated; not all workspace files are shown.'"
            />
          </div>

          <div v-if="!selectedPath" class="agents-code-empty">
            <button
              type="button"
              class="agents-code-open-btn"
              @click="openQuickPicker"
            >Open File</button>
          </div>

          <div v-else-if="fileError" class="agents-code-notice">
            <InlineNotification
              tone="warning"
              title="Could not load file"
              :message="fileError"
              action-label="Retry"
              @action="selectFile(selectedPath)"
            />
          </div>

          <div v-else-if="fileIsImage" class="agents-code-image">
            <div v-if="fileLoading" class="agents-code-loading-bar" aria-label="Loading image" />
            <div v-if="imageLoadFailed" class="agents-code-binary">
              <CodeFileIcon :name="leafName" :size="24" />
              <div class="agents-code-binary__path">{{ selectedPath }}</div>
              <div class="agents-code-binary__meta">
                Could not preview image<template v-if="formatBytes(fileSize)"> · {{ formatBytes(fileSize) }}</template>
              </div>
              <a
                v-if="imageUrl"
                :href="imageUrl"
                :download="leafName"
                class="agents-code-image__btn"
              >
                <Download :size="13" aria-hidden="true" />
                <span>Download</span>
              </a>
            </div>
            <template v-else>
              <div class="agents-code-image__stage" :class="{ 'is-actual-size': imageActualSize }">
                <div v-if="imageUrl" class="agents-code-image__canvas">
                  <img
                    :src="imageUrl"
                    :alt="selectedPath"
                    class="agents-code-image__img"
                    @load="onImageLoad"
                    @error="onImageError"
                  />
                </div>
              </div>
              <footer v-if="imageUrl || fileSize !== undefined" class="agents-code-image__bar">
                <span class="agents-code-image__meta">
                  <template v-if="imageDimensions">{{ imageDimensions.width }} × {{ imageDimensions.height }}</template>
                  <template v-if="imageDimensions && formatBytes(fileSize)"> · </template>
                  <template v-if="formatBytes(fileSize)">{{ formatBytes(fileSize) }}</template>
                </span>
                <div class="agents-code-image__actions">
                  <button
                    v-if="imageDimensions"
                    type="button"
                    class="agents-code-image__btn"
                    :aria-pressed="imageActualSize"
                    @click="imageActualSize = !imageActualSize"
                  >
                    <Minimize2 v-if="imageActualSize" :size="13" aria-hidden="true" />
                    <Maximize2 v-else :size="13" aria-hidden="true" />
                    <span>{{ imageActualSize ? 'Fit' : '100%' }}</span>
                  </button>
                  <a
                    v-if="imageUrl"
                    :href="imageUrl"
                    :download="leafName"
                    class="agents-code-image__btn"
                  >
                    <Download :size="13" aria-hidden="true" />
                    <span>Download</span>
                  </a>
                </div>
              </footer>
            </template>
          </div>

          <div v-else-if="fileBinary" class="agents-code-binary">
            <CodeFileIcon :name="leafName" :size="24" />
            <div class="agents-code-binary__path">{{ selectedPath }}</div>
            <div class="agents-code-binary__meta">
              Binary file preview omitted<template v-if="formatBytes(fileSize)"> · {{ formatBytes(fileSize) }}</template>
            </div>
          </div>

          <div v-else class="agents-code-editor">
            <div v-if="fileLoading" class="agents-code-loading-bar" aria-label="Loading file" />
            <div v-if="fileTruncated" class="agents-code-notice">
              <InlineNotification tone="warning" message="File preview truncated at 256 KiB." />
            </div>
            <div ref="scrollerRef" class="agents-code-scroller" :class="{ 'is-wrapped': wordWrap }">
              <div class="agents-code-lines" role="region" :aria-label="`Contents of ${selectedPath}`">
                <div
                  v-for="(lineHtml, idx) in highlightedLines"
                  :key="idx"
                  class="agents-code-line"
                  :class="{ 'is-highlighted': isLineHighlighted(idx + 1) }"
                  :data-line="idx + 1"
                >
                  <span class="agents-code-line__num" aria-hidden="true">{{ idx + 1 }}</span>
                  <code class="agents-code-line__code" v-html="lineHtml || '\u200b'" />
                </div>
              </div>
            </div>
          </div>
        </template>
      </div>

      <aside
        class="agents-code-sidebar"
        :class="{ 'is-collapsed': !sidebarOpen, 'is-dragover': dropTargetDir !== null }"
        :aria-hidden="!sidebarOpen"
        :inert="!sidebarOpen"
        @dragenter="onDropzoneDragEnter($event, defaultUploadDir)"
        @dragover="onDropzoneDragOver($event, defaultUploadDir)"
        @dragleave="onDropzoneDragLeave"
        @drop="onDropzoneDrop($event, defaultUploadDir)"
      >
        <div class="agents-code-sidebar__inner">
          <div class="agents-code-sidebar__head">
            <span class="agents-code-sidebar__title">Files</span>
            <div v-if="showScopeToggle" class="agents-code-scope-toggle" role="group" aria-label="File tree scope" data-code-scope-toggle>
              <button
                type="button"
                class="agents-code-scope-toggle__btn"
                :class="{ 'is-active': workspaceScope === 'closure' }"
                :aria-pressed="workspaceScope === 'closure'"
                data-code-scope-closure
                @click="setWorkspaceScope('closure')"
              >Project</button>
              <button
                type="button"
                class="agents-code-scope-toggle__btn"
                :class="{ 'is-active': workspaceScope === 'workspace' }"
                :aria-pressed="workspaceScope === 'workspace'"
                data-code-scope-workspace
                @click="setWorkspaceScope('workspace')"
              >Full repo</button>
            </div>
            <button
              type="button"
              class="agents-code-iconbtn agents-code-iconbtn--sm"
              :disabled="loading"
              title="Refresh workspace files"
              aria-label="Refresh workspace files"
              @click="loadFiles()"
            >
              <RefreshCw :size="13" :class="{ 'k-spin': loading }" :stroke-width="1.8" aria-hidden="true" />
            </button>
          </div>

          <button
            type="button"
            class="agents-code-tree-root"
            :aria-expanded="rootExpanded"
            @click="rootExpanded = !rootExpanded"
          >
            <ChevronDown v-if="rootExpanded" :size="13" class="agents-code-tree-root__chev" aria-hidden="true" />
            <ChevronRight v-else :size="13" class="agents-code-tree-root__chev" aria-hidden="true" />
            <FolderOpen v-if="rootExpanded" :size="15" class="agents-code-tree-root__folder" aria-hidden="true" />
            <CodeFileIcon v-else :name="projectName" dir :size="15" />
            <span class="agents-code-tree-root__name">{{ projectName }}</span>
          </button>

          <div
            ref="treeElRef"
            class="agents-code-tree"
            role="tree"
            aria-label="Project source files"
            tabindex="0"
            @keydown="handleTreeKeydown"
          >
            <button
              v-for="row in treeRows"
              :key="row.node.path"
              type="button"
              role="treeitem"
              class="agents-code-tree-row"
              :class="{
                'is-dir': row.node.dir,
                'is-active': !row.node.dir && selectedPath === row.node.path,
                'is-focused': focusedTreePath === row.node.path,
                'is-drop-target': row.node.dir && dropTargetDir === row.node.path,
                'is-shared': !row.node.dir && row.node.ownership === 'shared',
                'is-sibling': !row.node.dir && row.node.ownership === 'sibling',
                'is-workspace': !row.node.dir && row.node.ownership === 'workspace',
              }"
              :style="{ paddingInlineStart: `${12 + row.depth * 14}px` }"
              :data-tree-path="row.node.path"
              :data-ownership="!row.node.dir ? (row.node.ownership || undefined) : undefined"
              :aria-expanded="row.node.dir ? expandedDirs.has(row.node.path) : undefined"
              :aria-selected="!row.node.dir && selectedPath === row.node.path"
              :title="row.node.ownerProject ? `${row.node.path} (owned by ${row.node.ownerProject})` : row.node.path"
              @dragenter.stop="row.node.dir && onDropzoneDragEnter($event, row.node.path)"
              @dragover.stop="row.node.dir && onDropzoneDragOver($event, row.node.path)"
              @drop.stop="row.node.dir && onDropzoneDrop($event, row.node.path)"
              @click="row.node.dir ? (focusedTreePath = row.node.path, toggleDir(row.node.path)) : selectFile(row.node.path)"
            >
              <CodeFileIcon
                :name="row.node.name"
                :dir="row.node.dir"
                :expanded="row.node.dir && expandedDirs.has(row.node.path)"
                :size="15"
              />
              <span class="agents-code-tree-row__name">{{ row.node.name }}</span>
              <span
                v-if="!row.node.dir && fileOwnershipLabel(row.node)"
                class="agents-code-owner-tag"
                :class="`is-${row.node.ownership}`"
              >{{ fileOwnershipLabel(row.node) }}</span>
            </button>
          </div>
        </div>
      </aside>
    </div>

    <div
      v-if="quickOpen"
      ref="quickBackdropRef"
      class="agents-code-quickopen-backdrop"
      @click.self="closeQuickPicker"
    >
      <div
        ref="quickDialogRef"
        class="agents-code-quickopen"
        role="dialog"
        aria-modal="true"
        aria-label="Open file"
        tabindex="-1"
        @keydown="handleQuickKeydown"
      >
        <div class="agents-code-quickopen__search">
          <Search :size="14" class="agents-code-quickopen__search-icon" aria-hidden="true" />
          <input
            ref="quickInputRef"
            v-model="quickQuery"
            type="text"
            class="agents-code-quickopen__input"
            placeholder="Search files by path…"
            aria-label="Search files by path"
          />
          <button
            type="button"
            class="agents-code-iconbtn agents-code-iconbtn--sm"
            aria-label="Close file picker"
            @click="closeQuickPicker"
          >
            <X :size="14" aria-hidden="true" />
          </button>
        </div>
        <div class="agents-code-quickopen__list" role="listbox">
          <button
            v-for="(item, idx) in quickResults"
            :key="item.path"
            type="button"
            role="option"
            class="agents-code-quickopen__item"
            :class="{ 'is-selected': idx === quickIndex }"
            :aria-selected="idx === quickIndex"
            @mouseenter="quickIndex = idx"
            @click="pickQuickFile(item.path)"
          >
            <CodeFileIcon
              :name="splitPathParts(item.path).name"
              :size="14"
            />
            <span class="agents-code-quickopen__name">{{ splitPathParts(item.path).name }}</span>
            <span v-if="splitPathParts(item.path).dir" class="agents-code-quickopen__dir">{{ splitPathParts(item.path).dir }}</span>
          </button>
          <div v-if="quickResults.length === 0" class="agents-code-quickopen__empty">
            No matching files
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
