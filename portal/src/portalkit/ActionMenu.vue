<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch, type Component, type ComponentPublicInstance } from 'vue'
import { ArrowLeft, Check, ChevronDown, ChevronRight, Ellipsis, EllipsisVertical, Loader2, Plus } from 'lucide-vue-next'
import { useAnchoredPopover, usePopupHosting } from './useAnchoredPopover'

export type ActionMenuTone = 'neutral' | 'accent' | 'warning' | 'danger'

export interface ActionMenuItem {
  id: string
  label: string
  description?: string
  hint?: string
  icon?: Component
  shortcut?: string
  section?: string
  checked?: boolean
  closeOnSelect?: boolean
  separatorBefore?: boolean
  tone?: ActionMenuTone
  disabled?: boolean
  busy?: boolean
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
  /** Overflow trigger icon orientation. */
  orientation?: 'horizontal' | 'vertical'
  /** Render the overflow trigger borderless/transparent at rest. */
  quiet?: boolean
  /** Horizontal alignment of the menu relative to its trigger. */
  align?: 'start' | 'end'
  /** Preferred side for desktop flyout submenus (auto-flips when clipped). */
  submenuDirection?: 'left' | 'right'
  /** Explicit panel width in CSS pixels. */
  wide?: number
  /** Compact trigger sizing for inline rows (comments, revisions, tabs). */
  size?: 'md' | 'sm'
  /** Explicitly render the bordered overflow box trigger. */
  bordered?: boolean
  /** Extra class(es) applied to teleported root menu and flyout panels. */
  panelClass?: string | string[] | Record<string, boolean>
  /** Optional CSS selector for the enclosing pane used to size drilldown/flyout bounds. */
  paneSelector?: string
}>(), {
  disabled: false,
  busy: false,
  showLabel: false,
  orientation: 'horizontal',
  quiet: false,
  align: 'end',
  size: 'md',
  bordered: false,
  panelClass: undefined,
  paneSelector: undefined,
})

const accessibleLabel = computed(() => props.busy
  ? props.busyLabel || `${props.label}…`
  : props.label)
const unavailable = computed(() => props.disabled || props.busy)
const isQuietTrigger = computed(() => (props.quiet && !props.bordered) && !props.primaryLabel && !props.primaryMenu)

const emit = defineEmits<{
  select: [id: string]
  primary: []
  openChange: [open: boolean]
}>()

// Standalone provider portals load the exact canonical recipe through the
// shared helper; the host portal already imports the same railgrid-ui.css file.

const instanceID = useId()
const triggerID = `k-action-menu-trigger-${instanceID}`
const menuID = `k-action-menu-${instanceID}`
const root = ref<HTMLElement | null>(null)
const defaultWidth = computed(() => props.wide ?? (props.primaryMenu ? 288 : 216))
const {
  open,
  triggerRef: trigger,
  panelRef,
  panelStyle,
  close: closePopover,
  updatePosition,
} = useAnchoredPopover({ width: defaultWidth.value, gap: 5, align: props.align })
const { host: popupHost, modalPopover, reset: resetPopupHost, promote: promotePopup } = usePopupHosting(trigger)

const activeIndex = ref(-1)
const flyoutActiveIndexes = ref<number[]>([])
const submenuStack = ref<string[]>([])
const flyoutRefs = new Map<string, HTMLElement>()
const flyoutStyles = ref<Record<string, string>[]>([])
const navigationAnnouncement = ref('')
const portalTheme = ref<string | undefined>(undefined)
const paneBounds = ref({ left: 8, right: typeof window === 'undefined' ? 1272 : Math.max(9, window.innerWidth - 8) })
let paneObserver: ResizeObserver | null = null

const paneAvailableWidth = computed(() => Math.max(1, paneBounds.value.right - paneBounds.value.left))
const drilldown = computed(() => paneAvailableWidth.value < 650)
const customWidthStyle = computed(() => (props.wide ? { width: `${props.wide}px` } : undefined))

type MenuRow =
  | { kind: 'back'; label: string }
  | { kind: 'item'; item: ActionMenuItem }

function measurePane(): void {
  if (typeof window === 'undefined') return
  const vw = Math.max(1, window.innerWidth)
  if (props.paneSelector) {
    const pane = trigger.value?.closest(props.paneSelector)?.getBoundingClientRect()
    if (pane && pane.width > 0) {
      paneBounds.value = {
        left: Math.ceil(Math.max(0, pane.left) + 8),
        right: Math.floor(Math.min(vw, pane.right) - 8),
      }
      return
    }
  }
  paneBounds.value = { left: 8, right: Math.max(9, vw - 8) }
}

function disconnectPaneObserver(): void {
  paneObserver?.disconnect()
  paneObserver = null
}

function observePane(): void {
  disconnectPaneObserver()
  if (!props.paneSelector || typeof ResizeObserver === 'undefined') return
  const target = trigger.value?.closest(props.paneSelector)
  if (!target) return
  paneObserver = new ResizeObserver(() => {
    measurePane()
    if (open.value && !drilldown.value && flyoutChain.value.length) placeAllFlyouts()
  })
  paneObserver.observe(target)
}

function resolveSubmenuChain(stack: readonly string[]): ActionMenuItem[] {
  const chain: ActionMenuItem[] = []
  let list: readonly ActionMenuItem[] = props.items
  for (const id of stack) {
    const found = list.find(item => item.id === id)
    if (!found || found.disabled || found.busy || !found.children?.length) break
    chain.push(found)
    list = found.children
  }
  return chain
}

