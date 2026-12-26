import { afterEach, describe, expect, it, vi } from 'vitest'
import agentChat from '../views/AgentChat.vue?raw'
import subagentView from '../components/SubagentWorkbenchView.vue?raw'
import chatMessage from '../views/ChatMessage.vue?raw'
import {
  createTranscriptScrollController,
  LAYOUT_CLAMP_WINDOW_MS,
  POINTER_RELEASE_GRACE_MS,
  USER_SCROLL_INTENT_MS,
} from './transcriptScroll'

type Listener = (event: unknown) => void

class FakeTarget {
  private readonly listeners = new Map<string, Set<Listener>>()

  addEventListener(type: string, fn: Listener): void {
    let set = this.listeners.get(type)
    if (!set) {
      set = new Set()
      this.listeners.set(type, set)
    }
    set.add(fn)
  }

  removeEventListener(type: string, fn: Listener): void {
    this.listeners.get(type)?.delete(fn)
  }

  dispatch(type: string, event: Record<string, unknown> = {}): void {
    for (const fn of this.listeners.get(type) ?? []) {
      fn({ target: this, ...event })
    }
  }

  listenerCount(type?: string): number {
    if (type) return this.listeners.get(type)?.size ?? 0
    let total = 0
    for (const set of this.listeners.values()) total += set.size
    return total
  }
}

class FakeElement extends FakeTarget {
  clientHeight = 500
  scrollHeight = 1000
  scrollTop = 500
  rect = { top: 0, bottom: 500, left: 0, right: 800 }
  private readonly contentEl: FakeElement | null

  constructor(contentEl: FakeElement | null = null) {
    super()
    this.contentEl = contentEl
  }

  querySelector(selector: string): FakeElement | null {
    return selector === '.k-ai-transcript' ? this.contentEl : null
  }

  getBoundingClientRect() {
    return this.rect
  }
}

class FakeResizeObserver {
  static instances: FakeResizeObserver[] = []
  readonly observed: Element[] = []
  disconnected = false
  private readonly callback: () => void

  constructor(callback: () => void) {
    this.callback = callback
    FakeResizeObserver.instances.push(this)
  }

  observe(target: Element): void {
    this.observed.push(target)
  }

  disconnect(): void {
    this.disconnected = true
  }

  trigger(): void {
    if (!this.disconnected) this.callback()
  }
}

const origWindow = globalThis.window
const origResizeObserver = globalThis.ResizeObserver

afterEach(() => {
  if (origWindow === undefined) delete (globalThis as { window?: unknown }).window
  else (globalThis as { window?: unknown }).window = origWindow
  if (origResizeObserver === undefined) delete (globalThis as { ResizeObserver?: unknown }).ResizeObserver
  else (globalThis as { ResizeObserver?: unknown }).ResizeObserver = origResizeObserver
  FakeResizeObserver.instances = []
})

function setup(options: { initialAtBottom?: boolean } = {}) {
  const win = new FakeTarget()
  const content = new FakeElement()
  const container = new FakeElement(content)
  const extra = new FakeElement()
  const atBottom = { value: options.initialAtBottom ?? true }
  const onResize = vi.fn()
  const scheduled: Array<() => void> = []
  let nowMs = 1000

  ;(globalThis as { window?: unknown }).window = win
  ;(globalThis as { ResizeObserver?: unknown }).ResizeObserver = FakeResizeObserver

  const controller = createTranscriptScrollController({
    atBottom,
    getContainer: () => container as unknown as HTMLElement,
    extraResizeTargets: () => [extra as unknown as Element],
    onResize,
    now: () => nowMs,
    schedule: (fn) => { scheduled.push(fn) },
  })
  controller.attach()
  const ro = FakeResizeObserver.instances[0]

  return {
    win,
    container,
    content,
    extra,
    atBottom,
    onResize,
    controller,
    ro,
    advance(ms: number) { nowMs += ms },
    flush() {
      const fns = scheduled.splice(0)
      for (const fn of fns) fn()
    },
  }
}

