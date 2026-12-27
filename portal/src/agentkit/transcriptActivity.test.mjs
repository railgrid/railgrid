import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import * as vue from 'vue'

const here = path.resolve(new URL('.', import.meta.url).pathname)
const source = await readFile(path.join(here, 'AITranscriptActivity.vue'), 'utf8')
const activityCss = await readFile(path.join(here, 'activity.css'), 'utf8')
const activityTsSource = await readFile(path.join(here, 'activity.ts'), 'utf8')
const scriptRaw = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
assert.ok(scriptRaw, 'AITranscriptActivity.vue should contain a <script setup lang="ts"> block')
const scriptBody = scriptRaw.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
const { outputText: compiledScript } = ts.transpileModule(scriptBody, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})

const activityMod = { exports: {} }
const { outputText: compiledActivity } = ts.transpileModule(activityTsSource, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})
new Function('module', 'exports', compiledActivity)(activityMod, activityMod.exports)
const {
  ACTIVITY_COLLAPSED_ROW_LIMIT,
  activityCategory,
  activityHiddenSummary,
  activitySliceToggleLabel,
  activitySummaryTitle,
} = activityMod.exports

function makeRow(id, opts = {}) {
  return {
    id,
    title: opts.title ?? `Tool ${id}`,
    status: opts.status ?? (opts.busy ? 'running' : 'succeeded'),
    busy: Boolean(opts.busy),
    error: Boolean(opts.error),
    canceled: Boolean(opts.canceled),
    needsReview: Boolean(opts.needsReview),
    attention: Boolean(opts.attention),
    ...(opts.exitCode !== undefined ? { exitCode: opts.exitCode } : {}),
    expandable: opts.expandable ?? true,
    iconKey: opts.iconKey ?? 'run',
  }
}

