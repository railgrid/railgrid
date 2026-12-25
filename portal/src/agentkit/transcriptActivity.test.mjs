import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import * as vue from 'vue'

const here = path.resolve(new URL('.', import.meta.url).pathname)
const source = await readFile(path.join(here, 'AITranscriptActivity.vue'), 'utf8')
const scriptRaw = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
assert.ok(scriptRaw, 'AITranscriptActivity.vue should contain a <script setup lang="ts"> block')
const scriptBody = scriptRaw.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
const { outputText: compiledScript } = ts.transpileModule(scriptBody, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})

function makeRow(id, opts = {}) {
  return {
    id,
    title: opts.title ?? `Tool ${id}`,
    status: opts.busy ? 'running' : 'succeeded',
    busy: Boolean(opts.busy),
    expandable: opts.expandable ?? true,
    iconKey: opts.iconKey ?? 'run',
  }
}

function mountActivity(initialRows, initialExpandedRowKeys = undefined, initialFlat = undefined) {
  const props = vue.reactive({
    panelId: 'test-activity',
    rows: initialRows,
    expandedRowKeys: initialExpandedRowKeys,
    ...(initialFlat !== undefined ? { flat: initialFlat } : {}),
  })
  const emitted = []
  const iconStub = {}
  const scope = vue.effectScope()
  const state = scope.run(() => new Function(
    'computed', 'nextTick', 'ref', 'watch',
    'ArrowRightLeft', 'BookOpen', 'ChevronRight', 'Folder', 'GitCommitHorizontal', 'Globe', 'Image', 'Loader2', 'Pencil', 'Plug', 'Search', 'Sparkles', 'TerminalSquare', 'Trash2', 'TriangleAlert',
    'activityCategory', 'activitySummaryTitle', 'useDisclosureScroll', 'ensureAgentUIStyles', 'AIActionRow',
    'withDefaults', 'defineProps', 'defineEmits',
    `${compiledScript}
    return { manualOpen, animateDisclosure, expandedRows, single, busy, open, isExpanded, toggleRow, toggleGroup }`,
  )(
    vue.computed, vue.nextTick, vue.ref, vue.watch,
    iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub,
    () => 'other', () => 'Tools', () => () => {}, () => {}, {},
    d => d,
    () => props,
    () => (event, ...args) => emitted.push({ event, args }),
  ))
  return { ...state, props, emitted, scope }
}

test('grouped busy rows start collapsed and stay collapsed as calls start and complete', () => {
  const ctx = mountActivity([makeRow('1'), makeRow('2', { busy: true })])
  try {
    assert.equal(ctx.single.value, false)
    assert.equal(ctx.busy.value, true)
    assert.equal(ctx.open.value, false)

    ctx.props.rows = [makeRow('1'), makeRow('2')]
    assert.equal(ctx.busy.value, false)
    assert.equal(ctx.open.value, false)

    ctx.props.rows = [makeRow('1'), makeRow('2'), makeRow('3', { busy: true })]
    assert.equal(ctx.busy.value, true)
    assert.equal(ctx.open.value, false)

    ctx.props.rows = [makeRow('1'), makeRow('2'), makeRow('3')]
    assert.equal(ctx.busy.value, false)
    assert.equal(ctx.open.value, false)

    ctx.props.rows = [makeRow('1'), makeRow('2'), makeRow('3'), makeRow('4', { busy: true })]
    assert.equal(ctx.busy.value, true)
    assert.equal(ctx.open.value, false)

    ctx.props.rows = [makeRow('1'), makeRow('2'), makeRow('3'), makeRow('4')]
    assert.equal(ctx.busy.value, false)
    assert.equal(ctx.open.value, false)
  } finally {
    ctx.scope.stop()
  }
})

test('growing from 1 row to 2 rows with a new busy row keeps group collapsed without leave animation', async () => {
  const ctx = mountActivity([makeRow('1')])
  try {
    assert.equal(ctx.single.value, true)
    assert.equal(ctx.open.value, false)

    ctx.animateDisclosure.value = true
    ctx.props.rows = [makeRow('1'), makeRow('2', { busy: true })]
    await vue.nextTick()
    assert.equal(ctx.single.value, false)
    assert.equal(ctx.busy.value, true)
    assert.equal(ctx.open.value, false)
    assert.equal(ctx.animateDisclosure.value, false)
  } finally {
    ctx.scope.stop()
  }
})

