import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import * as vue from 'vue'

const here = path.resolve(new URL('.', import.meta.url).pathname)
const source = await readFile(path.join(here, 'AIActivityFeed.vue'), 'utf8')
const activityCss = await readFile(path.join(here, 'activity.css'), 'utf8')
const activityTsSource = await readFile(path.join(here, 'activity.ts'), 'utf8')
const scriptRaw = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
assert.ok(scriptRaw, 'AIActivityFeed.vue should contain a <script setup lang="ts"> block')
const scriptBody = scriptRaw.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
const { outputText: compiledScript } = ts.transpileModule(scriptBody, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})

const activityMod = { exports: {} }
const { outputText: compiledActivity } = ts.transpileModule(activityTsSource, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})
new Function('module', 'exports', compiledActivity)(activityMod, activityMod.exports)
const { ACTIVITY_COLLAPSED_ROW_LIMIT, activitySliceToggleLabel } = activityMod.exports

function makeRow(id, opts = {}) {
  return {
    id,
    title: opts.title ?? `Step ${id}`,
    status: opts.status ?? (opts.busy ? 'running' : 'succeeded'),
    busy: Boolean(opts.busy),
    error: Boolean(opts.error),
    canceled: Boolean(opts.canceled),
    needsReview: Boolean(opts.needsReview),
    attention: Boolean(opts.attention),
    ...(opts.exitCode !== undefined ? { exitCode: opts.exitCode } : {}),
    ...(opts.expanded !== undefined ? { expanded: opts.expanded } : {}),
    expandable: opts.expandable ?? true,
  }
}

function makeRows(prefix, count, overrides = {}) {
  return Array.from({ length: count }, (_, idx) => {
    const num = idx + 1
    const id = `${prefix}-${num}`
    return makeRow(id, overrides[num] ?? {})
  })
}

function mountFeed(initialGroups, initialExpandedRowKeys = undefined) {
  const props = vue.reactive({
    panelId: 'test-feed',
    groups: initialGroups,
    summary: '',
    count: undefined,
    label: 'step',
    expanded: true,
    busy: false,
    attention: false,
    error: false,
    collapsedGroupKeys: undefined,
    expandedRowKeys: initialExpandedRowKeys,
  })
  const emitted = []
  const stub = {}
  const scope = vue.effectScope()
  const state = scope.run(() => new Function(
    'computed', 'ref', 'watch',
    'ChevronDown', 'Circle',
    'ensureAgentUIStyles', 'ACTIVITY_COLLAPSED_ROW_LIMIT', 'activitySliceToggleLabel',
    'AIActionRow', 'AIActivityDisclosure',
    'withDefaults', 'defineProps', 'defineEmits',
    `${compiledScript}
    return {
      expandedSliceGroups,
      isGroupExpanded,
      isRowExpanded,
      toggleRow,
      isGroupSliceable,
      isGroupShowingAll,
      visibleGroupRows,
      hiddenGroupRows,
      toggleGroupShowAll,
      groupSliceToggleLabel,
    }`,
  )(
    vue.computed, vue.ref, vue.watch,
    stub, stub,
    () => {}, ACTIVITY_COLLAPSED_ROW_LIMIT, activitySliceToggleLabel,
    stub, stub,
    d => d,
    () => props,
    () => (event, ...args) => emitted.push({ event, args }),
  ))
  return { ...state, props, emitted, scope }
}

test('head-slices long groups to 8 rows and honors group.scrollable === false opt-out', () => {
  const sliceGroup = { key: 'steps', label: '', rows: makeRows('step', 12) }
  const exactEight = { key: 'eight', label: 'Eight', rows: makeRows('eight', 8) }
  const optOut = { key: 'unbounded', label: 'All rows', scrollable: false, rows: makeRows('opt', 12) }

  const ctx = mountFeed([sliceGroup, exactEight, optOut])
  try {
    assert.equal(ctx.isGroupSliceable(sliceGroup), true)
    assert.deepEqual(ctx.visibleGroupRows(sliceGroup).map(r => r.id), makeRows('step', 8).map(r => r.id))
    assert.equal(ctx.groupSliceToggleLabel(sliceGroup), 'Show 4 more')

    assert.equal(ctx.isGroupSliceable(exactEight), false)
    assert.equal(ctx.visibleGroupRows(exactEight).length, 8)

    assert.equal(ctx.isGroupSliceable(optOut), false)
    assert.equal(ctx.isGroupShowingAll(optOut), true)
    assert.equal(ctx.visibleGroupRows(optOut).length, 12)
  } finally {
    ctx.scope.stop()
  }
})

