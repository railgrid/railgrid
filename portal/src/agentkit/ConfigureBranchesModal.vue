<script setup lang="ts">
import { nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  Check,
  ChevronDown,
  Folder,
  GitBranch,
  Loader2,
  Search,
  X,
} from 'lucide-vue-next'
import type { EdgeFolderStatus, FolderBranchesResponse } from './edgeWorkspace'

const props = defineProps<{
  open: boolean
  folders: EdgeFolderStatus[]
  baseRefs?: Record<string, string>
  baseRef?: string
  branchesByFolder: Record<string, FolderBranchesResponse>
  branchesLoading: Record<string, boolean>
  error?: string
}>()

const emit = defineEmits<{
  'select': [folderId: string, branch: string]
  'close': []
}>()

const cardRef = ref<HTMLElement | null>(null)
const activeFolderId = ref<string | null>(null)
const branchQuery = ref('')
const searchInputRef = ref<HTMLInputElement | HTMLInputElement[] | null>(null)
let previousFocus: HTMLElement | null = null

function currentBranchFor(f: EdgeFolderStatus): string {
  return props.branchesByFolder[f.id]?.currentBranch || f.currentBranch || ''
}

function selectedBranchFor(f: EdgeFolderStatus): string {
  return props.baseRefs?.[f.id] || props.baseRef || currentBranchFor(f) || 'HEAD'
}

interface BranchOption {
  name: string
  isHead: boolean
}

function filteredBranches(f: EdgeFolderStatus): BranchOption[] {
  const q = branchQuery.value.trim().toLowerCase()
  const items: BranchOption[] = []
  const seen = new Set<string>()
  const head = currentBranchFor(f)
  if (head) {
    seen.add(head)
    if (!q || head.toLowerCase().includes(q)) {
      items.push({ name: head, isHead: true })
    }
  }
  const list = props.branchesByFolder[f.id]?.branches ?? []
  for (const b of list) {
    if (seen.has(b.name)) continue
    seen.add(b.name)
    if (!q || b.name.toLowerCase().includes(q)) {
      items.push({ name: b.name, isHead: false })
    }
  }
  return items
}

function toggleDropdown(folderId: string) {
  if (activeFolderId.value === folderId) {
    activeFolderId.value = null
    return
  }
  activeFolderId.value = folderId
  branchQuery.value = ''
  void nextTick(() => {
    const el = Array.isArray(searchInputRef.value) ? searchInputRef.value.find(Boolean) : searchInputRef.value
    el?.focus()
  })
}

function chooseBranch(folderId: string, branch: string) {
  emit('select', folderId, branch)
  activeFolderId.value = null
  branchQuery.value = ''
}

function closeModal() {
  activeFolderId.value = null
  branchQuery.value = ''
  emit('close')
}

function onModalClick(e: MouseEvent) {
  if (!activeFolderId.value) return
  const target = e.target as HTMLElement | null
  if (target && !target.closest('.ew-bmodal__picker')) {
    activeFolderId.value = null
  }
}

function onKeydown(e: KeyboardEvent) {
  if (!props.open || e.key !== 'Escape') return
  e.preventDefault()
  e.stopPropagation()
  if (activeFolderId.value) {
    activeFolderId.value = null
    return
  }
  closeModal()
}

watch(() => props.open, (isOpen) => {
  if (!isOpen) {
    activeFolderId.value = null
    branchQuery.value = ''
    if (previousFocus && typeof previousFocus.focus === 'function') {
      previousFocus.focus()
    }
    previousFocus = null
    return
  }
  previousFocus = typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
    ? document.activeElement
    : null
  void nextTick(() => {
    cardRef.value?.focus()
  })
})

onMounted(() => window.addEventListener('keydown', onKeydown, true))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown, true))
</script>

<template>
  <Teleport to="body">
    <div
      v-if="open"
      class="ew-bmodal-backdrop"
      role="dialog"
      aria-modal="true"
      aria-label="Configure Branches"
      data-configure-branches-modal
      @click.self="closeModal"
    >
      <div ref="cardRef" class="ew-bmodal" tabindex="-1" @click="onModalClick">
        <header class="ew-bmodal__head">
          <h2 class="ew-bmodal__title">Configure Branches</h2>
          <button
            type="button"
            class="ew-bmodal__close"
            aria-label="Close"
            @click="closeModal"
          >
            <X :size="15" aria-hidden="true" />
          </button>
        </header>

        <div v-if="error" class="ew-bmodal__error">{{ error }}</div>

        <div class="ew-bmodal__list">
          <div v-for="f in folders" :key="f.id" class="ew-bmodal__row">
            <div class="ew-bmodal__folder" :title="f.path || f.id">
              <Folder :size="15" class="ew-bmodal__folder-icon" aria-hidden="true" />
              <span class="ew-bmodal__folder-name mono">{{ f.id }}/</span>
            </div>

            <div class="ew-bmodal__picker">
              <button
                type="button"
                class="ew-bmodal__branch-btn"
                :class="{ 'is-open': activeFolderId === f.id }"
                :aria-expanded="activeFolderId === f.id ? 'true' : 'false'"
                :aria-label="`Select base branch for ${f.id}`"
                @click.stop="toggleDropdown(f.id)"
              >
                <GitBranch :size="13" aria-hidden="true" />
                <span class="ew-bmodal__branch-name mono">{{ selectedBranchFor(f) }}</span>
                <Loader2 v-if="branchesLoading[f.id]" :size="12" class="k-spin" aria-hidden="true" />
                <ChevronDown v-else :size="12" aria-hidden="true" />
              </button>

              <div
                v-if="activeFolderId === f.id"
                class="ew-bmodal__dropdown"
                role="listbox"
                :aria-label="`Branches for ${f.id}`"
                @click.stop
              >
                <div class="ew-bmodal__search">
                  <Search :size="12" aria-hidden="true" />
                  <input
                    ref="searchInputRef"
                    v-model="branchQuery"
                    type="text"
                    placeholder="Search branches…"
                  />
                </div>

                <div v-if="branchesLoading[f.id] && !filteredBranches(f).length" class="ew-bmodal__empty">
                  <Loader2 :size="12" class="k-spin" aria-hidden="true" />
                  <span>Loading branches…</span>
                </div>
                <div v-else-if="!filteredBranches(f).length" class="ew-bmodal__empty">
                  No matching branches
                </div>
                <div v-else class="ew-bmodal__scroll">
                  <button
                    v-for="opt in filteredBranches(f)"
                    :key="opt.name"
                    type="button"
                    class="ew-bmodal__opt"
                    :class="{ 'is-selected': selectedBranchFor(f) === opt.name }"
                    role="option"
                    :aria-selected="selectedBranchFor(f) === opt.name ? 'true' : 'false'"
                    @click="chooseBranch(f.id, opt.name)"
                  >
                    <span class="ew-bmodal__opt-name mono">{{ opt.name }}</span>
                    <span v-if="opt.isHead" class="ew-bmodal__tag">HEAD</span>
                    <Check v-if="selectedBranchFor(f) === opt.name" :size="13" class="ew-bmodal__check" aria-hidden="true" />
                  </button>
                </div>
              </div>
            </div>
          </div>
        </div>

        <footer class="ew-bmodal__foot">
          <button type="button" class="ew-bmodal__done" @click="closeModal">Done</button>
        </footer>
      </div>
    </div>
  </Teleport>
</template>

