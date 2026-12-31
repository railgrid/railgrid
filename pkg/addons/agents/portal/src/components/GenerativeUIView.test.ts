import ts from 'typescript'
import { computed, nextTick, ref, watch } from 'vue'
import { Check, Code2, Info } from 'lucide-vue-next'
import { describe, expect, it, vi } from 'vitest'
import viewSource from './GenerativeUIView.vue?raw'
import chatMessageSource from '../views/ChatMessage.vue?raw'
import { useHoverDetailCard } from '@portal/agentkit/useHoverDetailCard'
import { agentWorkbenchIcons } from '../agent-workbench'
import { boundedGenerativeUIHeight, buildGenerativeUIHTML, GenerativeUIBridge, resolveHostFontFaceCss } from '../generative-ui/host'
import { MCP_APP_PROXY_URL, MCP_APP_SANDBOX } from '../mcp-apps/host'
import type { ToolUI } from '../types'

const fsSpec = ['node', 'fs'].join(':')
const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }
const styleSource = readFileSync(new URL('../style.css', import.meta.url), 'utf8')

const viewScript = viewSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const viewTemplate = viewSource.match(/<template>([\s\S]*?)<\/template>/)?.[1] ?? ''
const compiledView = ts.transpileModule(
  viewScript.replace(/^import .*$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function setupView(overrides: Partial<{
  ui: ToolUI
  theme: 'light' | 'dark'
  mode: 'inline' | 'workbench'
  canOpenInWorkbench: boolean
  canBuildAsApp: boolean
}> = {}) {
  const props = {
    ui: overrides.ui ?? {
      id: 'addons-revamp',
      itemID: 'item-1',
      seq: 1,
      title: 'Addons Revamp Mockup',
      placement: 'workbench' as const,
      summary: 'Interactive HTML mockup of the revamped Railgrid Add-ons catalog.',
      html: '<div>Mock</div>',
    },
    theme: overrides.theme ?? ('dark' as const),
    mode: overrides.mode ?? ('inline' as const),
    canOpenInWorkbench: overrides.canOpenInWorkbench ?? true,
    canBuildAsApp: overrides.canBuildAsApp ?? true,
  }
  const emit = vi.fn()
  const copyTextToClipboard = vi.fn(async () => true)
  const toast = vi.fn()
  const state = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch',
    'copyTextToClipboard', 'MCP_APP_PROXY_URL', 'MCP_APP_SANDBOX', 'toast',
    'boundedGenerativeUIHeight', 'buildGenerativeUIHTML', 'GenerativeUIBridge', 'resolveHostFontFaceCss',
    'useHoverDetailCard', 'Check', 'Code2', 'Info',
    'withDefaults', 'defineProps', 'defineEmits',
    `${compiledView}
    return {
      frame, frameKey, menuRoot, menuButton, menuEl, menuOpen, fallbackInlineExpanded, viewport,
      isWorkbenchCard, effectivePlacement, stageWidthStyle,
      hoverOpen, hoverAnchorRect, hoverSubtitle, hoverDescription, hoverActionLabel,
      openWorkbenchCard, reloadFrame, selectViewport, copyHtml, triggerBuildAsApp,
      toggleMenu, onMenuKeyDown, onDocumentPointerDown, onWindowBlur,
      scheduleHoverOpen, openHoverNow, scheduleHoverClose, cancelHoverClose, closeHover, triggerHoverAction
    }`,
  )(
    computed, nextTick, () => {}, () => {}, ref, watch,
    copyTextToClipboard, MCP_APP_PROXY_URL, MCP_APP_SANDBOX, toast,
    boundedGenerativeUIHeight, buildGenerativeUIHTML, GenerativeUIBridge, resolveHostFontFaceCss,
    useHoverDetailCard, Check, Code2, Info,
    <T>(p: T) => p, () => props, () => emit,
  )
  return { props, emit, copyTextToClipboard, toast, ...state }
}

describe('GenerativeUIView Antigravity artifact card and Workbench chrome', () => {
  it('uses Code2 (</>) icon for ui-mock tabs in Workbench and launcher', () => {
    expect(agentWorkbenchIcons['ui-mock']).toBe(Code2)
  })

  it('renders workbench mocks in chat as a whole-card clickable button with title and summary', () => {
    expect(viewTemplate).toContain('<button\n    v-if="isWorkbenchCard"')
    expect(viewTemplate).toContain('class="agents-genui-card"')
    expect(viewTemplate).toContain('data-testid="generative-ui-workbench-card"')
    expect(viewTemplate).toContain('<Code2 :size="15" :stroke-width="1.75" class="agents-genui-card__icon"')
    expect(viewTemplate).toContain('<span class="agents-genui-card__title">{{ ui.title }}</span>')
    expect(viewTemplate).toContain('<p v-if="ui.summary" class="agents-genui-card__summary">{{ ui.summary }}</p>')
    expect(viewTemplate).not.toContain('agents-genui-card__btn')

    const card = setupView({ mode: 'inline', canOpenInWorkbench: true })
    expect(card.isWorkbenchCard.value).toBe(true)
    card.openWorkbenchCard()
    expect(card.emit).toHaveBeenCalledWith('open-in-workbench', card.props.ui)

    const fallback = setupView({ mode: 'inline', canOpenInWorkbench: false })
    expect(fallback.isWorkbenchCard.value).toBe(true)
    fallback.openWorkbenchCard()
    expect(fallback.emit).not.toHaveBeenCalled()
    expect(fallback.fallbackInlineExpanded.value).toBe(true)
    expect(fallback.isWorkbenchCard.value).toBe(false)
  })

  it('renders clean Workbench bar with overflow menu (viewport, Copy HTML, Build as App) and reload button', async () => {
    expect(viewTemplate).toContain('data-testid="generative-ui-workbench"')
    expect(viewTemplate).toContain('data-testid="generative-ui-more-menu"')
    expect(viewTemplate).toContain('data-testid="generative-ui-menu"')
    expect(viewTemplate).toContain('data-testid="generative-ui-reload"')
    expect(viewTemplate).toContain('@keydown="onMenuKeyDown"')
    expect(viewTemplate).toContain('Full width')
    expect(viewTemplate).toContain('Tablet (768px)')
    expect(viewTemplate).toContain('Mobile (375px)')
    expect(viewTemplate).toContain('Copy HTML')
    expect(viewTemplate).toContain('Build as App')
    expect(viewTemplate).toContain('v-if="canBuildAsApp"')

    const wb = setupView({ mode: 'workbench', canBuildAsApp: true })
    expect(wb.isWorkbenchCard.value).toBe(false)

    wb.menuOpen.value = true
    wb.selectViewport('tablet')
    expect(wb.viewport.value).toBe('tablet')
    expect(wb.stageWidthStyle.value).toEqual({ maxWidth: '768px' })
    expect(wb.menuOpen.value).toBe(false)

    wb.selectViewport('mobile')
    expect(wb.stageWidthStyle.value).toEqual({ maxWidth: '375px' })

    wb.menuOpen.value = true
    wb.reloadFrame()
    expect(wb.menuOpen.value).toBe(false)
    expect(wb.frameKey.value).toBe(1)

    wb.menuOpen.value = true
    await wb.copyHtml()
    expect(wb.copyTextToClipboard).toHaveBeenCalledWith('<div>Mock</div>')
    expect(wb.menuOpen.value).toBe(false)

    wb.menuOpen.value = true
    wb.onWindowBlur()
    expect(wb.menuOpen.value).toBe(false)

    // Keyboard navigation, ShadowRoot activeElement resolution, Tab close, and pointerdown dismissal
    const focused: number[] = []
    const rootStub: { activeElement: unknown } = { activeElement: null }
    const makeItem = (idx: number) => ({
      focus: () => {
        rootStub.activeElement = menuItems[idx]
        focused.push(idx)
      },
    })
    const menuItems = [makeItem(0), makeItem(1), makeItem(2)]
    wb.menuEl.value = {
      getRootNode: () => rootStub,
      querySelector: () => menuItems[0],
      querySelectorAll: () => menuItems,
    }
    await wb.toggleMenu()
    expect(wb.menuOpen.value).toBe(true)
    expect(focused[focused.length - 1]).toBe(0)

    const preventDefault = vi.fn()
    wb.onMenuKeyDown({ key: 'ArrowDown', preventDefault })
    expect(focused[focused.length - 1]).toBe(1)
    expect(preventDefault).toHaveBeenCalledTimes(1)

    wb.onMenuKeyDown({ key: 'End', preventDefault })
    expect(focused[focused.length - 1]).toBe(2)

    wb.onMenuKeyDown({ key: 'ArrowUp', preventDefault })
    expect(focused[focused.length - 1]).toBe(1)

    wb.onMenuKeyDown({ key: 'Home', preventDefault })
    expect(focused[focused.length - 1]).toBe(0)

    wb.menuRoot.value = { contains: () => false }
    wb.onDocumentPointerDown({ composedPath: () => [wb.menuRoot.value], target: null })
    expect(wb.menuOpen.value).toBe(true)
    wb.onDocumentPointerDown({ composedPath: () => [], target: null })
    expect(wb.menuOpen.value).toBe(false)

    wb.menuOpen.value = true
    wb.onMenuKeyDown({ key: 'Tab', preventDefault })
    expect(wb.menuOpen.value).toBe(false)

    // Initial mount when frame element already exists does not force an extra iframe swap;
    // subsequent reloadFrame increments frameKey.
    const hadWindow = 'window' in globalThis
    const origWindow = (globalThis as { window?: unknown }).window
    Object.defineProperty(globalThis, 'window', {
      value: { addEventListener: vi.fn(), removeEventListener: vi.fn() },
      configurable: true,
    })
    try {
      const fresh = setupView({ mode: 'workbench', canBuildAsApp: true })
      fresh.frame.value = { contentWindow: { postMessage: vi.fn() }, src: '' }
      await fresh.reloadFrame()
      expect(fresh.frameKey.value).toBe(0)
      await fresh.reloadFrame()
      expect(fresh.frameKey.value).toBe(1)
    } finally {
      if (!hadWindow) delete (globalThis as { window?: unknown }).window
      else Object.defineProperty(globalThis, 'window', { value: origWindow, configurable: true })
    }

    wb.menuOpen.value = true
    wb.triggerBuildAsApp()
    expect(wb.emit).toHaveBeenCalledWith('build-as-app', wb.props.ui)
    expect(wb.menuOpen.value).toBe(false)
  })

  it('deduplicates settled uiTools by ui.id in ChatMessage keeping latest seq', () => {
    const uiToolsSlice = chatMessageSource.match(
      /const uiTools = computed\([\s\S]*?\n\}\)/,
    )?.[0] ?? ''
    expect(uiToolsSlice).toBeTruthy()
    const compiledUiTools = ts.transpileModule(uiToolsSlice, {
      compilerOptions: { target: ts.ScriptTarget.ES2020 },
    }).outputText

    const toolsByID = ref(new Map([
      ['c1', { id: 'c1', name: 'render_ui', ui: { itemID: 'i1', seq: 2, id: 'dash', title: 'Dash', placement: 'inline', html: '<div/>' } }],
      ['c2', { id: 'c2', name: 'render_ui', ui: { itemID: 'i2', seq: 4, id: 'other', title: 'Other', placement: 'workbench', html: '<div/>' } }],
      ['c3', { id: 'c3', name: 'render_ui', ui: { itemID: 'i3', seq: 5, id: 'dash', title: 'Dash', placement: 'workbench', html: '<div>v2</div>' } }],
    ]))

    const resolved = new Function(
      'computed', 'toolsByID',
      `${compiledUiTools}
      return uiTools.value`,
    )(computed, toolsByID) as Array<{ id: string; ui: { id: string; placement: string; seq: number } }>

    expect(resolved.map(t => ({ callID: t.id, id: t.ui.id, placement: t.ui.placement, seq: t.ui.seq }))).toEqual([
      { callID: 'c2', id: 'other', placement: 'workbench', seq: 4 },
      { callID: 'c3', id: 'dash', placement: 'workbench', seq: 5 },
    ])
  })

  it('shows a hover detail card for inline and workbench dynamic widgets in chat mode', () => {
    expect(viewTemplate).toContain('<AIHoverDetailCard')
    expect(viewTemplate).toContain('test-id="generative-ui-hover-card"')
    expect(viewTemplate).toContain('data-testid="generative-ui-inline"')
    expect(viewTemplate).toContain('data-testid="generative-ui-inline-info"')
    expect(viewTemplate).not.toMatch(/<section[^>]*data-testid="generative-ui-inline"[^>]*@mouseenter=/)

    const rect = { top: 200, bottom: 260, left: 100, right: 320 }
    const card = setupView({ mode: 'inline', canOpenInWorkbench: true })
    expect(card.hoverSubtitle.value).toBe('Dynamic widget · Workbench')
    expect(card.hoverDescription.value).toBe('Interactive HTML mockup of the revamped Railgrid Add-ons catalog.')
    expect(card.hoverActionLabel.value).toBe('Open in Workbench')

    card.openHoverNow({ currentTarget: { getBoundingClientRect: () => rect } })
    expect(card.hoverOpen.value).toBe(true)
    expect(card.hoverAnchorRect.value).toEqual(rect)

    card.triggerHoverAction()
    expect(card.hoverOpen.value).toBe(false)
    expect(card.emit).toHaveBeenCalledWith('open-in-workbench', card.props.ui)

    const fallbackExpanded = setupView({
      mode: 'inline',
      canOpenInWorkbench: false,
      ui: {
        id: 'addons-revamp',
        itemID: 'item-1b',
        seq: 1,
        title: 'Addons Revamp Mockup',
        placement: 'workbench',
        html: '<div/>',
      },
    })
    expect(fallbackExpanded.hoverSubtitle.value).toBe('Dynamic widget · Workbench')
    expect(fallbackExpanded.hoverActionLabel.value).toBe('Expand inline')
    fallbackExpanded.openWorkbenchCard()
    expect(fallbackExpanded.fallbackInlineExpanded.value).toBe(true)
    expect(fallbackExpanded.hoverSubtitle.value).toBe('Dynamic widget · Inline')
    expect(fallbackExpanded.hoverDescription.value).toContain('Interactive dynamic widget rendered inline')
    expect(fallbackExpanded.hoverActionLabel.value).toBe('')

    const inlineOnly = setupView({
      mode: 'inline',
      canOpenInWorkbench: false,
      ui: {
        id: 'chart',
        itemID: 'item-2',
        seq: 1,
        title: 'Revenue Chart',
        placement: 'inline',
        html: '<div/>',
      },
    })
    expect(inlineOnly.hoverSubtitle.value).toBe('Dynamic widget · Inline')
    expect(inlineOnly.hoverDescription.value).toContain('Interactive dynamic widget rendered inline')
    expect(inlineOnly.hoverActionLabel.value).toBe('')

    const wb = setupView({ mode: 'workbench', canOpenInWorkbench: true })
    wb.openHoverNow({ currentTarget: { getBoundingClientRect: () => rect } })
    expect(wb.hoverOpen.value).toBe(false)
  })

  it('places inline widget actions in an in-flow header above the iframe instead of overlaying it', () => {
    const inlineSectionTag = viewTemplate.match(/<section\b[^>]*data-testid="generative-ui-inline"[^>]*>/)?.[0] ?? ''
    expect(inlineSectionTag).toMatch(/:class="[^"]*is-hover-open[^"]*hoverOpen[^"]*copied[^"]*"/)

    const barStart = viewTemplate.indexOf('<header class="agents-genui-inline__bar">')
    const titleSpan = viewTemplate.match(/<span\b[^>]*class="agents-genui-inline__title"[^>]*>[\s\S]*?<\/span>/)?.[0] ?? ''
    const titleStart = viewTemplate.indexOf('class="agents-genui-inline__title"')
    const actionsStart = viewTemplate.indexOf('class="agents-genui-inline__actions"')
    const barEnd = viewTemplate.indexOf('</header>', barStart)
    const frameStart = viewTemplate.indexOf('class="agents-genui-inline__frame"')
    expect(barStart).toBeGreaterThan(-1)
    expect(titleSpan).toContain('v-if="ui.title?.trim()"')
    expect(titleSpan).toContain(':title="ui.title.trim()"')
    expect(titleStart).toBeGreaterThan(barStart)
    expect(titleStart).toBeLessThan(barEnd)
    expect(actionsStart).toBeGreaterThan(barStart)
    expect(actionsStart).toBeLessThan(barEnd)
    expect(frameStart).toBeGreaterThan(barEnd)

    const inlineRule = styleSource.match(/railgrid-addon-agents \.agents-genui-inline\s*\{([^}]*)\}/)?.[1] ?? ''
    expect(inlineRule).toContain('flex-direction: column')

    const actionsRules = Array.from(
      styleSource.matchAll(/railgrid-addon-agents \.agents-genui-inline__actions\s*\{([^}]*)\}/g),
      match => match[1],
    )
    expect(actionsRules.length).toBeGreaterThan(0)
    for (const rule of actionsRules) {
      expect(rule).not.toMatch(/position:\s*(?:absolute|fixed)/)
    }
    expect(actionsRules[0]).toContain('pointer-events: none')

    const revealRule = styleSource.match(
      /railgrid-addon-agents \.agents-genui-inline\.is-hover-open \.agents-genui-inline__actions\s*\{([^}]*)\}/,
    )?.[1] ?? ''
    expect(revealRule).toContain('opacity: 1')
    expect(revealRule).toContain('pointer-events: auto')
  })
})
