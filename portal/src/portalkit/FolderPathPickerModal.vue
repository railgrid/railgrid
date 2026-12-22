<script lang="ts">
export interface FolderPickerEntry {
  name: string
  path: string
  isGitRepo?: boolean
}

export interface FolderPickerBrowseResult {
  roots: string[]
  path: string
  parent?: string
  entries: FolderPickerEntry[]
}
</script>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Folder, FolderGit2, Loader2 } from 'lucide-vue-next'

const props = defineProps<{
  open: boolean
  browseSupported: boolean
  browse: (path?: string) => Promise<FolderPickerBrowseResult>
  disabledHint?: string
  existingPaths?: readonly string[]
}>()

const emit = defineEmits<{
  select: [path: string, isGitRepo?: boolean]
  close: []
}>()

const inputRef = ref<HTMLInputElement | null>(null)
const listRef = ref<HTMLElement | null>(null)

const inputPath = ref('')
const loadedDir = ref('')
const loadedDirIsGitRepo = ref<boolean | undefined>(undefined)
const parentDir = ref('')
const roots = ref<string[]>([])
const entries = ref<FolderPickerEntry[]>([])
const loading = ref(false)
const error = ref('')
const activeIndex = ref(0)

let browseSeq = 0
let debounceTimer: ReturnType<typeof setTimeout> | null = null
let clickOpenTimer: ReturnType<typeof setTimeout> | null = null
let suppressInputWatch = false
let userEditedInput = false
let previousFocus: HTMLElement | null = null
const gitRepoByPath = new Map<string, boolean>()

function normalizeDir(raw: string): string {
  const trimmed = raw.trim()
  if (!trimmed) return ''
  if (trimmed === '/') return '/'
  return trimmed.replace(/\/+$/, '')
}

function splitPathInput(raw: string): { dirPart: string; filterPart: string } {
  const idx = raw.lastIndexOf('/')
  if (idx < 0) return { dirPart: '', filterPart: raw }
  const dirPart = idx === 0 ? '/' : raw.slice(0, idx)
  return { dirPart, filterPart: raw.slice(idx + 1) }
}

function formatInputForDir(dir: string): string {
  if (!dir) return ''
  return dir === '/' ? '/' : `${dir}/`
}

const existingSet = computed(() => new Set((props.existingPaths ?? []).map(normalizeDir)))

const parsedInput = computed(() => splitPathInput(inputPath.value))

const normalizedConfirmPath = computed(() => normalizeDir(inputPath.value))

const canConfirm = computed(() => normalizedConfirmPath.value.startsWith('/'))

const canGoUp = computed(() => Boolean(parentDir.value) || (roots.value.length > 1 && Boolean(loadedDir.value)))

interface PickerRow {
  key: string
  label: string
  path: string
  isParent: boolean
  isGitRepo?: boolean
  alreadyAdded: boolean
}

const visibleRows = computed<PickerRow[]>(() => {
  const q = parsedInput.value.filterPart.trim().toLowerCase()
  const rows: PickerRow[] = []

  if (canGoUp.value && (!q || '..'.includes(q))) {
    rows.push({
      key: '__parent__',
      label: '..',
      path: parentDir.value || '',
      isParent: true,
      alreadyAdded: false,
    })
  }

  const matched = entries.value
    .filter(e => {
      if (!q) return true
      return e.name.toLowerCase().includes(q) || (!loadedDir.value && e.path.toLowerCase().includes(q))
    })
    .sort((a, b) => {
      if (!q) return 0
      const aPrefix = a.name.toLowerCase().startsWith(q) ? 0 : 1
      const bPrefix = b.name.toLowerCase().startsWith(q) ? 0 : 1
      if (aPrefix !== bPrefix) return aPrefix - bPrefix
      return a.name.localeCompare(b.name)
    })

  for (const e of matched) {
    rows.push({
      key: e.path,
      label: !loadedDir.value && roots.value.length > 1 ? e.path : e.name,
      path: e.path,
      isParent: false,
      isGitRepo: e.isGitRepo,
      alreadyAdded: existingSet.value.has(normalizeDir(e.path)),
    })
  }
  return rows
})

function clearDebounce() {
  if (debounceTimer !== null) {
    clearTimeout(debounceTimer)
    debounceTimer = null
  }
}

function clearClickOpenTimer() {
  if (clickOpenTimer !== null) {
    clearTimeout(clickOpenTimer)
    clickOpenTimer = null
  }
}

