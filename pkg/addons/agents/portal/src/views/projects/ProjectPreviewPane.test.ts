import ts from 'typescript'
import { computed, reactive, ref, watch } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { addonPreviewStatus, developmentAddonTarget, isAddonBound, pickServerProcess, shouldPollDevelopmentAddon } from './addonPreview'
import addonCardSource from './ProjectAddonCard.vue?raw'
import previewSource from './ProjectPreviewPane.vue?raw'

const previewScript = previewSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const previewTemplate = previewSource.match(/<template>([\s\S]*?)<\/template>/)?.[1] ?? ''
const compiledPreview = ts.transpileModule(
  previewScript.replace(/^import .*$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function mountPreviewState(deps: {
  props: Record<string, unknown>
  getProjectView: ReturnType<typeof vi.fn>
  authorizeDevelopmentPreview: ReturnType<typeof vi.fn>
  requestDevelopmentAddon?: ReturnType<typeof vi.fn>
  getDevelopmentProcesses?: ReturnType<typeof vi.fn>
  addonTargetHref?: (ctx: unknown, target: { addon?: string; console?: string }) => string | undefined
}) {
  let unmountCb: (() => void) | undefined
  const state = new Function(
    'computed', 'onBeforeUnmount', 'ref', 'watch',
    'ExternalLink', 'Loader2', 'Monitor', 'RefreshCw', 'Smartphone',
    'addonTargetHref', 'followAddonTarget', 'InlineNotification',
    'authorizeDevelopmentPreview', 'getDevelopmentProcesses', 'getProjectView', 'requestDevelopmentAddon',
    'developmentAddonTarget', 'isAddonBound', 'pickServerProcess', 'shouldPollDevelopmentAddon',
    'ProjectAddonCard',
    'defineProps', 'defineEmits',
    `${compiledPreview}
    return { previewURL, readinessMessage, setupBlocker, error, loading, requestError, developmentAddon, isAddonProject, addonBound, addonHref, handleRequestAddon, server }`,
  )(
    computed, (cb: () => void) => { unmountCb = cb }, ref, watch,
    {}, {}, {}, {}, {},
    deps.addonTargetHref ?? ((_ctx: unknown, target: { addon?: string; console?: string }) => (target.addon ? `/ws/addons/${target.addon}` : '/ws')),
    vi.fn(), {},
    deps.authorizeDevelopmentPreview, deps.getDevelopmentProcesses ?? vi.fn(async () => ({})), deps.getProjectView, deps.requestDevelopmentAddon ?? vi.fn(),
    developmentAddonTarget, isAddonBound, pickServerProcess, shouldPollDevelopmentAddon,
    {},
    () => deps.props, () => vi.fn(),
  )
  return { state, unmount: () => unmountCb?.() }
}

describe('ProjectPreviewPane polling and setup diagnostics', () => {
  afterEach(() => {
    vi.useRealTimers()
  })

  it('auto-polls while starting, stops once ready or unmounted, and exposes setup blocker lines', async () => {
    vi.useFakeTimers()
    const props = reactive({
      api: { ctx: {} },
      projectName: 'meow-mail',
      active: true,
      refreshTick: 0,
    })

    const getProjectView = vi.fn(async () => ({
      name: 'meow-mail',
      displayName: 'Meow Mail',
      createdAt: '',
      setup: {
        state: 'waiting',
        line: 'component addon sync returned 503: the add-on runs without a runtime cluster',
        condition: 'DevelopmentSynced',
      },
    }))

    let authAttempt = 0
    const authorizeDevelopmentPreview = vi.fn(async () => {
      authAttempt += 1
      if (authAttempt < 3) {
        return { ready: false, message: 'Preview is getting ready.' }
      }
      return { ready: true, previewURL: 'https://meow-mail-dev.apps.dev.kyrosos.com' }
    })

    const { state, unmount } = mountPreviewState({ props, getProjectView, authorizeDevelopmentPreview })

    await vi.advanceTimersByTimeAsync(0)
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(1)
    expect(state.previewURL.value).toBe('')
    expect(state.setupBlocker.value).toContain('runs without a runtime cluster')

    // First retry fires after 2000ms.
    await vi.advanceTimersByTimeAsync(2_000)
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(2)
    expect(state.previewURL.value).toBe('')

    // Second retry uses exponential backoff (4000ms) and transitions to ready.
    await vi.advanceTimersByTimeAsync(4_000)
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(3)
    expect(state.previewURL.value).toBe('https://meow-mail-dev.apps.dev.kyrosos.com')

    // No further polling once ready.
    await vi.advanceTimersByTimeAsync(20_000)
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(3)

    unmount()
    expect(previewTemplate).toContain('Development sandbox needs attention')
    expect(previewTemplate).toContain('setupBlocker')
  })

  it('skips browser preview authorization and links to the bound add-on for add-on projects', async () => {
    vi.useFakeTimers()
    const props = reactive({
      api: { ctx: { basePath: '/o/w/addons/agents' } },
      projectName: 'renewal-radar',
      active: true,
      refreshTick: 0,
    })

    const getProjectView = vi.fn(async () => ({
      name: 'renewal-radar',
      displayName: 'Renewal Radar',
      template: 'addon-backend',
      createdAt: '',
      developmentAddon: {
        request: 'renewal-radar-dev',
        displayName: 'Renewal Radar (dev)',
        addon: 'addon-123',
        phase: 'Ready',
        binding: 'Bound',
      },
    }))
    const authorizeDevelopmentPreview = vi.fn(async () => ({ ready: false, reason: 'addon_no_browser_preview' }))

    const { state, unmount } = mountPreviewState({ props, getProjectView, authorizeDevelopmentPreview })

    await vi.advanceTimersByTimeAsync(0)
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(1)
    expect(state.isAddonProject.value).toBe(true)
    expect(state.addonBound.value).toBe(true)
    expect(state.addonHref.value).toBe('/ws/addons/addon-123')
    expect(addonPreviewStatus(state.developmentAddon.value).label).toBe('Bound')

    await vi.advanceTimersByTimeAsync(20_000)
    expect(getProjectView).toHaveBeenCalledTimes(1)
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(1)

    unmount()
    expect(previewTemplate).toContain('agents-addon-preview')
    expect(previewTemplate).toContain('<ProjectAddonCard')
    expect(addonCardSource).toContain('Open {{ addon.displayName }}')
  })

  it('polls add-on project view until bound and stops when failed or blocked', async () => {
    vi.useFakeTimers()
    const props = reactive({
      api: { ctx: {} },
      projectName: 'renewal-radar',
      active: true,
      refreshTick: 0,
    })

    let attempt = 0
    const getProjectView = vi.fn(async () => {
      attempt += 1
      if (attempt < 2) {
        return {
          name: 'renewal-radar',
          displayName: 'Renewal Radar',
          template: 'addon-backend',
          createdAt: '',
          developmentAddon: {
            request: 'renewal-radar-dev',
            displayName: 'Renewal Radar (dev)',
            addon: 'addon-123',
            phase: 'Ready',
            binding: 'WaitingForPublication',
          },
        }
      }
      return {
        name: 'renewal-radar',
        displayName: 'Renewal Radar',
        template: 'addon-backend',
        createdAt: '',
        developmentAddon: {
          request: 'renewal-radar-dev',
          displayName: 'Renewal Radar (dev)',
          addon: 'addon-123',
          phase: 'Ready',
          binding: 'Bound',
        },
      }
    })
    const authorizeDevelopmentPreview = vi.fn(async () => ({ ready: false, reason: 'addon_no_browser_preview' }))

    const { state, unmount } = mountPreviewState({ props, getProjectView, authorizeDevelopmentPreview })

    await vi.advanceTimersByTimeAsync(0)
    // Initial load runs in parallel; subsequent add-on polls skip authorizeDevelopmentPreview.
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(1)
    expect(state.addonBound.value).toBe(false)
    expect(addonPreviewStatus(state.developmentAddon.value).label).toBe('Waiting for server')

    await vi.advanceTimersByTimeAsync(2_000)
    expect(getProjectView).toHaveBeenCalledTimes(2)
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(1)
    expect(state.addonBound.value).toBe(true)

    await vi.advanceTimersByTimeAsync(20_000)
    expect(getProjectView).toHaveBeenCalledTimes(2)
    unmount()

    // Failed add-on requests surface Needs attention and do not keep polling.
    const failedView = vi.fn(async () => ({
      name: 'broken-addon',
      displayName: 'Broken Addon',
      template: 'addon',
      createdAt: '',
      developmentAddon: {
        request: 'broken-addon-dev',
        displayName: 'Broken Addon (dev)',
        phase: 'Failed',
        problem: 'the hub refused the development add-on',
      },
    }))
    const failed = mountPreviewState({
      props: reactive({ api: { ctx: {} }, projectName: 'broken-addon', active: true, refreshTick: 0 }),
      getProjectView: failedView,
      authorizeDevelopmentPreview,
    })
    await vi.advanceTimersByTimeAsync(0)
    expect(addonPreviewStatus(failed.state.developmentAddon.value).label).toBe('Needs attention')
    expect(addonPreviewStatus(failed.state.developmentAddon.value).tone).toBe('danger')
    await vi.advanceTimersByTimeAsync(20_000)
    expect(failedView).toHaveBeenCalledTimes(1)
    expect(addonCardSource).toContain('requestLabel')
    failed.unmount()
  })

  it('keeps web-app preview resilient when getProjectView fails transiently', async () => {
    vi.useFakeTimers()
    const props = reactive({
      api: { ctx: {} },
      projectName: 'meow-mail',
      active: true,
      refreshTick: 0,
    })

    const getProjectView = vi.fn(async () => {
      throw new Error('temporary project view timeout')
    })
    const authorizeDevelopmentPreview = vi.fn(async () => ({
      ready: true,
      previewURL: 'https://meow-mail-dev.apps.dev.kyrosos.com',
    }))

    const { state, unmount } = mountPreviewState({ props, getProjectView, authorizeDevelopmentPreview })

    await vi.advanceTimersByTimeAsync(0)
    expect(state.error.value).toBe('')
    expect(state.previewURL.value).toBe('https://meow-mail-dev.apps.dev.kyrosos.com')
    unmount()
  })
})
