<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  FileDiff,
  FileText,
  FolderOpen,
  GitBranch,
  ListTree,
  Loader2,
  MoreVertical,
  RefreshCw,
  Trash2,
  WrapText,
} from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import type { ApiClient } from '../api'
import { copyTextToClipboard } from '../threadActions'
import type {
  CodeFileOpenRequest,
  SessionWorkspaceGitStatus,
  WorkspaceFileEntry,
  WorkspaceGitDiff,
  WorkspaceGitFile,
  WorkspaceGitStatus,
} from '../types'
import CodeFileIcon from './projects/CodeFileIcon.vue'
import { parseUnifiedDiff } from './projects/codeDiff'
import { highlightCodeLines } from './projects/codeHighlight'
import {
  ancestorDirs,
  buildCodeTree,
  flattenCodeTree,
  type CodeTreeRow,
} from './projects/codeTree'
import { folderHasBranchChanges, resolveInitialDiffView } from '../edge-workspace-diff'

const props = defineProps<{
  api: ApiClient
  agent: string
  sessionId: string
  active?: boolean
  refreshToken?: number
  projectTitle?: string
  edgeName?: string
  openRequest?: CodeFileOpenRequest | null
  openDiffNonce?: number
}>()

const loading = ref(false)
const diffLoading = ref(false)
const fileLoading = ref(false)
const discarding = ref(false)
const error = ref('')
const diffError = ref('')
const fileError = ref('')

const status = ref<SessionWorkspaceGitStatus | null>(null)
const sidebarMode = ref<'changes' | 'files'>('changes')
const userPickedMode = ref(false)
const userPickedScope = ref(false)
const scope = ref<'working' | 'staged' | 'branch'>('working')

const selectedFolderID = ref('')
const selectedPath = ref('')
const diff = ref<WorkspaceGitDiff | null>(null)

const fileContent = ref('')
const fileBinary = ref(false)
const fileSize = ref<number | undefined>(undefined)
const fileTruncated = ref(false)

const dirEntries = ref<Record<string, WorkspaceFileEntry[]>>({})
const dirLoading = ref<Record<string, boolean>>({})
const dirTruncated = ref<Record<string, boolean>>({})
const expandedRoots = ref<Set<string>>(new Set())
const expandedFileDirs = ref<Set<string>>(new Set())
const expandedChangeDirs = ref<Set<string>>(new Set())

const rootRef = ref<HTMLElement | null>(null)
const sidebarOpen = ref(false)
const wordWrap = ref(false)
const menuOpen = ref(false)
const copiedKind = ref<'' | 'content' | 'path' | 'host' | 'branch'>('')
const headerActionsRef = ref<HTMLElement | null>(null)
const scrollerRef = ref<HTMLElement | null>(null)
const highlightRange = ref<{ folderId: string; path: string; startLine: number; endLine: number } | null>(null)
const pendingOpenRequest = ref<CodeFileOpenRequest | null>(null)
const pendingDiffRequest = ref(false)
const pendingScrollLine = ref<number | null>(null)
let lastHandledOpenNonce = 0
let lastHandledDiffNonce = 0

let statusSerial = 0
let diffSerial = 0
let readSerial = 0
let sessionGeneration = 0
let nextDirSerial = 0
const dirSerials = new Map<string, number>()
let prevRefreshToken: number | undefined
let prevActiveProp: boolean | undefined
let pendingBackgroundRefresh = false
let copyResetTimer: ReturnType<typeof setTimeout> | undefined

function dirKey(folderId: string, relPath: string): string {
  return `${folderId}::${relPath}`
}

function visibleFilesForFolder(folder: WorkspaceGitStatus): WorkspaceGitFile[] {
  const files = folder.files ?? []
  return scope.value === 'staged' ? files.filter(f => Boolean(f.staged)) : files
}

const folders = computed<WorkspaceGitStatus[]>(() => status.value?.folders ?? [])

const activeFolder = computed<WorkspaceGitStatus | null>(() => {
  const list = folders.value
  if (!list.length) return null
  return list.find(f => f.folderId === selectedFolderID.value) ?? list[0]
})

const totalWorkingChangedCount = computed(() =>
  folders.value.reduce((sum, folder) => sum + (folder.files?.length ?? 0), 0),
)

const totalChangedCount = computed(() =>
  folders.value.reduce((sum, folder) => sum + visibleFilesForFolder(folder).length, 0),
)

const changedFileMap = computed(() => {
  const map = new Map<string, WorkspaceGitFile>()
  for (const folder of folders.value) {
    for (const file of folder.files ?? []) {
      map.set(dirKey(folder.folderId, file.path), file)
    }
  }
  return map
})

const activeChangedFile = computed<WorkspaceGitFile | null>(() => {
  if (!selectedFolderID.value || !selectedPath.value) return null
  return changedFileMap.value.get(dirKey(selectedFolderID.value, selectedPath.value)) ?? null
})

const canShowBranchScope = computed(() =>
  folders.value.some(f => f.mode === 'worktree'),
)

const canSwitchToFileView = computed(() => {
  if (sidebarMode.value !== 'changes' || !selectedPath.value) return false
  const st = activeChangedFile.value?.status ?? ''
  return !st.includes('D')
})

const canSwitchToDiffView = computed(() => {
  if (sidebarMode.value !== 'files' || !selectedPath.value) return false
  return Boolean(activeChangedFile.value)
})

const diffRows = computed(() =>
  sidebarMode.value === 'changes' && diff.value?.unifiedDiff
    ? parseUnifiedDiff(diff.value.unifiedDiff, selectedPath.value || 'diff.txt')
    : [],
)

const highlightedLines = computed(() =>
  sidebarMode.value === 'files' && selectedPath.value && !fileBinary.value
    ? highlightCodeLines(fileContent.value, selectedPath.value)
    : [],
)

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

const canDiscardWorktree = computed(() =>
  Boolean(status.value && status.value.mode !== 'direct' && !status.value.external && status.value.workspaceKey),
)