async function loadDirectory(targetPath?: string, syncInput = false) {
  if (!props.browseSupported) return
  const seq = ++browseSeq
  loading.value = true
  error.value = ''
  try {
    const res = await props.browse(targetPath)
    if (seq !== browseSeq) return
    roots.value = res.roots ?? []
    loadedDir.value = normalizeDir(res.path || '')
    loadedDirIsGitRepo.value = loadedDir.value ? gitRepoByPath.get(loadedDir.value) : undefined
    parentDir.value = normalizeDir(res.parent || '')
    entries.value = res.entries ?? []
    for (const e of entries.value) {
      gitRepoByPath.set(normalizeDir(e.path), Boolean(e.isGitRepo))
    }
    activeIndex.value = 0
    if (syncInput && !userEditedInput) {
      suppressInputWatch = true
      inputPath.value = formatInputForDir(loadedDir.value)
      void nextTick(() => { suppressInputWatch = false })
    }
  } catch (e) {
    if (seq !== browseSeq) return
    error.value = e instanceof Error ? e.message : 'Could not browse that directory.'
    loadedDir.value = ''
    loadedDirIsGitRepo.value = undefined
    entries.value = []
  } finally {
    if (seq === browseSeq) loading.value = false
  }
}

function openDirectory(path: string, knownIsGitRepo?: boolean) {
  clearDebounce()
  clearClickOpenTimer()
  const norm = normalizeDir(path)
  if (typeof knownIsGitRepo === 'boolean') {
    gitRepoByPath.set(norm, knownIsGitRepo)
  }
  loadedDirIsGitRepo.value = gitRepoByPath.get(norm)
  suppressInputWatch = true
  inputPath.value = formatInputForDir(norm)
  void nextTick(() => {
    suppressInputWatch = false
    inputRef.value?.focus()
  })
  void loadDirectory(norm, false)
}

function onRowClick(row: PickerRow, event: MouseEvent) {
  clearClickOpenTimer()
  if (event.detail >= 2) return
  clickOpenTimer = setTimeout(() => {
    clickOpenTimer = null
    openDirectory(row.path, row.isParent ? undefined : row.isGitRepo)
  }, 180)
}

function onRowDblClick(row: PickerRow) {
  clearClickOpenTimer()
  if (!row.isParent) confirmPath(row.path, row.isGitRepo)
}

function confirmPath(path: string, isGitRepo?: boolean) {
  clearClickOpenTimer()
  const norm = normalizeDir(path)
  if (!norm.startsWith('/')) return
  const matched = entries.value.find(e => normalizeDir(e.path) === norm)
  const resolvedGit = isGitRepo
    ?? matched?.isGitRepo
    ?? gitRepoByPath.get(norm)
    ?? (norm === loadedDir.value ? loadedDirIsGitRepo.value : undefined)
  emit('select', norm, resolvedGit)
}

function confirmCurrentInput() {
  if (!canConfirm.value) return
  confirmPath(normalizedConfirmPath.value)
}

function scrollActiveIntoView() {
  void nextTick(() => {
    const container = listRef.value
    if (!container) return
    const activeEl = container.querySelector('[data-active="true"]') as HTMLElement | null
    activeEl?.scrollIntoView({ block: 'nearest' })
  })
}

function onInputKeydown(e: KeyboardEvent) {
  const rows = visibleRows.value
  if (e.key === 'ArrowDown') {
    if (!rows.length) return
    e.preventDefault()
    activeIndex.value = Math.min(rows.length - 1, activeIndex.value + 1)
    scrollActiveIntoView()
    return
  }
  if (e.key === 'ArrowUp') {
    if (!rows.length) return
    e.preventDefault()
    activeIndex.value = Math.max(0, activeIndex.value - 1)
    scrollActiveIntoView()
    return
  }
  if (e.key === 'Tab') {
    const row = rows[activeIndex.value]
    if (row && props.browseSupported) {
      e.preventDefault()
      openDirectory(row.path)
    }
    return
  }
  if (e.key === 'Enter') {
    e.preventDefault()
    const hasFilter = Boolean(parsedInput.value.filterPart.trim())
    const row = rows[activeIndex.value]
    if (hasFilter && row && props.browseSupported) {
      openDirectory(row.path)
      return
    }
    confirmCurrentInput()
  }
}

function onGlobalKeydown(e: KeyboardEvent) {
  if (!props.open || e.key !== 'Escape') return
  e.preventDefault()
  e.stopPropagation()
  emit('close')
}

