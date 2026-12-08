<!-- CANONICAL SOURCE — provider-sdk/portalkit-vue. Do not edit vendored copies
     under providers/*/portal/src/portalkit/; edit here and run
     `make sync-portalkit`.

     ActionMenu owns the compact overflow trigger and menu keyboard behavior.
     Callers own the action mutation and map the emitted id to their behavior. -->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch, type Component } from 'vue'
import { Check, ChevronDown, ChevronLeft, ChevronRight, Ellipsis, Loader2, Plus } from 'lucide-vue-next'
import { ensureRailgridUIStyles } from '../portalkit/styles'
import { useAnchoredPopover, usePopupHosting } from './useAnchoredPopover'

export type ActionMenuTone = 'neutral' | 'accent' | 'warning' | 'danger'

export interface ActionMenuItem {
  id: string
  label: string
  description?: string
  separatorBefore?: boolean
  tone?: ActionMenuTone
  disabled?: boolean
  busy?: boolean
  icon?: Component
  shortcut?: string
  checked?: boolean
  section?: string
  children?: readonly ActionMenuItem[]
}

const props = withDefaults(defineProps<{
  /** Accessible name for the overflow trigger and menu. */
  label: string
  items: readonly ActionMenuItem[]
  disabled?: boolean
  /** Caller-owned operation in progress after the menu closes. */
  busy?: boolean
  /** Resource-specific progress, for example "Issuing token for automation…". */
  busyLabel?: string
  /** Optional visible trigger text for actions such as dashboard "Add tile". */
  showLabel?: boolean
  /** The whole primary-styled button opens the menu. */
  primaryMenu?: boolean
  /** Primary action turns the menu into a shared split button. */
  primaryLabel?: string
}>(), {
  disabled: false,
  busy: false,
  showLabel: false,
})

const accessibleLabel = computed(() => props.busy
  ? props.busyLabel || `${props.label}…`
  : props.label)
const unavailable = computed(() => props.disabled || props.busy)

const emit = defineEmits<{
  select: [id: string]
  primary: []
}>()

// Standalone provider portals load the exact canonical recipe through the
// shared helper; the host portal already imports the same railgrid-ui.css file.
ensureRailgridUIStyles()

const instanceID = useId()
const triggerID = `k-action-menu-trigger-${instanceID}`
const menuID = `k-action-menu-${instanceID}`
const root = ref<HTMLElement | null>(null)
const {
  open,
  triggerRef: trigger,
  panelRef,
  panelStyle,
  close: closePopover,
  updatePosition,
} = useAnchoredPopover({ width: props.primaryMenu ? 288 : 180, gap: 5, align: 'end' })
const { host: popupHost, modalPopover, reset: resetPopupHost, promote: promotePopup } = usePopupHosting(trigger)
const activeIndex = ref(-1)
const submenuStack = ref<{ id: string; label: string; items: readonly ActionMenuItem[] }[]>([])
const currentSubmenu = computed(() => submenuStack.value[submenuStack.value.length - 1] ?? null)
const visibleItems = computed<readonly ActionMenuItem[]>(() => currentSubmenu.value?.items ?? props.items)

const selectableIndexes = computed(() => visibleItems.value.reduce<number[]>((indexes, item, index) => {
  if (!item.disabled && !item.busy) indexes.push(index)
  return indexes
}, []))

function isSelectable(index: number): boolean {
  const item = visibleItems.value[index]
  return !!item && !item.disabled && !item.busy
}

function firstSelectableIndex(): number {
  return selectableIndexes.value[0] ?? -1
}

function lastSelectableIndex(): number {
  const indexes = selectableIndexes.value
  return indexes[indexes.length - 1] ?? -1
}

function menuItems(): HTMLButtonElement[] {
  return panelRef.value ? [...panelRef.value.querySelectorAll<HTMLButtonElement>('[role="menuitem"], [role="menuitemcheckbox"]')] : []
}

function focusItem(index: number): void {
  activeIndex.value = index
  void nextTick(() => menuItems()[index]?.focus())
}

function openMenu(index = firstSelectableIndex()): void {
  if (unavailable.value || open.value || !props.items.length) return
  submenuStack.value = []
  resetPopupHost()
  open.value = true
  activeIndex.value = index
  void nextTick(async () => {
    if (!open.value) return
    if (!promotePopup(panelRef.value)) await nextTick()
    if (!open.value) return
    updatePosition()
    if (index >= 0) menuItems()[index]?.focus()
  })
}

function closeMenu(restoreFocus = false): void {
  if (!open.value) return
  closePopover()
  submenuStack.value = []
  activeIndex.value = -1
  if (restoreFocus) trigger.value?.focus()
}

