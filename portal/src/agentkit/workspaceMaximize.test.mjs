import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'

const here = path.resolve(new URL('.', import.meta.url).pathname)

test('AIWorkspace supports animated desktop maximize/restore state while preserving split width', async () => {
  const sfc = await readFile(path.join(here, 'AIWorkspace.vue'), 'utf8')
  const css = await readFile(path.join(here, 'agent-ui.css'), 'utf8')

  assert.match(sfc, /'k-ai-workspace--maximized':\s*effectiveMaximized/)
  assert.match(sfc, /:inert="conversationHidden \|\| effectiveMaximized"/)
  assert.match(
    css,
    /\.k-ai-workspace--open\.k-ai-workspace--maximized:not\(\.k-ai-workspace--mobile\)\s*\{\s*grid-template-columns:\s*minmax\(0,\s*0%\)\s+0px\s+minmax\(0,\s*1fr\);/,
  )
  assert.match(
    css,
    /@media \(prefers-reduced-motion:\s*reduce\)\s*\{[\s\S]*\.k-ai-workspace__conversation,[\s\S]*\.k-ai-workspace__workbench,[\s\S]*\.k-ai-workspace__resize,[\s\S]*transition:\s*none;/,
  )

  const script = sfc.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const withoutImports = script
    .replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
    .replace(/defineProps<[\s\S]*?>\s*\(/, 'defineProps(')
    .replace(/const props = withDefaults\([\s\S]*?\)\s*\n/, '')
    .replace(/const emit = defineEmits<[\s\S]*?>\(\)\s*\n/, '')
    .replace(/defineExpose\([^\n]*\)\s*\n?/, '')

  const compiled = ts.transpileModule(withoutImports, {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText

  const props = reactive({
    open: true,
    ariaLabel: 'AI workspace',
    conversationLabel: 'Conversation',
    workbenchLabel: 'Workbench',
    defaultSplit: 55,
    minSplit: 35,
    maxSplit: 70,
    minConversationWidth: 480,
    minWorkbenchWidth: 360,
    mobileBreakpoint: 767,
    maximized: false,
  })
  const emitted = []
  const emit = (event, ...args) => {
    emitted.push([event, ...args])
    if (event === 'update:maximized') props.maximized = args[0]
    if (event === 'update:open') props.open = args[0]
  }

  const state = new Function(
    'ArrowLeft', 'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'watch',
    'AIPaneDivider', 'ensureAgentUIStyles', 'props', 'emit', 'window', 'document', 'Element',
    `${compiled}
    return { split, mobileViewport, effectiveMaximized, toggleMaximized, handleKeydown, startResize, closeWorkbench }`,
  )(
    {}, computed, nextTick, () => {}, () => {}, ref, watch,
    {}, () => {}, props, emit, { innerWidth: 1440, matchMedia: () => ({ matches: false }) },
    { activeElement: null, removeEventListener() {} }, class FakeElement {},
  )

  assert.equal(state.split.value, 55)
  assert.equal(state.effectiveMaximized.value, false)

  state.toggleMaximized()
  assert.equal(props.maximized, true)
  assert.equal(state.effectiveMaximized.value, true)
  // Split width remains intact while maximized.
  assert.equal(state.split.value, 55)

  // Escape restores split view first before closing the workbench.
  let prevented = false
  let stopped = false
  state.handleKeydown({
    key: 'Escape',
    defaultPrevented: false,
    isComposing: false,
    keyCode: 27,
    target: { closest: () => null },
    preventDefault() { prevented = true },
    stopPropagation() { stopped = true },
  })
  assert.equal(prevented, true)
  assert.equal(stopped, true)
  assert.equal(props.maximized, false)
  assert.equal(props.open, true)
  assert.equal(state.split.value, 55)

  // Closing the workbench while maximized automatically clears maximized.
  state.toggleMaximized()
  assert.equal(props.maximized, true)
  props.open = false
  await nextTick()
  assert.equal(props.maximized, false)
})
