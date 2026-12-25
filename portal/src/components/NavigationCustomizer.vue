<!--
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
-->

<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { ArrowDownToLine, ArrowUp, GripVertical, Loader2, Plus, RotateCcw, Trash2 } from 'lucide-vue-next'
import NavIcon from '@/components/NavIcon.vue'
import {
  MAX_NAV_SECTION_LABEL_LEN,
  MAX_NAV_SECTIONS,
  WORKSPACE_SECTION_ID,
  addNavSection,
  buildEditableNavigation,
  defaultWorkspaceNavigation,
  deleteNavSection,
  moveNavItem,
  renameNavSection,
  reorderNavSection,
  resolveWorkspaceNavigation,
  sameWorkspaceNavigation,
  stepNavItem,
  type NavAddon,
  type NavDropTarget,
  type NavItem,
  type WorkspaceNavigation,
} from '@/lib/shellNavigation'

const props = withDefaults(defineProps<{
  variant: 'sidebar' | 'modal'
  addons: readonly NavAddon[]
  scopePath: (path: string) => string
  savedNavigation?: WorkspaceNavigation | null
  saving?: boolean
  error?: string
}>(), {
  savedNavigation: null,
  saving: false,
  error: '',
})

const emit = defineEmits<{
  save: [navigation: WorkspaceNavigation | null]
  cancel: []
}>()

const rootRef = ref<HTMLElement | null>(null)
const draft = ref<WorkspaceNavigation>(buildEditableNavigation(props.addons, props.savedNavigation))
const resetToDefault = ref(false)
const announcement = ref('')

const dragKind = ref<'section' | 'item' | null>(null)
const draggedId = ref<string | null>(null)
const dragArmedSectionId = ref<string | null>(null)
const dropSectionIndex = ref<number | null>(null)
const dropTarget = ref<{ kind: 'section'; sectionId: string; index: number } | { kind: 'overflow'; index: number } | null>(null)

const sectionInputRefs = new Map<string, HTMLInputElement>()

function setSectionInputRef(sectionId: string, el: unknown) {
  if (el instanceof HTMLInputElement) sectionInputRefs.set(sectionId, el)
  else sectionInputRefs.delete(sectionId)
}

const defaults = computed(() => defaultWorkspaceNavigation(props.addons))
const baseline = computed(() => buildEditableNavigation(props.addons, props.savedNavigation))

const itemById = computed(() => {
  const map = new Map<string, NavItem>()
  const resolved = resolveWorkspaceNavigation(props.addons, props.scopePath, null, { includeEmptySections: true })
  for (const section of resolved.sections) {
    for (const item of section.items) {
      if (item.id) map.set(item.id, item)
    }
  }
  for (const item of resolved.overflowItems) {
    if (item.id) map.set(item.id, item)
  }
  return map
})

const hasInvalidSection = computed(() => draft.value.sections.some(sec => !sec.label.trim()))
const atSectionLimit = computed(() => draft.value.sections.length >= MAX_NAV_SECTIONS)
const canReset = computed(() => !sameWorkspaceNavigation(draft.value, defaults.value) || Boolean(props.savedNavigation))
const dirty = computed(() => {
  if (resetToDefault.value) return Boolean(props.savedNavigation)
  return !sameWorkspaceNavigation(draft.value, baseline.value)
})

function itemLabel(itemId: string): string {
  return itemById.value.get(itemId)?.label ?? itemId
}

function resolveNavItem(itemId: string): NavItem {
  return itemById.value.get(itemId) ?? { id: itemId, label: itemId, to: props.scopePath(`/addons/${itemId}`) }
}

function applyDraft(next: WorkspaceNavigation, message?: string) {
  draft.value = next
  resetToDefault.value = false
  if (message) announcement.value = message
}

function clearDrag() {
  dragKind.value = null
  draggedId.value = null
  dragArmedSectionId.value = null
  dropSectionIndex.value = null
  dropTarget.value = null
}

function onReset() {
  if (props.saving || !canReset.value) return
  draft.value = defaultWorkspaceNavigation(props.addons)
  resetToDefault.value = true
  announcement.value = 'Reset draft to default sections and ordering.'
}