describe('createTranscriptScrollController', () => {
  it('observes container, inner .k-ai-transcript content, and extra targets and pins synchronously on content growth', () => {
    const s = setup()
    expect(s.ro.observed).toContain(s.container)
    expect(s.ro.observed).toContain(s.content)
    expect(s.ro.observed).toContain(s.extra)

    // Async image/iframe/receipt expands scrollHeight without changing container clientHeight
    s.container.scrollHeight = 1480
    s.ro.trigger()

    expect(s.container.scrollTop).toBe(1480)
    expect(s.atBottom.value).toBe(true)
    expect(s.onResize).toHaveBeenCalledTimes(1)

    s.controller.detach()
    expect(s.ro.disconnected).toBe(true)
    expect(s.container.listenerCount()).toBe(0)
    expect(s.win.listenerCount()).toBe(0)
  })

  it('keeps atBottom true and re-pins on layout-induced, subpixel, or clamped scroll events without user intent', () => {
    const s = setup()
    // Browser clamps scrollTop upward during temporary DOM replacement and fires scroll
    s.container.scrollHeight = 1300
    s.container.scrollTop = 400.5
    s.controller.onScroll({ target: s.container } as unknown as Event)

    expect(s.atBottom.value).toBe(true)
    expect(s.container.scrollTop).toBe(1300)
  })

  it('unpins on unexplained upward scrolls when layout geometry is unchanged', () => {
    // Single jump (e.g., find-in-page, Tab/focus from outside, assistive tech)
    {
      const s = setup()
      s.container.scrollTop = 200
      s.controller.onScroll({ target: s.container } as unknown as Event)

      expect(s.atBottom.value).toBe(false)
      expect(s.container.scrollTop).toBe(200)
    }

    // Incremental smooth-scroll steps crossing the 48px threshold by 1px
    {
      const s = setup()
      s.container.scrollTop = 470 // distance = 30px < 48px
      s.controller.onScroll({ target: s.container } as unknown as Event)
      expect(s.atBottom.value).toBe(true)

      s.container.scrollTop = 452 // distance = 48px (not < 48px)
      s.controller.onScroll({ target: s.container } as unknown as Event)
      expect(s.atBottom.value).toBe(false)
      expect(s.container.scrollTop).toBe(452)
    }
  })

  it('re-pins during LAYOUT_CLAMP_WINDOW_MS after ResizeObserver change and unpins once expired', () => {
    const s = setup()
    // ResizeObserver sees a layout height change and snaps to bottom
    s.container.scrollHeight = 1200
    s.ro.trigger()
    expect(s.container.scrollTop).toBe(1200)

    // Clamped scroll event with unchanged final scrollHeight within the clamp window -> stay pinned
    s.advance(LAYOUT_CLAMP_WINDOW_MS - 10)
    s.container.scrollTop = 300
    s.controller.onScroll({ target: s.container } as unknown as Event)
    expect(s.atBottom.value).toBe(true)
    expect(s.container.scrollTop).toBe(1200)

    // After the clamp window expires, an unexplained upward scroll unpins
    s.advance(LAYOUT_CLAMP_WINDOW_MS + 1)
    s.container.scrollTop = 300
    s.controller.onScroll({ target: s.container } as unknown as Event)
    expect(s.atBottom.value).toBe(false)
    expect(s.container.scrollTop).toBe(300)
  })

  it('unpins on user scroll-up via wheel, touchmove, scrollbar pointerdown, and navigation keys', () => {
    // 1. Wheel up
    {
      const s = setup()
      s.container.dispatch('wheel', { deltaY: -120 })
      s.container.scrollTop = 200
      s.controller.onScroll({ target: s.container } as unknown as Event)
      expect(s.atBottom.value).toBe(false)

      // Resize while user is scrolling up should NOT yank viewport back down
      s.container.scrollHeight = 1500
      s.ro.trigger()
      expect(s.container.scrollTop).toBe(200)
    }

    // 2. Touch drag down (finger moves down -> viewport scrolls up)
    {
      const s = setup()
      s.container.dispatch('touchstart', { touches: [{ clientY: 300 }] })
      s.container.dispatch('touchmove', { touches: [{ clientY: 360 }] })
      s.container.scrollTop = 250
      s.controller.onScroll({ target: s.container } as unknown as Event)
      expect(s.atBottom.value).toBe(false)
    }

    // 3. Scrollbar pointerdown on container itself (plus grace period after release)
    {
      const s = setup()
      s.container.dispatch('pointerdown', { target: s.container, button: 0 })
      s.container.scrollTop = 100
      s.controller.onScroll({ target: s.container } as unknown as Event)
      expect(s.atBottom.value).toBe(false)

      // Reset and test grace period right after pointerup
      s.atBottom.value = true
      s.container.scrollTop = 500
      s.container.dispatch('pointerdown', { target: s.container, button: 0 })
      s.win.dispatch('pointerup')
      s.advance(POINTER_RELEASE_GRACE_MS - 10)
      s.container.scrollTop = 150
      s.controller.onScroll({ target: s.container } as unknown as Event)
      expect(s.atBottom.value).toBe(false)
    }

    // 4. Keyboard PageUp / ArrowUp / Home / Shift+Space
    for (const evt of [
      { key: 'PageUp' },
      { key: 'ArrowUp' },
      { key: 'Home' },
      { key: ' ', shiftKey: true },
    ]) {
      const s = setup()
      s.container.dispatch('keydown', { target: s.container, ...evt })
      s.container.scrollTop = 200
      s.controller.onScroll({ target: s.container } as unknown as Event)
      expect(s.atBottom.value).toBe(false)
    }
  })

  it('ignores downward/horizontal wheel, child clicks, and editable keydown for unpinning', () => {
    const s = setup()
    s.container.dispatch('wheel', { deltaY: 120 })
    s.container.dispatch('wheel', { deltaY: 0 })
    s.container.dispatch('pointerdown', { target: s.content, button: 0 })
    s.container.dispatch('keydown', { target: { tagName: 'TEXTAREA' }, key: 'ArrowUp' })
    s.container.dispatch('keydown', { target: { isContentEditable: true }, key: 'PageUp' })

    s.container.scrollHeight = 1400
    s.container.scrollTop = 300
    s.controller.onScroll({ target: s.container } as unknown as Event)

    expect(s.atBottom.value).toBe(true)
    expect(s.container.scrollTop).toBe(1400)
  })

  it('stays unpinned while scrolled up on resize and non-user layout shrink, and re-pins when user scrolls back to bottom', () => {
    const s = setup({ initialAtBottom: false })
    s.container.scrollTop = 150

    // Async growth keeps user position
    s.container.scrollHeight = 1600
    s.ro.trigger()
    expect(s.atBottom.value).toBe(false)
    expect(s.container.scrollTop).toBe(150)

    // Non-user layout shrink brings viewport near bottom without user scrolling down -> stay unpinned
    s.container.scrollHeight = 650
    s.container.scrollTop = 140
    s.controller.onScroll({ target: s.container } as unknown as Event)
    expect(s.atBottom.value).toBe(false)

    // User actively scrolls down to within 48px of bottom -> re-pin
    s.container.dispatch('wheel', { deltaY: 120 })
    s.container.scrollTop = 120 // 650 - 120 - 500 = 30 < 48
    s.controller.onScroll({ target: s.container } as unknown as Event)
    expect(s.atBottom.value).toBe(true)
  })

  it('preserves scrollTop for loadEarlierMessages without re-pinning to bottom', () => {
    const s = setup({ initialAtBottom: false })
    s.container.scrollHeight = 900
    s.container.scrollTop = 400
    // Simulate loadEarlierMessages setting scrollTop near bottom after history prepend
    s.controller.preserveScrollTop(s.container as unknown as HTMLElement, 400)
    s.controller.onScroll({ target: s.container } as unknown as Event)
    expect(s.atBottom.value).toBe(false)
  })

  it('clears stale user scroll intent on resetForSession', () => {
    const s = setup()
    s.container.dispatch('wheel', { deltaY: -120 })
    s.controller.resetForSession()
    s.container.scrollHeight = 1400
    s.container.scrollTop = 200
    s.controller.onScroll({ target: s.container } as unknown as Event)
    expect(s.atBottom.value).toBe(true)
    expect(s.container.scrollTop).toBe(1400)
  })

  it('expires user scroll intent after USER_SCROLL_INTENT_MS', () => {
    const s = setup()
    s.container.dispatch('wheel', { deltaY: -120 })
    s.advance(USER_SCROLL_INTENT_MS + 1)
    s.container.scrollHeight = 1400
    s.container.scrollTop = 200
    s.controller.onScroll({ target: s.container } as unknown as Event)
    expect(s.atBottom.value).toBe(true)
    expect(s.container.scrollTop).toBe(1400)
  })

  it('wires transcriptScroll and is-pinned-bottom across AgentChat, SubagentWorkbenchView, ChatMessage, and agent-ui.css', async () => {
    const fsSpec = 'node:fs'
    const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }
    const agentUiCss = readFileSync(new URL('../../../../../../portal/src/agentkit/agent-ui.css', import.meta.url), 'utf8')

    expect(agentChat).toContain('createTranscriptScrollController')
    expect(agentChat).toContain('transcriptScroll.attach()')
    expect(agentChat).toContain('transcriptScroll.detach()')
    expect(agentChat).toContain('transcriptScroll.preserveScrollTop(')
    expect(agentChat).toContain(":class=\"{ 'is-pinned-bottom': atBottom }\"")
    expect(agentChat).toContain('<AITranscript>')
    expect(agentChat).toMatch(/atBottom\.value = false\s+card\.scrollIntoView\(/)
    expect(agentChat).not.toContain('followedScrollTop')
    expect(agentChat).not.toContain('logResizeObserver')

    expect(subagentView).toContain('createTranscriptScrollController')
    expect(subagentView).toContain('transcriptScroll.attach()')
    expect(subagentView).toContain('transcriptScroll.detach()')
    expect(subagentView).toContain(":class=\"{ 'is-pinned-bottom': nearBottom }\"")

    expect(chatMessage).toContain('function syncRenderedMarkdownDom(): void')
    expect(chatMessage).not.toContain('void nextTick(')

    expect(agentUiCss).toMatch(/\.k-ai-transcript-scroll\.is-pinned-bottom\s*\{\s*overflow-anchor:\s*none;\s*\}/)
  })
})
