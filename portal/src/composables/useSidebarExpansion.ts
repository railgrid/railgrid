import { computed, nextTick, onBeforeUnmount, onMounted, onUnmounted, ref, watch, watchEffect, type ComputedRef, type Ref } from 'vue'

export const MOBILE_VIEWPORT_QUERY = '(max-width: 767px)'

const SIDEBAR_EXPANDED_KEY = 'railgrid-sidebar-expanded'
const sharedSidebarHovered = ref(false)
const sharedOpenNarrowRequest = ref(0)
let activeShellCount = 0

/**
 * Tracks whether the viewport matches the shared mobile shell breakpoint.
 * Keeps `matchMedia` listener setup and cleanup in one place across shell
 * chrome and bottom-sheet menus.
 */
export function useMobileViewport(): Ref<boolean> {
  const media = typeof window !== 'undefined' && typeof window.matchMedia === 'function'
    ? window.matchMedia(MOBILE_VIEWPORT_QUERY) : null
  const isMobile = ref(media?.matches ?? false)

  function onChange(event: MediaQueryListEvent) {
    isMobile.value = event.matches
  }
  onMounted(() => media?.addEventListener('change', onChange))
  onBeforeUnmount(() => media?.removeEventListener('change', onChange))

  return isMobile
}

/** Ask the active shell layout to open its mobile navigation drawer. */
export function requestOpenShellNavigation(): void {
  sharedOpenNarrowRequest.value += 1
}

/** Reactive counter incremented whenever a full-bleed page requests shell nav. */
export function useShellNavigationOpenRequest(): Ref<number> {
  return sharedOpenNarrowRequest
}

function readSidebarExpansion(): boolean {
  try {
    if (typeof window === 'undefined') return false
    return window.localStorage.getItem(SIDEBAR_EXPANDED_KEY) === '1'
  } catch {
    // Storage is optional: SSR, private browsing, and blocked storage should
    // not prevent the shell from mounting.
    return false
  }
}

function writeSidebarExpansion(expanded: boolean): void {
  try {
    if (typeof window === 'undefined') return
    window.localStorage.setItem(SIDEBAR_EXPANDED_KEY, expanded ? '1' : '0')
  } catch {
    // A preference miss is non-fatal. Keep the in-memory state authoritative.
  }
}

/**
 * Shared expansion state for host shell rails. AppLayout and the platform-admin
 * shell are mutually exclusive routes, while localStorage keeps their geometry
 * consistent across navigation and reloads.
 */
export function useSidebarExpansion() {
  activeShellCount += 1
  const desktopExpanded = ref(readSidebarExpansion())
  const media = typeof window !== 'undefined' && typeof window.matchMedia === 'function'
    ? window.matchMedia(MOBILE_VIEWPORT_QUERY) : null
  const narrow = ref(media?.matches ?? false)
  const narrowExpanded = ref(false)
  const sidebarExpanded = computed(() => narrow.value ? narrowExpanded.value : desktopExpanded.value)

  function onViewportChange(event: MediaQueryListEvent) {
    narrow.value = event.matches
    narrowExpanded.value = false
    if (event.matches) sharedSidebarHovered.value = false
  }
  onMounted(() => media?.addEventListener('change', onViewportChange))
  onBeforeUnmount(() => media?.removeEventListener('change', onViewportChange))
  onUnmounted(() => {
    activeShellCount = Math.max(0, activeShellCount - 1)
    if (activeShellCount === 0) sharedSidebarHovered.value = false
  })

  function toggleSidebar() {
    if (narrow.value) narrowExpanded.value = !narrowExpanded.value
    else {
      desktopExpanded.value = !desktopExpanded.value
      writeSidebarExpansion(desktopExpanded.value)
    }
  }
  function openNarrowSidebar() { if (narrow.value) narrowExpanded.value = true }
  function closeNarrowSidebar() { narrowExpanded.value = false }

  return { sidebarExpanded, sidebarHovered: sharedSidebarHovered, narrow, toggleSidebar, openNarrowSidebar, closeNarrowSidebar }
}

export interface SidebarHoverOverlayOptions {
  asideRef: Ref<HTMLElement | null> | (() => HTMLElement | null)
  sidebarExpanded: ComputedRef<boolean>
  sidebarHovered: Ref<boolean>
  narrow: Ref<boolean>
  isBlocked?: () => boolean
  extraExpanded?: () => boolean
  isKeyboardFocusTarget?: (target: HTMLElement) => boolean
}

/**
 * Shared hover/focus-overlay state machine for collapsible shell sidebars.
 * Coordinates hover timers, keyboard focus retention, outside-pointer dismissal,
 * and cross-navigation mount checks across AppLayout and ManagementPage.
 */