function shortGitBadge(rawStatus: string): { label: string; cls: string } {
  const s = rawStatus.trim()
  if (s === '??' || s === '?') return { label: 'U', cls: 'is-untracked' }
  if (s.includes('A')) return { label: 'A', cls: 'is-add' }
  if (s.includes('D')) return { label: 'D', cls: 'is-del' }
  if (s.includes('R')) return { label: 'R', cls: 'is-mod' }
  return { label: 'M', cls: 'is-mod' }
}

function changedRowsForFolder(folder: WorkspaceGitStatus): Array<CodeTreeRow & { git?: WorkspaceGitFile }> {
  const files = visibleFilesForFolder(folder)
  if (!files.length) return []
  const tree = buildCodeTree(files.map(f => ({ path: f.path })))
  const folderExpanded = new Set<string>()
  const prefix = `${folder.folderId}::`
  for (const key of expandedChangeDirs.value) {
    if (key.startsWith(prefix)) folderExpanded.add(key.slice(prefix.length))
  }
  const byPath = new Map(files.map(f => [f.path, f]))
  return flattenCodeTree(tree, folderExpanded).map(row => ({
    ...row,
    git: row.node.dir ? undefined : byPath.get(row.node.path),
  }))
}

interface LazyTreeRow {
  kind: 'entry' | 'truncated' | 'loading'
  key: string
  folderId: string
  path: string
  name: string
  dir: boolean
  depth: number
  git?: WorkspaceGitFile
}

function lazyRowsForFolder(folderId: string): LazyTreeRow[] {
  const out: LazyTreeRow[] = []
  const walk = (relPath: string, depth: number) => {
    const key = dirKey(folderId, relPath)
    if (dirLoading.value[key] && !dirEntries.value[key]) {
      out.push({
        kind: 'loading',
        key: `${key}::__loading__`,
        folderId,
        path: relPath,
        name: 'Loading…',
        dir: false,
        depth,
      })
      return
    }
    const list = dirEntries.value[key] ?? []
    for (const entry of list) {
      const entryKey = dirKey(folderId, entry.path)
      out.push({
        kind: 'entry',
        key: entryKey,
        folderId,
        path: entry.path,
        name: entry.name,
        dir: Boolean(entry.dir),
        depth,
        git: entry.dir ? undefined : changedFileMap.value.get(entryKey),
      })
      if (entry.dir && expandedFileDirs.value.has(entryKey)) {
        walk(entry.path, depth + 1)
      }
    }
    if (dirTruncated.value[key]) {
      out.push({
        kind: 'truncated',
        key: `${key}::__truncated__`,
        folderId,
        path: relPath,
        name: 'Showing first 500 entries',
        dir: false,
        depth,
      })
    }
  }
  walk('', 0)
  return out
}

function ensureChangedAncestorsExpanded(list: WorkspaceGitStatus[]): void {
  const next = new Set(expandedChangeDirs.value)
  for (const folder of list) {
    for (const file of folder.files ?? []) {
      for (const dir of ancestorDirs(file.path)) {
        next.add(dirKey(folder.folderId, dir))
      }
    }
  }
  expandedChangeDirs.value = next
}

async function ensureDirLoaded(folderId: string, relPath: string, force = false): Promise<void> {
  if (!props.agent || !props.sessionId || !folderId) return
  const key = dirKey(folderId, relPath)
  if (!force && (dirEntries.value[key] || dirLoading.value[key])) return
  const gen = sessionGeneration
  const serial = ++nextDirSerial
  dirSerials.set(key, serial)
  dirLoading.value = { ...dirLoading.value, [key]: true }
  try {
    const res = await props.api.sessionWorkspaceFilesList(props.agent, props.sessionId, {
      folderId,
      path: relPath || undefined,
    })
    if (gen !== sessionGeneration || dirSerials.get(key) !== serial) return
    dirEntries.value = { ...dirEntries.value, [key]: res.entries ?? [] }
    dirTruncated.value = { ...dirTruncated.value, [key]: Boolean(res.truncated) }
  } catch (e) {
    if (gen !== sessionGeneration || dirSerials.get(key) !== serial) return
    error.value = e instanceof Error ? e.message : `Could not list ${relPath || folderId}.`
  } finally {
    if (gen === sessionGeneration && dirSerials.get(key) === serial) {
      const nextLoading = { ...dirLoading.value }
      delete nextLoading[key]
      dirLoading.value = nextLoading
    }
  }
}

