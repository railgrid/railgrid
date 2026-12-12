import { computed, nextTick, onBeforeUnmount, onDeactivated, ref, toValue, watch, type MaybeRefOrGetter, type Ref } from 'vue'

// Select the host before mounting so focusable descendants never move after
// receiving focus. A rejected promotion falls back to the existing visible
// body (or enclosing native dialog) host before the caller moves focus.
export function usePopupHosting(trigger: Ref<HTMLElement | null>) {
  const fallback = ref(false)
  const hostRevision = ref(0)
  const nativeHost = () => trigger.value?.closest('dialog[open]') ?? 'body'
  const host = computed(() => {
    void hostRevision.value
    if (fallback.value) return nativeHost()
    const modal = trigger.value?.closest('dialog[open], [role="dialog"][aria-modal="true"], [role="alertdialog"][aria-modal="true"]')
    if (!modal) return 'body'
    if (modal.matches('dialog[open]')) return modal
    return typeof HTMLElement !== 'undefined' && typeof HTMLElement.prototype.showPopover === 'function' ? modal : nativeHost()
  })
  const modalPopover = computed(() => host.value !== 'body' && !host.value.matches('dialog[open]'))

  function reset(): void {
    fallback.value = false
    hostRevision.value += 1
  }
  function promote(panel: HTMLElement | null): boolean {
    if (!modalPopover.value || !panel) return true
    try {
      panel.showPopover()
      return true
    } catch {
      fallback.value = true
      return false
    }
  }
  return { host, modalPopover, reset, promote }
}

export interface AnchoredPopoverOptions {
  /** Fallback width used before the teleported panel has been measured. */
  width?: number
  /** Gap between the trigger and panel in CSS pixels. */
  gap?: number
  /** Minimum distance from every viewport edge in CSS pixels. */
  viewportMargin?: number
  /** Which trigger edge to align with the panel. */
  align?: MaybeRefOrGetter<'start' | 'end'>
  /** Preferred vertical placement relative to the trigger. */
  placement?: 'bottom' | 'top'
  /** Match the panel width to the trigger element's width (clamped to viewport). */
  matchTriggerWidth?: boolean
}

export interface AnchoredPopover {
  open: Ref<boolean>
  triggerRef: Ref<HTMLElement | null>
  panelRef: Ref<HTMLElement | null>
  panelStyle: Ref<Record<string, string>>
  close: (options?: { restoreFocus?: boolean }) => void
  toggle: () => void
  updatePosition: () => void
}

/**
 * Keep a body-teleported panel anchored to its trigger without allowing it to
 * run off either viewport edge. Consumers own keyboard and dismissal rules;
 * this composable only owns geometry, resize/scroll updates, and optional
 * focus restoration when the consumer closes the panel.
 */