function closeMenuAfterTab(): void {
  // The panel is teleported after the owning trigger in document order. Close
  // it and put focus back on that trigger before allowing the browser's native
  // Tab default to run; this keeps exit relative to the trigger and removes
  // teleported menu items from the sequential focus order.
  closeMenu()
  trigger.value?.focus()
}

function toggleMenu(): void {
  if (open.value) closeMenu()
  else openMenu()
}

function onPrimary(): void {
  if (unavailable.value) return
  closeMenu()
  emit('primary')
}

function findItemByID(items: readonly ActionMenuItem[], id: string): ActionMenuItem | undefined {
  for (const candidate of items) {
    if (candidate.id === id) return candidate
    if (candidate.children?.length) {
      const nested = findItemByID(candidate.children, id)
      if (nested) return nested
    }
  }
  return undefined
}

function openSubmenu(item: ActionMenuItem): void {
  if (!item.children?.length) return
  submenuStack.value = [...submenuStack.value, { id: item.id, label: item.label, items: item.children }]
  focusItem(firstSelectableIndex())
}

function exitSubmenu(): boolean {
  if (!submenuStack.value.length) return false
  submenuStack.value = submenuStack.value.slice(0, -1)
  focusItem(firstSelectableIndex())
  return true
}

function select(id: string): void {
  const item = visibleItems.value.find(candidate => candidate.id === id) ?? findItemByID(props.items, id)
  if (!item || unavailable.value || item.disabled || item.busy) return
  if (item.children?.length) {
    openSubmenu(item)
    return
  }
  closeMenu()
  // Restore focus before notifying the caller. A caller may synchronously
  // open a dialog, which must capture the still-connected trigger as its
  // return target rather than the menu item that is about to be removed.
  trigger.value?.focus()
  emit('select', id)
}

function selectActive(): void {
  const item = visibleItems.value[activeIndex.value]
  if (item) select(item.id)
}

function moveActive(direction: 1 | -1): void {
  const count = visibleItems.value.length
  if (count === 0 || selectableIndexes.value.length === 0) return

  let index = activeIndex.value
  for (let attempts = 0; attempts < count; attempts += 1) {
    index = (index + direction + count) % count
    if (isSelectable(index)) {
      focusItem(index)
      return
    }
  }
}

function matchAction(key: string): boolean {
  const count = visibleItems.value.length
  const prefix = key.toLocaleLowerCase()
  for (let offset = 1; offset <= count; offset += 1) {
    const index = (activeIndex.value + offset) % count
    if (isSelectable(index) && visibleItems.value[index].label.trimStart().toLocaleLowerCase().startsWith(prefix)) {
      focusItem(index)
      return true
    }
  }
  return false
}

function handleTriggerKeydown(event: KeyboardEvent): void {
  if (event.isComposing || event.keyCode === 229) return
  if (event.altKey || event.ctrlKey || event.metaKey || (event.shiftKey && event.key !== 'Tab')) return
  if (event.key === 'Escape') {
    if (!open.value) return
    event.preventDefault()
    event.stopPropagation()
    closeMenu(true)
    return
  }
  if (event.key === 'Tab') {
    if (open.value) closeMenuAfterTab()
    return
  }
  if (open.value) return

  if (event.key === 'ArrowDown' || event.key === 'Enter' || event.key === ' ') {
    event.preventDefault()
    openMenu(firstSelectableIndex())
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    openMenu(lastSelectableIndex())
  }
}

function handleMenuKeydown(event: KeyboardEvent): void {
  if (event.isComposing || event.keyCode === 229) return
  if (event.altKey || event.ctrlKey || event.metaKey || (event.shiftKey && event.key !== 'Tab' && (event.key.length !== 1 || event.key === ' '))) return
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    if (!exitSubmenu()) closeMenu(true)
    return
  }
  if (event.key === 'ArrowLeft' && submenuStack.value.length) {
    event.preventDefault()
    exitSubmenu()
    return
  }
  if (event.key === 'ArrowRight') {
    const item = visibleItems.value[activeIndex.value]
    if (item?.children?.length && !item.disabled && !item.busy) {
      event.preventDefault()
      openSubmenu(item)
    }
    return
  }
  if (event.key === 'Tab') {
    closeMenuAfterTab()
    return
  }
  if (event.key === 'Enter' || event.key === ' ' || event.key === 'Spacebar') {
    event.preventDefault()
    selectActive()
    return
  }

  if (event.key === 'Home') {
    event.preventDefault()
    focusItem(firstSelectableIndex())
  } else if (event.key === 'End') {
    event.preventDefault()
    focusItem(lastSelectableIndex())
  } else if (event.key === 'ArrowDown') {
    event.preventDefault()
    moveActive(1)
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    moveActive(-1)
  } else if (event.key.length === 1 && matchAction(event.key)) {
    event.preventDefault()
  }
}