test('expanding a visible row (< 8) never un-slices its group', async () => {
  const group = { key: 'steps', label: '', rows: makeRows('step', 12) }

  const uncontrolled = mountFeed([group])
  try {
    uncontrolled.toggleRow(group.rows[1])
    await vue.nextTick()
    assert.equal(uncontrolled.isRowExpanded(group.rows[1]), true)
    assert.equal(uncontrolled.isGroupShowingAll(group), false)
    assert.equal(uncontrolled.visibleGroupRows(group).length, 8)
  } finally {
    uncontrolled.scope.stop()
  }

  const controlled = mountFeed([group], [])
  try {
    controlled.props.expandedRowKeys = ['step-2']
    await vue.nextTick()
    assert.equal(controlled.isRowExpanded(group.rows[1]), true)
    assert.equal(controlled.isGroupShowingAll(group), false)
    assert.equal(controlled.visibleGroupRows(group).length, 8)
  } finally {
    controlled.scope.stop()
  }
})

test('toggleGroupShowAll expands and collapses per group independently with hidden-row status hints', () => {
  const groupA = {
    key: 'a',
    label: 'Group A',
    rows: makeRows('a', 12, { 10: { busy: true }, 11: { error: true, exitCode: 1 } }),
  }
  const groupB = {
    key: 'b',
    label: 'Group B',
    rows: makeRows('b', 10, { 9: { needsReview: true } }),
  }

  const ctx = mountFeed([groupA, groupB])
  try {
    assert.equal(ctx.groupSliceToggleLabel(groupA), 'Show 4 more · 1 running · 1 failed')
    assert.equal(ctx.groupSliceToggleLabel(groupB), 'Show 2 more · 1 to review')

    ctx.toggleGroupShowAll(groupA)
    assert.equal(ctx.visibleGroupRows(groupA).length, 12)
    assert.equal(ctx.groupSliceToggleLabel(groupA), 'Show fewer')
    assert.equal(ctx.visibleGroupRows(groupB).length, 8)
    assert.equal(ctx.groupSliceToggleLabel(groupB), 'Show 2 more · 1 to review')

    ctx.toggleGroupShowAll(groupA)
    assert.equal(ctx.visibleGroupRows(groupA).length, 8)
    assert.equal(ctx.groupSliceToggleLabel(groupA), 'Show 4 more · 1 running · 1 failed')
  } finally {
    ctx.scope.stop()
  }
})

test('programmatically expanded hidden row auto-reveals only its group, respects Show fewer, and re-reveals on new hidden key', async () => {
  const groupA = { key: 'a', label: 'Group A', rows: makeRows('a', 12) }
  const groupB = { key: 'b', label: 'Group B', rows: makeRows('b', 12, { 11: { error: true }, 12: { error: true } }) }

  const ctx = mountFeed([groupA, groupB], ['b-11'])
  try {
    // Only groupB auto-reveals on mount
    assert.equal(ctx.isGroupShowingAll(groupA), false)
    assert.equal(ctx.visibleGroupRows(groupA).length, 8)
    assert.equal(ctx.isGroupShowingAll(groupB), true)
    assert.equal(ctx.visibleGroupRows(groupB).length, 12)

    // Explicit Show fewer stays collapsed without mutating parent expandedRowKeys
    ctx.toggleGroupShowAll(groupB)
    await vue.nextTick()
    assert.equal(ctx.isGroupShowingAll(groupB), false)
    assert.equal(ctx.visibleGroupRows(groupB).length, 8)
    assert.deepEqual(ctx.props.expandedRowKeys, ['b-11'])

    // Expanding a visible row in groupB does not re-open the slice
    ctx.props.expandedRowKeys = ['b-11', 'b-2']
    await vue.nextTick()
    assert.equal(ctx.isGroupShowingAll(groupB), false)
    assert.equal(ctx.visibleGroupRows(groupB).length, 8)

    // Adding a newly expanded hidden row in groupB re-reveals groupB
    ctx.props.expandedRowKeys = ['b-11', 'b-2', 'b-12']
    await vue.nextTick()
    assert.equal(ctx.isGroupShowingAll(groupB), true)
    assert.equal(ctx.visibleGroupRows(groupB).length, 12)
    assert.equal(ctx.isGroupShowingAll(groupA), false)
  } finally {
    ctx.scope.stop()
  }

  // Uncontrolled row.expanded on a hidden row also auto-reveals
  const uncontrolled = mountFeed([{ key: 'steps', label: '', rows: makeRows('s', 11, { 10: { expanded: true } }) }])
  try {
    assert.equal(uncontrolled.visibleGroupRows(uncontrolled.props.groups[0]).length, 11)
  } finally {
    uncontrolled.scope.stop()
  }
})