test('manual expand and collapse enable disclosure animation and ignore subsequent busy updates', () => {
  const ctx = mountActivity([makeRow('1'), makeRow('2')])
  try {
    assert.equal(ctx.open.value, false)
    assert.equal(ctx.animateDisclosure.value, false)

    ctx.toggleGroup()
    assert.equal(ctx.animateDisclosure.value, true)
    assert.equal(ctx.manualOpen.value, true)
    assert.equal(ctx.open.value, true)

    ctx.props.rows = [makeRow('1'), makeRow('2'), makeRow('3', { busy: true })]
    assert.equal(ctx.open.value, true)

    ctx.props.rows = [makeRow('1'), makeRow('2'), makeRow('3')]
    assert.equal(ctx.open.value, true)

    ctx.toggleGroup()
    assert.equal(ctx.animateDisclosure.value, true)
    assert.equal(ctx.manualOpen.value, false)
    assert.equal(ctx.open.value, false)

    ctx.props.rows = [makeRow('1'), makeRow('2'), makeRow('3'), makeRow('4', { busy: true })]
    assert.equal(ctx.open.value, false)
  } finally {
    ctx.scope.stop()
  }
})

test('expanding a single row before a second row arrives keeps the group open and latches manualOpen', async () => {
  const row1 = makeRow('1')
  const ctx = mountActivity([row1])
  try {
    assert.equal(ctx.single.value, true)
    ctx.toggleRow(row1)
    assert.equal(ctx.isExpanded(row1), true)
    assert.equal(ctx.open.value, true)
    assert.equal(ctx.manualOpen.value, undefined)

    ctx.animateDisclosure.value = true
    ctx.props.rows = [row1, makeRow('2', { busy: true })]
    await vue.nextTick()
    assert.equal(ctx.single.value, false)
    assert.equal(ctx.manualOpen.value, true)
    assert.equal(ctx.open.value, true)
    assert.equal(ctx.animateDisclosure.value, false)

    ctx.toggleRow(row1)
    assert.equal(ctx.isExpanded(row1), false)
    assert.equal(ctx.open.value, true)

    ctx.toggleGroup()
    assert.equal(ctx.animateDisclosure.value, true)
    assert.equal(ctx.manualOpen.value, false)
    assert.equal(ctx.open.value, false)
  } finally {
    ctx.scope.stop()
  }
})

test('controlled expandedRowKeys handles 1 to 2 row transition without stale-prop latch or internal mutation', async () => {
  const row1 = makeRow('1')
  const ctx = mountActivity([row1], ['1'])
  try {
    assert.equal(ctx.single.value, true)
    assert.equal(ctx.isExpanded(row1), true)
    assert.equal(ctx.expandedRows.value.size, 0)

    ctx.toggleRow(row1)
    assert.deepEqual(ctx.emitted, [{ event: 'toggleRow', args: ['1'] }])
    assert.equal(ctx.expandedRows.value.size, 0)

    ctx.animateDisclosure.value = true
    ctx.props.rows = [row1, makeRow('2', { busy: true })]
    await vue.nextTick()
    assert.equal(ctx.single.value, false)
    assert.equal(ctx.manualOpen.value, true)
    assert.equal(ctx.open.value, true)
    assert.equal(ctx.animateDisclosure.value, false)
  } finally {
    ctx.scope.stop()
  }

  const sameTickCtx = mountActivity([row1], ['1'])
  try {
    sameTickCtx.animateDisclosure.value = true
    sameTickCtx.props.rows = [row1, makeRow('2', { busy: true })]
    sameTickCtx.props.expandedRowKeys = []
    await vue.nextTick()
    assert.equal(sameTickCtx.single.value, false)
    assert.equal(sameTickCtx.manualOpen.value, undefined)
    assert.equal(sameTickCtx.open.value, false)
    assert.equal(sameTickCtx.animateDisclosure.value, false)
  } finally {
    sameTickCtx.scope.stop()
  }
})

test('expandedRowKeys opens a grouped list when manualOpen is unset and toggleGroup can collapse it', () => {
  const ctx = mountActivity([makeRow('1'), makeRow('2')], ['1'])
  try {
    assert.equal(ctx.manualOpen.value, undefined)
    assert.equal(ctx.open.value, true)

    ctx.toggleGroup()
    assert.equal(ctx.animateDisclosure.value, true)
    assert.equal(ctx.manualOpen.value, false)
    assert.equal(ctx.open.value, false)
  } finally {
    ctx.scope.stop()
  }
})

test('flat forces single mode with multiple rows and omitting flat yields strict false', () => {
  const grouped = mountActivity([makeRow('1'), makeRow('2')])
  try {
    assert.strictEqual(grouped.single.value, false)
  } finally {
    grouped.scope.stop()
  }

  const flat = mountActivity([makeRow('1'), makeRow('2')], undefined, true)
  try {
    assert.strictEqual(flat.single.value, true)
  } finally {
    flat.scope.stop()
  }
})

test('template binds :css="animateDisclosure" and open does not depend on busy.value', () => {
  assert.match(source, /<Transition\s+:css="animateDisclosure"\s+name="k-ai-disclosure">/)
  const openLine = source.match(/const open = computed\([^\n]+\)/)?.[0] ?? ''
  assert.ok(openLine, 'open computed definition should exist')
  assert.doesNotMatch(openLine, /\bbusy\.value\b/)
})