export function useAnchoredPopover(options: AnchoredPopoverOptions = {}): AnchoredPopover {
  const open = ref(false)
  const triggerRef = ref<HTMLElement | null>(null)
  const panelRef = ref<HTMLElement | null>(null)
  const panelStyle = ref<Record<string, string>>({})

  const fallbackWidth = Math.max(1, options.width ?? 180)
  const gap = Math.max(0, options.gap ?? 6)
  const margin = Math.max(0, options.viewportMargin ?? 8)
  const placement = options.placement ?? 'bottom'
  const matchTriggerWidth = options.matchTriggerWidth === true
  let resizeObserver: ResizeObserver | null = null
  let unmounted = false

  function clearPositionListeners(): void {
    resizeObserver?.disconnect()
    resizeObserver = null
    if (typeof window === 'undefined') return
    window.removeEventListener('resize', updatePosition)
    window.removeEventListener('scroll', updatePosition, true)
  }

  function updatePosition(): void {
    if (!open.value || typeof window === 'undefined') return
    const trigger = triggerRef.value
    if (!trigger) return

    const triggerRect = trigger.getBoundingClientRect()
    const panelRect = panelRef.value?.getBoundingClientRect()
    const viewportWidth = Math.max(1, window.innerWidth)
    const viewportHeight = Math.max(1, window.innerHeight)
    const availableWidth = Math.max(1, viewportWidth - margin * 2)
    const availableHeight = Math.max(1, viewportHeight - margin * 2)
    const matchedWidth = matchTriggerWidth && triggerRect.width > 0
      ? Math.min(availableWidth, Math.max(240, Math.round(triggerRect.width)))
      : 0
    const panelWidth = matchedWidth || Math.max(1, panelRect?.width || fallbackWidth)
    const panelHeight = Math.max(1, panelRect?.height || 320)
    const maxLeft = Math.max(margin, viewportWidth - panelWidth - margin)
    const resolvedAlign = toValue(options.align) ?? 'start'
    const preferredLeft = resolvedAlign === 'end'
      ? triggerRect.right - panelWidth
      : triggerRect.left
    const left = Math.min(maxLeft, Math.max(margin, preferredLeft))

    const roomBelow = viewportHeight - triggerRect.bottom - margin
    const roomAbove = triggerRect.top - margin
    const canOpenBelow = roomBelow >= panelHeight + gap
    const canOpenAbove = roomAbove >= panelHeight + gap
    const preferredTop = placement === 'top'
      ? (canOpenAbove ? triggerRect.top - panelHeight - gap : canOpenBelow ? triggerRect.bottom + gap : triggerRect.top - panelHeight - gap)
      : (canOpenBelow ? triggerRect.bottom + gap : canOpenAbove ? triggerRect.top - panelHeight - gap : triggerRect.bottom + gap)
    const maxTop = Math.max(margin, viewportHeight - panelHeight - margin)
    const top = Math.min(maxTop, Math.max(margin, preferredTop))

    panelStyle.value = {
      position: 'fixed',
      top: `${Math.round(top)}px`,
      left: `${Math.round(left)}px`,
      ...(matchedWidth ? { width: `${matchedWidth}px` } : {}),
      maxWidth: `${Math.round(availableWidth)}px`,
      maxHeight: `${Math.round(availableHeight)}px`,
    }
  }

  function observePanel(): void {
    resizeObserver?.disconnect()
    resizeObserver = null
    if (typeof ResizeObserver === 'undefined') return
    if (panelRef.value || (matchTriggerWidth && triggerRef.value)) {
      resizeObserver = new ResizeObserver(updatePosition)
      if (panelRef.value) resizeObserver.observe(panelRef.value)
      if (matchTriggerWidth && triggerRef.value) resizeObserver.observe(triggerRef.value)
    }
  }

  function close(closeOptions: { restoreFocus?: boolean } = {}): void {
    if (!open.value) return
    open.value = false
    clearPositionListeners()
    panelStyle.value = {}
    if (closeOptions.restoreFocus) {
      void nextTick(() => triggerRef.value?.focus())
    }
  }

  function toggle(): void {
    if (open.value) close()
    else open.value = true
  }

  watch(open, async isOpen => {
    if (!isOpen) {
      clearPositionListeners()
      panelStyle.value = {}
      return
    }

    await nextTick()
    if (!open.value || unmounted) return
    updatePosition()
    observePanel()
    // A second pass measures the panel after its teleported styles settle.
    await nextTick()
    if (!open.value || unmounted) return
    updatePosition()
    if (typeof window !== 'undefined') {
      window.addEventListener('resize', updatePosition, { passive: true })
      window.addEventListener('scroll', updatePosition, { capture: true, passive: true })
    }
  })

  watch(
    () => toValue(options.align),
    () => {
      if (open.value) updatePosition()
    },
  )

  onDeactivated(() => close())

  onBeforeUnmount(() => {
    unmounted = true
    clearPositionListeners()
    panelStyle.value = {}
  })

  return {
    open,
    triggerRef,
    panelRef,
    panelStyle,
    close,
    toggle,
    updatePosition,
  }
}