function makeRows(count, overrides = {}) {
  return Array.from({ length: count }, (_, idx) => {
    const id = String(idx + 1)
    return makeRow(id, overrides[id] ?? {})
  })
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
    'computed', 'ref', 'watch',
    'ArrowRightLeft', 'BookOpen', 'ChevronRight', 'Folder', 'GitCommitHorizontal', 'Globe', 'Image', 'Loader2', 'Pencil', 'Plug', 'Search', 'Sparkles', 'TerminalSquare', 'Trash2', 'TriangleAlert',
    'ACTIVITY_COLLAPSED_ROW_LIMIT', 'activityCategory', 'activitySliceToggleLabel', 'activitySummaryTitle', 'useDisclosureScroll', 'ensureAgentUIStyles', 'AIActionRow',
    'withDefaults', 'defineProps', 'defineEmits',
    `${compiledScript}
    return { manualOpen, animateDisclosure, showAll, expandedRows, single, busy, open, isSliceable, visibleRows, hiddenRows, sliceToggleLabel, isExpanded, toggleRow, toggleGroup, toggleShowAll }`,
  )(
    vue.computed, vue.ref, vue.watch,
    iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub, iconStub,
    ACTIVITY_COLLAPSED_ROW_LIMIT, activityCategory, activitySliceToggleLabel, activitySummaryTitle, () => () => {}, () => {}, {},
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

test('head-slices lists longer than 8 rows and keeps exact chronological order', () => {
  const exactEight = mountActivity(makeRows(8), undefined, true)
  try {
    assert.equal(exactEight.isSliceable.value, false)
    assert.equal(exactEight.visibleRows.value.length, 8)
    assert.equal(exactEight.hiddenRows.value.length, 0)
  } finally {
    exactEight.scope.stop()
  }

  const fourteen = mountActivity(makeRows(14), undefined, true)
  try {
    assert.equal(fourteen.isSliceable.value, true)
    assert.equal(fourteen.showAll.value, false)
    assert.deepEqual(fourteen.visibleRows.value.map(r => r.id), ['1', '2', '3', '4', '5', '6', '7', '8'])
    assert.deepEqual(fourteen.hiddenRows.value.map(r => r.id), ['9', '10', '11', '12', '13', '14'])
    assert.equal(fourteen.sliceToggleLabel.value, 'Show 6 more')
  } finally {
    fourteen.scope.stop()
  }
})

test('expanding a visible row (< 8) never un-slices the list in uncontrolled or controlled mode', async () => {
  const rows = makeRows(12)
  const uncontrolled = mountActivity(rows, undefined, true)
  try {
    uncontrolled.toggleRow(rows[1])
    await vue.nextTick()
    assert.equal(uncontrolled.isExpanded(rows[1]), true)
    assert.equal(uncontrolled.showAll.value, false)
    assert.equal(uncontrolled.visibleRows.value.length, 8)
    assert.equal(uncontrolled.sliceToggleLabel.value, 'Show 4 more')
  } finally {
    uncontrolled.scope.stop()
  }

  const controlled = mountActivity(rows, [], true)
  try {
    controlled.props.expandedRowKeys = ['2']
    await vue.nextTick()
    assert.equal(controlled.isExpanded(rows[1]), true)
    assert.equal(controlled.showAll.value, false)
    assert.equal(controlled.visibleRows.value.length, 8)
  } finally {
    controlled.scope.stop()
  }
})

test('toggleShowAll reveals all rows in one click and collapses back to the first 8 rows', () => {
  const ctx = mountActivity(makeRows(12), undefined, true)
  try {
    assert.equal(ctx.visibleRows.value.length, 8)
    assert.equal(ctx.sliceToggleLabel.value, 'Show 4 more')

    ctx.toggleShowAll()
    assert.equal(ctx.showAll.value, true)
    assert.equal(ctx.visibleRows.value.length, 12)
    assert.equal(ctx.sliceToggleLabel.value, 'Show fewer')

    ctx.toggleShowAll()
    assert.equal(ctx.showAll.value, false)
    assert.equal(ctx.visibleRows.value.length, 8)
    assert.equal(ctx.sliceToggleLabel.value, 'Show 4 more')
  } finally {
    ctx.scope.stop()
  }
})

test('hidden-row status hints reflect running, failed/nonzero exit, review, and attention states', () => {
  const plain = makeRows(12)
  assert.equal(activitySliceToggleLabel(plain.slice(8), false), 'Show 4 more')
  assert.equal(activitySliceToggleLabel(plain.slice(8), true), 'Show fewer')

  const running = makeRows(12, { 9: { busy: true } })
  assert.equal(activitySliceToggleLabel(running.slice(8), false), 'Show 4 more · 1 running')

  // Error + nonzero exitCode on the same row counts once; canceled and exitCode 0 are not failed.
  const failed = makeRows(12, {
    9: { error: true, exitCode: 1 },
    10: { exitCode: 2 },
    11: { canceled: true },
    12: { exitCode: 0 },
  })
  assert.deepEqual(activityHiddenSummary(failed.slice(8)), {
    hiddenCount: 4,
    busyCount: 0,
    failedCount: 2,
    reviewCount: 0,
    attention: false,
  })
  assert.equal(activitySliceToggleLabel(failed.slice(8), false), 'Show 4 more · 2 failed')

  const canceledOnly = makeRows(12, { 9: { canceled: true }, 10: { canceled: true } })
  assert.equal(activitySliceToggleLabel(canceledOnly.slice(8), false), 'Show 4 more')

  const review = makeRows(12, { 10: { needsReview: true, attention: true } })
  assert.equal(activitySliceToggleLabel(review.slice(8), false), 'Show 4 more · 1 to review')

  const attentionOnly = makeRows(12, { 10: { attention: true } })
  assert.equal(activitySliceToggleLabel(attentionOnly.slice(8), false), 'Show 4 more · needs attention')

  const attentionWithFailure = makeRows(12, { 9: { error: true }, 10: { attention: true } })
  assert.equal(activitySliceToggleLabel(attentionWithFailure.slice(8), false), 'Show 4 more · 1 failed')

  const combined = mountActivity(makeRows(14, {
    1: { busy: true, error: true }, // visible row: must NOT count in hidden hints
    10: { busy: true },
    11: { error: true },
    12: { exitCode: 1 },
    13: { needsReview: true },
  }), undefined, true)
  try {
    assert.equal(combined.sliceToggleLabel.value, 'Show 6 more · 1 running · 2 failed · 1 to review')
  } finally {
    combined.scope.stop()
  }
})

test('live growth past 8 rows with a running appended row keeps visibleRows head-anchored and surfaces running hint', async () => {
  const ctx = mountActivity(makeRows(8), undefined, true)
  try {
    assert.equal(ctx.isSliceable.value, false)
    assert.deepEqual(ctx.visibleRows.value.map(r => r.id), ['1', '2', '3', '4', '5', '6', '7', '8'])

    ctx.props.rows = makeRows(9, { 9: { busy: true } })
    await vue.nextTick()
    assert.equal(ctx.isSliceable.value, true)
    assert.equal(ctx.showAll.value, false)
    assert.deepEqual(ctx.visibleRows.value.map(r => r.id), ['1', '2', '3', '4', '5', '6', '7', '8'])
    assert.equal(ctx.sliceToggleLabel.value, 'Show 1 more · 1 running')

    ctx.props.rows = makeRows(10, { 10: { busy: true } })
    await vue.nextTick()
    assert.equal(ctx.showAll.value, false)
    assert.deepEqual(ctx.visibleRows.value.map(r => r.id), ['1', '2', '3', '4', '5', '6', '7', '8'])
    assert.equal(ctx.sliceToggleLabel.value, 'Show 2 more · 1 running')
  } finally {
    ctx.scope.stop()
  }
})

test('programmatically expanded hidden row auto-reveals, Show fewer stays collapsed, and a new hidden key re-reveals', async () => {
  // Initial mount with hidden row already expanded
  const initial = mountActivity(makeRows(12), ['10'], true)
  try {
    assert.equal(initial.showAll.value, true)
    assert.equal(initial.visibleRows.value.length, 12)

    // User clicks Show fewer -> stays collapsed without mutating expandedRowKeys
    initial.toggleShowAll()
    await vue.nextTick()
    assert.equal(initial.showAll.value, false)
    assert.equal(initial.visibleRows.value.length, 8)
    assert.deepEqual(initial.props.expandedRowKeys, ['10'])

    // Expanding a visible row does not re-open the slice
    initial.props.expandedRowKeys = ['10', '2']
    await vue.nextTick()
    assert.equal(initial.showAll.value, false)
    assert.equal(initial.visibleRows.value.length, 8)

    // Adding a newly expanded hidden row re-reveals the slice
    initial.props.expandedRowKeys = ['10', '2', '11']
    await vue.nextTick()
    assert.equal(initial.showAll.value, true)
    assert.equal(initial.visibleRows.value.length, 12)
  } finally {
    initial.scope.stop()
  }

  // Clearing then re-expanding the same hidden key re-reveals after Show fewer
  const dynamic = mountActivity(makeRows(12), [], true)
  try {
    assert.equal(dynamic.showAll.value, false)

    dynamic.props.expandedRowKeys = ['10']
    await vue.nextTick()
    assert.equal(dynamic.showAll.value, true)

    dynamic.toggleShowAll()
    await vue.nextTick()
    assert.equal(dynamic.showAll.value, false)

    dynamic.props.expandedRowKeys = []
    await vue.nextTick()
    assert.equal(dynamic.showAll.value, false)

    dynamic.props.expandedRowKeys = ['10']
    await vue.nextTick()
    assert.equal(dynamic.showAll.value, true)
  } finally {
    dynamic.scope.stop()
  }
})

test('panelId changes and shrinking to <= 8 rows reset slice expansion and seen hidden keys', async () => {
  const ctx = mountActivity(makeRows(12), [], true)
  try {
    ctx.toggleShowAll()
    assert.equal(ctx.showAll.value, true)

    // Changing panelId to a plain >8 list resets showAll
    ctx.props.panelId = 'test-activity-2'
    await vue.nextTick()
    assert.equal(ctx.showAll.value, false)
    assert.equal(ctx.visibleRows.value.length, 8)

    // Dismissing a hidden expanded row then switching panelId to a panel with
    // that hidden row already expanded in the same tick auto-reveals cleanly
    ctx.props.expandedRowKeys = ['10']
    await vue.nextTick()
    assert.equal(ctx.showAll.value, true)

    ctx.toggleShowAll()
    await vue.nextTick()
    assert.equal(ctx.showAll.value, false)

    ctx.props.panelId = 'test-activity-3'
    await vue.nextTick()
    assert.equal(ctx.showAll.value, true)
    assert.equal(ctx.visibleRows.value.length, 12)

    // Shrinking to <= 8 rows resets showAll and seen keys so regrowing starts sliced
    ctx.props.expandedRowKeys = []
    ctx.props.rows = makeRows(6)
    await vue.nextTick()
    assert.equal(ctx.isSliceable.value, false)
    assert.equal(ctx.showAll.value, false)

    ctx.props.rows = makeRows(12)
    await vue.nextTick()
    assert.equal(ctx.isSliceable.value, true)
    assert.equal(ctx.showAll.value, false)
    assert.equal(ctx.visibleRows.value.length, 8)
  } finally {
    ctx.scope.stop()
  }
})

test('template and CSS replace bounded scrollbox with rendered slicing and preserve disclosure contracts', () => {
  assert.match(source, /<Transition\s+:css="animateDisclosure"\s+name="k-ai-disclosure">/)
  assert.match(source, /v-if="single \|\| open"/)
  assert.match(source, /v-for="row in visibleRows"/)
  assert.match(source, /class="k-ai-transcript-activity__more"[^>]*data-disclosure-scroll="none"[^>]*:aria-controls="panelId"/)
  assert.doesNotMatch(source, /\bis-bounded\b/)
  assert.doesNotMatch(source, /\bonScroll\b/)
  assert.doesNotMatch(source, /\bscrollTop\b/)
  assert.doesNotMatch(activityCss, /\.k-ai-transcript-activity__list\.is-bounded\b/)
  const openLine = source.match(/const open = computed\([^\n]+\)/)?.[0] ?? ''
  assert.ok(openLine, 'open computed definition should exist')
  assert.doesNotMatch(openLine, /\bbusy\.value\b/)
})
