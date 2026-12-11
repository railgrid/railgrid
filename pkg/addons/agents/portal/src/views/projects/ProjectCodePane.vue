<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  FileText,
  FolderOpen,
  ListTree,
  Loader2,
  MoreVertical,
  RefreshCw,
  Search,
  WrapText,
  X,
} from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import type { ApiClient } from '../../api'
import { listProjectFiles, readProjectFile, type ProjectFileEntry } from '../../projectsApi'
import CodeFileIcon from './CodeFileIcon.vue'
import { highlightCodeLines } from './codeHighlight'
import {
  ancestorDirs,
  buildCodeTree,
  flattenCodeTree,
  pickDefaultCodeFile,
} from './codeTree'

const props = defineProps<{ api: ApiClient; projectName: string; active?: boolean; refreshTick?: number }>()

const loading = ref(false)
const fileLoading = ref(false)
const error = ref('')
const fileError = ref('')
const files = ref<ProjectFileEntry[]>([])
const selectedPath = ref('')
const fileContent = ref('')
const fileBinary = ref(false)
const fileSize = ref<number | undefined>(undefined)

const sidebarOpen = ref(true)
const rootExpanded = ref(true)
const expandedDirs = ref<Set<string>>(new Set())
const focusedTreePath = ref('')
const wordWrap = ref(false)

const menuOpen = ref(false)
const copiedKind = ref<'' | 'content' | 'path'>('')
const quickOpen = ref(false)
const quickQuery = ref('')
const quickIndex = ref(0)

const headerActionsRef = ref<HTMLElement | null>(null)
const quickInputRef = ref<HTMLInputElement | null>(null)
const treeElRef = ref<HTMLElement | null>(null)

let listSerial = 0
let readSerial = 0
let copyResetTimer: ReturnType<typeof setTimeout> | undefined