async function loadStatus(opts: { resetDirs?: boolean } = {}): Promise<void> {
  if (!props.agent || !props.sessionId) return
  const serial = ++statusSerial
  loading.value = true
  error.value = ''
  try {
    const res = await props.api.sessionWorkspaceGitStatus(props.agent, props.sessionId)
    if (serial !== statusSerial) return
    status.value = res

    const nextRoots = new Set(expandedRoots.value)
    for (const folder of res.folders) {
      nextRoots.add(folder.folderId)
    }
    expandedRoots.value = nextRoots
    ensureChangedAncestorsExpanded(res.folders)

    if (res.folders.length && !res.folders.some(f => f.folderId === selectedFolderID.value)) {
      const firstDirty = res.folders.find(f => visibleFilesForFolder(f).length > 0)
      const firstBranch = res.folders.find(folderHasBranchChanges)
      selectedFolderID.value = firstDirty?.folderId || firstBranch?.folderId || res.primaryFolderId || res.folders[0].folderId
    }

    const pending = pendingOpenRequest.value
    if (pending && res.folders.length > 0) {
      if (opts.resetDirs) {
        dirSerials.clear()
        dirEntries.value = {}
        dirLoading.value = {}
        dirTruncated.value = {}
      }
      await applyOpenRequest(pending)
      return
    }

    if (pendingDiffRequest.value && res.folders.length > 0) {
      if (opts.resetDirs) {
        dirSerials.clear()
        dirEntries.value = {}
        dirLoading.value = {}
        dirTruncated.value = {}
      }
      await applyDiffRequest(res.folders)
      return
    }

    const totalChanges = res.folders.reduce((sum, f) => sum + visibleFilesForFolder(f).length, 0)
    if (!userPickedMode.value && res.folders.length > 0) {
      const resolved = resolveInitialDiffView(res.folders)
      sidebarMode.value = resolved.sidebarMode
      if (!userPickedScope.value) {
        scope.value = resolved.scope
        if (resolved.scope === 'branch' && resolved.folderId) {
          selectedFolderID.value = resolved.folderId
        }
      }
    }

    if (opts.resetDirs) {
      dirSerials.clear()
      dirEntries.value = {}
      dirLoading.value = {}
      dirTruncated.value = {}
    }

    if (sidebarMode.value === 'files') {
      await refreshVisibleFileDirs(res.folders)
      if (serial !== statusSerial) return
      if (selectedFolderID.value && selectedPath.value) {
        await readFile(selectedFolderID.value, selectedPath.value)
      }
    } else {
      let folder = res.folders.find(f => f.folderId === selectedFolderID.value) ?? res.folders[0]
      if (folder && visibleFilesForFolder(folder).length === 0 && totalChanges > 0) {
        const firstDirty = res.folders.find(f => visibleFilesForFolder(f).length > 0)
        if (firstDirty) {
          folder = firstDirty
          selectedFolderID.value = firstDirty.folderId
        }
      }
      if (folder) {
        if (scope.value === 'branch') {
          selectedPath.value = ''
          await loadDiff()
        } else {
          const files = visibleFilesForFolder(folder)
          if (selectedPath.value && !files.some(f => f.path === selectedPath.value)) {
            selectedPath.value = files[0]?.path ?? ''
          } else if (!selectedPath.value && files.length) {
            selectedPath.value = files[0].path
          }
          if (selectedPath.value) {
            await loadDiff()
          } else {
            diffSerial++
            diffLoading.value = false
            diffError.value = ''
            diff.value = null
          }
        }
      } else {
        diffSerial++
        diffLoading.value = false
        diffError.value = ''
        diff.value = null
      }
    }
  } catch (e) {
    if (serial !== statusSerial) return
    error.value = e instanceof Error ? e.message : 'Could not load workspace status.'
  } finally {
    if (serial === statusSerial) {
      loading.value = false
      if (pendingOpenRequest.value && props.active !== false && folders.value.length > 0) {
        void applyOpenRequest(pendingOpenRequest.value)
      } else if (pendingDiffRequest.value && props.active !== false && folders.value.length > 0) {
        void applyDiffRequest(folders.value)
      }
    }
  }
}

async function refreshVisibleFileDirs(list: WorkspaceGitStatus[] = folders.value): Promise<void> {
  const tasks: Promise<void>[] = []
  for (const folder of list) {
    if (expandedRoots.value.has(folder.folderId)) {
      tasks.push(ensureDirLoaded(folder.folderId, '', true))
    }
  }
  for (const key of expandedFileDirs.value) {
    const idx = key.indexOf('::')
    if (idx <= 0) continue
    const fid = key.slice(0, idx)
    const rel = key.slice(idx + 2)
    tasks.push(ensureDirLoaded(fid, rel, true))
  }
  await Promise.all(tasks)
}

async function loadDiff(): Promise<void> {
  const folder = activeFolder.value
  if (!folder || !props.agent || !props.sessionId || (scope.value !== 'branch' && !selectedPath.value)) {
    diffSerial++
    diffLoading.value = false
    diffError.value = ''
    diff.value = null
    return
  }
  const serial = ++diffSerial
  diffLoading.value = true
  diffError.value = ''
  try {
    const res = await props.api.sessionWorkspaceGitDiff(props.agent, props.sessionId, {
      folderId: folder.folderId,
      path: scope.value === 'branch' ? undefined : (selectedPath.value || undefined),
      scope: scope.value,
    })
    if (serial !== diffSerial) return
    diff.value = res
  } catch (e) {
    if (serial !== diffSerial) return
    diff.value = null
    diffError.value = e instanceof Error ? e.message : 'Could not load unified diff.'
  } finally {
    if (serial === diffSerial) diffLoading.value = false
  }
}

async function readFile(folderId: string, relPath: string): Promise<void> {
  if (!folderId || !relPath || !props.agent || !props.sessionId) return
  const serial = ++readSerial
  const scrollTarget = pendingScrollLine.value !== null && highlightRange.value?.folderId === folderId && highlightRange.value?.path === relPath
    ? pendingScrollLine.value
    : null
  fileLoading.value = true
  fileError.value = ''
  fileBinary.value = false
  fileTruncated.value = false
  try {
    const res = await props.api.sessionWorkspaceFileRead(props.agent, props.sessionId, {
      folderId,
      path: relPath,
    })
    if (serial !== readSerial) return
    fileBinary.value = Boolean(res.binary)
    fileTruncated.value = Boolean(res.truncated)
    fileSize.value = res.size
    fileContent.value = res.binary ? '' : (res.content ?? '')
    if (!res.binary && scrollTarget !== null && highlightRange.value?.folderId === folderId && highlightRange.value?.path === relPath) {
      pendingScrollLine.value = null
      void scrollToHighlightedLine(scrollTarget)
    }
  } catch (e) {
    if (serial !== readSerial) return
    fileContent.value = ''
    fileError.value = e instanceof Error ? e.message : `Could not read ${relPath}.`
  } finally {
    if (serial === readSerial) fileLoading.value = false
  }
}

