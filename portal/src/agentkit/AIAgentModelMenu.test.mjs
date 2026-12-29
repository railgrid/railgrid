import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'
import { computed, nextTick, reactive, ref, watch } from 'vue'

function loadTS(url) {
  const source = readFileSync(new URL(url, import.meta.url), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2020, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, name => {
    throw new Error(`unexpected import ${name}`)
  })
  return mod.exports
}

const providerUsage = loadTS('./providerUsage.ts')
const modelReasoning = loadTS('./modelReasoning.ts')

const menuSource = readFileSync(new URL('./AIAgentModelMenu.vue', import.meta.url), 'utf8')
const script = menuSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const withoutImports = script
  .replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
  .replace(/^export interface[\s\S]*?\n\}/gm, '')
  .replace(/const props = withDefaults\(defineProps<[\s\S]*?>\(\), \{[\s\S]*?\}\)/, '')
  .replace(/const emit = defineEmits<[\s\S]*?>\(\)/, '')

const compiled = ts.transpileModule(withoutImports, {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

const SAMPLE_USAGE = [
  {
    provider: 'railgrid-cloud',
    label: 'Railgrid Cloud',
    usage: {
      supported: true,
      source: 'switchboard',
      windows: [{ name: 'allowance', unit: 'tokens', renewal: 'fixed', periodSeconds: 604800, limit: 1000, remaining: 400 }],
    },
  },
]

const SAMPLE_AGENTS = [
  { name: 'agent-a', displayName: 'Agent A', ready: true },
  { name: 'agent-b', displayName: 'Agent B', ready: true },
]

const SAMPLE_MODELS = [
  {
    id: 'm1',
    name: 'Model One',
    model: 'model-1',
    effort: 'medium',
    effortOptions: [{ value: 'low', label: 'Low' }, { value: 'high', label: 'High' }],
    ready: true,
  },
  {
    id: 'm2',
    name: 'Model Two',
    model: 'model-2',
    effort: '',
    effortOptions: [{ value: 'high', label: 'High' }],
    ready: true,
  },
]

function mountMenu(overrides = {}, env = {}) {
  const props = reactive({
    agents: SAMPLE_AGENTS,
    selectedAgent: 'agent-a',
    agentLabel: 'Agent A',
    canSwitchAgent: true,
    models: SAMPLE_MODELS,
    selectedModelID: 'm1',
    harnessLabel: '',
    configureLabel: 'Configure agent',
    disabled: false,
    selectionDisabled: false,
    selectionDisabledReason: '',
    modelsDisabled: false,
    saving: false,
    saveError: '',
    providerUsage: SAMPLE_USAGE,
    activeProvider: 'railgrid-cloud',
    usageRefreshing: false,
    ...overrides,
  })

  const emitted = []
  const emit = (event, ...args) => {
    emitted.push(args.length ? [event, args[0]] : [event])
  }

  const open = ref(false)
  const panelStyle = ref({ bottom: '40px', right: '12px' })
  let panelRect = env.panelRect ?? { left: 400, right: 680, top: 200, bottom: 500, width: 280, height: 300 }
  const triggerRef = ref({ contains: () => false })
  const panelRef = ref({ getBoundingClientRect: () => panelRect, contains: () => false })
  const submenuRef = ref(null)
  const usageFlyoutRef = ref(null)
  const clock = ref(Date.parse('2026-12-22T15:00:00Z'))

  const prevWindow = globalThis.window
  const prevDocument = globalThis.document
  globalThis.window = {
    innerWidth: env.innerWidth ?? 1280,
    innerHeight: env.innerHeight ?? 800,
    matchMedia: () => ({ matches: (env.innerWidth ?? 1280) >= 768, addEventListener() {}, removeEventListener() {} }),
  }
  globalThis.document = {
    getElementById: () => null,
    addEventListener() {},
    removeEventListener() {},
  }

  const close = () => { open.value = false }
  const toggle = () => { open.value = !open.value }

  const state = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'useId', 'watch',
    'ensureAgentUIStyles', 'useReactiveTimestampNow', 'useAnchoredPopover',
    'presentProviderUsageGroups', 'summarizeUsageIndicator', 'worstUsageTone',
    'reasoningEffortLabel', 'acquireShellMainInert', 'isEscapeDismissEvent', 'restoreFocusTarget', 'props', 'emit',
    `${compiled}
    return {
      open, canOpen, agentsLocked, modelsLocked, flyoutModel, inlineEffortModel,
      usageFlyoutOpen, usageFlyoutVisible, inlineUsageOpen, submenuVisible,
      hoveredModelID, usageHovered, desktopViewport,
      hoverModelRow, hoverUsageRow, openUsageView, scheduleSubmenuClose, clearHoverFlyouts,
      chooseAgent, chooseModel, openInlineEffort, chooseModelEffort,
      updateUsageFlyoutPosition, handleKeydown, close, toggle,
    }`,
  )(
    computed, nextTick, () => {}, () => {}, ref, () => 'test', watch,
    () => {}, () => clock, () => ({ open, triggerRef, panelRef, panelStyle, close, toggle }),
    providerUsage.presentProviderUsageGroups, providerUsage.summarizeUsageIndicator, providerUsage.worstUsageTone,
    modelReasoning.reasoningEffortLabel,
    () => () => {},
    e => e.key === 'Escape' && !e.defaultPrevented && !e.isComposing && e.keyCode !== 229,
    () => {},
    props, emit,
  )

  state.desktopViewport.value = (env.innerWidth ?? 1280) >= 768

  const setPanelRect = next => { panelRect = next }
  const cleanup = () => {
    state.clearHoverFlyouts()
    globalThis.window = prevWindow
    globalThis.document = prevDocument
  }

  return { props, emitted, state, setPanelRect, cleanup }
}

async function flush() {
  await Promise.resolve()
  await nextTick()
  await Promise.resolve()
  await nextTick()
}

test('AIAgentModelMenu read-only mid-turn mode keeps usage/configure accessible and blocks selection mutations', async () => {
  // Compact mode with usage only: remains openable mid-turn.
  const withUsage = mountMenu({ selectionDisabled: true, configureLabel: '', providerUsage: SAMPLE_USAGE })
  try {
    assert.equal(withUsage.state.agentsLocked.value, true)
    assert.equal(withUsage.state.modelsLocked.value, true)
    assert.equal(withUsage.state.canOpen.value, true)
    withUsage.state.open.value = true
    await flush()

    withUsage.state.chooseAgent(SAMPLE_AGENTS[1])
    withUsage.state.chooseModel(SAMPLE_MODELS[1])
    withUsage.state.openInlineEffort(SAMPLE_MODELS[0])
    withUsage.state.chooseModelEffort('m1', 'high')
    assert.deepEqual(withUsage.emitted, [])

    withUsage.state.hoverModelRow(SAMPLE_MODELS[0])
    assert.equal(withUsage.state.hoveredModelID.value, '')
    assert.equal(withUsage.state.flyoutModel.value, undefined)
    assert.equal(withUsage.state.inlineEffortModel.value, undefined)
  } finally {
    withUsage.cleanup()
  }

  // Configure only (no usage): remains openable mid-turn.
  const withConfigure = mountMenu({ selectionDisabled: true, providerUsage: [], configureLabel: 'Configure agent' })
  try {
    assert.equal(withConfigure.state.canOpen.value, true)
  } finally {
    withConfigure.cleanup()
  }

  // Neither usage nor configure: locked shut mid-turn.
  const bare = mountMenu({ selectionDisabled: true, providerUsage: [], configureLabel: '' })
  try {
    assert.equal(bare.state.canOpen.value, false)
  } finally {
    bare.cleanup()
  }
})

test('AIAgentModelMenu clears effort flyout/inline state when locking mid-turn and respects unready-agent and hard-disabled modes', async () => {
  const m = mountMenu({ selectionDisabled: false, modelsDisabled: false })
  try {
    m.state.open.value = true
    await flush()

    m.state.hoverModelRow(SAMPLE_MODELS[0])
    assert.equal(m.state.flyoutModel.value?.id, 'm1')
    m.state.openInlineEffort(SAMPLE_MODELS[0])
    assert.equal(m.state.inlineEffortModel.value?.id, 'm1')

    // Turn starts while menu is open: effort state clears, menu stays open for usage/configure.
    m.props.selectionDisabled = true
    await flush()
    assert.equal(m.state.open.value, true)
    assert.equal(m.state.inlineEffortModel.value, undefined)
    assert.equal(m.state.hoveredModelID.value, '')
    assert.equal(m.state.submenuVisible.value, false)

    // Turn ends: selection unlocks again without needing reopen.
    m.props.selectionDisabled = false
    await flush()
    m.state.chooseModel(SAMPLE_MODELS[1])
    assert.deepEqual(m.emitted, [['select-model', 'm2']])
    assert.equal(m.state.open.value, false)

    // Unready agent: agents stay selectable while models stay locked.
    m.emitted.length = 0
    m.props.modelsDisabled = true
    m.state.open.value = true
    await flush()
    assert.equal(m.state.agentsLocked.value, false)
    assert.equal(m.state.modelsLocked.value, true)
    m.state.chooseModel(SAMPLE_MODELS[1])
    assert.deepEqual(m.emitted, [])
    m.state.chooseAgent(SAMPLE_AGENTS[1])
    assert.deepEqual(m.emitted, [['select-agent', 'agent-b']])

    // Hard disabled closes an open menu immediately.
    m.props.disabled = true
    await flush()
    assert.equal(m.state.canOpen.value, false)
    assert.equal(m.state.open.value, false)
  } finally {
    m.cleanup()
  }
})

test('AIAgentModelMenu emits inspect-usage only when usage UI is actually visible and cancels close timer on openUsageView', async () => {
  // Narrow desktop viewport where the 312px flyout cannot fit on either side.
  const narrow = mountMenu({}, { innerWidth: 780, panelRect: { left: 250, right: 530, top: 200, bottom: 500, width: 280, height: 300 } })
  try {
    narrow.state.open.value = true
    await flush()
    narrow.state.hoverUsageRow()
    await flush()
    assert.equal(narrow.state.usageFlyoutOpen.value, true)
    assert.equal(narrow.state.usageFlyoutVisible.value, false)
    assert.deepEqual(narrow.emitted, [])

    // Escape closes the menu immediately when the hover flyout is not visible.
    const escEvent = () => ({ key: 'Escape', preventDefault() {}, stopPropagation() {} })
    narrow.state.handleKeydown(escEvent())
    await flush()
    assert.equal(narrow.state.open.value, false)

    // Reopen and click View Usage: falls back to inline usage and emits inspect-usage.
    narrow.state.open.value = true
    await flush()
    narrow.state.openUsageView()
    await flush()
    assert.equal(narrow.state.inlineUsageOpen.value, true)
    assert.deepEqual(narrow.emitted, [['inspect-usage']])
  } finally {
    narrow.cleanup()
  }

  // Wide desktop viewport: flyout fits, inspect-usage fires when flyout becomes visible, and openUsageView cancels close timer.
  const wide = mountMenu({}, { innerWidth: 1280, panelRect: { left: 400, right: 680, top: 200, bottom: 500, width: 280, height: 300 } })
  try {
    wide.state.open.value = true
    await flush()
    wide.state.scheduleSubmenuClose()
    wide.state.openUsageView()
    await flush()
    assert.equal(wide.state.usageFlyoutVisible.value, true)
    assert.deepEqual(wide.emitted, [['inspect-usage']])

    await new Promise(resolve => setTimeout(resolve, 210))
    await flush()
    assert.equal(wide.state.usageHovered.value, true)
    assert.equal(wide.state.usageFlyoutVisible.value, true)

    // First Escape closes only the visible usage flyout; second closes the menu.
    const escEvent = () => ({ key: 'Escape', preventDefault() {}, stopPropagation() {} })
    wide.state.handleKeydown(escEvent())
    await flush()
    assert.equal(wide.state.usageHovered.value, false)
    assert.equal(wide.state.usageFlyoutVisible.value, false)
    assert.equal(wide.state.open.value, true)
    wide.state.handleKeydown(escEvent())
    await flush()
    assert.equal(wide.state.open.value, false)
  } finally {
    wide.cleanup()
  }
})
