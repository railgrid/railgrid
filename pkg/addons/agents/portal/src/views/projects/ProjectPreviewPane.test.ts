import ts from 'typescript'
import { computed, nextTick, reactive, ref, watch } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { addonPreviewStatus, developmentAddonTarget, isAddonBound, pickServerProcess, shouldPollDevelopmentAddon } from './addonPreview'
import addonCardSource from './ProjectAddonCard.vue?raw'
import previewSource from './ProjectPreviewPane.vue?raw'

const previewScript = previewSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const previewTemplate = previewSource.match(/<template>([\s\S]*?)<\/template>/)?.[1] ?? ''
const compiledPreview = ts.transpileModule(
  previewScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function mountPreviewState(deps: {
  props: Record<string, unknown>
  getProjectView: ReturnType<typeof vi.fn>
  authorizeDevelopmentPreview: ReturnType<typeof vi.fn>
  listDevelopmentTemplates?: ReturnType<typeof vi.fn>
  setProjectTemplate?: ReturnType<typeof vi.fn>
  requestDevelopmentAddon?: ReturnType<typeof vi.fn>
  getDevelopmentProcesses?: ReturnType<typeof vi.fn>
  addonTargetHref?: (ctx: unknown, target: { addon?: string; console?: string }) => string | undefined
  emit?: ReturnType<typeof vi.fn>
}) {
  let unmountCb: (() => void) | undefined
  const emit = deps.emit ?? vi.fn()
  const state = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'ref', 'watch',
    'ExternalLink', 'Layers', 'Loader2', 'Monitor', 'MousePointerClick', 'RefreshCw', 'Smartphone', 'Sparkles', 'Trash2',
    'addonTargetHref', 'followAddonTarget', 'InlineNotification',
    'addAnnotation', 'annotationFromSelection', 'annotationKey', 'annotationLabel', 'captured', 'MAX_ANNOTATION_COMMENT', 'MAX_ANNOTATIONS', 'removeAnnotation', 'setThreadAnnotations', 'threadAnnotations', 'updateComment',
    'PreviewBridgeController',
    'authorizeDevelopmentPreview', 'getDevelopmentProcesses', 'getProjectView', 'listDevelopmentTemplates', 'requestDevelopmentAddon', 'setProjectTemplate',
    'developmentAddonTarget', 'isAddonBound', 'pickServerProcess', 'shouldPollDevelopmentAddon',
    'ProjectAddonCard',
    'defineProps', 'defineEmits',
    `${compiledPreview}
    return { previewURL, readinessMessage, setupBlocker, error, loading, requestError, developmentAddon, isAddonProject, addonBound, addonHref, handleRequestAddon, server, needsTemplate, templates, templatesLoadError, templateActionError, selectedTemplate, applyTemplate, autoDetectTemplate, refresh, annotating, annotationAvailable, bridgeState, annotationDraft, annotationError, projectPendingCount }`,
  )(
    computed, nextTick, (cb: () => void) => { unmountCb = cb }, ref, watch,
    {}, {}, {}, {}, {}, {}, {}, {}, {},
    deps.addonTargetHref ?? ((_ctx: unknown, target: { addon?: string; console?: string }) => (target.addon ? `/ws/addons/${target.addon}` : '/ws')),
    vi.fn(), {},
    vi.fn(s => s), vi.fn(), () => '', () => '', vi.fn(s => s), 2048, 8, vi.fn(s => s), vi.fn(), () => ({ drafts: [] }), vi.fn(s => s),
    class { connect() {} disconnect() {} destroy() {} startAnnotationMode() { return true } stopAnnotationMode() {} setAnnotationPins() {} },
    deps.authorizeDevelopmentPreview,
    deps.getDevelopmentProcesses ?? vi.fn(async () => ({})),
    deps.getProjectView,
    deps.listDevelopmentTemplates ?? vi.fn(async () => []),
    deps.requestDevelopmentAddon ?? vi.fn(),
    deps.setProjectTemplate ?? vi.fn(async (_ctx: unknown, _name: string, input: { template?: string }) => ({ template: input.template ?? 'simple-webapp' })),
    developmentAddonTarget, isAddonBound, pickServerProcess, shouldPollDevelopmentAddon,
    {},
    () => deps.props, () => emit,
  )
  return { state, emit, unmount: () => unmountCb?.() }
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
      template: 'simple-webapp',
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
    expect(previewTemplate).toContain('agents-preview-annotate-btn')
    expect(previewTemplate).toContain('agents-annotation-popover')
    expect(previewTemplate).toContain('agents-annotation-tooltip')
    expect(previewTemplate).toContain('sandbox="allow-downloads allow-forms allow-modals allow-pointer-lock allow-popups allow-scripts allow-same-origin"')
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

  it('shows template selector without Infrastructure error or retries when project has no template', async () => {
    vi.useFakeTimers()
    const props = reactive({
      api: { ctx: {}, cluster: 'c1' },
      projectName: 'task-tracker',
      active: true,
      refreshTick: 0,
    })

    const getProjectView = vi.fn(async () => ({
      name: 'task-tracker',
      displayName: 'Task Tracker',
      template: '',
      createdAt: '',
    }))
    const authorizeDevelopmentPreview = vi.fn<() => Promise<{ ready: boolean; previewURL?: string }>>(async () => {
      throw Object.assign(new Error('project has no development template yet — select one first'), { status: 400 })
    })
    const listDevelopmentTemplates = vi.fn(async () => [
      { name: 'application', displayName: 'Application', description: 'Full-stack', browserPreview: true },
      { name: 'simple-webapp', displayName: 'Simple Web App', description: 'SPA', browserPreview: true },
    ])
    const setProjectTemplate = vi.fn(async (_ctx: unknown, _name: string, input: { template?: string; auto?: boolean }) => ({
      template: input.auto ? 'simple-webapp' : (input.template ?? ''),
      source: input.auto ? 'inferred' : undefined,
    }))
    const emit = vi.fn()

    const { state, unmount } = mountPreviewState({
      props,
      getProjectView,
      authorizeDevelopmentPreview,
      listDevelopmentTemplates,
      setProjectTemplate,
      emit,
    })

    await vi.advanceTimersByTimeAsync(0)
    expect(state.needsTemplate.value).toBe(true)
    expect(state.error.value).toBe('')
    expect(state.selectedTemplate.value).toBe('simple-webapp')
    expect(listDevelopmentTemplates).toHaveBeenCalledTimes(1)

    // No background retry loop while waiting for template selection.
    await vi.advanceTimersByTimeAsync(20_000)
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(1)

    // Applying a template updates view, emits template-changed, and retries preview.
    authorizeDevelopmentPreview.mockResolvedValueOnce({
      ready: true,
      previewURL: 'https://task-tracker-dev.apps.dev.kyrosos.com',
    })
    getProjectView.mockResolvedValueOnce({
      name: 'task-tracker',
      displayName: 'Task Tracker',
      template: 'application',
      createdAt: '',
    })
    state.selectedTemplate.value = 'application'
    await state.applyTemplate()
    expect(setProjectTemplate).toHaveBeenCalledWith(props.api.ctx, 'task-tracker', { template: 'application' })
    expect(emit).toHaveBeenCalledWith('template-changed', 'application')
    expect(state.needsTemplate.value).toBe(false)
    expect(state.previewURL.value).toBe('https://task-tracker-dev.apps.dev.kyrosos.com')

    expect(previewTemplate).toContain('Choose a development template')
    expect(previewTemplate).toContain('Auto-detect from files')
    unmount()
  })

  it('separates template load errors from apply errors and avoids redundant refreshes', async () => {
    vi.useFakeTimers()
    const props = reactive({
      api: { ctx: {}, cluster: 'c1' },
      projectName: 'task-tracker',
      active: true,
      refreshTick: 0,
    })

    const getProjectView = vi.fn(async () => ({
      name: 'task-tracker',
      displayName: 'Task Tracker',
      template: '',
      createdAt: '',
    }))
    const authorizeDevelopmentPreview = vi.fn<() => Promise<{ ready: boolean; previewURL?: string }>>(async () => ({
      ready: true,
      previewURL: 'https://task-tracker-dev.apps.dev.kyrosos.com',
    }))
    const listDevelopmentTemplates = vi.fn(async () => [
      { name: 'simple-webapp', displayName: 'Simple Web App', description: 'SPA', browserPreview: true },
    ])
    const setProjectTemplate = vi.fn<(_ctx: unknown, _name: string, _input: { template?: string; auto?: boolean }) => Promise<{ template: string }>>(async () => {
      throw new Error('policy denied')
    })
    const emit = vi.fn((event: string) => {
      if (event === 'template-changed') props.refreshTick += 1
    })

    const { state, unmount } = mountPreviewState({
      props,
      getProjectView,
      authorizeDevelopmentPreview,
      listDevelopmentTemplates,
      setProjectTemplate,
      emit,
    })

    await vi.advanceTimersByTimeAsync(0)
    expect(state.needsTemplate.value).toBe(true)
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(1)

    // Manual refresh on a known template-less project skips authorizeDevelopmentPreview.
    await state.refresh({ resetBackoff: true })
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(1)

    // Action error is stored in templateActionError without affecting templatesLoadError.
    await state.applyTemplate()
    expect(state.templateActionError.value).toBe('policy denied')
    expect(state.templatesLoadError.value).toBe('')

    // When parent increments refreshTick on template-changed, applyTemplate does not double-refresh.
    setProjectTemplate.mockResolvedValueOnce({ template: 'simple-webapp' })
    getProjectView.mockResolvedValueOnce({
      name: 'task-tracker',
      displayName: 'Task Tracker',
      template: 'simple-webapp',
      createdAt: '',
    })
    const viewCallsBefore = getProjectView.mock.calls.length
    await state.applyTemplate()
    await vi.advanceTimersByTimeAsync(0)
    expect(state.templateActionError.value).toBe('')
    expect(getProjectView.mock.calls.length - viewCallsBefore).toBe(1)
    expect(authorizeDevelopmentPreview).toHaveBeenCalledTimes(2)
    unmount()
  })

  it('does not render a commit SHA chip or emit latestSHA in status updates', async () => {
    vi.useFakeTimers()
    expect(previewTemplate).not.toContain('View commit checkpoints')
    expect(previewTemplate).not.toContain('agents-chip--link')
    expect(previewTemplate).not.toContain('latestSHA')

    const props = reactive({
      api: { ctx: {} },
      projectName: 'pencil-shop',
      active: true,
      refreshTick: 0,
    })
    const getProjectView = vi.fn(async () => ({
      name: 'pencil-shop',
      displayName: 'Pencil Shop',
      template: 'simple-webapp',
      createdAt: '',
      repository: {
        ref: 'repo-pencil-shop',
        commits: [{ commitSHA: 'a4858791234567890abcdef1234567890abcdef' }],
      },
    }))
    const authorizeDevelopmentPreview = vi.fn(async () => ({
      ready: true,
      previewURL: 'https://pencil-shop-dev-99df87e18216.dev.railgrid.app',
    }))
    const emit = vi.fn()

    const { unmount } = mountPreviewState({ props, getProjectView, authorizeDevelopmentPreview, emit })
    await vi.advanceTimersByTimeAsync(0)

    const statusCalls = emit.mock.calls.filter(([event]) => event === 'status')
    expect(statusCalls.length).toBeGreaterThan(0)
    const lastPayload = statusCalls[statusCalls.length - 1][1]
    expect(lastPayload).toEqual({
      previewURL: 'https://pencil-shop-dev-99df87e18216.dev.railgrid.app',
      loading: false,
      ready: true,
    })
    expect('latestSHA' in lastPayload).toBe(false)
    unmount()
  })
})
