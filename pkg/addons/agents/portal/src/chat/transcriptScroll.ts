import { nextTick } from 'vue'

export const TRANSCRIPT_BOTTOM_THRESHOLD_PX = 48
export const USER_SCROLL_INTENT_MS = 600
export const POINTER_RELEASE_GRACE_MS = 150
export const PROGRAMMATIC_TOLERANCE_PX = 2
export const LAYOUT_CLAMP_WINDOW_MS = 120

export interface TranscriptScrollControllerOptions {
  atBottom: { value: boolean }
  getContainer: () => HTMLElement | null
  getContent?: () => HTMLElement | null
  extraResizeTargets?: () => Array<Element | null | undefined>
  onResize?: () => void
  now?: () => number
  schedule?: (fn: () => void) => void
}

export interface TranscriptScrollController {
  attach(): void
  detach(): void
  onScroll(event?: Event): void
  scrollToBottom(): void
  scrollToBottomNow(): void
  preserveScrollTop(element: HTMLElement, scrollTop: number): void
  resetForSession(): void
}

function defaultNow(): number {
  return typeof performance !== 'undefined' ? performance.now() : Date.now()
}

function isEditableTarget(target: EventTarget | null): boolean {
  if (!target || typeof target !== 'object') return false
  const el = target as { tagName?: string; isContentEditable?: boolean }
  if (el.isContentEditable) return true
  const tag = el.tagName?.toUpperCase()
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT'
}