function setSidebarMode(next: 'changes' | 'files', explicit = true): void {
  if (explicit) userPickedMode.value = true
  if (sidebarMode.value === next) return
  sidebarMode.value = next
  if (next === 'files') {
    for (const folder of folders.value) {
      if (expandedRoots.value.has(folder.folderId)) {
        void ensureDirLoaded(folder.folderId, '')
      }
    }
    if (selectedFolderID.value && selectedPath.value) {
      const st = activeChangedFile.value?.status ?? ''
      if (!st.includes('D')) {
        void readFile(selectedFolderID.value, selectedPath.value)
      } else {
        selectedPath.value = ''
        fileContent.value = ''
      }
    }
  } else {
    let folder = activeFolder.value
    if (folder && visibleFilesForFolder(folder).length === 0) {
      const firstDirty = folders.value.find(f => visibleFilesForFolder(f).length > 0)
      if (firstDirty) {
        folder = firstDirty
        selectedFolderID.value = firstDirty.folderId
      }
    }
    if (folder) {
      if (scope.value === 'branch') {
        selectedPath.value = ''
        void loadDiff()
      } else {
        const files = visibleFilesForFolder(folder)
        if (!files.some(f => f.path === selectedPath.value)) {
          selectedPath.value = files[0]?.path ?? ''
        }
        if (selectedPath.value) void loadDiff()
        else {
          diffSerial++
          diffLoading.value = false
          diffError.value = ''
          diff.value = null
        }
      }
    }
  }
}

function setScope(next: 'working' | 'staged' | 'branch'): void {
  userPickedScope.value = true
  if (scope.value === next) return
  scope.value = next
  if (next === 'branch') {
    selectedPath.value = ''
    void loadDiff()
    return
  }
  let folder = activeFolder.value
  if (next === 'staged' && folder && visibleFilesForFolder(folder).length === 0) {
    const firstStaged = folders.value.find(f => visibleFilesForFolder(f).length > 0)
    if (firstStaged) {
      folder = firstStaged
      selectedFolderID.value = firstStaged.folderId
    }
  }
  const files = folder ? visibleFilesForFolder(folder) : []
  if (selectedPath.value && !files.some(f => f.path === selectedPath.value)) {
    selectedPath.value = files[0]?.path ?? ''
  } else if (!selectedPath.value && files.length) {
    selectedPath.value = files[0].path
  }
  if (selectedPath.value) {
    void loadDiff()
  } else {
    diffSerial++
    diffLoading.value = false
    diffError.value = ''
    diff.value = null
  }
}

function toggleRoot(folderId: string): void {
  const next = new Set(expandedRoots.value)
  if (next.has(folderId)) {
    next.delete(folderId)
  } else {
    next.add(folderId)
    if (sidebarMode.value === 'files') {
      void ensureDirLoaded(folderId, '')
    }
  }
  expandedRoots.value = next
}

function toggleChangeDir(folderId: string, dirPath: string): void {
  const key = dirKey(folderId, dirPath)
  const next = new Set(expandedChangeDirs.value)
  if (next.has(key)) next.delete(key)
  else next.add(key)
  expandedChangeDirs.value = next
}

function toggleFileDir(folderId: string, dirPath: string): void {
  const key = dirKey(folderId, dirPath)
  const next = new Set(expandedFileDirs.value)
  if (next.has(key)) {
    next.delete(key)
  } else {
    next.add(key)
    void ensureDirLoaded(folderId, dirPath)
  }
  expandedFileDirs.value = next
}

function isLineHighlighted(lineNum: number): boolean {
  const range = highlightRange.value
  if (!range || range.folderId !== selectedFolderID.value || range.path !== selectedPath.value) return false
  return lineNum >= range.startLine && lineNum <= range.endLine
}

async function scrollToHighlightedLine(startLine: number): Promise<void> {
  await nextTick()
  const el = scrollerRef.value?.querySelector<HTMLElement>(`[data-line="${startLine}"]`)
  el?.scrollIntoView?.({ block: 'center', behavior: 'smooth' })
}

async function applyOpenRequest(req: CodeFileOpenRequest): Promise<void> {
  if (!req.path) return
  const targetFolderId = (req.folderId && folders.value.some(f => f.folderId === req.folderId) ? req.folderId : '')
    || status.value?.primaryFolderId
    || folders.value[0]?.folderId
    || ''
  if (!targetFolderId) {
    pendingOpenRequest.value = req
    return
  }
  pendingOpenRequest.value = null
  userPickedMode.value = true
  sidebarMode.value = 'files'
  selectedFolderID.value = targetFolderId
  selectedPath.value = req.path
  const roots = new Set(expandedRoots.value)
  roots.add(targetFolderId)
  expandedRoots.value = roots
  void ensureDirLoaded(targetFolderId, '')
  const nextDirs = new Set(expandedFileDirs.value)
  for (const anc of ancestorDirs(req.path)) {
    nextDirs.add(dirKey(targetFolderId, anc))
    void ensureDirLoaded(targetFolderId, anc)
  }
  expandedFileDirs.value = nextDirs
  const range = req.startLine && req.startLine > 0
    ? { folderId: targetFolderId, path: req.path, startLine: req.startLine, endLine: req.endLine && req.endLine >= req.startLine ? req.endLine : req.startLine }
    : null
  highlightRange.value = range
  pendingScrollLine.value = range ? range.startLine : null
  await readFile(targetFolderId, req.path)
}

async function applyDiffRequest(list: WorkspaceGitStatus[]): Promise<void> {
  pendingDiffRequest.value = false
  pendingOpenRequest.value = null
  highlightRange.value = null
  pendingScrollLine.value = null
  userPickedMode.value = true
  userPickedScope.value = true
  const resolved = resolveInitialDiffView(list, { forceChanges: true })
  sidebarMode.value = 'changes'
  scope.value = resolved.scope
  if (resolved.folderId) {
    selectedFolderID.value = resolved.folderId
  }
  if (resolved.scope === 'branch') {
    selectedPath.value = ''
    await loadDiff()
    return
  }
  const folder = list.find(f => f.folderId === selectedFolderID.value) ?? list[0]
  const files = folder ? visibleFilesForFolder(folder) : []
  selectedPath.value = files[0]?.path ?? ''
  if (selectedPath.value) {
    await loadDiff()
  } else {
    diffSerial++
    diffLoading.value = false
    diffError.value = ''
    diff.value = null
  }
}