function closeFromOutsidePointer(event: PointerEvent): void {
  const target = event.target as Node | null
  if (!open.value || (target && (root.value?.contains(target) || panelRef.value?.contains(target)))) return
  closeMenu()
}

function closeFromOutsideFocus(event: FocusEvent): void {
  const target = event.target as Node | null
  if (!open.value || (target && (root.value?.contains(target) || panelRef.value?.contains(target)))) return
  closeMenu()
}

function startsDangerGroup(index: number): boolean {
  return index > 0
    && visibleItems.value[index]?.tone === 'danger'
    && visibleItems.value[index - 1]?.tone !== 'danger'
}

function focusTrigger(): void {
  trigger.value?.focus()
}

defineExpose({ focus: focusTrigger })

watch(() => props.items.map(item => ({ id: item.id, selectable: !item.disabled && !item.busy })), (items, previous) => {
  if (!open.value) return
  const previousID = previous[activeIndex.value]?.id
  const retained = items.findIndex(item => item.id === previousID && item.selectable)
  const focused = typeof document === 'undefined' ? null : document.activeElement
  const wasInMenu = !!focused && !!panelRef.value?.contains(focused)
  activeIndex.value = retained >= 0 ? retained : firstSelectableIndex()
  if (wasInMenu) void nextTick(() => {
    if (!open.value || (document.activeElement !== focused && document.activeElement !== document.body)) return
    if (retained >= 0 && document.activeElement === focused) return
    if (activeIndex.value >= 0) menuItems()[activeIndex.value]?.focus()
    else trigger.value?.focus()
  })
})

watch(unavailable, blocked => {
  if (!blocked) return
  const focused = typeof document === 'undefined' ? null : document.activeElement
  const wasInMenu = !!focused && !!panelRef.value?.contains(focused)
  closeMenu()
  if (wasInMenu && props.busy) void nextTick(() => {
    if (document.activeElement === focused || document.activeElement === document.body) trigger.value?.focus()
  })
})

onMounted(() => {
  document.addEventListener('pointerdown', closeFromOutsidePointer, true)
  document.addEventListener('focusin', closeFromOutsideFocus)
})

onBeforeUnmount(() => {
  document.removeEventListener('pointerdown', closeFromOutsidePointer, true)
  document.removeEventListener('focusin', closeFromOutsideFocus)
})
</script>