test('panelId changes and non-sliceable/removed groups reset and prune expandedSliceGroups', async () => {
  const groupA = { key: 'a', label: 'Group A', rows: makeRows('a', 12) }
  const groupB = { key: 'b', label: 'Group B', rows: makeRows('b', 12) }

  const ctx = mountFeed([groupA, groupB], [])
  try {
    ctx.toggleGroupShowAll(groupA)
    assert.equal(ctx.expandedSliceGroups.value.has('a'), true)

    // Shrinking group A to <= 8 rows prunes 'a' so regrowing starts sliced
    ctx.props.groups = [{ key: 'a', label: 'Group A', rows: makeRows('a', 8) }, groupB]
    await vue.nextTick()
    assert.equal(ctx.expandedSliceGroups.value.has('a'), false)
    ctx.props.groups = [groupA, groupB]
    await vue.nextTick()
    assert.equal(ctx.isGroupShowingAll(groupA), false)
    assert.equal(ctx.visibleGroupRows(groupA).length, 8)

    // Setting scrollable: false prunes 'a' so re-enabling slicing starts sliced
    ctx.toggleGroupShowAll(groupA)
    assert.equal(ctx.expandedSliceGroups.value.has('a'), true)
    ctx.props.groups = [{ ...groupA, scrollable: false }, groupB]
    await vue.nextTick()
    assert.equal(ctx.expandedSliceGroups.value.has('a'), false)
    ctx.props.groups = [groupA, groupB]
    await vue.nextTick()
    assert.equal(ctx.isGroupShowingAll(groupA), false)

    // Removing a group prunes its key so re-adding starts sliced
    ctx.toggleGroupShowAll(groupA)
    assert.equal(ctx.expandedSliceGroups.value.has('a'), true)
    ctx.props.groups = [groupB]
    await vue.nextTick()
    assert.equal(ctx.expandedSliceGroups.value.has('a'), false)
    ctx.props.groups = [groupA, groupB]
    await vue.nextTick()
    assert.equal(ctx.isGroupShowingAll(groupA), false)

    // Changing panelId resets expandedSliceGroups for a plain >8 group
    ctx.toggleGroupShowAll(groupA)
    assert.equal(ctx.expandedSliceGroups.value.has('a'), true)
    ctx.props.panelId = 'test-feed-2'
    await vue.nextTick()
    assert.equal(ctx.expandedSliceGroups.value.size, 0)
    assert.equal(ctx.isGroupShowingAll(groupA), false)

    // Dismissing a hidden expanded row then changing panelId in the same tick
    // to a panel where that hidden row is expanded auto-reveals cleanly
    ctx.props.expandedRowKeys = ['b-11']
    await vue.nextTick()
    assert.equal(ctx.isGroupShowingAll(groupB), true)

    ctx.toggleGroupShowAll(groupB)
    await vue.nextTick()
    assert.equal(ctx.isGroupShowingAll(groupB), false)

    ctx.props.panelId = 'test-feed-3'
    await vue.nextTick()
    assert.equal(ctx.isGroupShowingAll(groupB), true)
    assert.equal(ctx.visibleGroupRows(groupB).length, 12)
  } finally {
    ctx.scope.stop()
  }
})

test('AIActivityFeed template and activity.css remove scrollable clamp and style slice toggle cleanly', () => {
  assert.match(source, /v-for="row in visibleGroupRows\(group\)"/)
  assert.match(source, /class="k-ai-activity-feed__more"/)
  assert.match(source, /'k-ai-activity-feed__more--ungrouped': !group\.label/)
  assert.match(source, /data-disclosure-scroll="none"/)
  assert.match(source, /:aria-controls="groupPanelID\(group\)"/)
  assert.doesNotMatch(source, /isGroupScrollable/)
  assert.doesNotMatch(source, /k-ai-activity-feed__group-rows--scrollable/)
  assert.doesNotMatch(activityCss, /\.k-ai-activity-feed__group-rows--scrollable\b/)
  assert.match(activityCss, /\.k-ai-activity-feed__more\s*\{/)
  assert.match(activityCss, /\.k-ai-activity-feed__more--ungrouped\s*\{/)
  assert.match(activityCss, /\.k-ai-activity-feed__more:focus-visible\s*\{/)
  assert.match(activityCss, /@media\s*\(pointer:\s*coarse\),\s*\(any-pointer:\s*coarse\)\s*\{[\s\S]*?\.k-ai-activity-feed__more/)
})