const currentDrilldownSubmenu = computed(() => {
  if (!drilldown.value || !submenuStack.value.length) return null
  const chain = resolveSubmenuChain(submenuStack.value)
  if (!chain.length) return null
  const current = chain[chain.length - 1]!
  const parentLabel = chain.length > 1 ? chain[chain.length - 2]!.label : props.label
  return { id: current.id, label: current.label, parentLabel, items: current.children! }
})

const flyoutChain = computed<ActionMenuItem[]>(() => {
  if (drilldown.value || !submenuStack.value.length) return []
  return resolveSubmenuChain(submenuStack.value)
})

function flyoutKey(level: number, itemID?: string): string | null {
  const id = itemID ?? flyoutChain.value[level]?.id
  return id ? `${level}:${id}` : null
}

function setFlyoutRef(key: string, el: Element | ComponentPublicInstance | null): void {
  if (el instanceof HTMLElement) flyoutRefs.set(key, el)
  else flyoutRefs.delete(key)
}

function flyoutPanel(level: number): HTMLElement | null {
  const key = flyoutKey(level)
  return key ? (flyoutRefs.get(key) ?? null) : null
}

function flyoutItemsAt(level: number): readonly ActionMenuItem[] {
  return flyoutChain.value[level]?.children ?? []
}

function flyoutSelectableIndexesAt(level: number): number[] {
  return flyoutItemsAt(level).reduce<number[]>((indexes, item, index) => {
    if (!item.disabled && !item.busy) indexes.push(index)
    return indexes
  }, [])
}

function flyoutActiveIndexAt(level: number): number {
  return flyoutActiveIndexes.value[level] ?? -1
}

function setFlyoutActiveIndex(level: number, index: number): void {
  const next = [...flyoutActiveIndexes.value]
  while (next.length <= level) next.push(-1)
  next[level] = index
  flyoutActiveIndexes.value = next
}

function clearFlyoutsState(): void {
  submenuStack.value = []
  flyoutActiveIndexes.value = []
  flyoutStyles.value = []
}

function flyoutLevelFromKey(key: string): number {
  const colonIdx = key.indexOf(':')
  const level = colonIdx > 0 ? Number.parseInt(key.slice(0, colonIdx), 10) : -1
  return Number.isNaN(level) ? -1 : level
}

function focusedFlyoutLevel(target: Node | null = typeof document === 'undefined' ? null : document.activeElement): number {
  if (!target) return -1
  for (const [key, el] of flyoutRefs) {
    if (el.isConnected && el.contains(target)) return flyoutLevelFromKey(key)
  }
  return -1
}

function hasFocusInFlyout(minLevel = 0): boolean {
  return focusedFlyoutLevel() >= minLevel
}

const visibleRows = computed<MenuRow[]>(() => {
  const drill = currentDrilldownSubmenu.value
  if (drill) {
    return [
      { kind: 'back', label: `Back to ${drill.parentLabel}` },
      ...drill.items.map(item => ({ kind: 'item' as const, item })),
    ]
  }
  return props.items.map(item => ({ kind: 'item' as const, item }))
})

const selectableIndexes = computed(() => visibleRows.value.reduce<number[]>((indexes, row, index) => {
  if (row.kind === 'back' || (!row.item.disabled && !row.item.busy)) indexes.push(index)
  return indexes
}, []))

function isSelectable(index: number): boolean {
  const row = visibleRows.value[index]
  return !!row && (row.kind === 'back' || (!row.item.disabled && !row.item.busy))
}

function isFlyoutSelectable(level: number, index: number): boolean {
  const item = flyoutItemsAt(level)[index]
  return !!item && !item.disabled && !item.busy
}

function firstSelectableIndex(): number {
  return selectableIndexes.value[0] ?? -1
}

function lastSelectableIndex(): number {
  const indexes = selectableIndexes.value
  return indexes[indexes.length - 1] ?? -1
}

function firstActionIndex(): number {
  const index = visibleRows.value.findIndex((row, rowIndex) => row.kind === 'item' && isSelectable(rowIndex))
  return index >= 0 ? index : firstSelectableIndex()
}

function firstFlyoutSelectableIndex(level: number): number {
  return flyoutSelectableIndexesAt(level)[0] ?? -1
}

function lastFlyoutSelectableIndex(level: number): number {
  const indexes = flyoutSelectableIndexesAt(level)
  return indexes[indexes.length - 1] ?? -1
}

function panelControls(container: HTMLElement | null): HTMLButtonElement[] {
  return container ? [...container.querySelectorAll<HTMLButtonElement>('[role="menuitem"], [role="menuitemcheckbox"]')] : []
}

function actionRow(container: HTMLElement | null | undefined, id: string): HTMLButtonElement | null {
  if (!container) return null
  return container.querySelector<HTMLButtonElement>(`[data-action-id="${CSS.escape(id)}"]:not(:disabled)`)
}

function focusItem(index: number): void {
  activeIndex.value = index
  void nextTick(() => {
    if (open.value && activeIndex.value === index) panelControls(panelRef.value)[index]?.focus({ preventScroll: true })
  })
}

function focusFlyoutItem(level: number, index: number): void {
  setFlyoutActiveIndex(level, index)
  void nextTick(() => {
    if (open.value && flyoutChain.value[level] && flyoutActiveIndexAt(level) === index) {
      panelControls(flyoutPanel(level))[index]?.focus({ preventScroll: true })
    }
  })
}

