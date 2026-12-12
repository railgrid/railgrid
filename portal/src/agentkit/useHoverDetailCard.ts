import { getCurrentInstance, onBeforeUnmount, ref, type Ref } from 'vue'

export interface HoverDetailAnchor {
  getBoundingClientRect: () => DOMRect
  isConnected?: boolean
}

export interface HoverDetailState<T> {
  payload: T
  rect: DOMRect
}

export interface UseHoverDetailCardOptions {
  openDelayMs?: number
  closeDelayMs?: number
  isEnabled?: () => boolean
}

export interface UseHoverDetailCardReturn<T> {
  state: Ref<HoverDetailState<T> | null>
  clearTimers: () => void
  close: () => void
  cancelClose: () => void
  scheduleOpen: (payload: T, target: unknown) => void
  openNow: (payload: T, target: unknown) => void
  scheduleClose: () => void
}

function asHoverAnchor(candidate: unknown): HoverDetailAnchor | null {
  if (!candidate || typeof candidate !== 'object') return null
  const anchor = candidate as HoverDetailAnchor
  return typeof anchor.getBoundingClientRect === 'function' ? anchor : null
}

/**
 * Shared delayed hover/focus popover state for inline chips and dynamic widgets.
 */
export function useHoverDetailCard<T>(options: UseHoverDetailCardOptions = {}): UseHoverDetailCardReturn<T> {
  const openDelayMs = options.openDelayMs ?? 160
  const closeDelayMs = options.closeDelayMs ?? 140
  const state = ref<HoverDetailState<T> | null>(null) as Ref<HoverDetailState<T> | null>

  let openTimer: ReturnType<typeof setTimeout> | undefined
  let closeTimer: ReturnType<typeof setTimeout> | undefined

  function clearOpenTimer(): void {
    if (openTimer !== undefined) {
      clearTimeout(openTimer)
      openTimer = undefined
    }
  }

  function clearCloseTimer(): void {
    if (closeTimer !== undefined) {
      clearTimeout(closeTimer)
      closeTimer = undefined
    }
  }

  function clearTimers(): void {
    clearOpenTimer()
    clearCloseTimer()
  }

  function close(): void {
    clearTimers()
    state.value = null
  }

  function cancelClose(): void {
    clearCloseTimer()
  }

  function scheduleOpen(payload: T, target: unknown): void {
    if (options.isEnabled?.() === false) return
    const anchor = asHoverAnchor(target)
    if (!anchor) return
    clearTimers()
    openTimer = setTimeout(() => {
      openTimer = undefined
      if (options.isEnabled?.() === false || anchor.isConnected === false) return
      state.value = { payload, rect: anchor.getBoundingClientRect() }
    }, openDelayMs)
  }

  function openNow(payload: T, target: unknown): void {
    if (options.isEnabled?.() === false) return
    const anchor = asHoverAnchor(target)
    if (!anchor) return
    clearTimers()
    state.value = { payload, rect: anchor.getBoundingClientRect() }
  }

  function scheduleClose(): void {
    clearOpenTimer()
    clearCloseTimer()
    closeTimer = setTimeout(() => {
      closeTimer = undefined
      state.value = null
    }, closeDelayMs)
  }

  if (getCurrentInstance()) {
    onBeforeUnmount(clearTimers)
  }

  return {
    state,
    clearTimers,
    close,
    cancelClose,
    scheduleOpen,
    openNow,
    scheduleClose,
  }
}