<template>
  <div ref="root" class="k-action-menu" :class="{ 'k-action-menu--split': primaryLabel }">
    <button
      v-if="primaryLabel"
      type="button"
      class="k-btn k-btn--primary k-action-menu__primary"
      :disabled="disabled"
      :aria-disabled="busy ? 'true' : undefined"
      :aria-busy="busy || undefined"
      @click="onPrimary"
    >
      <Plus :size="16" aria-hidden="true" />{{ primaryLabel }}
    </button>
    <button
      :id="triggerID"
      ref="trigger"
      type="button"
      :class="[
        primaryLabel ? 'k-btn k-btn--primary k-action-menu__split-toggle'
          : primaryMenu ? 'k-btn k-btn--primary'
          : 'k-icon-action k-action-menu__trigger',
        { 'k-action-menu__trigger--with-label': showLabel, 'k-table-action--busy': busy, 'k-table-action--neutral': busy },
      ]"
      :data-k-tip="primaryLabel || primaryMenu ? undefined : accessibleLabel"
      :aria-label="accessibleLabel"
      :aria-busy="busy || undefined"
      :aria-disabled="busy ? 'true' : undefined"
      :aria-controls="menuID"
      aria-haspopup="menu"
      :aria-expanded="open"
      :disabled="disabled && !busy"
      @click="toggleMenu"
      @keydown="handleTriggerKeydown"
    >
      <Loader2 v-if="busy" class="k-action-menu__busy" :size="16" :stroke-width="1.75" aria-hidden="true" />
      <ChevronDown v-else-if="primaryLabel" :size="16" aria-hidden="true" />
      <Plus v-else-if="primaryMenu" :size="16" aria-hidden="true" />
      <Ellipsis v-else :size="16" :stroke-width="1.75" aria-hidden="true" />
      <span v-if="primaryMenu">{{ accessibleLabel }}</span>
      <span v-else-if="showLabel" class="k-action-menu__trigger-label">{{ accessibleLabel }}</span>
      <ChevronDown v-if="primaryMenu" :size="14" aria-hidden="true" />
    </button>
    <span class="k-table__live" role="status" aria-live="polite" aria-atomic="true">{{ busy ? accessibleLabel : '' }}</span>

    <!-- Native modal dialogs make the rest of the document inert. Keep the
         menu in the dialog's top layer when its trigger is inside one. -->
    <Teleport :to="popupHost">
      <div
        v-if="open"
        :id="menuID"
        ref="panelRef"
        class="k-menu k-action-menu__menu"
        :class="{ 'k-action-menu__menu--primary': primaryMenu }"
        :style="[modalPopover ? { inset: 'auto', margin: '0' } : {}, panelStyle]"
        :popover="modalPopover ? 'manual' : undefined"
        role="menu"
        :aria-label="label"
        :aria-labelledby="triggerID"
        @keydown="handleMenuKeydown"
      >
        <button
          v-if="currentSubmenu"
          type="button"
          class="k-action-menu__submenu-header"
          @click="exitSubmenu"
        >
          <ChevronLeft :size="14" aria-hidden="true" />
          <span>{{ currentSubmenu.label }}</span>
        </button>
        <template v-for="(item, index) in visibleItems" :key="item.id">
          <div v-if="item.separatorBefore || startsDangerGroup(index)" class="k-menu-sep" role="separator" aria-hidden="true" />
          <div v-if="item.section" class="k-action-menu__section">{{ item.section }}</div>
          <button
            type="button"
            class="k-menu-item k-action-menu__item"
            :class="item.tone ? `k-menu-item--${item.tone}` : undefined"
            v-if="typeof item.checked !== 'boolean'"
            role="menuitem"
            :aria-haspopup="item.children?.length ? 'menu' : undefined"
            :aria-label="item.description ? item.label : undefined"
            :aria-describedby="item.description ? `${menuID}-description-${index}` : undefined"
            :disabled="item.disabled || item.busy"
            :aria-disabled="item.disabled || item.busy ? 'true' : undefined"
            :aria-busy="item.busy ? 'true' : undefined"
            :tabindex="index === activeIndex && isSelectable(index) ? 0 : -1"
            @focus="activeIndex = index"
            @click="select(item.id)"
          >
            <Loader2 v-if="item.busy" class="k-action-menu__busy" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <component :is="item.icon" v-else-if="item.icon" class="k-action-menu__icon" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span v-if="item.description" class="k-action-menu__copy">
              <span class="k-action-menu__label">{{ item.label }}</span>
              <span :id="`${menuID}-description-${index}`" class="k-action-menu__description">{{ item.description }}</span>
            </span>
            <span v-else>{{ item.label }}</span>
            <span v-if="item.shortcut" class="k-action-menu__shortcut">{{ item.shortcut }}</span>
            <ChevronRight v-if="item.children?.length" class="k-action-menu__chevron" :size="14" aria-hidden="true" />
          </button>
          <button
            v-else
            type="button"
            class="k-menu-item k-action-menu__item"
            :class="item.tone ? `k-menu-item--${item.tone}` : undefined"
            role="menuitemcheckbox"
            :aria-checked="item.checked"
            :aria-label="item.description ? item.label : undefined"
            :aria-describedby="item.description ? `${menuID}-description-${index}` : undefined"
            :disabled="item.disabled || item.busy"
            :aria-disabled="item.disabled || item.busy ? 'true' : undefined"
            :aria-busy="item.busy ? 'true' : undefined"
            :tabindex="index === activeIndex && isSelectable(index) ? 0 : -1"
            @focus="activeIndex = index"
            @click="select(item.id)"
          >
            <Loader2 v-if="item.busy" class="k-action-menu__busy" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <Check v-else class="k-action-menu__check" :class="{ 'k-action-menu__check--empty': !item.checked }" :size="14" :stroke-width="2" aria-hidden="true" />
            <component :is="item.icon" v-if="item.icon && !item.busy" class="k-action-menu__icon" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span v-if="item.description" class="k-action-menu__copy">
              <span class="k-action-menu__label">{{ item.label }}</span>
              <span :id="`${menuID}-description-${index}`" class="k-action-menu__description">{{ item.description }}</span>
            </span>
            <span v-else>{{ item.label }}</span>
            <span v-if="item.shortcut" class="k-action-menu__shortcut">{{ item.shortcut }}</span>
          </button>
        </template>
      </div>
    </Teleport>
  </div>
</template>

<style scoped>
.k-action-menu__menu--primary { width: 288px; }
.k-action-menu__copy { display: grid; gap: 2px; }
.k-action-menu__label { color: var(--color-text-primary); font-weight: 600; }
.k-action-menu__description { color: var(--color-text-secondary); }
</style>