function placeFlyout(level: number, row: HTMLElement): void {
  const parentEl = level === 0 ? panelRef.value : flyoutPanel(level - 1)
  const menuEl = flyoutPanel(level)
  const parent = parentEl?.getBoundingClientRect()
  const menu = menuEl?.getBoundingClientRect()
  if (!parent || !menu || typeof window === 'undefined') return
  const rowRect = row.getBoundingClientRect()
  const minLeft = paneBounds.value.left
  const maxRight = Math.max(minLeft + 1, paneBounds.value.right)
  const menuWidth = menu.width || 202
  const menuHeight = menu.height || 240
  const parentStyle = level === 0 ? panelStyle.value : (flyoutStyles.value[level - 1] ?? {})
  const parentLeft = parentStyle.left ? Number.parseFloat(parentStyle.left) : parent.left
  const parentTop = parentStyle.top ? Number.parseFloat(parentStyle.top) : parent.top
  const parentWidth = parent.width || (level === 0 ? defaultWidth.value : 202)
  const leftPos = parentLeft - menuWidth - 4
  const rightPos = parentLeft + parentWidth + 4
  const preferLeft = (props.submenuDirection ?? (props.align === 'end' ? 'left' : 'right')) === 'left'
  const preferred = (preferLeft || rightPos + menuWidth > maxRight) && leftPos >= minLeft
    ? leftPos
    : rightPos
  const clampedLeft = Math.max(minLeft, Math.min(preferred, maxRight - menuWidth))
  const rowOffset = parent.height > 0 ? rowRect.top - parent.top : 0
  const clampedTop = Math.max(6, Math.min(parentTop + rowOffset - 5, window.innerHeight - menuHeight - 6))
  const nextStyles = [...flyoutStyles.value]
  while (nextStyles.length < level) nextStyles.push({})
  nextStyles[level] = {
    left: `${Math.round(clampedLeft)}px`,
    top: `${Math.round(clampedTop)}px`,
    maxHeight: `${Math.max(120, window.innerHeight - 12)}px`,
  }
  flyoutStyles.value = nextStyles
}

function placeAllFlyouts(): void {
  for (let level = 0; level < flyoutChain.value.length; level += 1) {
    const parentEl = level === 0 ? panelRef.value : flyoutPanel(level - 1)
    const item = flyoutChain.value[level]
    if (!item) break
    const row = actionRow(parentEl, item.id)
    if (row) placeFlyout(level, row)
  }
}

async function openFlyout(level: number, item: ActionMenuItem, row: HTMLElement, focus = false): Promise<void> {
  if (!item.children?.length || item.disabled || item.busy) return
  const sameFlyout = flyoutChain.value[level]?.id === item.id
  const hasDeeper = flyoutChain.value.length > level + 1
  if (!sameFlyout || hasDeeper) {
    const prefix = flyoutChain.value.slice(0, level).map(entry => entry.id)
    submenuStack.value = [...prefix, item.id]
    const nextActive = flyoutActiveIndexes.value.slice(0, sameFlyout ? level + 1 : level)
    if (!sameFlyout || focus) {
      nextActive[level] = focus ? firstFlyoutSelectableIndex(level) : -1
    }
    flyoutActiveIndexes.value = nextActive
    flyoutStyles.value = flyoutStyles.value.slice(0, sameFlyout ? level + 1 : level)
  }
  await nextTick()
  if (!open.value || drilldown.value || flyoutChain.value[level]?.id !== item.id) return
  const menuEl = flyoutPanel(level)
  if (modalPopover.value && menuEl) {
    try {
      menuEl.showPopover?.()
    } catch {
      // Ignore if already open or unsupported in test environments.
    }
  }
  placeFlyout(level, row)
  if (focus) {
    const first = firstFlyoutSelectableIndex(level)
    if (first >= 0) focusFlyoutItem(level, first)
  }
}

function closeFlyoutsFrom(level: number, restoreParentFocus = false): void {
  const closedParentID = flyoutChain.value[level]?.id
  if (submenuStack.value.length <= level) return
  submenuStack.value = submenuStack.value.slice(0, level)
  flyoutActiveIndexes.value = flyoutActiveIndexes.value.slice(0, level)
  flyoutStyles.value = flyoutStyles.value.slice(0, level)
  if (restoreParentFocus && closedParentID) {
    if (level === 0) {
      const idx = visibleRows.value.findIndex(row => row.kind === 'item' && row.item.id === closedParentID)
      if (idx >= 0) focusItem(idx)
      else void nextTick(() => actionRow(panelRef.value, closedParentID)?.focus({ preventScroll: true }))
    } else {
      const parentLevel = level - 1
      const idx = flyoutItemsAt(parentLevel).findIndex(item => item.id === closedParentID)
      if (idx >= 0) focusFlyoutItem(parentLevel, idx)
      else void nextTick(() => actionRow(flyoutPanel(parentLevel), closedParentID)?.focus({ preventScroll: true }))
    }
  }
}

function openMenu(index = firstSelectableIndex()): void {
  if (unavailable.value || open.value || !props.items.length) return
  measurePane()
  observePane()
  clearFlyoutsState()
  navigationAnnouncement.value = ''
  portalTheme.value = trigger.value?.closest('[data-theme]')?.getAttribute('data-theme') || undefined
  resetPopupHost()
  open.value = true
  activeIndex.value = index
  void nextTick(async () => {
    if (!open.value) return
    if (!promotePopup(panelRef.value)) await nextTick()
    if (!open.value) return
    updatePosition()
    if (index >= 0) panelControls(panelRef.value)[index]?.focus({ preventScroll: true })
  })
}

function closeMenu(restoreFocus = false): void {
  if (!open.value) return
  disconnectPaneObserver()
  closePopover()
  clearFlyoutsState()
  navigationAnnouncement.value = ''
  activeIndex.value = -1
  if (restoreFocus) trigger.value?.focus({ preventScroll: true })
}