async function onAddSection() {
  if (props.saving || atSectionLimit.value) return
  const result = addNavSection(draft.value, 'New section')
  applyDraft(result.nav, `Added section ${result.section.label}.`)
  await nextTick()
  const input = sectionInputRefs.get(result.section.id)
  if (input) {
    input.focus()
    input.select()
  }
}

function onRenameSection(sectionId: string, event: Event) {
  const input = event.target as HTMLInputElement
  applyDraft(renameNavSection(draft.value, sectionId, input.value))
}

function onDeleteSection(sectionId: string) {
  if (props.saving) return
  const sec = draft.value.sections.find(s => s.id === sectionId)
  if (!sec) return
  const count = sec.items.length
  const label = sec.label.trim() || 'section'
  applyDraft(
    deleteNavSection(draft.value, sectionId),
    count > 0 ? `Deleted ${label}. Moved ${count} item${count === 1 ? '' : 's'} to More.` : `Deleted ${label}.`,
  )
}

function escapeAttr(value: string): string {
  return typeof CSS !== 'undefined' && typeof CSS.escape === 'function' ? CSS.escape(value) : value
}

async function restoreHandleFocus(attr: 'data-nav-section-handle' | 'data-nav-item-handle', id: string) {
  await nextTick()
  rootRef.value?.querySelector<HTMLButtonElement>(`[${attr}="${escapeAttr(id)}"]`)?.focus()
}

async function onSectionHandleKeydown(event: KeyboardEvent, sectionId: string, index: number) {
  if (props.saving) return
  if (event.key !== 'ArrowUp' && event.key !== 'ArrowDown') return
  event.preventDefault()
  const nextIndex = event.key === 'ArrowUp' ? index - 1 : index + 1
  if (nextIndex < 0 || nextIndex >= draft.value.sections.length) return
  const sec = draft.value.sections[index]
  applyDraft(
    reorderNavSection(draft.value, sectionId, nextIndex),
    `Moved section ${sec?.label.trim() || 'section'} to position ${nextIndex + 1} of ${draft.value.sections.length}.`,
  )
  await restoreHandleFocus('data-nav-section-handle', sectionId)
}

async function onItemHandleKeydown(event: KeyboardEvent, itemId: string) {
  if (props.saving) return
  if (event.key !== 'ArrowUp' && event.key !== 'ArrowDown') return
  event.preventDefault()
  const dir = event.key === 'ArrowUp' ? 'up' : 'down'
  const next = stepNavItem(draft.value, itemId, dir)
  if (next === draft.value) return
  const sec = next.sections.find(s => s.items.includes(itemId))
  const where = sec ? sec.label.trim() || 'section' : 'More'
  applyDraft(next, `Moved ${itemLabel(itemId)} ${dir} into ${where}.`)
  await restoreHandleFocus('data-nav-item-handle', itemId)
}

function moveItemToOverflow(itemId: string) {
  if (props.saving) return
  applyDraft(
    moveNavItem(draft.value, itemId, { kind: 'overflow' }),
    `Moved ${itemLabel(itemId)} to More.`,
  )
}

function moveItemToDefaultSection(itemId: string) {
  if (props.saving || !draft.value.sections.length) return
  const target = draft.value.sections.find(sec => sec.id === WORKSPACE_SECTION_ID) ?? draft.value.sections[draft.value.sections.length - 1]
  applyDraft(
    moveNavItem(draft.value, itemId, { kind: 'section', sectionId: target.id }),
    `Moved ${itemLabel(itemId)} to ${target.label.trim() || 'section'}.`,
  )
}

// --- Section drag-and-drop ---
function onSectionDragStart(event: DragEvent, sectionId: string) {
  if (props.saving || dragArmedSectionId.value !== sectionId) {
    event.preventDefault()
    return
  }
  dragKind.value = 'section'
  draggedId.value = sectionId
  if (event.dataTransfer) {
    event.dataTransfer.effectAllowed = 'move'
    event.dataTransfer.setData('text/plain', `section:${sectionId}`)
  }
}

