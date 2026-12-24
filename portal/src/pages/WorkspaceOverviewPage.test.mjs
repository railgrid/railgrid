import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { compileStyle, parse } from '@vue/compiler-sfc'
import ts from 'typescript'
import { computed, nextTick, reactive, ref, watch } from 'vue'

function splitSFC(url) {
  const source = readFileSync(new URL(url, import.meta.url), 'utf8')
  const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const templateStart = source.indexOf('<template>')
  const templateEnd = source.lastIndexOf('</template>')
  const template = templateStart >= 0 && templateEnd > templateStart ? source.slice(templateStart, templateEnd + 11) : ''
  const withoutImports = script.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
  const compiled = ts.transpileModule(withoutImports, {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText
  return { source, script, template, compiled }
}

function deferred() {
  let resolve
  let reject
  const promise = new Promise((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

async function flushMicrotasks() {
  await Promise.resolve()
  await nextTick()
  await Promise.resolve()
}

function restoreGlobal(key, existed, originalValue) {
  if (existed) globalThis[key] = originalValue
  else delete globalThis[key]
}

const overviewSFC = splitSFC('./WorkspaceOverviewPage.vue')
const usageTileSFC = splitSFC('../components/DashboardUsageTile.vue')

function mountUsageTile(options = {}) {
  const {
    orgUUID = 'org-1',
    userId = 'u-1',
    fetchOrgBilling = async () => ({ installed: false }),
  } = options

  const tenant = reactive({
    orgUUID,
    fetchOrgBilling,
  })
  const auth = reactive({
    user: { userId },
  })
  const emitted = []
  const unmountCallbacks = []
  let sessionRevision = 1

  const fn = new Function(
    'computed',
    'nextTick',
    'onBeforeUnmount',
    'ref',
    'watch',
    'defineEmits',
    'authSessionRevision',
    'useAuthStore',
    'useTenantStore',
    'useScopedNavigation',
    'canUpgradeDefaultPlan',
    'scopedBillingSettingsLocation',
    'ArrowUpRight',
    'RefreshCw',
    'MeteringUsageList',
    'ResourceTimestamp',
    `${usageTileSFC.compiled}
    return { billing, loading, failed, meteringInstalled, load };`,
  )

  const state = fn(
    computed,
    nextTick,
    (cb) => unmountCallbacks.push(cb),
    ref,
    watch,
    () => (event, ...args) => emitted.push([event, ...args]),
    () => sessionRevision,
    () => auth,
    () => tenant,
    () => ({ scopePath: (p) => p }),
    () => false,
    () => '/settings/billing',
    {},
    {},
    {},
    {},
  )

  return {
    tenant,
    auth,
    emitted,
    bumpSession: () => { sessionRevision++ },
    unmount: () => {
      for (const cb of unmountCallbacks) cb()
    },
    ...state,
  }
}

function mountOverviewPage(options = {}) {
  const {
    orgUUID = 'org-1',
    activeOrg = { displayName: 'Acme Corp' },
    activeWorkspace = { uuid: 'ws-1', displayName: 'Engineering', type: 'Workspace', clusterName: 'c-1' },
  } = options

  const tenant = reactive({
    orgUUID,
    activeOrg,
    activeWorkspace,
  })
  const unmountCallbacks = []

  const fn = new Function(
    'computed',
    'nextTick',
    'onBeforeUnmount',
    'ref',
    'watch',
    'useScopedNavigation',
    'useTenantStore',
    'ArrowDown',
    'Building2',
    'Settings',
    'AddonContract',
    'AppLayout',
    'DashboardAgentComposer',
    'DashboardUsageTile',
    'WorkspaceControlHeader',
    `${overviewSFC.compiled}
    return {
      workspace,
      isAddon,
      surfaceRef,
      usageAnchorRef,
      cueButtonRef,
      meteringEnabled,
      usageVisible,
      showUsageCue,
      onMeteringChange,
      onSurfaceScroll,
      scrollToUsage,
    };`,
  )

  const state = fn(
    computed,
    nextTick,
    (cb) => unmountCallbacks.push(cb),
    ref,
    watch,
    () => ({ scopePath: (p) => `/org-1/ws-1${p}` }),
    () => tenant,
    {},
    {},
    {},
    {},
    {},
    {},
    {},
    {},
  )

  return {
    tenant,
    unmount: () => {
      for (const cb of unmountCallbacks) cb()
    },
    ...state,
  }
}

test('DashboardUsageTile emits installed-change for metered, unmetered, org/user switch, stale responses, failures, and unmount', async () => {
  const queue = []
  const mounted = mountUsageTile({
    fetchOrgBilling: (org) => {
      const d = deferred()
      queue.push({ org, ...d })
      return d.promise
    },
  })

  // Immediate emit before async load resolves is false.
  assert.deepEqual(mounted.emitted, [['installed-change', false]])
  assert.equal(queue.length, 1)
  queue[0].resolve({ installed: true, plan: 'starter' })
  await flushMicrotasks()
  assert.deepEqual(mounted.emitted, [
    ['installed-change', false],
    ['installed-change', true],
  ])

  // Manual refresh failure preserves last known billing state (installed stays true).
  const refreshPromise = mounted.load()
  queue[1].reject(new Error('network error'))
  await refreshPromise
  assert.equal(mounted.failed.value, true)
  assert.equal(mounted.meteringInstalled.value, true)
  assert.deepEqual(mounted.emitted, [
    ['installed-change', false],
    ['installed-change', true],
  ])

  // Switching org resets immediately to false; a stale response from org-2 cannot flip org-3 to true.
  mounted.tenant.orgUUID = 'org-2'
  await nextTick()
  assert.equal(mounted.meteringInstalled.value, false)
  assert.deepEqual(mounted.emitted.at(-1), ['installed-change', false])
  const org2Req = queue[2]
  assert.equal(org2Req.org, 'org-2')

  mounted.tenant.orgUUID = 'org-3'
  await nextTick()
  const org3Req = queue[3]
  assert.equal(org3Req.org, 'org-3')

  // Stale org-2 response resolves with installed: true after org-3 became active -> ignored.
  org2Req.resolve({ installed: true, plan: 'starter' })
  await flushMicrotasks()
  assert.equal(mounted.meteringInstalled.value, false)

  // Initial failure on org-3 keeps installed-change false.
  org3Req.reject(new Error('hub unavailable'))
  await flushMicrotasks()
  assert.equal(mounted.failed.value, true)
  assert.equal(mounted.meteringInstalled.value, false)

  // Switching userId on a metered org resets to false immediately and reloads.
  mounted.tenant.orgUUID = 'org-4'
  await nextTick()
  queue[4].resolve({ installed: true, plan: 'pro' })
  await flushMicrotasks()
  assert.equal(mounted.meteringInstalled.value, true)
  assert.deepEqual(mounted.emitted.at(-1), ['installed-change', true])

  mounted.auth.user.userId = 'u-2'
  await nextTick()
  assert.equal(mounted.meteringInstalled.value, false)
  assert.deepEqual(mounted.emitted.at(-1), ['installed-change', false])
  queue[5].resolve({ installed: true, plan: 'pro' })
  await flushMicrotasks()
  assert.equal(mounted.meteringInstalled.value, true)

  // Unmount emits false.
  mounted.unmount()
  assert.deepEqual(mounted.emitted.at(-1), ['installed-change', false])
})

test('WorkspaceOverviewPage gates scroll cue on meteringEnabled, aligns IO/scroll thresholds, manages focus, and cleans up safely', async () => {
  const observedTargets = []
  const observerOptions = []
  let observerCallback = null
  let disconnectedCount = 0

  const hadIO = Object.prototype.hasOwnProperty.call(globalThis, 'IntersectionObserver')
  const originalIO = globalThis.IntersectionObserver
  const hadWindow = Object.prototype.hasOwnProperty.call(globalThis, 'window')
  const originalWindow = globalThis.window
  const hadDocument = Object.prototype.hasOwnProperty.call(globalThis, 'document')
  const originalDocument = globalThis.document

  class FakeIntersectionObserver {
    constructor(cb, opts) {
      observerCallback = cb
      observerOptions.push(opts)
    }
    observe(target) {
      observedTargets.push(target)
    }
    disconnect() {
      disconnectedCount++
    }
  }

  let reducedMotion = false
  let blurred = 0
  const focusedCalls = []
  const cueBtn = { blur: () => { blurred++ } }
  const headingEl = { focus: (opts) => focusedCalls.push(opts) }

  globalThis.IntersectionObserver = FakeIntersectionObserver
  globalThis.window = {
    matchMedia: (query) => ({ matches: query === '(prefers-reduced-motion: reduce)' ? reducedMotion : false }),
  }
  globalThis.document = { activeElement: null }

  try {
    const mounted = mountOverviewPage()
    assert.equal(mounted.meteringEnabled.value, false)
    assert.equal(mounted.showUsageCue.value, false)

    const scrollCalls = []
    let rectReads = 0
    let anchorTop = 924
    const surfaceEl = {
      scrollTop: 0,
      getBoundingClientRect: () => {
        rectReads++
        return { top: 0, bottom: 900, height: 900 }
      },
      scrollTo: (opts) => scrollCalls.push({ kind: 'scrollTo', opts }),
    }
    const anchorEl = {
      offsetTop: 924,
      getBoundingClientRect: () => {
        rectReads++
        return { top: anchorTop, bottom: anchorTop + 400, height: 400 }
      },
      scrollIntoView: (opts) => scrollCalls.push({ kind: 'scrollIntoView', opts }),
      querySelector: (selector) => (selector === 'h2[tabindex="-1"]' ? headingEl : null),
    }
    mounted.surfaceRef.value = surfaceEl
    mounted.usageAnchorRef.value = anchorEl
    mounted.cueButtonRef.value = cueBtn

    // Metering disabled keeps cue hidden and does not attach observer.
    mounted.onMeteringChange(false)
    await flushMicrotasks()
    assert.equal(mounted.showUsageCue.value, false)
    assert.equal(observedTargets.length, 0)

    // Metering enabled shows cue and attaches observer with -24px bottom rootMargin matching scroll check.
    mounted.onMeteringChange(true)
    await flushMicrotasks()
    assert.equal(mounted.meteringEnabled.value, true)
    assert.equal(mounted.showUsageCue.value, true)
    assert.equal(observedTargets.length, 1)
    assert.equal(observedTargets[0], mounted.usageAnchorRef.value)
    assert.deepEqual(observerOptions[0], {
      root: mounted.surfaceRef.value,
      rootMargin: '0px 0px -24px 0px',
      threshold: 0,
    })

    // Clicking scroll cue uses smooth scroll by default, auto under reduced motion, and moves focus without scroll jump.
    mounted.scrollToUsage()
    reducedMotion = true
    mounted.scrollToUsage()
    assert.deepEqual(scrollCalls, [
      { kind: 'scrollIntoView', opts: { behavior: 'smooth', block: 'start' } },
      { kind: 'scrollIntoView', opts: { behavior: 'auto', block: 'start' } },
    ])
    assert.deepEqual(focusedCalls, [
      { preventScroll: true },
      { preventScroll: true },
    ])

    // Fallback to surface.scrollTo when scrollIntoView is unavailable.
    mounted.usageAnchorRef.value = {
      offsetTop: 924,
      getBoundingClientRect: () => ({ top: anchorTop, bottom: anchorTop + 400, height: 400 }),
      querySelector: () => null,
    }
    reducedMotion = false
    mounted.scrollToUsage()
    assert.deepEqual(scrollCalls.at(-1), { kind: 'scrollTo', opts: { top: 924, behavior: 'smooth' } })
    mounted.usageAnchorRef.value = anchorEl
    await flushMicrotasks()

    // Blurs focused cue button when cue hides so aria-hidden/inert never traps activeElement.
    globalThis.document.activeElement = mounted.cueButtonRef.value
    observerCallback([{ isIntersecting: true }])
    await nextTick()
    assert.equal(mounted.usageVisible.value, true)
    assert.equal(mounted.showUsageCue.value, false)
    assert.equal(blurred, 1)

    observerCallback([{ isIntersecting: false }])
    assert.equal(mounted.usageVisible.value, false)
    assert.equal(mounted.showUsageCue.value, true)

    // While IntersectionObserver is active, passive scroll events skip redundant bounding-rect reads.
    const rectReadsBeforeScroll = rectReads
    anchorTop = 860
    mounted.onSurfaceScroll()
    assert.equal(rectReads, rectReadsBeforeScroll)
    assert.equal(mounted.usageVisible.value, false)
    assert.equal(mounted.showUsageCue.value, true)
    anchorTop = 924

    // Switching workspaces within the same org keeps meteringEnabled true.
    mounted.tenant.activeWorkspace = { uuid: 'ws-2', displayName: 'Infra', type: 'Workspace', clusterName: 'c-2' }
    await nextTick()
    assert.equal(mounted.meteringEnabled.value, true)
    assert.equal(mounted.showUsageCue.value, true)

    // Switching to an Add-on workspace resets meteringEnabled and disconnects observer.
    const beforeAddonDisconnects = disconnectedCount
    mounted.tenant.activeWorkspace = { uuid: 'ws-addon', displayName: 'Edges Addon', type: 'Addon', clusterName: 'c-3' }
    await nextTick()
    assert.equal(mounted.meteringEnabled.value, false)
    assert.equal(mounted.showUsageCue.value, false)
    assert.ok(disconnectedCount > beforeAddonDisconnects)

    mounted.unmount()

    // Unmounting before async nextTick resolves must not attach a leaked observer.
    const countBeforeUnmountRace = observedTargets.length
    const racing = mountOverviewPage()
    racing.surfaceRef.value = surfaceEl
    racing.usageAnchorRef.value = anchorEl
    racing.onMeteringChange(true)
    racing.unmount()
    await flushMicrotasks()
    assert.equal(observedTargets.length, countBeforeUnmountRace)
  } finally {
    restoreGlobal('IntersectionObserver', hadIO, originalIO)
    restoreGlobal('window', hadWindow, originalWindow)
    restoreGlobal('document', hadDocument, originalDocument)
  }
})

test('WorkspaceOverviewPage falls back to scroll rect and scrollTop thresholds when IntersectionObserver is unavailable', async () => {
  const hadIO = Object.prototype.hasOwnProperty.call(globalThis, 'IntersectionObserver')
  const originalIO = globalThis.IntersectionObserver
  delete globalThis.IntersectionObserver

  try {
    const mounted = mountOverviewPage()
    let surfaceHeight = 900
    let anchorHeight = 400
    let anchorTop = 924
    const surfaceEl = {
      scrollTop: 0,
      getBoundingClientRect: () => ({ top: 0, bottom: surfaceHeight, height: surfaceHeight }),
    }
    const anchorEl = {
      getBoundingClientRect: () => ({ top: anchorTop, bottom: anchorTop + anchorHeight, height: anchorHeight }),
    }
    mounted.surfaceRef.value = surfaceEl
    mounted.usageAnchorRef.value = anchorEl
    mounted.onMeteringChange(true)
    await flushMicrotasks()

    assert.equal(mounted.usageVisible.value, false)
    assert.equal(mounted.showUsageCue.value, true)

    // Uses the same -24px inset (including notched safe-area case where top is 10px inside border box).
    anchorTop = 890
    mounted.onSurfaceScroll()
    assert.equal(mounted.usageVisible.value, false)
    assert.equal(mounted.showUsageCue.value, true)

    anchorTop = 860
    mounted.onSurfaceScroll()
    assert.equal(mounted.usageVisible.value, true)
    assert.equal(mounted.showUsageCue.value, false)

    anchorTop = 924
    mounted.onSurfaceScroll()
    assert.equal(mounted.usageVisible.value, false)
    assert.equal(mounted.showUsageCue.value, true)

    // Falls back to scrollTop > 48 when layout rects report zero height.
    surfaceHeight = 0
    anchorHeight = 0
    surfaceEl.scrollTop = 64
    mounted.onSurfaceScroll()
    assert.equal(mounted.usageVisible.value, true)
    assert.equal(mounted.showUsageCue.value, false)

    surfaceEl.scrollTop = 12
    mounted.onSurfaceScroll()
    assert.equal(mounted.usageVisible.value, false)
    assert.equal(mounted.showUsageCue.value, true)

    mounted.unmount()
  } finally {
    restoreGlobal('IntersectionObserver', hadIO, originalIO)
  }
})

test('WorkspaceOverviewPage template and scoped styles meet accessibility, motion, touch, tab-hidden, and layout invariants', () => {
  assert.match(overviewSFC.template, /data-testid="home-scroll-usage-cue"/)
  assert.match(overviewSFC.template, /v-if="meteringEnabled"/)
  assert.match(overviewSFC.template, /aria-label="Scroll down to view plan usage"/)
  assert.match(overviewSFC.template, /aria-controls="workspace-home-usage"/)
  assert.match(overviewSFC.template, /:tabindex="showUsageCue \? 0 : -1"/)
  assert.match(overviewSFC.template, /:aria-hidden="!showUsageCue \|\| undefined"/)
  assert.match(overviewSFC.template, /:inert="!showUsageCue"/)
  assert.match(overviewSFC.template, /<DashboardUsageTile @installed-change="onMeteringChange" \/>/)
  // Usage wrapper applies vertical margin only when metering is enabled so unmetered workspaces have zero phantom overflow.
  assert.match(overviewSFC.template, /:class="meteringEnabled \? 'mx-auto my-6 w-full max-w-\[51\.25rem\] px-4' : ''"/)

  const { descriptor } = parse(overviewSFC.source)
  const styleBlock = descriptor.styles[0]
  assert.ok(styleBlock, 'Expected <style scoped> block')
  assert.equal(Boolean(styleBlock.scoped), true)
  const compiled = compileStyle({
    source: styleBlock.content,
    filename: 'WorkspaceOverviewPage.vue',
    id: 'data-v-test',
    scoped: true,
  })
  assert.deepEqual(compiled.errors, [])
  assert.match(compiled.code, /html\.is-tab-hidden \.workspace-home-usage-cue__icon\b/)
  assert.doesNotMatch(compiled.code, /html\.is-tab-hidden\s*\{/)
  assert.match(overviewSFC.source, /\.workspace-home-usage-cue--hidden \.workspace-home-usage-cue__icon\s*\{\s*animation-play-state:\s*paused;\s*\}/)
  assert.match(overviewSFC.source, /@media \(pointer: coarse\)[\s\S]*\.workspace-home-usage-cue__btn[\s\S]*min-height:\s*44px;/)
  assert.match(overviewSFC.source, /@media \(max-width: 767px\)[\s\S]*\.workspace-home-usage[\s\S]*scroll-margin-top:\s*calc\(52px \+ env\(safe-area-inset-top, 0px\) \+ 0\.75rem\);/)
  assert.match(overviewSFC.source, /@media \(prefers-reduced-motion: reduce\)[\s\S]*\.workspace-home-usage-cue__icon[\s\S]*animation:\s*none !important;/)
})