function closeMenuAfterTab(): void {
  // The panel is teleported after the owning trigger in document order. Close
  // it and put focus back on that trigger before allowing the browser's native
  // Tab default to run; this keeps exit relative to the trigger and removes
  // teleported menu items from the sequential focus order.
  closeMenu()
  trigger.value?.focus({ preventScroll: true })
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

function enterDrilldown(item: ActionMenuItem): void {
  if (!item.children?.length || item.disabled || item.busy) return
  submenuStack.value = [...submenuStack.value, item.id]
  activeIndex.value = -1
  navigationAnnouncement.value = `Opened ${item.label} menu.`
  void nextTick(() => focusItem(firstActionIndex()))
}

function exitDrilldown(): boolean {
  if (!drilldown.value || !submenuStack.value.length) return false
  const exitedID = submenuStack.value[submenuStack.value.length - 1]
  submenuStack.value = submenuStack.value.slice(0, -1)
  activeIndex.value = -1
  const parentLabel = currentDrilldownSubmenu.value?.label ?? props.label
  navigationAnnouncement.value = `Returned to ${parentLabel}.`
  void nextTick(() => {
    const parentIndex = visibleRows.value.findIndex(row => row.kind === 'item' && row.item.id === exitedID)
    focusItem(parentIndex >= 0 ? parentIndex : firstSelectableIndex())
  })
  return true
}

function itemRole(item: ActionMenuItem): 'menuitem' | 'menuitemcheckbox' {
  return typeof item.checked === 'boolean' && !item.children?.length ? 'menuitemcheckbox' : 'menuitem'
}

function itemDescription(item: ActionMenuItem): string | undefined {
  const hint = item.hint?.trim() || ''
  const submenu = item.children?.length ? `Opens the ${item.label} menu.` : ''
  const combined = [hint, submenu].filter(Boolean).join(' ')
  return combined || undefined
}

function selectItem(item: ActionMenuItem, rowEl?: HTMLElement | null, childFlyoutLevel = 0): void {
  if (unavailable.value || item.disabled || item.busy) return
  if (item.children?.length) {
    if (drilldown.value) {
      enterDrilldown(item)
    } else if (rowEl) {
      void openFlyout(childFlyoutLevel, item, rowEl, true)
    }
    return
  }
  if (item.closeOnSelect === false || (typeof item.checked === 'boolean' && item.closeOnSelect !== true)) {
    emit('select', item.id)
    return
  }
  closeMenu()
  // Restore focus before notifying the caller. A caller may synchronously
  // open a dialog, which must capture the still-connected trigger as its
  // return target rather than the menu item that is about to be removed.
  trigger.value?.focus({ preventScroll: true })
  emit('select', item.id)
}

function activateRootRow(index: number): void {
  const row = visibleRows.value[index]
  if (!row || !isSelectable(index)) return
  if (row.kind === 'back') {
    exitDrilldown()
    return
  }
  selectItem(row.item, panelControls(panelRef.value)[index], 0)
}

function activateFlyoutRow(level: number, index: number): void {
  const item = flyoutItemsAt(level)[index]
  if (!item || !isFlyoutSelectable(level, index)) return
  selectItem(item, panelControls(flyoutPanel(level))[index], level + 1)
}

function selectActiveFlyout(level: number): void {
  const active = flyoutActiveIndexAt(level)
  const item = flyoutItemsAt(level)[active]
  if (item) selectItem(item, panelControls(flyoutPanel(level))[active], level + 1)
}

function moveActive(direction: 1 | -1): void {
  const indexes = selectableIndexes.value
  if (!indexes.length) return
  const pos = indexes.indexOf(activeIndex.value)
  const nextPos = pos < 0
    ? (direction > 0 ? 0 : indexes.length - 1)
    : (pos + direction + indexes.length) % indexes.length
  focusItem(indexes[nextPos]!)
}

function moveFlyoutActive(level: number, direction: 1 | -1): void {
  const indexes = flyoutSelectableIndexesAt(level)
  if (!indexes.length) return
  const pos = indexes.indexOf(flyoutActiveIndexAt(level))
  const nextPos = pos < 0
    ? (direction > 0 ? 0 : indexes.length - 1)
    : (pos + direction + indexes.length) % indexes.length
  focusFlyoutItem(level, indexes[nextPos]!)
}

function matchAction(key: string): boolean {
  const count = visibleRows.value.length
  const prefix = key.toLocaleLowerCase()
  for (let offset = 1; offset <= count; offset += 1) {
    const index = (activeIndex.value + offset) % count
    const row = visibleRows.value[index]
    if (row?.kind === 'item' && isSelectable(index) && row.item.label.trimStart().toLocaleLowerCase().startsWith(prefix)) {
      focusItem(index)
      return true
    }
  }
  return false
}

function matchFlyoutAction(level: number, key: string): boolean {
  const items = flyoutItemsAt(level)
  const count = items.length
  const currentActive = flyoutActiveIndexAt(level)
  const prefix = key.toLocaleLowerCase()
  for (let offset = 1; offset <= count; offset += 1) {
    const index = (currentActive + offset) % count
    const item = items[index]
    if (item && isFlyoutSelectable(level, index) && item.label.trimStart().toLocaleLowerCase().startsWith(prefix)) {
      focusFlyoutItem(level, index)
      return true
    }
  }
  return false
}

function handleRootPointerEnter(row: MenuRow, index: number, event: PointerEvent): void {
  if (drilldown.value) return
  if (event.pointerType && event.pointerType !== 'mouse') return
  const focusInFlyout = hasFocusInFlyout(0)
  if (row.kind === 'item' && row.item.children?.length && !row.item.disabled && !row.item.busy) {
    const switchingFlyout = !!flyoutChain.value[0] && flyoutChain.value[0].id !== row.item.id
    const focusInClosing = hasFocusInFlyout(switchingFlyout ? 0 : 1)
    void openFlyout(0, row.item, event.currentTarget as HTMLElement, false)
    if (focusInClosing) focusItem(index)
    else activeIndex.value = index
  } else if (flyoutChain.value.length) {
    closeFlyoutsFrom(0, false)
    if (focusInFlyout) {
      const targetIndex = isSelectable(index) ? index : firstSelectableIndex()
      if (targetIndex >= 0) focusItem(targetIndex)
      else trigger.value?.focus({ preventScroll: true })
    }
  }
}

function handleFlyoutPointerEnter(level: number, item: ActionMenuItem, index: number, event: PointerEvent): void {
  if (drilldown.value) return
  if (event.pointerType && event.pointerType !== 'mouse') return
  const childLevel = level + 1
  const focusInDeeper = hasFocusInFlyout(childLevel)
  if (item.children?.length && !item.disabled && !item.busy) {
    const switchingFlyout = !!flyoutChain.value[childLevel] && flyoutChain.value[childLevel]!.id !== item.id
    const focusInClosing = hasFocusInFlyout(switchingFlyout ? childLevel : childLevel + 1)
    void openFlyout(childLevel, item, event.currentTarget as HTMLElement, false)
    if (focusInClosing) focusFlyoutItem(level, index)
    else setFlyoutActiveIndex(level, index)
  } else if (flyoutChain.value.length > childLevel) {
    closeFlyoutsFrom(childLevel, false)
    if (focusInDeeper) {
      const targetIndex = isFlyoutSelectable(level, index) ? index : firstFlyoutSelectableIndex(level)
      if (targetIndex >= 0) focusFlyoutItem(level, targetIndex)
      else trigger.value?.focus({ preventScroll: true })
    }
  }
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
    if (drilldown.value && exitDrilldown()) return
    if (!drilldown.value && flyoutChain.value.length) {
      closeFlyoutsFrom(0, true)
      return
    }
    closeMenu(true)
    return
  }
  if (event.key === 'ArrowLeft' && drilldown.value && submenuStack.value.length) {
    event.preventDefault()
    exitDrilldown()
    return
  }
  if (event.key === 'ArrowRight') {
    const row = visibleRows.value[activeIndex.value]
    if (row?.kind === 'item' && row.item.children?.length && !row.item.disabled && !row.item.busy) {
      event.preventDefault()
      if (drilldown.value) enterDrilldown(row.item)
      else {
        const el = panelControls(panelRef.value)[activeIndex.value]
        if (el) void openFlyout(0, row.item, el, true)
      }
    }
    return
  }
  if (event.key === 'Tab') {
    closeMenuAfterTab()
    return
  }
  if (event.key === 'Enter' || event.key === ' ' || event.key === 'Spacebar') {
    event.preventDefault()
    activateRootRow(activeIndex.value)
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

function handleSubmenuKeydown(level: number, event: KeyboardEvent): void {
  if (event.isComposing || event.keyCode === 229) return
  if (event.altKey || event.ctrlKey || event.metaKey || (event.shiftKey && event.key !== 'Tab' && (event.key.length !== 1 || event.key === ' '))) return
  if (event.key === 'Escape' || event.key === 'ArrowLeft') {
    event.preventDefault()
    event.stopPropagation()
    closeFlyoutsFrom(level, true)
    return
  }
  if (event.key === 'ArrowRight') {
    const active = flyoutActiveIndexAt(level)
    const item = flyoutItemsAt(level)[active]
    if (item?.children?.length && !item.disabled && !item.busy) {
      event.preventDefault()
      event.stopPropagation()
      const el = panelControls(flyoutPanel(level))[active]
      if (el) void openFlyout(level + 1, item, el, true)
    }
    return
  }
  if (event.key === 'Tab') {
    closeMenuAfterTab()
    return
  }
  if (event.key === 'Enter' || event.key === ' ' || event.key === 'Spacebar') {
    event.preventDefault()
    selectActiveFlyout(level)
    return
  }

  if (event.key === 'Home') {
    event.preventDefault()
    focusFlyoutItem(level, firstFlyoutSelectableIndex(level))
  } else if (event.key === 'End') {
    event.preventDefault()
    focusFlyoutItem(level, lastFlyoutSelectableIndex(level))
  } else if (event.key === 'ArrowDown') {
    event.preventDefault()
    moveFlyoutActive(level, 1)
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    moveFlyoutActive(level, -1)
  } else if (event.key.length === 1 && matchFlyoutAction(level, event.key)) {
    event.preventDefault()
  }
}

function isInsideMenu(target: Node | null): boolean {
  if (!target) return false
  return !!(root.value?.contains(target) || panelRef.value?.contains(target) || focusedFlyoutLevel(target) >= 0)
}

function closeFromOutsidePointer(event: PointerEvent): void {
  const target = event.target as Node | null
  if (!open.value || isInsideMenu(target)) return
  closeMenu()
}

function closeFromOutsideFocus(event: FocusEvent): void {
  const target = event.target as Node | null
  if (!open.value || isInsideMenu(target)) return
  closeMenu()
}

function showsSeparatorBefore(index: number): boolean {
  if (index <= 0) return false
  const current = visibleRows.value[index]
  const previous = visibleRows.value[index - 1]
  if (current?.kind !== 'item' || previous?.kind !== 'item') return false
  return !!current.item.separatorBefore || (current.item.tone === 'danger' && previous.item.tone !== 'danger')
}

function showsFlyoutSeparatorBefore(level: number, index: number): boolean {
  if (index <= 0) return false
  const items = flyoutItemsAt(level)
  const current = items[index]
  const previous = items[index - 1]
  if (!current || !previous) return false
  return !!current.separatorBefore || (current.tone === 'danger' && previous.tone !== 'danger')
}

function focusTrigger(): void {
  trigger.value?.focus({ preventScroll: true })
}

defineExpose({ focus: focusTrigger, root })

watch(open, isOpen => {
  emit('openChange', isOpen)
})

watch(paneBounds, () => {
  if (!open.value || !trigger.value?.isConnected) return
  updatePosition()
  if (!drilldown.value && flyoutChain.value.length) {
    void nextTick(() => {
      if (open.value && !drilldown.value && flyoutChain.value.length) placeAllFlyouts()
    })
  }
}, { flush: 'post' })

watch(panelStyle, () => {
  if (!open.value || drilldown.value || !flyoutChain.value.length) return
  placeAllFlyouts()
}, { flush: 'post' })

watch(drilldown, async () => {
  if (!open.value || !submenuStack.value.length) return
  const ownerID = submenuStack.value[0]
  const focused = typeof document === 'undefined' ? null : document.activeElement
  const ownedFocus = !!focused && (!!panelRef.value?.contains(focused) || hasFocusInFlyout(0))
  clearFlyoutsState()
  navigationAnnouncement.value = ''
  if (!ownedFocus || !ownerID) return
  await nextTick()
  if (!open.value || submenuStack.value.length || !trigger.value?.isConnected) return
  const idx = visibleRows.value.findIndex(row => row.kind === 'item' && row.item.id === ownerID)
  focusItem(idx >= 0 ? idx : firstSelectableIndex())
})

type ItemStateSnapshot = [string, string, boolean, boolean, boolean | undefined, ItemStateSnapshot[] | undefined]

function snapshotItemState(items: readonly ActionMenuItem[]): ItemStateSnapshot[] {
  return items.map(item => [
    item.id,
    item.label,
    !!item.disabled,
    !!item.busy,
    item.checked,
    item.children?.length ? snapshotItemState(item.children) : undefined,
  ])
}

const itemsStateSignature = computed(() => JSON.stringify(snapshotItemState(props.items)))

watch(itemsStateSignature, () => {
  if (!open.value) return
  const focused = typeof document === 'undefined' ? null : (document.activeElement as HTMLElement | null)
  const currentFocusedFlyoutLevel = focusedFlyoutLevel(focused)
  const inFlyout = currentFocusedFlyoutLevel >= 0
  const inPanel = !!focused && !!panelRef.value?.contains(focused)
  const focusedActionID = focused?.getAttribute('data-action-id') ?? null

  const previousStack = [...submenuStack.value]
  const validChain = resolveSubmenuChain(previousStack)
  submenuStack.value = validChain.map(item => item.id)

  if (!drilldown.value && flyoutChain.value.length) {
    const nextActive = flyoutChain.value.map((_, level) => {
      const items = flyoutItemsAt(level)
      const current = flyoutActiveIndexes.value[level] ?? -1
      if (level === currentFocusedFlyoutLevel) {
        const flyoutIdx = focusedActionID
          ? items.findIndex(item => item.id === focusedActionID && !item.disabled && !item.busy)
          : -1
        return flyoutIdx >= 0 ? flyoutIdx : firstFlyoutSelectableIndex(level)
      }
      const existing = items[current]
      if (existing && !existing.disabled && !existing.busy) return current
      return -1
    })
    flyoutActiveIndexes.value = nextActive
    flyoutStyles.value = flyoutStyles.value.slice(0, flyoutChain.value.length)

    if (inFlyout && currentFocusedFlyoutLevel < flyoutChain.value.length) {
      const targetLevel = currentFocusedFlyoutLevel
      void nextTick(() => {
        if (!open.value || drilldown.value || !flyoutChain.value[targetLevel]) return
        const targetIdx = flyoutActiveIndexAt(targetLevel)
        if (targetIdx >= 0) {
          panelControls(flyoutPanel(targetLevel))[targetIdx]?.focus({ preventScroll: true })
        }
        placeAllFlyouts()
      })
      return
    }
    if (inFlyout) {
      const fallbackLevel = flyoutChain.value.length - 1
      const exitedChildID = previousStack[flyoutChain.value.length]
      const items = flyoutItemsAt(fallbackLevel)
      const preferredChildIndex = exitedChildID
        ? items.findIndex(item => item.id === exitedChildID && !item.disabled && !item.busy)
        : -1
      const targetIndex = preferredChildIndex >= 0 ? preferredChildIndex : firstFlyoutSelectableIndex(fallbackLevel)
      setFlyoutActiveIndex(fallbackLevel, targetIndex)
      void nextTick(() => {
        if (!open.value || drilldown.value || !flyoutChain.value[fallbackLevel]) return
        if (targetIndex >= 0) panelControls(flyoutPanel(fallbackLevel))[targetIndex]?.focus({ preventScroll: true })
        else trigger.value?.focus({ preventScroll: true })
        placeAllFlyouts()
      })
      return
    }
    void nextTick(() => {
      if (open.value && !drilldown.value && flyoutChain.value.length) placeAllFlyouts()
    })
    return
  } else if (inFlyout) {
    flyoutActiveIndexes.value = []
    flyoutStyles.value = []
  }

  const exitedID = previousStack[submenuStack.value.length]
  const preferredID = exitedID ?? (inPanel ? focusedActionID : null)
  const preferredIndex = preferredID
    ? visibleRows.value.findIndex(row => row.kind === 'item' && row.item.id === preferredID && !row.item.disabled && !row.item.busy)
    : -1
  activeIndex.value = preferredIndex >= 0 ? preferredIndex : firstSelectableIndex()

  if (inPanel || inFlyout) {
    void nextTick(() => {
      if (!open.value) return
      const current = document.activeElement
      if (current !== focused && current !== document.body && !isInsideMenu(current)) return
      if (activeIndex.value >= 0) panelControls(panelRef.value)[activeIndex.value]?.focus({ preventScroll: true })
      else trigger.value?.focus({ preventScroll: true })
    })
  }
})

watch(unavailable, blocked => {
  if (!blocked) return
  const focused = typeof document === 'undefined' ? null : document.activeElement
  const wasInMenu = !!focused && (!!panelRef.value?.contains(focused) || hasFocusInFlyout(0))
  closeMenu()
  if (wasInMenu && props.busy) void nextTick(() => {
    if (document.activeElement === focused || document.activeElement === document.body) trigger.value?.focus({ preventScroll: true })
  })
})

onMounted(() => {
  document.addEventListener('pointerdown', closeFromOutsidePointer, true)
  document.addEventListener('focusin', closeFromOutsideFocus)
  if (typeof window !== 'undefined') window.addEventListener('resize', measurePane, { passive: true })
})

onBeforeUnmount(() => {
  disconnectPaneObserver()
  document.removeEventListener('pointerdown', closeFromOutsidePointer, true)
  document.removeEventListener('focusin', closeFromOutsideFocus)
  if (typeof window !== 'undefined') window.removeEventListener('resize', measurePane)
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
        {
          'k-icon-action--quiet': isQuietTrigger,
          'k-action-menu__trigger--quiet': isQuietTrigger,
          'k-action-menu__trigger--sm': size === 'sm' && !primaryLabel && !primaryMenu,
          'k-action-menu__trigger--with-label': showLabel,
          'k-table-action--busy': busy,
          'k-table-action--neutral': busy,
        },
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
      <Loader2 v-if="busy" class="k-action-menu__busy k-spin" :size="size === 'sm' ? 14 : 16" :stroke-width="1.75" aria-hidden="true" />
      <ChevronDown v-else-if="primaryLabel" :size="16" aria-hidden="true" />
      <Plus v-else-if="primaryMenu" :size="16" aria-hidden="true" />
      <EllipsisVertical v-else-if="orientation === 'vertical'" :size="size === 'sm' ? 14 : 16" fill="currentColor" :stroke-width="0.75" aria-hidden="true" />
      <Ellipsis v-else :size="size === 'sm' ? 14 : 16" :stroke-width="1.75" aria-hidden="true" />
      <span v-if="primaryMenu">{{ accessibleLabel }}</span>
      <span v-else-if="showLabel" class="k-action-menu__trigger-label">{{ accessibleLabel }}</span>
      <ChevronDown v-if="primaryMenu" :size="14" aria-hidden="true" />
    </button>
    <span class="k-table__live" role="status" aria-live="polite" aria-atomic="true">{{ busy ? accessibleLabel : navigationAnnouncement }}</span>

    <!-- Native modal dialogs make the rest of the document inert. Keep the
         menu in the dialog's top layer when its trigger is inside one. -->
    <Teleport :to="popupHost">
      <div
        v-if="open"
        :id="menuID"
        ref="panelRef"
        class="k-menu k-action-menu__menu"
        :class="[{ 'k-action-menu__menu--primary': primaryMenu }, panelClass]"
        :data-theme="portalTheme"
        :style="[modalPopover ? { inset: 'auto', margin: '0' } : {}, panelStyle, customWidthStyle]"
        :popover="modalPopover ? 'manual' : undefined"
        data-action-menu-panel
        role="menu"
        :aria-label="currentDrilldownSubmenu ? currentDrilldownSubmenu.label : undefined"
        :aria-labelledby="currentDrilldownSubmenu ? undefined : triggerID"
        @keydown="handleMenuKeydown"
      >
        <template v-for="(row, index) in visibleRows" :key="row.kind === 'back' ? `back-${currentDrilldownSubmenu?.id}` : row.item.id">
          <template v-if="row.kind === 'back'">
            <button
              type="button"
              class="k-menu-item k-action-menu__item k-action-menu__back"
              role="menuitem"
              data-action-id="back"
              :tabindex="index === activeIndex && isSelectable(index) ? 0 : -1"
              @focus="activeIndex = index"
              @click="activateRootRow(index)"
            >
              <ArrowLeft class="k-action-menu__icon" :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span class="k-action-menu__text">{{ row.label }}</span>
            </button>
            <div class="k-menu-sep" role="separator" aria-hidden="true" />
          </template>
          <template v-else>
            <div v-if="showsSeparatorBefore(index)" class="k-menu-sep" role="separator" aria-hidden="true" />
            <div v-if="row.item.section" class="k-action-menu__section" role="presentation">{{ row.item.section }}</div>
            <button
              type="button"
              class="k-menu-item k-action-menu__item"
              :class="[
                row.item.tone ? `k-menu-item--${row.item.tone}` : undefined,
                {
                  'k-action-menu__item--described': !!row.item.description && primaryMenu,
                  'is-selected': !drilldown && flyoutChain[0]?.id === row.item.id,
                },
              ]"
              :role="itemRole(row.item)"
              :aria-checked="itemRole(row.item) === 'menuitemcheckbox' ? row.item.checked : undefined"
              :aria-haspopup="row.item.children?.length ? 'menu' : undefined"
              :aria-expanded="row.item.children?.length ? (!drilldown && flyoutChain[0]?.id === row.item.id) : undefined"
              :title="row.item.hint"
              :aria-label="row.item.description && primaryMenu ? row.item.label : undefined"
              :aria-describedby="row.item.description && primaryMenu ? `${menuID}-description-${index}` : undefined"
              :aria-description="!primaryMenu ? itemDescription(row.item) : undefined"
              :disabled="row.item.disabled || row.item.busy"
              :aria-disabled="row.item.disabled || row.item.busy ? 'true' : undefined"
              :aria-busy="row.item.busy ? 'true' : undefined"
              :data-action-id="row.item.id"
              data-action-menu-control="true"
              :tabindex="index === activeIndex && isSelectable(index) ? 0 : -1"
              @focus="activeIndex = index"
              @pointerenter="handleRootPointerEnter(row, index, $event)"
              @click="activateRootRow(index)"
            >
              <Loader2 v-if="row.item.busy" class="k-action-menu__busy k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
              <component v-else-if="row.item.icon" :is="row.item.icon" class="k-action-menu__icon" :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span v-if="row.item.description && primaryMenu" class="k-action-menu__copy">
                <span class="k-action-menu__label">{{ row.item.label }}</span>
                <span :id="`${menuID}-description-${index}`" class="k-action-menu__description">{{ row.item.description }}</span>
              </span>
              <span v-else-if="row.item.description" class="k-action-menu__item-label">
                <span>{{ row.item.label }}</span>
                <small class="k-action-menu__inline-desc">{{ row.item.description }}</small>
              </span>
              <span v-else class="k-action-menu__text">{{ row.item.label }}</span>
              <kbd v-if="row.item.shortcut && !row.item.busy" class="k-action-menu__shortcut" aria-hidden="true">{{ row.item.shortcut }}</kbd>
              <Check v-if="row.item.checked === true" class="k-action-menu__check" :size="14" :stroke-width="1.75" aria-hidden="true" />
              <ChevronRight v-else-if="row.item.children?.length" class="k-action-menu__chevron" :size="14" :stroke-width="1.75" aria-hidden="true" />
            </button>
          </template>
        </template>
      </div>

      <div
        v-for="(flyout, level) in (open && !drilldown ? flyoutChain : [])"
        :key="`${level}:${flyout.id}`"
        :ref="el => setFlyoutRef(`${level}:${flyout.id}`, el)"
        class="k-menu k-action-menu__menu k-action-menu__submenu"
        :class="panelClass"
        :data-theme="portalTheme"
        :style="[modalPopover ? { inset: 'auto', margin: '0' } : {}, flyoutStyles[level] ?? {}]"
        :popover="modalPopover ? 'manual' : undefined"
        data-action-menu-panel
        data-action-menu-flyout
        :data-action-menu-depth="level + 1"
        role="menu"
        :aria-label="flyout.label"
        @keydown="handleSubmenuKeydown(level, $event)"
      >
        <template v-for="(childItem, childIndex) in flyoutItemsAt(level)" :key="childItem.id">
          <div v-if="showsFlyoutSeparatorBefore(level, childIndex)" class="k-menu-sep" role="separator" aria-hidden="true" />
          <div v-if="childItem.section" class="k-action-menu__section" role="presentation">{{ childItem.section }}</div>
          <button
            type="button"
            class="k-menu-item k-action-menu__item"
            :class="[childItem.tone ? `k-menu-item--${childItem.tone}` : undefined, { 'is-selected': flyoutChain[level + 1]?.id === childItem.id }]"
            :role="itemRole(childItem)"
            :aria-checked="itemRole(childItem) === 'menuitemcheckbox' ? childItem.checked : undefined"
            :aria-haspopup="childItem.children?.length ? 'menu' : undefined"
            :aria-expanded="childItem.children?.length ? (flyoutChain[level + 1]?.id === childItem.id) : undefined"
            :title="childItem.hint"
            :aria-description="itemDescription(childItem)"
            :disabled="childItem.disabled || childItem.busy"
            :aria-disabled="childItem.disabled || childItem.busy ? 'true' : undefined"
            :aria-busy="childItem.busy ? 'true' : undefined"
            :data-action-id="childItem.id"
            data-action-menu-control="true"
            :tabindex="childIndex === flyoutActiveIndexAt(level) && isFlyoutSelectable(level, childIndex) ? 0 : -1"
            @focus="setFlyoutActiveIndex(level, childIndex)"
            @pointerenter="handleFlyoutPointerEnter(level, childItem, childIndex, $event)"
            @click="activateFlyoutRow(level, childIndex)"
          >
            <Loader2 v-if="childItem.busy" class="k-action-menu__busy k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <component :is="childItem.icon" v-else-if="childItem.icon" class="k-action-menu__icon" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <span v-if="childItem.description" class="k-action-menu__item-label">
              <span>{{ childItem.label }}</span>
              <small class="k-action-menu__inline-desc">{{ childItem.description }}</small>
            </span>
            <span v-else class="k-action-menu__text">{{ childItem.label }}</span>
            <kbd v-if="childItem.shortcut && !childItem.busy" class="k-action-menu__shortcut" aria-hidden="true">{{ childItem.shortcut }}</kbd>
            <Check v-if="childItem.checked === true" class="k-action-menu__check" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <ChevronRight v-else-if="childItem.children?.length" class="k-action-menu__chevron" :size="14" :stroke-width="1.75" aria-hidden="true" />
          </button>
        </template>
      </div>
    </Teleport>
  </div>
</template>