function onSectionDragOver(event: DragEvent, index: number) {
  if (dragKind.value !== 'section' || !draggedId.value) return
  event.preventDefault()
  if (event.dataTransfer) event.dataTransfer.dropEffect = 'move'
  const el = event.currentTarget as HTMLElement | null
  if (!el) {
    dropSectionIndex.value = index
    return
  }
  const rect = el.getBoundingClientRect()
  dropSectionIndex.value = event.clientY < rect.top + rect.height / 2 ? index : index + 1
}

function onSectionDrop(event: DragEvent, index: number) {
  if (dragKind.value !== 'section' || !draggedId.value) return
  event.preventDefault()
  const rawIndex = dropSectionIndex.value ?? index
  const fromIdx = draft.value.sections.findIndex(s => s.id === draggedId.value)
  const targetIdx = fromIdx >= 0 && fromIdx < rawIndex ? rawIndex - 1 : rawIndex
  const sec = fromIdx >= 0 ? draft.value.sections[fromIdx] : undefined
  const next = reorderNavSection(draft.value, draggedId.value, targetIdx)
  if (next !== draft.value) {
    applyDraft(next, `Moved section ${sec?.label.trim() || 'section'} to position ${targetIdx + 1}.`)
  }
  clearDrag()
}

// --- Item drag-and-drop ---
function onItemDragStart(event: DragEvent, itemId: string) {
  if (props.saving) {
    event.preventDefault()
    return
  }
  dragKind.value = 'item'
  draggedId.value = itemId
  if (event.dataTransfer) {
    event.dataTransfer.effectAllowed = 'move'
    event.dataTransfer.setData('text/plain', `item:${itemId}`)
  }
}

function onItemRowDragOver(
  event: DragEvent,
  target: { kind: 'section'; sectionId: string } | { kind: 'overflow' },
  index: number,
) {
  if (dragKind.value !== 'item' || !draggedId.value) return
  event.preventDefault()
  if (event.dataTransfer) event.dataTransfer.dropEffect = 'move'
  const el = event.currentTarget as HTMLElement | null
  const rect = el?.getBoundingClientRect()
  const insertIdx = rect && event.clientY >= rect.top + rect.height / 2 ? index + 1 : index
  dropTarget.value = target.kind === 'overflow'
    ? { kind: 'overflow', index: insertIdx }
    : { kind: 'section', sectionId: target.sectionId, index: insertIdx }
}

function onContainerDragOver(
  event: DragEvent,
  target: { kind: 'section'; sectionId: string } | { kind: 'overflow' },
  length: number,
) {
  if (dragKind.value !== 'item' || !draggedId.value) return
  event.preventDefault()
  if (event.dataTransfer) event.dataTransfer.dropEffect = 'move'
  dropTarget.value = target.kind === 'overflow'
    ? { kind: 'overflow', index: length }
    : { kind: 'section', sectionId: target.sectionId, index: length }
}

function dropItem(
  target: { kind: 'section'; sectionId: string } | { kind: 'overflow' },
  fallbackIndex: number,
) {
  if (dragKind.value !== 'item' || !draggedId.value) return
  const itemId = draggedId.value
  const rawIndex = dropTarget.value
    && dropTarget.value.kind === target.kind
    && (target.kind === 'overflow' || (dropTarget.value.kind === 'section' && dropTarget.value.sectionId === target.sectionId))
    ? dropTarget.value.index
    : fallbackIndex
  const currentList = target.kind === 'overflow'
    ? draft.value.overflow
    : draft.value.sections.find(sec => sec.id === target.sectionId)?.items ?? []
  const fromIdx = currentList.indexOf(itemId)
  const insertIndex = fromIdx >= 0 && fromIdx < rawIndex ? rawIndex - 1 : rawIndex
  const nextTarget: NavDropTarget = target.kind === 'overflow'
    ? { kind: 'overflow', index: insertIndex }
    : { kind: 'section', sectionId: target.sectionId, index: insertIndex }
  const where = target.kind === 'overflow'
    ? 'More'
    : draft.value.sections.find(sec => sec.id === target.sectionId)?.label.trim() || 'section'
  applyDraft(moveNavItem(draft.value, itemId, nextTarget), `Moved ${itemLabel(itemId)} to ${where}.`)
  clearDrag()
}

