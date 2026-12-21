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
import type { EdgeFolderStatus, FolderBranchesResponse } from '../types'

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

<style scoped>
.ew-bmodal-backdrop {
  position: fixed;
  inset: 0;
  z-index: var(--k-layer-modal, 2147483000);
  display: flex;
  align-items: flex-start;
  justify-content: center;
  padding: 24px 16px;
  overflow-y: auto;
  background: color-mix(in srgb, var(--color-surface, #000) 58%, transparent);
  backdrop-filter: blur(2px);
}
.ew-bmodal {
  margin: auto;
  width: 100%;
  max-width: 440px;
  border-radius: 16px;
  padding: 18px 20px 16px;
  background: var(--color-surface-raised);
  border: 1px solid var(--color-border-default);
  box-shadow: 0 20px 50px rgba(0, 0, 0, 0.28);
  overflow: visible;
}
.ew-bmodal__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 14px;
}
.ew-bmodal__title {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
  color: var(--color-text-primary);
}
.ew-bmodal__close {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  padding: 0;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--color-text-muted);
  cursor: pointer;
}
.ew-bmodal__close:hover {
  background: var(--color-surface-hover);
  color: var(--color-text-primary);
}
.ew-bmodal__close:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: 2px;
}
.ew-bmodal__error {
  margin-bottom: 10px;
  font-size: 12px;
  color: var(--color-danger);
}
.ew-bmodal__list {
  border: 1px solid var(--color-border-subtle);
  border-radius: 10px;
  background: var(--color-surface);
  overflow: visible;
}
.ew-bmodal__row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 11px 14px;
}
.ew-bmodal__row + .ew-bmodal__row {
  border-top: 1px solid var(--color-border-subtle);
}
.ew-bmodal__folder {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  flex: 1;
}
.ew-bmodal__folder-icon {
  color: var(--color-text-muted);
  flex: none;
}
.ew-bmodal__folder-name {
  font-size: 13px;
  color: var(--color-text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.ew-bmodal__picker {
  position: relative;
  flex: none;
}
.ew-bmodal__branch-btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 4px 8px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--color-text-secondary);
  font-size: 13px;
  cursor: pointer;
  transition: background 120ms ease, color 120ms ease;
}
.ew-bmodal__branch-btn:hover,
.ew-bmodal__branch-btn.is-open {
  background: var(--color-surface-hover);
  color: var(--color-text-primary);
}
.ew-bmodal__branch-btn:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: 2px;
}
.ew-bmodal__branch-name {
  max-width: 190px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.ew-bmodal__dropdown {
  position: absolute;
  top: calc(100% + 4px);
  right: 0;
  z-index: 10;
  min-width: 240px;
  max-width: min(320px, calc(100vw - 48px));
  padding: 5px;
  border: 1px solid var(--color-border-default);
  border-radius: 10px;
  background: var(--color-surface-raised);
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.28);
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.ew-bmodal__search {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 0 8px;
  height: 28px;
  border: 1px solid var(--color-border-subtle);
  border-radius: 6px;
  background: var(--color-surface);
  color: var(--color-text-muted);
}
.ew-bmodal__search input {
  flex: 1;
  min-width: 0;
  border: 0;
  outline: 0;
  background: transparent;
  color: var(--color-text-primary);
  font-size: 12px;
}
.ew-bmodal__scroll {
  max-height: 200px;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 1px;
}
.ew-bmodal__opt {
  width: 100%;
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 6px 8px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--color-text-primary);
  font-size: 12px;
  text-align: left;
  cursor: pointer;
}
.ew-bmodal__opt:hover,
.ew-bmodal__opt.is-selected {
  background: var(--color-surface-hover);
}
.ew-bmodal__opt-name {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.ew-bmodal__tag {
  font-size: 10px;
  font-weight: 600;
  padding: 1px 5px;
  border-radius: 3px;
  background: var(--color-surface-hover);
  color: var(--color-text-muted);
  flex: none;
}
.ew-bmodal__check {
  color: var(--color-accent);
  flex: none;
}
.ew-bmodal__empty {
  padding: 10px 8px;
  font-size: 12px;
  color: var(--color-text-muted);
  text-align: center;
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
}
.ew-bmodal__foot {
  display: flex;
  justify-content: flex-end;
  margin-top: 16px;
}
.ew-bmodal__done {
  height: 32px;
  padding: 0 16px;
  border-radius: 999px;
  border: 1px solid var(--color-border-default);
  background: var(--color-surface-hover);
  color: var(--color-text-primary);
  font-size: 13px;
  font-weight: 500;
  cursor: pointer;
  transition: background 120ms ease, border-color 120ms ease;
}
.ew-bmodal__done:hover {
  background: color-mix(in srgb, var(--color-text-primary) 8%, var(--color-surface-hover));
}
.ew-bmodal__done:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: 2px;
}
.mono {
  font-family: var(--font-mono, ui-monospace, monospace);
}
</style>