const tree = computed(() => buildCodeTree(files.value))
const treeRows = computed(() => rootExpanded.value ? flattenCodeTree(tree.value, expandedDirs.value) : [])
const highlightedLines = computed(() =>
  selectedPath.value && !fileBinary.value ? highlightCodeLines(fileContent.value, selectedPath.value) : [],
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

async function selectFile(path: string, opts: { preserveMenu?: boolean } = {}): Promise<void> {
  if (!path || !props.projectName) return
  const targetProject = props.projectName
  const serial = ++readSerial
  selectedPath.value = path
  focusedTreePath.value = path
  fileError.value = ''
  fileLoading.value = true
  fileBinary.value = false
  fileSize.value = files.value.find(f => f.path === path)?.size
  rootExpanded.value = true
  expandAncestors(path)
  if (!opts.preserveMenu) menuOpen.value = false

  try {
    const res = await readProjectFile(props.api.ctx, targetProject, path)
    if (serial !== readSerial || props.projectName !== targetProject) return
    fileBinary.value = Boolean(res.binary)
    if (typeof res.size === 'number') fileSize.value = res.size
    fileContent.value = res.binary ? '' : (res.content ?? '')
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

async function loadFiles(): Promise<void> {
  if (!props.projectName) return
  const targetProject = props.projectName
  const serial = ++listSerial
  loading.value = true
  error.value = ''

  try {
    const res = await listProjectFiles(props.api.ctx, targetProject)
    if (serial !== listSerial || props.projectName !== targetProject) return
    const nextFiles = (res.files ?? []).filter(f => !f.dir && f.path)
    files.value = nextFiles

    if (nextFiles.length === 0) {
      readSerial++
      selectedPath.value = ''
      fileContent.value = ''
      fileBinary.value = false
      fileError.value = ''
      return
    }

    const currentStillExists = selectedPath.value && nextFiles.some(f => f.path === selectedPath.value)
    if (currentStillExists) {
      await selectFile(selectedPath.value, { preserveMenu: true })
    } else {
      const def = pickDefaultCodeFile(nextFiles)
      if (def) await selectFile(def, { preserveMenu: true })
    }
  } catch (err) {
    if (serial !== listSerial || props.projectName !== targetProject) return
    error.value = err instanceof Error ? err.message : 'Code explorer unavailable.'
  } finally {
    if (serial === listSerial && props.projectName === targetProject) {
      loading.value = false
    }
  }
}

function closeActiveFile(): void {
  readSerial++
  selectedPath.value = ''
  fileContent.value = ''
  fileError.value = ''
  fileBinary.value = false
  fileLoading.value = false
  menuOpen.value = false
}

async function openQuickPicker(): Promise<void> {
  menuOpen.value = false
  quickQuery.value = ''
  quickIndex.value = 0
  quickOpen.value = true
  await nextTick()
  quickInputRef.value?.focus()
}

function closeQuickPicker(): void {
  quickOpen.value = false
}

async function pickQuickFile(path: string): Promise<void> {
  closeQuickPicker()
  await selectFile(path)
}

function handleQuickKeydown(event: KeyboardEvent): void {
  const list = quickResults.value
  if (event.key === 'Escape') {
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
  if (!selectedPath.value || fileBinary.value) return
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

function handleDocumentPointerDown(event: PointerEvent): void {
  if (!menuOpen.value) return
  const target = event.target as Node | null
  if (target && headerActionsRef.value?.contains(target)) return
  menuOpen.value = false
}

function handleDocumentKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape') {
    if (quickOpen.value) closeQuickPicker()
    else if (menuOpen.value) menuOpen.value = false
  }
}

watch(quickQuery, () => {
  quickIndex.value = 0
})

watch(() => props.projectName, () => {
  listSerial++
  readSerial++
  loading.value = false
  fileLoading.value = false
  files.value = []
  selectedPath.value = ''
  fileContent.value = ''
  fileBinary.value = false
  fileSize.value = undefined
  fileError.value = ''
  error.value = ''
  expandedDirs.value = new Set()
  focusedTreePath.value = ''
  menuOpen.value = false
  quickOpen.value = false
})

watch([() => props.projectName, () => props.active, () => props.refreshTick], ([name, active]) => {
  if (name && active) void loadFiles()
}, { immediate: true })

onMounted(() => {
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
        </span>
      </nav>
      <div v-else class="agents-code-breadcrumb agents-code-breadcrumb--empty" />

      <div ref="headerActionsRef" class="agents-code-header__actions">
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
              :disabled="!selectedPath || fileBinary"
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
          @click="loadFiles"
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
        <div v-if="error && files.length === 0" class="agents-code-notice">
          <InlineNotification
            tone="warning"
            title="Code capability unavailable"
            :message="error"
            action-label="Retry"
            @action="loadFiles"
          />
        </div>
        <div v-else-if="loading && files.length === 0" class="agents-project-state">
          <Loader2 class="k-spin" :size="18" aria-hidden="true" />
          <span>Loading workspace files…</span>
        </div>
        <div v-else-if="files.length === 0" class="agents-project-state">
          <span>No files generated yet in {{ projectName }}.</span>
        </div>
        <template v-else>
          <div v-if="error" class="agents-code-notice">
            <InlineNotification
              tone="warning"
              title="Could not refresh workspace files"
              :message="error"
              action-label="Retry"
              @action="loadFiles"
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

          <div v-else-if="fileBinary" class="agents-code-binary">
            <CodeFileIcon :name="leafName" :size="24" />
            <div class="agents-code-binary__path">{{ selectedPath }}</div>
            <div class="agents-code-binary__meta">
              Binary file preview omitted<template v-if="formatBytes(fileSize)"> · {{ formatBytes(fileSize) }}</template>
            </div>
          </div>

          <div v-else class="agents-code-editor">
            <div v-if="fileLoading" class="agents-code-loading-bar" aria-label="Loading file" />
            <div class="agents-code-scroller" :class="{ 'is-wrapped': wordWrap }">
              <div class="agents-code-lines" role="region" :aria-label="`Contents of ${selectedPath}`">
                <div
                  v-for="(lineHtml, idx) in highlightedLines"
                  :key="idx"
                  class="agents-code-line"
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
        :class="{ 'is-collapsed': !sidebarOpen }"
        :aria-hidden="!sidebarOpen"
        :inert="!sidebarOpen"
      >
        <div class="agents-code-sidebar__inner">
          <div class="agents-code-sidebar__head">
            <span class="agents-code-sidebar__title">Files</span>
            <button
              type="button"
              class="agents-code-iconbtn agents-code-iconbtn--sm"
              :disabled="loading"
              title="Refresh workspace files"
              aria-label="Refresh workspace files"
              @click="loadFiles"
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
              }"
              :style="{ paddingInlineStart: `${12 + row.depth * 14}px` }"
              :data-tree-path="row.node.path"
              :aria-expanded="row.node.dir ? expandedDirs.has(row.node.path) : undefined"
              :aria-selected="!row.node.dir && selectedPath === row.node.path"
              :title="row.node.path"
              @click="row.node.dir ? (focusedTreePath = row.node.path, toggleDir(row.node.path)) : selectFile(row.node.path)"
            >
              <CodeFileIcon
                :name="row.node.name"
                :dir="row.node.dir"
                :expanded="row.node.dir && expandedDirs.has(row.node.path)"
                :size="15"
              />
              <span class="agents-code-tree-row__name">{{ row.node.name }}</span>
            </button>
          </div>
        </div>
      </aside>
    </div>

    <div
      v-if="quickOpen"
      class="agents-code-quickopen-backdrop"
      @click.self="closeQuickPicker"
    >
      <div
        class="agents-code-quickopen"
        role="dialog"
        aria-modal="true"
        aria-label="Open file"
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