export function createTranscriptScrollController(
  options: TranscriptScrollControllerOptions,
): TranscriptScrollController {
  const { atBottom, getContainer } = options
  const now = options.now ?? defaultNow
  const schedule = options.schedule ?? ((fn) => { void nextTick(fn) })
  const getContent = options.getContent ?? (() => {
    const container = getContainer()
    return container?.querySelector?.<HTMLElement>('.k-ai-transcript') ?? null
  })

  let userScrollUpUntil = 0
  let userScrollDownUntil = 0
  let pointerScrolling = false
  let pointerDownInside = false
  let lastTouchY: number | null = null
  let programmaticScrollTop: number | null = null
  let lastScrollHeight: number | null = null
  let lastClientHeight: number | null = null
  let layoutChangeUntil = 0
  let scrollScheduled = false

  function recordGeometry(el: HTMLElement): void {
    lastScrollHeight = el.scrollHeight
    lastClientHeight = el.clientHeight
  }

  function clearGeometry(): void {
    lastScrollHeight = null
    lastClientHeight = null
    layoutChangeUntil = 0
  }

  function hasGeometryChanged(el: HTMLElement): boolean {
    return lastScrollHeight !== null
      && lastClientHeight !== null
      && (el.scrollHeight !== lastScrollHeight || el.clientHeight !== lastClientHeight)
  }

  let attachedContainer: HTMLElement | null = null
  let attachedWindow: Window | null = null
  let resizeObserver: ResizeObserver | null = null

  function isUserScrollingUp(): boolean {
    return pointerScrolling || now() <= userScrollUpUntil
  }

  function isUserScrollingDown(): boolean {
    return pointerScrolling || now() <= userScrollDownUntil
  }

  function markUp(): void {
    userScrollUpUntil = now() + USER_SCROLL_INTENT_MS
    programmaticScrollTop = null
  }

  function markDown(): void {
    userScrollDownUntil = now() + USER_SCROLL_INTENT_MS
  }

  function markBoth(): void {
    const until = now() + USER_SCROLL_INTENT_MS
    userScrollUpUntil = until
    userScrollDownUntil = until
    programmaticScrollTop = null
  }

  function onWheel(event: WheelEvent): void {
    if (event.deltaY < 0) {
      markUp()
    } else if (event.deltaY > 0) {
      markDown()
    }
  }

  function onTouchStart(event: TouchEvent): void {
    lastTouchY = event.touches?.[0]?.clientY ?? null
  }

  function onTouchMove(event: TouchEvent): void {
    const touch = event.touches?.[0]
    if (!touch) {
      markBoth()
      return
    }
    const y = touch.clientY
    if (lastTouchY !== null) {
      if (y > lastTouchY) {
        markUp()
      } else if (y < lastTouchY) {
        markDown()
      }
    }
    lastTouchY = y
  }

  function onTouchEnd(): void {
    lastTouchY = null
  }

  function onPointerDown(event: PointerEvent): void {
    if (event.target === attachedContainer || event.button === 1) {
      pointerScrolling = true
      markBoth()
    } else {
      pointerDownInside = true
    }
  }

  function onPointerMove(event: PointerEvent): void {
    if (!pointerDownInside || pointerScrolling) return
    if ((event.buttons ?? 0) === 0) return
    const container = attachedContainer
    if (!container) return
    const rect = container.getBoundingClientRect()
    if (event.clientY < rect.top || event.clientY > rect.bottom) {
      pointerScrolling = true
      markBoth()
    }
  }

  function onPointerRelease(): void {
    if (pointerScrolling) {
      const graceUntil = now() + POINTER_RELEASE_GRACE_MS
      userScrollUpUntil = Math.max(userScrollUpUntil, graceUntil)
      userScrollDownUntil = Math.max(userScrollDownUntil, graceUntil)
    }
    pointerScrolling = false
    pointerDownInside = false
  }

  function onKeyDown(event: KeyboardEvent): void {
    if (isEditableTarget(event.target)) return
    const key = event.key
    if (key === 'ArrowUp' || key === 'PageUp' || key === 'Home') {
      markUp()
    } else if (key === 'ArrowDown' || key === 'PageDown' || key === 'End') {
      markDown()
    } else if (key === ' ' || key === 'Tab') {
      if (event.shiftKey) markUp()
      else markDown()
    }
  }

  function scrollToBottomNow(): void {
    if (!atBottom.value) return
    const el = getContainer()
    if (!el || !el.clientHeight) return
    if (hasGeometryChanged(el)) {
      layoutChangeUntil = now() + LAYOUT_CLAMP_WINDOW_MS
    }
    const previousTop = el.scrollTop
    el.scrollTop = el.scrollHeight
    if (el.scrollTop !== previousTop) {
      programmaticScrollTop = el.scrollTop
    }
    recordGeometry(el)
  }

  function scrollToBottom(): void {
    if (!atBottom.value || scrollScheduled) return
    scrollScheduled = true
    schedule(() => {
      scrollScheduled = false
      scrollToBottomNow()
    })
  }

  function onScroll(event?: Event): void {
    const el = (event?.target as HTMLElement | null) ?? getContainer()
    if (!el || !el.clientHeight) return
    const distanceFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight
    const nearBottom = distanceFromBottom < TRANSCRIPT_BOTTOM_THRESHOLD_PX
    const userUp = isUserScrollingUp()
    const userDown = isUserScrollingDown()
    const matchesProgrammatic = programmaticScrollTop !== null
      && Math.abs(el.scrollTop - programmaticScrollTop) <= PROGRAMMATIC_TOLERANCE_PX
    const geometryChanged = hasGeometryChanged(el)
    const recentLayoutChange = now() <= layoutChangeUntil

    if (atBottom.value) {
      if (userUp && !nearBottom) {
        programmaticScrollTop = null
        atBottom.value = false
        recordGeometry(el)
        return
      }
      if (!nearBottom) {
        if (!userUp && (matchesProgrammatic || geometryChanged || recentLayoutChange)) {
          scrollToBottomNow()
          return
        }
        programmaticScrollTop = null
        atBottom.value = false
        recordGeometry(el)
        return
      }
      if (matchesProgrammatic) {
        programmaticScrollTop = null
      }
      recordGeometry(el)
      return
    }

    if (matchesProgrammatic) {
      programmaticScrollTop = null
      recordGeometry(el)
      return
    }
    if (userDown && nearBottom) {
      atBottom.value = true
    }
    recordGeometry(el)
  }

  function preserveScrollTop(element: HTMLElement, scrollTop: number): void {
    element.scrollTop = scrollTop
    programmaticScrollTop = element.scrollTop
    userScrollUpUntil = 0
    userScrollDownUntil = 0
    layoutChangeUntil = 0
    recordGeometry(element)
  }

  function resetForSession(): void {
    userScrollUpUntil = 0
    userScrollDownUntil = 0
    pointerScrolling = false
    pointerDownInside = false
    lastTouchY = null
    programmaticScrollTop = null
    layoutChangeUntil = 0
    const container = getContainer()
    if (container?.clientHeight) {
      recordGeometry(container)
    } else {
      clearGeometry()
    }
  }

  function detach(): void {
    if (attachedContainer) {
      attachedContainer.removeEventListener('wheel', onWheel)
      attachedContainer.removeEventListener('touchstart', onTouchStart)
      attachedContainer.removeEventListener('touchmove', onTouchMove)
      attachedContainer.removeEventListener('touchend', onTouchEnd)
      attachedContainer.removeEventListener('touchcancel', onTouchEnd)
      attachedContainer.removeEventListener('pointerdown', onPointerDown)
      attachedContainer.removeEventListener('keydown', onKeyDown)
      attachedContainer = null
    }
    if (attachedWindow) {
      attachedWindow.removeEventListener('pointermove', onPointerMove)
      attachedWindow.removeEventListener('pointerup', onPointerRelease)
      attachedWindow.removeEventListener('pointercancel', onPointerRelease)
      attachedWindow.removeEventListener('blur', onPointerRelease)
      attachedWindow = null
    }
    resizeObserver?.disconnect()
    resizeObserver = null
  }

  function attach(): void {
    detach()
    const container = getContainer()
    const win = typeof window !== 'undefined' ? window : null
    if (container) {
      attachedContainer = container
      if (container.clientHeight) {
        recordGeometry(container)
      }
      container.addEventListener('wheel', onWheel, { passive: true })
      container.addEventListener('touchstart', onTouchStart, { passive: true })
      container.addEventListener('touchmove', onTouchMove, { passive: true })
      container.addEventListener('touchend', onTouchEnd, { passive: true })
      container.addEventListener('touchcancel', onTouchEnd, { passive: true })
      container.addEventListener('pointerdown', onPointerDown, { passive: true })
      container.addEventListener('keydown', onKeyDown)
    }
    if (win) {
      attachedWindow = win
      win.addEventListener('pointermove', onPointerMove)
      win.addEventListener('pointerup', onPointerRelease)
      win.addEventListener('pointercancel', onPointerRelease)
      win.addEventListener('blur', onPointerRelease)
    }
    if (typeof ResizeObserver !== 'undefined') {
      const targets = new Set<Element>()
      if (container) targets.add(container)
      const content = getContent()
      if (content) targets.add(content)
      for (const extra of options.extraResizeTargets?.() ?? []) {
        if (extra) targets.add(extra)
      }
      if (targets.size > 0) {
        resizeObserver = new ResizeObserver(() => {
          const el = getContainer()
          if (el && el.clientHeight && hasGeometryChanged(el)) {
            layoutChangeUntil = now() + LAYOUT_CLAMP_WINDOW_MS
          }
          if (atBottom.value && !isUserScrollingUp()) {
            scrollToBottomNow()
          } else if (el && el.clientHeight) {
            recordGeometry(el)
          }
          options.onResize?.()
        })
        for (const target of targets) {
          resizeObserver.observe(target)
        }
      }
    }
  }

  return {
    attach,
    detach,
    onScroll,
    scrollToBottom,
    scrollToBottomNow,
    preserveScrollTop,
    resetForSession,
  }
}