export function useSidebarHoverOverlay(options: SidebarHoverOverlayOptions) {
  const { asideRef } = options
  const getAside = typeof asideRef === 'function' ? asideRef : () => asideRef.value
  const sidebarFocused = ref(false)
  let hoverEnterTimer: ReturnType<typeof setTimeout> | undefined
  let hoverLeaveTimer: ReturnType<typeof setTimeout> | undefined
  let hoverCheckTimer: ReturnType<typeof setTimeout> | undefined
  let idleCheckTimer: ReturnType<typeof setTimeout> | undefined
  let hoverCheckFrame: number | null = null
  let disposed = false

  const isPinnedDesktopSidebar = computed(() => !options.narrow.value && options.sidebarExpanded.value)
  const effectiveSidebarExpanded = computed(() =>
    options.sidebarExpanded.value || (!options.narrow.value && (options.sidebarHovered.value || sidebarFocused.value || Boolean(options.extraExpanded?.()))),
  )
  const isHoverOverlay = computed(() =>
    !options.narrow.value && !options.sidebarExpanded.value && (options.sidebarHovered.value || sidebarFocused.value),
  )

  function clearHoverEnterTimer() {
    if (hoverEnterTimer !== undefined) {
      clearTimeout(hoverEnterTimer)
      hoverEnterTimer = undefined
    }
  }

  function clearSidebarHoverTimers() {
    clearHoverEnterTimer()
    if (hoverLeaveTimer !== undefined) {
      clearTimeout(hoverLeaveTimer)
      hoverLeaveTimer = undefined
    }
    if (hoverCheckTimer !== undefined) {
      clearTimeout(hoverCheckTimer)
      hoverCheckTimer = undefined
    }
    if (idleCheckTimer !== undefined) {
      clearTimeout(idleCheckTimer)
      idleCheckTimer = undefined
    }
    if (hoverCheckFrame !== null && typeof cancelAnimationFrame === 'function') {
      cancelAnimationFrame(hoverCheckFrame)
      hoverCheckFrame = null
    }
  }

  function hasOpenSidebarPopover(): boolean {
    const aside = getAside()
    if (!aside) return false
    if (aside.querySelector('[aria-expanded="true"][aria-haspopup]')) return true
    if (typeof document !== 'undefined' && document.querySelector('[role="dialog"][aria-modal="true"]')) return true
    return false
  }

  function collapseHoverIfIdle() {
    if (disposed || options.narrow.value || options.sidebarExpanded.value) return
    const aside = getAside()
    if (!aside) return
    if (sidebarFocused.value || options.isBlocked?.() || hasOpenSidebarPopover()) return
    if (aside.matches(':hover')) return
    options.sidebarHovered.value = false
  }

  function resetSidebarHover() {
    clearSidebarHoverTimers()
    options.sidebarHovered.value = false
    sidebarFocused.value = false
  }

  function scheduleHoverIdleCheck() {
    if (idleCheckTimer !== undefined) clearTimeout(idleCheckTimer)
    idleCheckTimer = setTimeout(() => {
      idleCheckTimer = undefined
      collapseHoverIfIdle()
    }, 0)
  }

  function onSidebarMouseEnter() {
    if (options.narrow.value || options.sidebarExpanded.value) return
    if (hoverLeaveTimer !== undefined) {
      clearTimeout(hoverLeaveTimer)
      hoverLeaveTimer = undefined
    }
    if (options.sidebarHovered.value || hoverEnterTimer !== undefined) return
    hoverEnterTimer = setTimeout(() => {
      hoverEnterTimer = undefined
      if (!disposed) options.sidebarHovered.value = true
    }, 90)
  }

  function onSidebarMouseLeave() {
    if (options.narrow.value || options.sidebarExpanded.value) return
    clearHoverEnterTimer()
    if (sidebarFocused.value || options.isBlocked?.() || hasOpenSidebarPopover()) return
    hoverLeaveTimer = setTimeout(() => {
      hoverLeaveTimer = undefined
      collapseHoverIfIdle()
    }, 150)
  }

  function onSidebarFocusIn(event: FocusEvent) {
    if (options.narrow.value || options.sidebarExpanded.value) return
    const target = event.target as HTMLElement | null
    if (!target) return
    let keyboardFocused = Boolean(options.isKeyboardFocusTarget?.(target))
    if (!keyboardFocused) {
      try {
        keyboardFocused = target.matches(':focus-visible')
      } catch {
        keyboardFocused = false
      }
    }
    if (keyboardFocused) sidebarFocused.value = true
  }

  function onSidebarFocusOut(event: FocusEvent) {
    const next = event.relatedTarget as Node | null
    if (next && getAside()?.contains(next)) return
    sidebarFocused.value = false
    if (hoverLeaveTimer !== undefined) clearTimeout(hoverLeaveTimer)
    hoverLeaveTimer = setTimeout(() => {
      hoverLeaveTimer = undefined
      collapseHoverIfIdle()
    }, 80)
  }

  watchEffect((onCleanup) => {
    if (typeof document === 'undefined' || !isHoverOverlay.value) return
    const scheduleCheck = () => {
      if (hoverCheckTimer !== undefined) clearTimeout(hoverCheckTimer)
      hoverCheckTimer = setTimeout(() => {
        hoverCheckTimer = undefined
        collapseHoverIfIdle()
      }, 0)
    }
    const onPointerMove = (event: PointerEvent) => {
      const aside = getAside()
      if (event.target instanceof Node && aside && !aside.contains(event.target)) {
        if (hoverLeaveTimer === undefined) onSidebarMouseLeave()
      }
    }
    document.addEventListener('pointerdown', scheduleCheck, true)
    document.addEventListener('click', scheduleCheck, true)
    document.addEventListener('keyup', scheduleCheck, true)
    document.addEventListener('pointermove', onPointerMove, true)
    onCleanup(() => {
      if (hoverCheckTimer !== undefined) {
        clearTimeout(hoverCheckTimer)
        hoverCheckTimer = undefined
      }
      document.removeEventListener('pointerdown', scheduleCheck, true)
      document.removeEventListener('click', scheduleCheck, true)
      document.removeEventListener('keyup', scheduleCheck, true)
      document.removeEventListener('pointermove', onPointerMove, true)
    })
  })

  onMounted(() => {
    if (options.sidebarHovered.value && typeof requestAnimationFrame === 'function') {
      hoverCheckFrame = requestAnimationFrame(() => {
        hoverCheckFrame = null
        collapseHoverIfIdle()
      })
    }
  })

  onBeforeUnmount(() => {
    disposed = true
    clearSidebarHoverTimers()
  })

  return {
    sidebarFocused,
    isPinnedDesktopSidebar,
    effectiveSidebarExpanded,
    isHoverOverlay,
    clearHoverEnterTimer,
    clearSidebarHoverTimers,
    resetSidebarHover,
    collapseHoverIfIdle,
    scheduleHoverIdleCheck,
    onSidebarMouseEnter,
    onSidebarMouseLeave,
    onSidebarFocusIn,
    onSidebarFocusOut,
  }
}