function onItemRowDrop(
  event: DragEvent,
  target: { kind: 'section'; sectionId: string } | { kind: 'overflow' },
  index: number,
) {
  if (dragKind.value !== 'item' || !draggedId.value) return
  event.preventDefault()
  dropItem(target, index)
}

function onContainerDrop(
  event: DragEvent,
  target: { kind: 'section'; sectionId: string } | { kind: 'overflow' },
  length: number,
) {
  if (dragKind.value !== 'item' || !draggedId.value) return
  event.preventDefault()
  dropItem(target, length)
}

function isDropLine(
  target: { kind: 'section'; sectionId: string } | { kind: 'overflow' },
  index: number,
): boolean {
  if (dragKind.value !== 'item' || !dropTarget.value) return false
  if (dropTarget.value.kind !== target.kind) return false
  if (target.kind === 'section' && (dropTarget.value.kind !== 'section' || dropTarget.value.sectionId !== target.sectionId)) {
    return false
  }
  return dropTarget.value.index === index
}

function isSectionDropTarget(sectionId: string): boolean {
  return dragKind.value === 'item'
    && dropTarget.value?.kind === 'section'
    && dropTarget.value.sectionId === sectionId
}

function isOverflowDropTarget(): boolean {
  return dragKind.value === 'item' && dropTarget.value?.kind === 'overflow'
}

function handleSave() {
  if (!dirty.value || hasInvalidSection.value || props.saving) return
  if (resetToDefault.value) {
    emit('save', null)
    return
  }
  emit('save', {
    sections: draft.value.sections.map(sec => ({
      id: sec.id,
      label: sec.label.trim(),
      items: [...sec.items],
    })),
    overflow: [...draft.value.overflow],
  })
}

function handleCancel() {
  if (props.saving) return
  emit('cancel')
}

function onKeydown(event: KeyboardEvent) {
  if (props.variant !== 'sidebar' || props.saving) return
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    handleCancel()
  }
}

watch(() => props.savedNavigation, (next) => {
  if (!dirty.value) {
    draft.value = buildEditableNavigation(props.addons, next)
    resetToDefault.value = false
  }
})
</script>