function selectChangedFile(folderId: string, file: WorkspaceGitFile): void {
  highlightRange.value = null
  pendingScrollLine.value = null
  if (scope.value === 'branch') scope.value = 'working'
  selectedFolderID.value = folderId
  selectedPath.value = file.path
  void loadDiff()
}

function selectWorkspaceFile(folderId: string, relPath: string): void {
  highlightRange.value = null
  pendingScrollLine.value = null
  selectedFolderID.value = folderId
  selectedPath.value = relPath
  void readFile(folderId, relPath)
}

function revealInSidebar(dirPath = ''): void {
  sidebarOpen.value = true
  const folderId = selectedFolderID.value || activeFolder.value?.folderId || ''
  if (!folderId) return
  const roots = new Set(expandedRoots.value)
  roots.add(folderId)
  expandedRoots.value = roots
  if (sidebarMode.value === 'files') void ensureDirLoaded(folderId, '')
  if (!dirPath) return
  const targetSet = sidebarMode.value === 'files' ? expandedFileDirs : expandedChangeDirs
  const next = new Set(targetSet.value)
  for (const anc of ancestorDirs(dirPath)) {
    next.add(dirKey(folderId, anc))
    if (sidebarMode.value === 'files') void ensureDirLoaded(folderId, anc)
  }
  next.add(dirKey(folderId, dirPath))
  if (sidebarMode.value === 'files') void ensureDirLoaded(folderId, dirPath)
  targetSet.value = next
}

function setCopiedFeedback(kind: 'content' | 'path' | 'host' | 'branch'): void {
  copiedKind.value = kind
  if (copyResetTimer) clearTimeout(copyResetTimer)
  copyResetTimer = setTimeout(() => { copiedKind.value = '' }, 1600)
}

async function copyItem(kind: 'content' | 'path' | 'host' | 'branch', label: string, value: string | undefined): Promise<void> {
  menuOpen.value = false
  if (!value) return
  const ok = await copyTextToClipboard(value)
  if (ok) {
    setCopiedFeedback(kind)
    toast('ok', `Copied ${label}.`)
  } else {
    toast('error', `Could not copy ${label}.`)
  }
}

async function discardWorktree(): Promise<void> {
  menuOpen.value = false
  if (!canDiscardWorktree.value || discarding.value) return
  const targetAgent = props.agent
  const targetSession = props.sessionId
  const gen = sessionGeneration
  const ok = await confirmDialog({
    title: 'Discard managed git worktree?',
    message: 'Removes this thread’s isolated worktree checkout(s) and discards uncommitted changes inside them. Your main repository checkout is untouched.',
    danger: true,
    confirmLabel: 'Discard worktree',
  })
  if (!ok || gen !== sessionGeneration || props.agent !== targetAgent || props.sessionId !== targetSession) return
  discarding.value = true
  error.value = ''
  try {
    await props.api.discardSessionWorkspace(targetAgent, targetSession)
    if (gen !== sessionGeneration) return
    toast('info', 'Worktree discarded.')
    statusSerial++
    diffSerial++
    readSerial++
    status.value = null
    userPickedMode.value = false
    userPickedScope.value = false
    scope.value = 'working'
    selectedFolderID.value = ''
    selectedPath.value = ''
    highlightRange.value = null
    pendingOpenRequest.value = null
    pendingScrollLine.value = null
    diff.value = null
    diffError.value = ''
    diffLoading.value = false
    fileContent.value = ''
    fileBinary.value = false
    fileTruncated.value = false
    fileError.value = ''
    fileSize.value = undefined
    fileLoading.value = false
    dirSerials.clear()
    dirEntries.value = {}
    dirLoading.value = {}
    dirTruncated.value = {}
    expandedRoots.value = new Set()
    expandedFileDirs.value = new Set()
    expandedChangeDirs.value = new Set()
    await loadStatus({ resetDirs: true })
  } catch (e) {
    if (gen !== sessionGeneration) return
    error.value = e instanceof Error ? e.message : 'Could not discard worktree.'
  } finally {
    if (gen === sessionGeneration) discarding.value = false
  }
}