export interface MobileDrawerOptions {
  asideRef: Ref<HTMLElement | null> | (() => HTMLElement | null)
  triggerRef: Ref<HTMLElement | null>
  closeButtonRef: Ref<HTMLElement | null>
  narrow: Ref<boolean>
  sidebarExpanded: ComputedRef<boolean>
  closeNarrowSidebar: () => void
}

/**
 * Shared mobile drawer focus and Escape dismissal logic for AppLayout and
 * ManagementPage. Guards focus-on-open so shortcuts like Cmd/Ctrl+K that
 * focus a control inside the drawer keep their focus target.
 */
export function useMobileDrawer(options: MobileDrawerOptions) {
  const { asideRef } = options
  const getAside = typeof asideRef === 'function'
    ? asideRef
    : () => asideRef.value

  function closeMobileDrawerAndFocus() {
    if (!options.narrow.value || !options.sidebarExpanded.value) return
    options.closeNarrowSidebar()
    void nextTick(() => options.triggerRef.value?.focus())
  }

  function onMobileDrawerEscape(event: KeyboardEvent) {
    if (event.key !== 'Escape' || event.defaultPrevented) return
    if (!options.narrow.value || !options.sidebarExpanded.value) return
    event.preventDefault()
    closeMobileDrawerAndFocus()
  }

  watch(() => options.narrow.value && options.sidebarExpanded.value, async (open) => {
    if (!open) return
    await nextTick()
    if (!options.narrow.value || !options.sidebarExpanded.value) return
    const aside = getAside()
    if (typeof document !== 'undefined' && aside?.contains(document.activeElement)) return
    options.closeButtonRef.value?.focus()
  })

  onMounted(() => {
    if (typeof document !== 'undefined') {
      document.addEventListener('keydown', onMobileDrawerEscape)
    }
  })

  onBeforeUnmount(() => {
    if (typeof document !== 'undefined') {
      document.removeEventListener('keydown', onMobileDrawerEscape)
    }
  })

  return { closeMobileDrawerAndFocus }
}