watch(inputPath, (next) => {
  if (!props.open || !props.browseSupported || suppressInputWatch) return
  userEditedInput = true
  activeIndex.value = 0
  clearDebounce()
  clearClickOpenTimer()
  const { dirPart } = splitPathInput(next)
  if (!dirPart.startsWith('/')) return
  const normDir = normalizeDir(dirPart)
  if (!error.value && normDir === loadedDir.value) return
  const delay = next.endsWith('/') ? 0 : 150
  debounceTimer = setTimeout(() => {
    void loadDirectory(normDir, false)
  }, delay)
})

watch(() => props.open, (isOpen) => {
  clearDebounce()
  clearClickOpenTimer()
  browseSeq++
  if (!isOpen) {
    if (previousFocus && typeof previousFocus.focus === 'function') {
      previousFocus.focus()
    }
    previousFocus = null
    return
  }
  previousFocus = typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
    ? document.activeElement
    : null
  userEditedInput = false
  error.value = ''
  entries.value = []
  roots.value = []
  loadedDir.value = ''
  loadedDirIsGitRepo.value = undefined
  parentDir.value = ''
  activeIndex.value = 0
  gitRepoByPath.clear()
  suppressInputWatch = true
  inputPath.value = ''
  void nextTick(() => {
    suppressInputWatch = false
    inputRef.value?.focus()
  })
  if (props.browseSupported) {
    void loadDirectory(undefined, true)
  }
}, { immediate: true })

onMounted(() => window.addEventListener('keydown', onGlobalKeydown, true))
onBeforeUnmount(() => {
  clearDebounce()
  clearClickOpenTimer()
  window.removeEventListener('keydown', onGlobalKeydown, true)
})
</script>

<template>
  <Teleport to="body">
    <div
      v-if="open"
      class="fp-backdrop"
      role="dialog"
      aria-modal="true"
      aria-label="Choose folder path"
      data-folder-path-picker
      @click.self="emit('close')"
    >
      <div class="fp-card">
        <div class="fp-head">
          <input
            ref="inputRef"
            v-model="inputPath"
            type="text"
            class="fp-input mono"
            placeholder="/path/to/folder"
            autocomplete="off"
            spellcheck="false"
            aria-label="Folder path"
            @keydown="onInputKeydown"
          />
          <button
            type="button"
            class="fp-ok"
            :disabled="!canConfirm"
            data-folder-picker-ok
            @click="confirmCurrentInput"
          >
            OK
          </button>
        </div>

        <div ref="listRef" class="fp-list" role="listbox" aria-label="Directories">
          <div v-if="!browseSupported" class="fp-empty">
            {{ disabledHint || 'Start railgrid-agent with --allowed-folder-roots=/path/to/repos to browse host directories, or type an absolute path above and click OK.' }}
          </div>
          <div v-else-if="loading && !visibleRows.length" class="fp-empty">
            <Loader2 :size="14" class="k-spin" aria-hidden="true" />
            <span>Loading directories…</span>
          </div>
          <div v-else-if="error" class="fp-empty">
            {{ error }}
          </div>
          <div v-else-if="!visibleRows.length" class="fp-empty">
            No matching subdirectories. Click <strong>OK</strong> to use the typed path.
          </div>
          <button
            v-for="(row, idx) in visibleRows"
            v-else
            :key="row.key"
            type="button"
            class="fp-row"
            :class="{ 'is-active': idx === activeIndex }"
            :data-active="idx === activeIndex ? 'true' : undefined"
            role="option"
            :aria-selected="idx === activeIndex ? 'true' : 'false'"
            @mouseenter="activeIndex = idx"
            @click="onRowClick(row, $event)"
            @dblclick.stop="onRowDblClick(row)"
          >
            <FolderGit2 v-if="row.isGitRepo" :size="15" class="fp-row__icon fp-row__icon--git" aria-hidden="true" />
            <Folder v-else :size="15" class="fp-row__icon" aria-hidden="true" />
            <span class="fp-row__name" :class="{ mono: !loadedDir && roots.length > 1 }">{{ row.label }}</span>
            <span v-if="row.isGitRepo" class="fp-tag">git</span>
            <span v-if="row.alreadyAdded" class="fp-tag fp-tag--muted">Added</span>
          </button>
        </div>

        <footer class="fp-foot">
          <span>Click to open</span>
          <span aria-hidden="true">·</span>
          <span>Double-click or OK to select</span>
          <span aria-hidden="true">·</span>
          <span>Esc to cancel</span>
        </footer>
      </div>
    </div>
  </Teleport>
</template>