function formatBytes(size?: number): string {
  if (typeof size !== 'number' || !Number.isFinite(size) || size < 0) return ''
  if (size < 1024) return `${size} B`
  if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KiB`
  return `${(size / (1024 * 1024)).toFixed(1)} MiB`
}

function handleDocumentPointerDown(event: PointerEvent): void {
  if (!menuOpen.value) return
  const target = event.target as Node | null
  if (target && headerActionsRef.value?.contains(target)) return
  menuOpen.value = false
}

function handleDocumentKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && menuOpen.value) {
    menuOpen.value = false
  }
}

watch(() => [props.agent, props.sessionId], () => {
  sessionGeneration++
  statusSerial++
  diffSerial++
  readSerial++
  dirSerials.clear()
  loading.value = false
  diffLoading.value = false
  fileLoading.value = false
  discarding.value = false
  pendingBackgroundRefresh = false
  status.value = null
  userPickedMode.value = false
  userPickedScope.value = false
  sidebarMode.value = 'changes'
  scope.value = 'working'
  selectedFolderID.value = ''
  selectedPath.value = ''
  diff.value = null
  diffError.value = ''
  fileContent.value = ''
  fileBinary.value = false
  fileSize.value = undefined
  fileTruncated.value = false
  fileError.value = ''
  dirEntries.value = {}
  dirLoading.value = {}
  dirTruncated.value = {}
  expandedRoots.value = new Set()
  expandedFileDirs.value = new Set()
  expandedChangeDirs.value = new Set()
  highlightRange.value = null
  pendingOpenRequest.value = null
  pendingDiffRequest.value = false
  pendingScrollLine.value = null
  error.value = ''
  if (props.active !== false) void loadStatus()
})

watch(() => props.openRequest, req => {
  if (!req || !req.path || req.nonce === lastHandledOpenNonce) return
  lastHandledOpenNonce = req.nonce
  pendingDiffRequest.value = false
  pendingOpenRequest.value = req
  if (props.active !== false && status.value && folders.value.length > 0 && !loading.value) {
    void applyOpenRequest(req)
  }
}, { immediate: true })

watch(() => props.openDiffNonce, nonce => {
  if (!nonce || nonce === lastHandledDiffNonce) return
  lastHandledDiffNonce = nonce
  pendingDiffRequest.value = true
  pendingOpenRequest.value = null
  if (props.active !== false && status.value && folders.value.length > 0 && !loading.value) {
    void applyDiffRequest(folders.value)
  }
}, { immediate: true })

watch([() => props.active, () => props.refreshToken], ([rawActive, token]) => {
  const active = rawActive !== false
  const tokenChanged = prevRefreshToken !== undefined && token !== prevRefreshToken
  const becameActive = active && prevActiveProp !== true
  prevActiveProp = active
  prevRefreshToken = token
  if (!active) {
    if (tokenChanged && token) pendingBackgroundRefresh = true
    return
  }
  if (props.agent && props.sessionId && (becameActive || tokenChanged)) {
    if (!tokenChanged && !pendingBackgroundRefresh && loading.value) return
    const resetDirs = pendingBackgroundRefresh || (tokenChanged && Boolean(token))
    pendingBackgroundRefresh = false
    void loadStatus({ resetDirs })
  }
}, { immediate: true })

onMounted(() => {
  const initialWidth = rootRef.value?.clientWidth || (typeof window !== 'undefined' ? window.innerWidth : 1280)
  sidebarOpen.value = initialWidth > 560
  document.addEventListener('pointerdown', handleDocumentPointerDown, true)
  document.addEventListener('keydown', handleDocumentKeydown)
})

onBeforeUnmount(() => {
  if (copyResetTimer) clearTimeout(copyResetTimer)
  document.removeEventListener('pointerdown', handleDocumentPointerDown, true)
  document.removeEventListener('keydown', handleDocumentKeydown)
})
</script>

<template>
  <div ref="rootRef" class="agents-project-pane agents-code-workbench" data-edge-workspace-code>
    <header class="agents-code-header">
      <nav v-if="selectedPath" class="agents-code-breadcrumb" aria-label="Open file path">
        <button
          type="button"
          class="agents-code-crumb"
          :title="activeFolder?.folderId || projectTitle"
          @click="revealInSidebar()"
        >{{ activeFolder?.folderId || projectTitle }}</button>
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
        </span>
      </nav>
      <div v-else class="agents-code-breadcrumb agents-code-breadcrumb--meta">
        <span v-if="projectTitle || activeFolder?.folderId" class="agents-code-header__label">
          {{ projectTitle || activeFolder?.folderId }}
        </span>
        <span v-if="activeFolder?.branch" class="agents-code-header__branch mono">
          <GitBranch :size="12" aria-hidden="true" />
          {{ activeFolder.branch }}
        </span>
      </div>

      <div ref="headerActionsRef" class="agents-code-header__actions">
        <button
          v-if="canSwitchToFileView"
          type="button"
          class="agents-code-header__switch"
          title="View full file"
          @click="setSidebarMode('files')"
        >
          <FileText :size="12" aria-hidden="true" />
          <span>File</span>
        </button>
        <button
          v-else-if="canSwitchToDiffView"
          type="button"
          class="agents-code-header__switch"
          title="View git diff"
          @click="setSidebarMode('changes')"
        >
          <FileDiff :size="12" aria-hidden="true" />
          <span>Diff</span>
        </button>

        <div class="agents-code-menu-wrap">
          <button
            type="button"
            class="agents-code-iconbtn"
            :class="{ 'is-active': menuOpen }"
            title="Workspace actions"
            aria-label="Workspace actions"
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
              :disabled="sidebarMode === 'files' ? (!selectedPath || fileBinary || !fileContent) : !diff?.unifiedDiff"
              @click="copyItem('content', sidebarMode === 'files' ? 'file contents' : 'diff', sidebarMode === 'files' ? fileContent : diff?.unifiedDiff)"
            >
              <Check v-if="copiedKind === 'content'" :size="14" aria-hidden="true" />
              <Copy v-else :size="14" aria-hidden="true" />
              <span>{{ sidebarMode === 'files' ? 'Copy file contents' : 'Copy unified diff' }}</span>
            </button>
            <button
              type="button"
              class="agents-code-menu__item"
              role="menuitem"
              :disabled="!selectedPath"
              @click="copyItem('path', 'path', selectedPath)"
            >
              <Check v-if="copiedKind === 'path'" :size="14" aria-hidden="true" />
              <Copy v-else :size="14" aria-hidden="true" />
              <span>Copy relative path</span>
            </button>
            <button
              v-if="activeFolder?.path"
              type="button"
              class="agents-code-menu__item"
              role="menuitem"
              @click="copyItem('host', 'host path', activeFolder?.path)"
            >
              <Copy :size="14" aria-hidden="true" />
              <span>Copy host path</span>
            </button>
            <button
              v-if="activeFolder?.branch"
              type="button"
              class="agents-code-menu__item"
              role="menuitem"
              @click="copyItem('branch', 'branch name', activeFolder?.branch)"
            >
              <GitBranch :size="14" aria-hidden="true" />
              <span>Copy branch</span>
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
              v-if="canDiscardWorktree"
              type="button"
              class="agents-code-menu__item agents-code-menu__item--danger"
              role="menuitem"
              :disabled="discarding"
              @click="discardWorktree"
            >
              <Trash2 :size="14" aria-hidden="true" />
              <span>Discard worktree</span>
            </button>
          </div>
        </div>

        <button
          type="button"
          class="agents-code-iconbtn"
          :disabled="loading"
          title="Refresh workspace"
          aria-label="Refresh workspace"
          @click="loadStatus({ resetDirs: true })"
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

    <div class="agents-code-split">
      <div class="agents-code-main">
        <div v-if="error && !folders.length" class="agents-code-notice">
          <InlineNotification
            tone="warning"
            title="Workspace explorer unavailable"
            :message="error"
            action-label="Retry"
            @action="loadStatus({ resetDirs: true })"
          />
        </div>
        <div v-else-if="loading && !status" class="agents-project-state">
          <Loader2 class="k-spin" :size="18" aria-hidden="true" />
          <span>Loading workspace…</span>
        </div>
        <div v-else-if="!loading && status && !folders.length" class="agents-project-state">
          <span>No worktree has been created yet. Send a message in this thread to check out the repository.</span>
        </div>
        <template v-else>
          <div v-if="error" class="agents-code-notice">
            <InlineNotification
              tone="warning"
              title="Could not refresh workspace"
              :message="error"
              action-label="Retry"
              @action="loadStatus({ resetDirs: true })"
            />
          </div>

          <template v-if="sidebarMode === 'changes'">
            <div v-if="scope !== 'branch' && totalChangedCount === 0" class="agents-project-state agents-code-empty-stack">
              <span v-if="scope === 'staged'">No staged changes.</span>
              <span v-else>
                Working tree is clean
                <template v-if="activeFolder?.branch"> on <code class="mono">{{ activeFolder.branch }}</code></template>.
              </span>
              <button type="button" class="agents-code-open-btn" @click="setSidebarMode('files')">
                Browse files
              </button>
            </div>
            <div v-else-if="scope !== 'branch' && !selectedPath" class="agents-code-empty">
              <span class="muted">Select a changed file to view its diff.</span>
            </div>
            <div v-else-if="diffError" class="agents-code-notice">
              <InlineNotification
                tone="warning"
                title="Could not load diff"
                :message="diffError"
                action-label="Retry"
                @action="loadDiff"
              />
            </div>
            <div v-else-if="diff?.binary && !diffLoading && selectedPath" class="agents-code-binary">
              <CodeFileIcon :name="leafName" :size="24" />
              <div class="agents-code-binary__path">{{ selectedPath }}</div>
              <div class="agents-code-binary__meta">Binary file — diff preview unavailable.</div>
            </div>
            <div v-else-if="diffLoading && !diffRows.length" class="agents-project-state">
              <Loader2 class="k-spin" :size="18" aria-hidden="true" />
              <span>Loading diff…</span>
            </div>
            <div v-else-if="!diffRows.length" class="agents-project-state">
              <span>{{ scope === 'branch' ? 'No branch changes from base commit.' : 'No diff output for this selection.' }}</span>
            </div>
            <div v-else class="agents-code-editor">
              <div v-if="diffLoading" class="agents-code-loading-bar" aria-label="Loading diff" />
              <div v-if="diff?.truncated" class="agents-code-notice">
                <InlineNotification tone="warning" message="Diff output was truncated to keep the preview responsive." />
              </div>
              <div class="agents-code-scroller" :class="{ 'is-wrapped': wordWrap }">
                <div class="agents-code-lines agents-code-diff-lines" role="region" :aria-label="scope === 'branch' && !selectedPath ? 'Branch diff' : `Diff of ${selectedPath}`">
                  <div
                    v-for="(row, idx) in diffRows"
                    :key="idx"
                    class="agents-code-line agents-code-diff-line"
                    :class="`is-${row.kind}`"
                  >
                    <span class="agents-code-line__num agents-code-diff-num" aria-hidden="true">{{ row.oldLine ?? '' }}</span>
                    <span class="agents-code-line__num agents-code-diff-num" aria-hidden="true">{{ row.newLine ?? '' }}</span>
                    <span class="agents-code-diff-sign" aria-hidden="true">{{ row.sign }}</span>
                    <code class="agents-code-line__code" v-html="row.html" />
                  </div>
                </div>
              </div>
            </div>
          </template>

          <template v-else>
            <div v-if="!selectedPath" class="agents-project-state">
              <span>Select a file from the tree to inspect it.</span>
            </div>
            <div v-else-if="fileError" class="agents-code-notice">
              <InlineNotification
                tone="warning"
                title="Could not load file"
                :message="fileError"
                action-label="Retry"
                @action="readFile(selectedFolderID, selectedPath)"
              />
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
                <InlineNotification tone="warning" message="File preview was truncated at 512 KiB." />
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
        </template>
      </div>

      <div
        v-if="sidebarOpen"
        class="agents-code-sidebar-backdrop"
        aria-hidden="true"
        @click="sidebarOpen = false"
      />
      <aside
        class="agents-code-sidebar"
        :class="{ 'is-collapsed': !sidebarOpen }"
        :aria-hidden="!sidebarOpen"
        :inert="!sidebarOpen"
      >
        <div class="agents-code-sidebar__inner">
          <div class="agents-code-sidebar__head">
            <div class="agents-code-sidebar__tabs" role="tablist" aria-label="Explorer mode">
              <button
                type="button"
                role="tab"
                class="agents-code-sidebar__tab"
                :class="{ 'is-active': sidebarMode === 'changes' }"
                :aria-selected="sidebarMode === 'changes'"
                @click="setSidebarMode('changes')"
              >
                <span>Changes</span>
                <span v-if="totalWorkingChangedCount > 0" class="agents-code-sidebar__count">{{ totalWorkingChangedCount }}</span>
              </button>
              <button
                type="button"
                role="tab"
                class="agents-code-sidebar__tab"
                :class="{ 'is-active': sidebarMode === 'files' }"
                :aria-selected="sidebarMode === 'files'"
                @click="setSidebarMode('files')"
              >Files</button>
            </div>
            <button
              type="button"
              class="agents-code-iconbtn agents-code-iconbtn--sm"
              :disabled="loading"
              title="Refresh workspace"
              aria-label="Refresh workspace"
              @click="loadStatus({ resetDirs: true })"
            >
              <RefreshCw :size="13" :class="{ 'k-spin': loading }" :stroke-width="1.8" aria-hidden="true" />
            </button>
          </div>

          <div v-if="sidebarMode === 'changes' && folders.length" class="agents-code-scopes" role="group" aria-label="Diff scope">
            <button type="button" class="agents-code-scope" :class="{ 'is-active': scope === 'working' }" @click="setScope('working')">Working</button>
            <button type="button" class="agents-code-scope" :class="{ 'is-active': scope === 'staged' }" @click="setScope('staged')">Staged</button>
            <button v-if="canShowBranchScope" type="button" class="agents-code-scope" :class="{ 'is-active': scope === 'branch' }" @click="setScope('branch')">Branch</button>
          </div>

          <div class="agents-code-tree" role="tree" aria-label="Workspace files">
            <template v-for="folder in folders" :key="folder.folderId">
              <button
                type="button"
                class="agents-code-tree-root"
                :aria-expanded="expandedRoots.has(folder.folderId)"
                @click="toggleRoot(folder.folderId)"
              >
                <ChevronDown v-if="expandedRoots.has(folder.folderId)" :size="13" class="agents-code-tree-root__chev" aria-hidden="true" />
                <ChevronRight v-else :size="13" class="agents-code-tree-root__chev" aria-hidden="true" />
                <FolderOpen v-if="expandedRoots.has(folder.folderId)" :size="15" class="agents-code-tree-root__folder" aria-hidden="true" />
                <CodeFileIcon v-else :name="folder.folderId" dir :size="15" />
                <span class="agents-code-tree-root__name">{{ folder.folderId }}</span>
                <span v-if="sidebarMode === 'changes' && visibleFilesForFolder(folder).length > 0" class="agents-code-tree-root__count">
                  {{ visibleFilesForFolder(folder).length }}
                </span>
              </button>

              <template v-if="expandedRoots.has(folder.folderId) && sidebarMode === 'changes'">
                <button
                  v-for="row in changedRowsForFolder(folder)"
                  :key="`${folder.folderId}:c:${row.node.path}`"
                  type="button"
                  role="treeitem"
                  class="agents-code-tree-row"
                  :class="{
                    'is-dir': row.node.dir,
                    'is-active': !row.node.dir && selectedFolderID === folder.folderId && selectedPath === row.node.path,
                  }"
                  :style="{ paddingInlineStart: `${12 + row.depth * 14}px` }"
                  :aria-expanded="row.node.dir ? expandedChangeDirs.has(dirKey(folder.folderId, row.node.path)) : undefined"
                  :aria-selected="!row.node.dir && selectedFolderID === folder.folderId && selectedPath === row.node.path"
                  :title="row.node.path"
                  @click="row.node.dir ? toggleChangeDir(folder.folderId, row.node.path) : selectChangedFile(folder.folderId, row.git!)"
                >
                  <CodeFileIcon
                    :name="row.node.name"
                    :dir="row.node.dir"
                    :expanded="row.node.dir && expandedChangeDirs.has(dirKey(folder.folderId, row.node.path))"
                    :size="15"
                  />
                  <span class="agents-code-tree-row__name">{{ row.node.name }}</span>
                  <span v-if="row.git && !row.git.binary && (row.git.additions || row.git.deletions)" class="agents-code-tree-row__stat mono">
                    <span v-if="row.git.additions" class="is-add">+{{ row.git.additions }}</span>
                    <span v-if="row.git.deletions" class="is-del">-{{ row.git.deletions }}</span>
                  </span>
                  <span v-if="row.git" class="agents-code-tree-row__git" :class="shortGitBadge(row.git.status).cls">
                    {{ shortGitBadge(row.git.status).label }}
                  </span>
                </button>
              </template>

              <template v-else-if="expandedRoots.has(folder.folderId) && sidebarMode === 'files'">
                <template v-for="row in lazyRowsForFolder(folder.folderId)" :key="row.key">
                  <div
                    v-if="row.kind === 'loading'"
                    class="agents-code-tree-hint"
                    :style="{ paddingInlineStart: `${12 + row.depth * 14}px` }"
                  >
                    <Loader2 class="k-spin" :size="12" aria-hidden="true" />
                    <span>{{ row.name }}</span>
                  </div>
                  <div
                    v-else-if="row.kind === 'truncated'"
                    class="agents-code-tree-hint"
                    :style="{ paddingInlineStart: `${12 + row.depth * 14}px` }"
                  >
                    <span>{{ row.name }}</span>
                  </div>
                  <button
                    v-else
                    type="button"
                    role="treeitem"
                    class="agents-code-tree-row"
                    :class="{
                      'is-dir': row.dir,
                      'is-active': !row.dir && selectedFolderID === folder.folderId && selectedPath === row.path,
                    }"
                    :style="{ paddingInlineStart: `${12 + row.depth * 14}px` }"
                    :aria-expanded="row.dir ? expandedFileDirs.has(dirKey(folder.folderId, row.path)) : undefined"
                    :aria-selected="!row.dir && selectedFolderID === folder.folderId && selectedPath === row.path"
                    :title="row.path"
                    @click="row.dir ? toggleFileDir(folder.folderId, row.path) : selectWorkspaceFile(folder.folderId, row.path)"
                  >
                    <CodeFileIcon
                      :name="row.name"
                      :dir="row.dir"
                      :expanded="row.dir && expandedFileDirs.has(dirKey(folder.folderId, row.path))"
                      :size="15"
                    />
                    <span class="agents-code-tree-row__name">{{ row.name }}</span>
                    <span v-if="row.git" class="agents-code-tree-row__git" :class="shortGitBadge(row.git.status).cls">
                      {{ shortGitBadge(row.git.status).label }}
                    </span>
                  </button>
                </template>
              </template>
            </template>
          </div>
        </div>
      </aside>
    </div>
  </div>
</template>