<template>
  <div
    ref="rootRef"
    class="nav-customizer flex min-h-0 flex-1 flex-col"
    :class="variant === 'sidebar' ? 'pt-2' : ''"
    @keydown="onKeydown"
  >
    <div v-if="variant === 'sidebar'" class="shrink-0 px-1 pb-2">
      <div class="flex items-center justify-between gap-2">
        <h2 class="truncate text-xs font-semibold text-text-primary">Customize navigation</h2>
        <button
          type="button"
          class="k-btn k-btn--text shrink-0 px-1.5 py-0.5 text-[11px] text-text-secondary hover:text-text-primary disabled:opacity-40"
          :disabled="saving || !canReset"
          @click="onReset"
        >
          <RotateCcw class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />
          Reset
        </button>
      </div>
      <p class="mt-1 text-[11px] leading-snug text-text-secondary">
        Applies to everyone in this workspace.
      </p>
      <p class="mt-0.5 text-[10px] leading-snug text-text-muted">
        Home and Threads stay pinned at top.
      </p>
    </div>

    <div v-else class="mb-3 flex flex-wrap items-center justify-between gap-2">
      <p class="text-[11px] text-text-muted">Home and Threads stay pinned at top.</p>
      <button
        type="button"
        class="k-btn k-btn--text shrink-0 px-1.5 py-0.5 text-[11px] text-text-secondary hover:text-text-primary disabled:opacity-40"
        :disabled="saving || !canReset"
        @click="onReset"
      >
        <RotateCcw class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />
        Reset to defaults
      </button>
    </div>

    <div
      class="nav-customizer__scroll min-h-0 flex-1 space-y-2 overflow-y-auto overflow-x-hidden pr-0.5"
      :class="variant === 'modal' ? 'max-h-[55vh]' : ''"
    >
      <div v-if="error" role="alert" class="rounded-md border border-danger/30 bg-danger-subtle px-2.5 py-1.5 text-[11px] text-danger">
        {{ error }}
      </div>
      <div v-else-if="hasInvalidSection" role="alert" class="rounded-md border border-danger/30 bg-danger-subtle px-2.5 py-1.5 text-[11px] text-danger">
        Section names cannot be empty.
      </div>

      <div
        v-for="(section, sIdx) in draft.sections"
        :key="section.id"
        class="relative"
        :draggable="dragArmedSectionId === section.id"
        @dragstart="onSectionDragStart($event, section.id)"
        @dragover="onSectionDragOver($event, sIdx)"
        @drop="onSectionDrop($event, sIdx)"
        @dragend="clearDrag"
      >
        <div
          v-if="dragKind === 'section' && dropSectionIndex === sIdx"
          class="pointer-events-none absolute -top-1 left-0 right-0 h-0.5 rounded-full bg-accent"
          aria-hidden="true"
        />

        <div
          class="rounded-md border bg-surface-overlay/50 p-1.5 transition-colors"
          :class="[
            isSectionDropTarget(section.id) ? 'border-accent' : (!section.label.trim() ? 'border-danger/60' : 'border-border-default/80'),
            dragKind === 'section' && draggedId === section.id ? 'opacity-60' : '',
          ]"
        >
          <div class="mb-1 flex items-center gap-1">
            <button
              type="button"
              :data-nav-section-handle="section.id"
              class="nav-customizer__handle flex h-6 w-5 shrink-0 cursor-grab items-center justify-center rounded-sm border-0 bg-transparent p-0 text-text-muted transition-colors hover:bg-surface-hover hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              :aria-label="`Reorder section ${section.label.trim() || 'unnamed'}. Use Up and Down arrow keys.`"
              title="Drag or use Up/Down arrows to reorder section"
              :disabled="saving"
              @pointerdown="dragArmedSectionId = section.id"
              @pointerup="dragArmedSectionId = null"
              @keydown="onSectionHandleKeydown($event, section.id, sIdx)"
            >
              <GripVertical class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
            </button>
            <input
              :ref="el => setSectionInputRef(section.id, el)"
              type="text"
              :value="section.label"
              :maxlength="MAX_NAV_SECTION_LABEL_LEN"
              :disabled="saving"
              placeholder="Section name"
              :aria-label="`Section name for ${section.label.trim() || 'unnamed section'}`"
              :aria-invalid="!section.label.trim() || undefined"
              class="min-w-0 flex-1 rounded-sm border border-transparent bg-transparent px-1 py-0.5 text-[10px] font-semibold uppercase tracking-[0.1em] text-text-primary placeholder:text-text-muted focus:border-accent focus:bg-surface-raised focus:outline-none"
              @input="onRenameSection(section.id, $event)"
              @dragstart.stop.prevent
            />
            <button
              type="button"
              class="flex h-6 w-6 shrink-0 items-center justify-center rounded-sm border-0 bg-transparent p-0 text-text-muted transition-colors hover:bg-danger-subtle hover:text-danger focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent disabled:opacity-40"
              :aria-label="`Delete section ${section.label.trim() || 'unnamed'} (moves items to More)`"
              title="Delete section (moves items to More)"
              :disabled="saving"
              @click="onDeleteSection(section.id)"
            >
              <Trash2 class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />
            </button>
          </div>

          <div
            class="min-h-[28px] space-y-0.5 rounded-sm transition-colors"
            @dragover="onContainerDragOver($event, { kind: 'section', sectionId: section.id }, section.items.length)"
            @drop="onContainerDrop($event, { kind: 'section', sectionId: section.id }, section.items.length)"
          >
            <p
              v-if="section.items.length === 0"
              class="px-2 py-1.5 text-center text-[11px] text-text-muted"
            >
              Drop add-ons here
            </p>
            <div
              v-for="(itemId, iIdx) in section.items"
              :key="itemId"
              class="relative"
              draggable="true"
              @dragstart.stop="onItemDragStart($event, itemId)"
              @dragover.stop="onItemRowDragOver($event, { kind: 'section', sectionId: section.id }, iIdx)"
              @drop.stop="onItemRowDrop($event, { kind: 'section', sectionId: section.id }, iIdx)"
              @dragend="clearDrag"
            >
              <div
                v-if="isDropLine({ kind: 'section', sectionId: section.id }, iIdx)"
                class="pointer-events-none absolute -top-0.5 left-1 right-1 h-0.5 rounded-full bg-accent"
                aria-hidden="true"
              />
              <div
                class="nav-customizer__row group flex h-7 items-center gap-1 rounded-sm px-1 text-xs text-text-primary transition-colors hover:bg-surface-hover"
                :class="dragKind === 'item' && draggedId === itemId ? 'opacity-50' : ''"
              >
                <button
                  type="button"
                  :data-nav-item-handle="itemId"
                  class="flex h-5 w-5 shrink-0 cursor-grab items-center justify-center rounded-sm border-0 bg-transparent p-0 text-text-muted hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
                  :aria-label="`Reorder ${itemLabel(itemId)}. Use Up and Down arrow keys.`"
                  title="Drag or use Up/Down arrows to reorder"
                  :disabled="saving"
                  @keydown="onItemHandleKeydown($event, itemId)"
                >
                  <GripVertical class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />
                </button>
                <NavIcon :item="resolveNavItem(itemId)" class="h-3.5 w-3.5 shrink-0 text-text-secondary" />
                <span class="min-w-0 flex-1 truncate">{{ itemLabel(itemId) }}</span>
                <button
                  type="button"
                  class="nav-customizer__quick flex h-5 w-5 shrink-0 items-center justify-center rounded-sm border-0 bg-transparent p-0 text-text-muted opacity-0 transition-opacity hover:bg-surface-overlay hover:text-text-primary focus-visible:opacity-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent disabled:opacity-40"
                  :aria-label="`Move ${itemLabel(itemId)} to More`"
                  title="Move to More"
                  :disabled="saving"
                  @click="moveItemToOverflow(itemId)"
                >
                  <ArrowDownToLine class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />
                </button>
              </div>
            </div>
            <div
              v-if="section.items.length > 0 && isDropLine({ kind: 'section', sectionId: section.id }, section.items.length)"
              class="mx-1 h-0.5 rounded-full bg-accent"
              aria-hidden="true"
            />
          </div>
        </div>

        <div
          v-if="dragKind === 'section' && sIdx === draft.sections.length - 1 && dropSectionIndex === draft.sections.length"
          class="pointer-events-none absolute -bottom-1 left-0 right-0 h-0.5 rounded-full bg-accent"
          aria-hidden="true"
        />
      </div>

      <button
        type="button"
        class="k-btn k-btn--ghost flex h-7 w-full items-center justify-center gap-1.5 text-[11px] disabled:opacity-40"
        :disabled="saving || atSectionLimit"
        @click="onAddSection"
      >
        <Plus class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
        {{ atSectionLimit ? `Maximum ${MAX_NAV_SECTIONS} sections` : 'Add section' }}
      </button>

      <!-- Overflow (More) drop zone -->
      <div
        class="rounded-md border border-dashed p-1.5 transition-colors"
        :class="isOverflowDropTarget() ? 'border-accent bg-accent-subtle/40' : 'border-border-default bg-surface-raised/60'"
        @dragover="onContainerDragOver($event, { kind: 'overflow' }, draft.overflow.length)"
        @drop="onContainerDrop($event, { kind: 'overflow' }, draft.overflow.length)"
      >
        <div class="mb-1 flex items-center justify-between px-1">
          <span class="text-[10px] font-semibold uppercase tracking-[0.1em] text-text-secondary">
            More (overflow)
          </span>
          <span class="text-[10px] text-text-muted tabular-nums">{{ draft.overflow.length }}</span>
        </div>

        <p
          v-if="draft.overflow.length === 0"
          class="px-2 py-2 text-center text-[11px] text-text-muted"
        >
          Drop add-ons here to move into More
        </p>
        <div v-else class="space-y-0.5">
          <div
            v-for="(itemId, iIdx) in draft.overflow"
            :key="itemId"
            class="relative"
            draggable="true"
            @dragstart.stop="onItemDragStart($event, itemId)"
            @dragover.stop="onItemRowDragOver($event, { kind: 'overflow' }, iIdx)"
            @drop.stop="onItemRowDrop($event, { kind: 'overflow' }, iIdx)"
            @dragend="clearDrag"
          >
            <div
              v-if="isDropLine({ kind: 'overflow' }, iIdx)"
              class="pointer-events-none absolute -top-0.5 left-1 right-1 h-0.5 rounded-full bg-accent"
              aria-hidden="true"
            />
            <div
              class="nav-customizer__row group flex h-7 items-center gap-1 rounded-sm px-1 text-xs text-text-secondary transition-colors hover:bg-surface-hover hover:text-text-primary"
              :class="dragKind === 'item' && draggedId === itemId ? 'opacity-50' : ''"
            >
              <button
                type="button"
                :data-nav-item-handle="itemId"
                class="flex h-5 w-5 shrink-0 cursor-grab items-center justify-center rounded-sm border-0 bg-transparent p-0 text-text-muted hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
                :aria-label="`Reorder ${itemLabel(itemId)} in More. Use Up and Down arrow keys.`"
                title="Drag or use Up/Down arrows to reorder"
                :disabled="saving"
                @keydown="onItemHandleKeydown($event, itemId)"
              >
                <GripVertical class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />
              </button>
              <NavIcon :item="resolveNavItem(itemId)" class="h-3.5 w-3.5 shrink-0" />
              <span class="min-w-0 flex-1 truncate">{{ itemLabel(itemId) }}</span>
              <button
                v-if="draft.sections.length > 0"
                type="button"
                class="nav-customizer__quick flex h-5 w-5 shrink-0 items-center justify-center rounded-sm border-0 bg-transparent p-0 text-text-muted opacity-0 transition-opacity hover:bg-surface-overlay hover:text-text-primary focus-visible:opacity-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent disabled:opacity-40"
                :aria-label="`Move ${itemLabel(itemId)} to a section`"
                title="Move to section"
                :disabled="saving"
                @click="moveItemToDefaultSection(itemId)"
              >
                <ArrowUp class="h-3 w-3" :stroke-width="1.75" aria-hidden="true" />
              </button>
            </div>
          </div>
          <div
            v-if="draft.overflow.length > 0 && isDropLine({ kind: 'overflow' }, draft.overflow.length)"
            class="mx-1 h-0.5 rounded-full bg-accent"
            aria-hidden="true"
          />
        </div>
      </div>
    </div>

    <span class="sr-only" role="status" aria-live="polite" aria-atomic="true">{{ announcement }}</span>

    <div
      class="mt-2 flex shrink-0 items-center justify-end gap-1.5 border-t border-border-default/60 pt-2"
    >
      <button
        type="button"
        class="k-btn k-btn--ghost h-7 px-2.5 text-[11px]"
        :disabled="saving"
        @click="handleCancel"
      >
        Cancel
      </button>
      <button
        type="button"
        class="k-btn k-btn--primary h-7 px-3 text-[11px]"
        :disabled="!dirty || hasInvalidSection || saving"
        @click="handleSave"
      >
        <Loader2 v-if="saving" class="h-3 w-3 animate-spin" :stroke-width="2" aria-hidden="true" />
        {{ saving ? 'Saving…' : 'Save' }}
      </button>
    </div>
  </div>
</template>

<style scoped>
.nav-customizer__row:hover .nav-customizer__quick,
.nav-customizer__row:focus-within .nav-customizer__quick {
  opacity: 1;
}

@media (hover: none) {
  .nav-customizer__quick {
    opacity: 1;
  }
}

@media (pointer: coarse) {
  .nav-customizer__row {
    min-height: 36px;
  }
  .nav-customizer__handle,
  .nav-customizer__quick {
    opacity: 1;
    min-width: 32px;
    min-height: 32px;
  }
}
</style>
