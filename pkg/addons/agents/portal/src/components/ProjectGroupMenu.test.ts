import ts from 'typescript'
import { effectScope, nextTick, reactive, ref, watch } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import menuSource from './ProjectGroupMenu.vue?raw'
import type { ThreadFolderGroup } from '../threadFolders'

function extractScript(source: string): string {
  const raw = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  return raw.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
}

const sampleGroup: ThreadFolderGroup = {
  key: 'p:railgrid',
  kind: 'project',
  label: 'railgrid',
  items: [],
}

describe('ProjectGroupMenu', () => {
  const hadWindow = 'window' in globalThis
  const origWindow = globalThis.window
  const hadDocument = 'document' in globalThis
  const origDocument = globalThis.document

  let windowListeners: Map<string, Set<EventListener>>
  let documentListeners: Map<string, Set<EventListener>>
  let mockDocument: {
    activeElement: unknown
    addEventListener: ReturnType<typeof vi.fn>
    removeEventListener: ReturnType<typeof vi.fn>
  }
  let mockWindow: {
    innerWidth: number
    innerHeight: number
    addEventListener: ReturnType<typeof vi.fn>
    removeEventListener: ReturnType<typeof vi.fn>
  }

  beforeEach(() => {
    windowListeners = new Map()
    documentListeners = new Map()
    mockDocument = {
      activeElement: null,
      addEventListener: vi.fn((type: string, cb: EventListener) => {
        if (!documentListeners.has(type)) documentListeners.set(type, new Set())
        documentListeners.get(type)!.add(cb)
      }),
      removeEventListener: vi.fn((type: string, cb: EventListener) => {
        documentListeners.get(type)?.delete(cb)
      }),
    }
    mockWindow = {
      innerWidth: 1000,
      innerHeight: 600,
      addEventListener: vi.fn((type: string, cb: EventListener) => {
        if (!windowListeners.has(type)) windowListeners.set(type, new Set())
        windowListeners.get(type)!.add(cb)
      }),
      removeEventListener: vi.fn((type: string, cb: EventListener) => {
        windowListeners.get(type)?.delete(cb)
      }),
    }
    Object.defineProperty(globalThis, 'window', { value: mockWindow, configurable: true })
    Object.defineProperty(globalThis, 'document', { value: mockDocument, configurable: true })
  })

  afterEach(() => {
    if (hadWindow) Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
    else delete (globalThis as { window?: unknown }).window
    if (hadDocument) Object.defineProperty(globalThis, 'document', { value: origDocument, configurable: true })
    else delete (globalThis as { document?: unknown }).document
  })

  function mountMenu(initial: {
    open?: boolean
    anchorEl?: HTMLElement | null
    anchorPoint?: { x: number; y: number } | null
    group?: ThreadFolderGroup | null
  } = {}) {
    const compiled = ts.transpileModule(extractScript(menuSource), {
      compilerOptions: { target: ts.ScriptTarget.ES2020 },
    }).outputText
    const emitted: Array<{ event: string; args: unknown[] }> = []
    const mountedHooks: Array<() => void> = []
    const unmountHooks: Array<() => void> = []
    const props = reactive({
      open: initial.open ?? false,
      anchorEl: initial.anchorEl ?? null,
      anchorPoint: initial.anchorPoint ?? null,
      group: initial.group ?? sampleGroup,
      displayName: 'Railgrid',
      pinned: false,
      busy: false,
      canOpenWorkbench: true,
      canOpenSettings: true,
      canDelete: true,
    })
    const scope = effectScope()
    const state = scope.run(() => new Function(
      'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch',
      'defineProps', 'defineEmits',
      `${compiled}
      return { panelRef, panelStyle, onPointerDown, onKeydown, close, handleAction }`,
    )(
      nextTick,
      (fn: () => void) => unmountHooks.push(fn),
      (fn: () => void) => mountedHooks.push(fn),
      ref,
      watch,
      () => props,
      () => (event: string, ...args: unknown[]) => emitted.push({ event, args }),
    )) as {
      panelRef: { value: HTMLElement | null }
      panelStyle: { value: Record<string, string> }
      onPointerDown: (e: PointerEvent) => void
      onKeydown: (e: KeyboardEvent) => void
      close: () => void
      handleAction: (action: () => void) => void
    }
    mountedHooks.forEach(fn => fn())
    const unmount = () => {
      unmountHooks.forEach(fn => fn())
      scope.stop()
    }
    return { ...state, props, emitted, unmount }
  }

  function dispatchWindow(type: string) {
    for (const cb of windowListeners.get(type) ?? []) cb({ type } as Event)
  }

  function dispatchDocument(type: string, event: unknown) {
    for (const cb of documentListeners.get(type) ?? []) cb(event as Event)
  }

  it('positions and clamps right-click anchorPoint menus on right, left, and bottom edges', async () => {
    const m = mountMenu({ open: false, anchorPoint: { x: 200, y: 120 } })
    try {
      m.panelRef.value = {
        getBoundingClientRect: () => ({ height: 180 }),
        querySelectorAll: () => [],
        contains: () => false,
      } as unknown as HTMLElement

      // Normal point inside viewport
      m.props.open = true
      await nextTick()
      await nextTick()
      expect(m.panelStyle.value).toEqual({ top: '122px', left: '202px', width: '204px' })

      // Near right edge: flips left of cursor
      m.props.anchorPoint = { x: 950, y: 100 }
      await nextTick()
      await nextTick()
      expect(m.panelStyle.value.left).toBe('744px')

      // Negative/tiny left edge on narrow viewport: clamps to MARGIN (10px)
      mockWindow.innerWidth = 220
      m.props.anchorPoint = { x: 215, y: 100 }
      await nextTick()
      await nextTick()
      expect(m.panelStyle.value.left).toBe('10px')

      // Near bottom edge: clamps to innerHeight - height - MARGIN (600 - 180 - 10 = 410)
      mockWindow.innerWidth = 1000
      m.props.anchorPoint = { x: 100, y: 590 }
      await nextTick()
      await nextTick()
      expect(m.panelStyle.value.top).toBe('410px')
    } finally {
      m.unmount()
    }
  })

  it('positions anchorEl menus immediately when mounted open and focuses the first enabled item', async () => {
    const firstFocus = vi.fn()
    const secondFocus = vi.fn()
    const anchor = {
      focus: vi.fn(),
      contains: () => false,
      getBoundingClientRect: () => ({ left: 20, right: 240, top: 80, bottom: 104 }),
    } as unknown as HTMLElement

    const m = mountMenu({ open: true, anchorEl: anchor, anchorPoint: null })
    try {
      m.panelRef.value = {
        getBoundingClientRect: () => ({ height: 150 }),
        querySelectorAll: () => [
          { focus: firstFocus },
          { focus: secondFocus },
        ],
        contains: () => false,
      } as unknown as HTMLElement

      await nextTick()
      await nextTick()
      expect(m.panelStyle.value).toEqual({ top: '80px', left: '246px', width: '204px' })
      expect(firstFocus).toHaveBeenCalledTimes(1)
      expect(secondFocus).not.toHaveBeenCalled()
    } finally {
      m.unmount()
    }
  })

  it('supports ArrowDown, ArrowUp, Home, End, Tab, and Escape focus restoration', async () => {
    const items = [
      { focus: vi.fn() },
      { focus: vi.fn() },
      { focus: vi.fn() },
    ]
    const anchorFocus = vi.fn()
    const anchor = {
      focus: anchorFocus,
      contains: () => false,
      getBoundingClientRect: () => ({ left: 10, right: 40, top: 10, bottom: 30 }),
    } as unknown as HTMLElement

    const m = mountMenu({ open: true, anchorEl: anchor, anchorPoint: null })
    try {
      m.panelRef.value = {
        getBoundingClientRect: () => ({ height: 150 }),
        querySelectorAll: () => items,
        contains: () => false,
      } as unknown as HTMLElement

      const makeKey = (key: string) => ({ key, preventDefault: vi.fn(), stopPropagation: vi.fn() })

      // ArrowDown when focus is outside focuses first item
      mockDocument.activeElement = null
      const down1 = makeKey('ArrowDown')
      dispatchDocument('keydown', down1)
      expect(down1.preventDefault).toHaveBeenCalled()
      expect(items[0]!.focus).toHaveBeenCalledTimes(1)

      // ArrowDown wraps from last to first
      mockDocument.activeElement = items[2]
      dispatchDocument('keydown', makeKey('ArrowDown'))
      expect(items[0]!.focus).toHaveBeenCalledTimes(2)

      // ArrowUp wraps from first to last
      mockDocument.activeElement = items[0]
      dispatchDocument('keydown', makeKey('ArrowUp'))
      expect(items[2]!.focus).toHaveBeenCalledTimes(1)

      // Home and End jump to bounds
      dispatchDocument('keydown', makeKey('Home'))
      expect(items[0]!.focus).toHaveBeenCalledTimes(3)
      dispatchDocument('keydown', makeKey('End'))
      expect(items[2]!.focus).toHaveBeenCalledTimes(2)

      // Tab closes without preventing default
      const tab = makeKey('Tab')
      dispatchDocument('keydown', tab)
      expect(tab.preventDefault).not.toHaveBeenCalled()
      expect(m.emitted).toEqual([{ event: 'close', args: [] }])

      // Escape restores focus to anchor when opened from button (no anchorPoint)
      m.emitted.length = 0
      const esc = makeKey('Escape')
      dispatchDocument('keydown', esc)
      expect(esc.preventDefault).toHaveBeenCalled()
      expect(esc.stopPropagation).toHaveBeenCalled()
      expect(m.emitted).toEqual([{ event: 'close', args: [] }])
      expect(anchorFocus).toHaveBeenCalledTimes(1)

      // Escape does NOT steal focus to anchor when opened via right-click (anchorPoint present)
      m.emitted.length = 0
      anchorFocus.mockClear()
      m.props.anchorPoint = { x: 100, y: 100 }
      dispatchDocument('keydown', makeKey('Escape'))
      expect(m.emitted).toEqual([{ event: 'close', args: [] }])
      expect(anchorFocus).not.toHaveBeenCalled()
    } finally {
      m.unmount()
    }
  })

  it('dismisses on outside pointerdown, resize, and blur, while ignoring anchorEl only for button opens', () => {
    const insideTarget = {} as Node
    const anchorTarget = {} as Node
    const outsideTarget = {} as Node
    const anchor = {
      focus: vi.fn(),
      contains: (t: Node) => t === anchorTarget,
      getBoundingClientRect: () => ({ left: 10, right: 40, top: 10, bottom: 30 }),
    } as unknown as HTMLElement

    const m = mountMenu({ open: true, anchorEl: anchor, anchorPoint: null })
    try {
      m.panelRef.value = {
        getBoundingClientRect: () => ({ height: 150 }),
        querySelectorAll: () => [],
        contains: (t: Node) => t === insideTarget,
      } as unknown as HTMLElement

      // Inside menu click -> stays open
      dispatchDocument('pointerdown', { target: insideTarget })
      expect(m.emitted).toEqual([])

      // Anchor click when opened via button -> ignored (button toggle owns closing)
      dispatchDocument('pointerdown', { target: anchorTarget })
      expect(m.emitted).toEqual([])

      // Anchor click when opened via right-click -> closes
      m.props.anchorPoint = { x: 50, y: 50 }
      dispatchDocument('pointerdown', { target: anchorTarget })
      expect(m.emitted).toHaveLength(1)

      // Outside click -> closes
      m.emitted.length = 0
      dispatchDocument('pointerdown', { target: outsideTarget })
      expect(m.emitted).toHaveLength(1)

      // Window resize & blur -> close
      m.emitted.length = 0
      dispatchWindow('resize')
      expect(m.emitted).toHaveLength(1)
      m.emitted.length = 0
      dispatchWindow('blur')
      expect(m.emitted).toHaveLength(1)
    } finally {
      m.unmount()
      // All listeners removed on unmount
      expect(mockWindow.removeEventListener).toHaveBeenCalledWith('resize', m.close)
      expect(mockWindow.removeEventListener).toHaveBeenCalledWith('blur', m.close)
      expect(mockDocument.removeEventListener).toHaveBeenCalledWith('pointerdown', m.onPointerDown, true)
      expect(mockDocument.removeEventListener).toHaveBeenCalledWith('keydown', m.onKeydown, true)
    }
  })
})
