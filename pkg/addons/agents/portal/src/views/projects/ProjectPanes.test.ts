import ts from 'typescript'
import { computed, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import { useProjectAuthentication, type UseProjectAuthenticationOptions } from './useProjectAuthentication'
import { safeExternalHref } from '../../chat/delegatedWorkbench'
import historySource from './ProjectHistoryPane.vue?raw'
import integrationsSource from './ProjectIntegrationsPane.vue?raw'
import publishingSource from './ProjectPublishingPane.vue?raw'
import settingsSource from './ProjectSettingsPane.vue?raw'

const historyScript = historySource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const compiledHistory = ts.transpileModule(
  historyScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

describe('Project workbench panes redesign', () => {
  it('ProjectHistoryPane loads real commits from getProjectView().repository.commits and orders newest first', async () => {
    const props = reactive({
      api: { ctx: {} },
      projectName: 'simple-todo',
      active: true,
      refreshTick: 0,
    })

    const getProjectView = vi.fn(async () => ({
      name: 'simple-todo',
      displayName: 'Simple Todo',
      createdAt: '',
      sourceRevision: 4,
      repository: {
        ref: 'repo-simple-todo',
        commits: [
          {
            commitSHA: '1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
            branch: 'main',
            message: 'Initial scaffold',
            completedAt: '2026-12-10T20:00:00Z',
          },
          {
            commitSHA: '6c61f8cbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
            branch: 'main',
            message: 'Build todo UI',
            completedAt: '2026-12-10T23:35:00Z',
          },
        ],
      },
    }))
    const restoreProjectCheckpoint = vi.fn(async () => ({}))

    const state = new Function(
      'computed', 'ref', 'watch',
      'ExternalLink', 'GitBranch', 'Loader2', 'RefreshCw', 'RotateCcw',
      'AITimestamp', 'AIWorkbenchPane', 'InlineNotification', 'StatusBadge',
      'confirmDialog', 'toast', 'AgentsWorkbenchSection',
      'getProjectView', 'restoreProjectCheckpoint', 'safeExternalHref',
      'defineProps', 'defineEmits',
      `${compiledHistory}
      return { commits, error, sourceRevision, repoRef, repoBranch }`,
    )(
      computed, ref, watch,
      {}, {}, {}, {}, {},
      {}, {}, {}, {},
      async () => true, () => {}, {},
      getProjectView, restoreProjectCheckpoint, safeExternalHref,
      () => props, () => vi.fn(),
    )

    await new Promise(r => setTimeout(r, 0))
    expect(getProjectView).toHaveBeenCalledTimes(1)
    expect(state.repoRef.value).toBe('repo-simple-todo')
    expect(state.repoBranch.value).toBe('main')
    expect(state.error.value).toBe('')
    expect(state.sourceRevision.value).toBe(4)
    expect(state.commits.value.map((c: { commitSHA?: string }) => c.commitSHA?.slice(0, 7))).toEqual([
      '6c61f8c',
      '1111111',
    ])
    expect(historySource).not.toContain('getProjectCheckpoints')
    expect(historySource).toContain('<AITimestamp')
    expect(historySource).toContain('<AIWorkbenchPane')
    expect(historySource).toContain('<AgentsWorkbenchSection')
    expect(historySource).not.toContain('k-btn--secondary')
  })

  it('ProjectHistoryPane surfaces repository.commitsError instead of empty state', async () => {
    const props = reactive({
      api: { ctx: {} },
      projectName: 'simple-todo',
      active: true,
      refreshTick: 0,
    })

    const getProjectView = vi.fn(async () => ({
      name: 'simple-todo',
      displayName: 'Simple Todo',
      createdAt: '',
      sourceRevision: 4,
      repository: {
        ref: 'repo-simple-todo',
        commitsError: 'Git commit history is temporarily unavailable.',
      },
    }))

    const state = new Function(
      'computed', 'ref', 'watch',
      'ExternalLink', 'GitBranch', 'Loader2', 'RefreshCw', 'RotateCcw',
      'AITimestamp', 'AIWorkbenchPane', 'InlineNotification', 'StatusBadge',
      'confirmDialog', 'toast', 'AgentsWorkbenchSection',
      'getProjectView', 'restoreProjectCheckpoint', 'safeExternalHref',
      'defineProps', 'defineEmits',
      `${compiledHistory}
      return { commits, error, sourceRevision, repoRef, repoBranch }`,
    )(
      computed, ref, watch,
      {}, {}, {}, {}, {},
      {}, {}, {}, {},
      async () => true, () => {}, {},
      getProjectView, vi.fn(async () => ({})), safeExternalHref,
      () => props, () => vi.fn(),
    )

    await new Promise(r => setTimeout(r, 0))
    expect(getProjectView).toHaveBeenCalledTimes(1)
    expect(state.commits.value).toEqual([])
    expect(state.repoBranch.value).toBe('')
    expect(state.error.value).toBe('Git commit history is temporarily unavailable.')
  })

  it('uses canonical AIWorkbenchPane, AgentsWorkbenchSection, and valid button/input classes across Project panes', () => {
    for (const [name, src] of [
      ['ProjectSettingsPane', settingsSource],
      ['ProjectPublishingPane', publishingSource],
      ['ProjectIntegrationsPane', integrationsSource],
      ['ProjectHistoryPane', historySource],
    ] as const) {
      expect(src, `${name} should use AIWorkbenchPane`).toContain('<AIWorkbenchPane')
      expect(src, `${name} should use AgentsWorkbenchSection`).toContain('<AgentsWorkbenchSection')
      expect(src, `${name} must not use invalid k-btn--secondary`).not.toContain('k-btn--secondary')
    }

    expect(settingsSource).toContain('class="k-input"')
    expect(settingsSource).toContain('getProjectView')
    expect(publishingSource).toContain('agents-release-list')
    expect(integrationsSource).toContain('getProjectView')
    expect(publishingSource).not.toContain('promotion?.railgridAuth')
    expect(integrationsSource).not.toContain('sharing?.railgridAuth')
    expect(publishingSource.indexOf('title="Access &amp; custom domains"')).toBeGreaterThan(
      publishingSource.indexOf('</template>\n\n      <AgentsWorkbenchSection\n        title="Access &amp; custom domains"'),
    )
  })

  it('ProjectPublishingPane reads real auth state and toggles via setProjectAuthentication', async () => {
    const publishingScript = publishingSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
    const compiledPublishing = ts.transpileModule(
      publishingScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
      { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
    ).outputText

    const props = reactive({
      api: { ctx: { cluster: 'c1' } },
      projectName: 'chicago-weather-hub',
      active: true,
    })

    const getPromotion = vi.fn(async () => ({
      template: 'application',
      promotable: false,
    }))
    const listReleases = vi.fn(async () => [])
    const getProjectAuthentication = vi.fn(async () => ({
      enabled: false,
      supported: true,
      supportReason: 'supported',
      environments: [{ environment: 'development', instance: 'chicago-weather-hub-dev', runtimeExists: true, configured: true, runtimeReady: true }],
    }))
    const setProjectAuthentication = vi.fn(async (_ctx: unknown, _name: string, enabled: boolean) => ({
      enabled,
      supported: true,
      supportReason: 'supported',
      environments: [{ environment: 'development', instance: 'chicago-weather-hub-dev', runtimeExists: true, configured: false, runtimeReady: false }],
    }))
    const toast = vi.fn()

    const withAuthMocks = (opts: UseProjectAuthenticationOptions) =>
      useProjectAuthentication({
        ...opts,
        getAuth: getProjectAuthentication as never,
        setAuth: setProjectAuthentication as never,
        notify: toast,
      })

    const state = new Function(
      'computed', 'onBeforeUnmount', 'ref', 'watch',
      'Check', 'Copy', 'ExternalLink', 'Loader2', 'RefreshCw', 'Rocket', 'Users',
      'AITimestamp', 'AIWorkbenchPane', 'InlineNotification', 'StatusBadge',
      'toast', 'getPromotion', 'listReleases', 'promoteProject',
      'useProjectAuthentication', 'AgentsWorkbenchSection', 'defineProps', 'defineEmits',
      `${compiledPublishing}
      return { authentication, authBadge, authSubtitle, canToggleAuth, error, missingTemplate, load, toggleAuthentication }`,
    )(
      computed, () => {}, ref, watch,
      {}, {}, {}, {}, {}, {}, {},
      {}, {}, {}, {},
      toast, getPromotion, listReleases, vi.fn(),
      withAuthMocks, {}, () => props, () => vi.fn(),
    )

    await new Promise(r => setTimeout(r, 0))
    expect(getProjectAuthentication).toHaveBeenCalledWith(props.api.ctx, 'chicago-weather-hub')
    expect(state.authBadge.value).toEqual({ label: 'OFF', tone: 'muted' })
    expect(state.canToggleAuth.value).toBe(true)

    await state.toggleAuthentication()
    expect(setProjectAuthentication).toHaveBeenCalledWith(props.api.ctx, 'chicago-weather-hub', true)
    expect(state.authBadge.value).toEqual({ label: 'CONFIGURING', tone: 'warning' })
    expect(toast).toHaveBeenCalledWith('ok', 'Railgrid Auth enabled. Runtime is updating.')

    state.authentication.value = {
      enabled: false,
      supported: false,
      supportReason: 'not_declared',
      supportMessage: 'This template does not declare Railgrid Auth support.',
      environments: [],
    }
    expect(state.authBadge.value).toEqual({ label: 'UNAVAILABLE', tone: 'muted' })
    expect(state.canToggleAuth.value).toBe(false)
    expect(state.authSubtitle.value).toBe('This template does not declare Railgrid Auth support.')

    state.authentication.value = {
      enabled: true,
      supported: false,
      supportReason: 'not_declared',
      environments: [],
    }
    expect(state.canToggleAuth.value).toBe(true)

    // Omitted environments array from the backend does not throw and keeps auth toggleable.
    state.authentication.value = {
      enabled: true,
      supported: true,
      supportReason: 'supported',
    }
    expect(state.authBadge.value).toEqual({ label: 'ENABLED', tone: 'success' })
    expect(state.canToggleAuth.value).toBe(true)

    // Promotion error leaves Railgrid Auth state loaded and toggleable, and does not falsely claim missingTemplate.
    getPromotion.mockRejectedValueOnce(new Error('Infrastructure required'))
    await state.load()
    expect(state.error.value).toBe('Infrastructure required')
    expect(state.missingTemplate.value).toBe(false)

    // Omitted template key (Go omitempty when unbound) is detected as missingTemplate.
    getPromotion.mockResolvedValueOnce({ promotable: false } as never)
    await state.load()
    expect(state.error.value).toBe('')
    expect(state.missingTemplate.value).toBe(true)
    expect(state.authentication.value?.enabled).toBe(false)
    expect(state.canToggleAuth.value).toBe(true)

    // In-flight load() resolving after toggleAuthentication() must not overwrite the toggled state.
    let resolveStaleAuth!: (value: Awaited<ReturnType<typeof getProjectAuthentication>>) => void
    getProjectAuthentication.mockImplementationOnce(
      () => new Promise(resolve => { resolveStaleAuth = resolve }),
    )
    const pendingLoad = state.load()
    await state.toggleAuthentication()
    expect(state.authentication.value?.enabled).toBe(true)
    resolveStaleAuth({
      enabled: false,
      supported: true,
      supportReason: 'supported',
      environments: [],
    })
    await pendingLoad
    expect(state.authentication.value?.enabled).toBe(true)

    // Reload started DURING an in-flight toggle must not discard the toggle POST result
    // or overwrite it afterwards regardless of GET vs POST completion order.
    let resolveSlowToggle!: (value: Awaited<ReturnType<typeof setProjectAuthentication>>) => void
    setProjectAuthentication.mockImplementationOnce(
      () => new Promise(resolve => { resolveSlowToggle = resolve }),
    )
    let resolveMidToggleGet!: (value: Awaited<ReturnType<typeof getProjectAuthentication>>) => void
    getProjectAuthentication.mockImplementationOnce(
      () => new Promise(resolve => { resolveMidToggleGet = resolve }),
    )
    const pendingToggle = state.toggleAuthentication()
    const pendingMidLoad = state.load()
    resolveMidToggleGet({
      enabled: true,
      supported: true,
      supportReason: 'supported',
      environments: [],
    })
    await Promise.resolve()
    resolveSlowToggle({
      enabled: false,
      supported: true,
      supportReason: 'supported',
      environments: [],
    })
    await pendingToggle
    await pendingMidLoad
    expect(state.authentication.value?.enabled).toBe(false)

    let resolveSecondToggle!: (value: Awaited<ReturnType<typeof setProjectAuthentication>>) => void
    setProjectAuthentication.mockImplementationOnce(
      () => new Promise(resolve => { resolveSecondToggle = resolve }),
    )
    let resolveLateMidGet!: (value: Awaited<ReturnType<typeof getProjectAuthentication>>) => void
    getProjectAuthentication.mockImplementationOnce(
      () => new Promise(resolve => { resolveLateMidGet = resolve }),
    )
    const pendingSecondToggle = state.toggleAuthentication()
    const pendingLateMidLoad = state.load()
    resolveSecondToggle({
      enabled: true,
      supported: true,
      supportReason: 'supported',
      environments: [],
    })
    await pendingSecondToggle
    expect(state.authentication.value?.enabled).toBe(true)
    resolveLateMidGet({
      enabled: false,
      supported: true,
      supportReason: 'supported',
      environments: [],
    })
    await pendingLateMidLoad
    expect(state.authentication.value?.enabled).toBe(true)
  })

  it('ProjectIntegrationsPane reads real auth state and sharing.preview.mode', async () => {
    const integrationsScript = integrationsSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
    const compiledIntegrations = ts.transpileModule(
      integrationsScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
      { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
    ).outputText

    const props = reactive({
      store: { toolConnections: { data: [] } },
      api: { ctx: { cluster: 'c1' } },
      projectName: 'chicago-weather-hub',
      active: true,
    })

    const getProjectView = vi.fn(async () => ({
      name: 'chicago-weather-hub',
      displayName: 'Chicago Weather Hub',
      createdAt: '',
      sharing: { preview: { mode: 'public' } },
    }))
    const getProjectAuthentication = vi.fn(async () => ({
      enabled: false,
      supported: true,
      supportReason: 'supported',
      environments: [],
    }))
    const setProjectAuthentication = vi.fn(async () => ({
      enabled: true,
      supported: true,
      supportReason: 'supported',
      environments: [{ environment: 'development', instance: 'chicago-weather-hub-dev', runtimeExists: true, configured: true, runtimeReady: true }],
    }))
    const toast = vi.fn()

    const withAuthMocks = (opts: UseProjectAuthenticationOptions) =>
      useProjectAuthentication({
        ...opts,
        getAuth: getProjectAuthentication as never,
        setAuth: setProjectAuthentication as never,
        notify: toast,
      })

    const state = new Function(
      'computed', 'ref', 'watch',
      'Loader2', 'RefreshCw', 'Users', 'Wrench',
      'AIWorkbenchPane', 'InlineNotification', 'StatusBadge',
      'getProjectView', 'useProjectAuthentication',
      'safeExternalHref', 'useStoreRevision', 'AgentsWorkbenchSection', 'defineProps', 'defineEmits',
      `${compiledIntegrations}
      return { authentication, authBadge, canToggleAuth, visibilityLabel, safePullRequestURL, hasDevOverrides, toggleAuthentication }`,
    )(
      computed, ref, watch,
      {}, {}, {}, {},
      {}, {}, {},
      getProjectView, withAuthMocks,
      safeExternalHref, () => ref(0), {}, () => props, () => vi.fn(),
    )

    await new Promise(r => setTimeout(r, 0))
    expect(getProjectAuthentication).toHaveBeenCalledWith(props.api.ctx, 'chicago-weather-hub')
    expect(state.authBadge.value).toEqual({ label: 'OFF', tone: 'muted' })
    expect(state.visibilityLabel.value).toBe('Public')

    await state.toggleAuthentication()
    expect(setProjectAuthentication).toHaveBeenCalledWith(props.api.ctx, 'chicago-weather-hub', true)
    expect(state.authBadge.value).toEqual({ label: 'ENABLED', tone: 'success' })
  })

  it('ProjectSettingsPane never shows Default scaffold and supports manual and auto template selection', async () => {
    expect(settingsSource).not.toContain('Default scaffold')
    expect(settingsSource).toContain('None selected')
    expect(publishingSource).toContain('Development template required')

    const settingsScript = settingsSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
    const compiledSettings = ts.transpileModule(
      settingsScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
      { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
    ).outputText

    const props = reactive({
      store: { project: () => null, refresh: vi.fn(async () => {}) },
      api: { ctx: { cluster: 'c1' } },
      projectName: 'task-tracker',
    })
    const getProjectObject = vi.fn(async () => ({
      metadata: { name: 'task-tracker', uid: 'u1' },
      spec: { displayName: 'Task Tracker', description: '' },
    }))
    const getProjectView = vi.fn(async () => ({
      name: 'task-tracker',
      displayName: 'Task Tracker',
      createdAt: '',
      template: '',
    }))
    const listDevelopmentTemplates = vi.fn(async () => [
      { name: 'simple-webapp', displayName: 'Simple Web App', description: 'SPA', browserPreview: true },
      { name: 'application', displayName: 'Application', description: 'Full-stack', browserPreview: true },
    ])
    const setProjectTemplate = vi.fn(async (_ctx: unknown, _name: string, input: { template?: string; auto?: boolean }) => ({
      template: input.auto ? 'simple-webapp' : (input.template ?? ''),
      source: input.auto ? 'inferred' : undefined,
    }))
    const emit = vi.fn()
    const toast = vi.fn()
    const confirmDialog = vi.fn(async () => true)

    const state = new Function(
      'computed', 'onBeforeUnmount', 'ref', 'watch',
      'Check', 'Layers', 'Loader2', 'Sparkles', 'Trash2', 'Unlink',
      'AIWorkbenchPane', 'FormSelect', 'InlineNotification', 'StatusBadge',
      'confirmDialog', 'toast',
      'deleteProject', 'getProjectObject', 'getProjectView', 'listDevelopmentTemplates', 'projectStatusTag', 'setProjectTemplate', 'updateProjectDetails', 'updateProjectMonorepoConfig',
      'safeExternalHref', 'AgentsWorkbenchSection', 'defineProps', 'defineEmits',
      `${compiledSettings}
      return { currentTemplate, selectedTemplate, templates, templatesError, repoBranch, repoPath, repoIncludePaths, repoPublishMode, syncConflict, syncConflictMessage, safePullRequestURL, sourceWorkspaceConditionError, loadError, monorepoLoaded, attachedProjectCount, isMonorepoDirty, load, applyTemplate, autoDetectTemplate, saveMonorepo }`,
    )(
      computed, () => {}, ref, watch,
      {}, {}, {}, {}, {}, {},
      {}, {}, {}, {},
      confirmDialog, toast,
      vi.fn(), getProjectObject, getProjectView, listDevelopmentTemplates, () => ({ label: 'DEV', tone: 'warning' }), setProjectTemplate, vi.fn(), vi.fn(async () => ({})),
      safeExternalHref, {}, () => props, () => emit,
    )

    await new Promise(r => setTimeout(r, 0))
    expect(state.currentTemplate.value).toBe('')
    expect(state.selectedTemplate.value).toBe('simple-webapp')
    expect(state.templatesError.value).toBe('')

    state.selectedTemplate.value = 'application'
    await state.applyTemplate()
    expect(setProjectTemplate).toHaveBeenCalledWith(props.api.ctx, 'task-tracker', { template: 'application' })
    expect(emit).toHaveBeenCalledWith('template-changed', 'application')
    expect(toast).toHaveBeenCalledWith('ok', 'Template set to application.')

    // Replacing an existing template via auto-detect asks for confirmation first.
    confirmDialog.mockClear()
    confirmDialog.mockResolvedValueOnce(false)
    await state.autoDetectTemplate()
    expect(confirmDialog).toHaveBeenCalledTimes(1)
    expect(setProjectTemplate).toHaveBeenCalledTimes(1)

    confirmDialog.mockResolvedValueOnce(true)
    await state.autoDetectTemplate()
    expect(setProjectTemplate).toHaveBeenCalledWith(props.api.ctx, 'task-tracker', { auto: true })
    expect(state.currentTemplate.value).toBe('simple-webapp')
    expect(emit).toHaveBeenCalledWith('template-changed', 'simple-webapp')

    // When getProjectView fails, fallbackTemplate keeps currentTemplate accurate and templatesError surfaces failures.
    getProjectObject.mockResolvedValueOnce({
      metadata: { name: 'task-tracker', uid: 'u1' },
      spec: { displayName: 'Task Tracker', description: '', template: { name: 'application' } },
    } as never)
    getProjectView.mockRejectedValueOnce(new Error('view timeout'))
    listDevelopmentTemplates.mockRejectedValueOnce(new Error('catalog down'))
    await state.load()
    expect(state.currentTemplate.value).toBe('application')
    expect(state.templatesError.value).toBe('catalog down')
  })

  it('ProjectSettingsPane surfaces SyncConflict banner and saves monorepo overrides', async () => {
    const settingsScript = settingsSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
    const compiledSettings = ts.transpileModule(
      settingsScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
      { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
    ).outputText

    const props = reactive({
      store: { project: () => null, refresh: vi.fn(async () => {}) },
      api: { ctx: { cluster: 'c1' } },
      projectName: 'web-app',
    })
    const updateProjectMonorepoConfig = vi.fn(async () => ({}))
    const toast = vi.fn()
    const state = new Function(
      'computed', 'onBeforeUnmount', 'ref', 'watch',
      'Check', 'Layers', 'Loader2', 'Sparkles', 'Trash2', 'Unlink',
      'AIWorkbenchPane', 'FormSelect', 'InlineNotification', 'StatusBadge',
      'confirmDialog', 'toast',
      'deleteProject', 'getProjectObject', 'getProjectView', 'listDevelopmentTemplates', 'projectStatusTag', 'setProjectTemplate', 'updateProjectDetails', 'updateProjectMonorepoConfig',
      'safeExternalHref', 'AgentsWorkbenchSection', 'defineProps', 'defineEmits',
      `${compiledSettings}
      return { repoBranch, repoPath, repoIncludePaths, repoPublishMode, syncConflict, syncConflictMessage, attachedProjectCount, isMonorepoDirty, saveMonorepo }`,
    )(
      computed, () => {}, ref, watch,
      {}, {}, {}, {}, {}, {},
      {}, {}, {}, {},
      vi.fn(async () => true), toast,
      vi.fn(),
      vi.fn(async () => ({
        metadata: { name: 'web-app', uid: 'u1' },
        spec: {
          displayName: 'Web App',
          repository: { branch: 'main', path: 'apps/web', includePaths: ['pnpm-workspace.yaml'], publishMode: 'direct' },
        },
      })),
      vi.fn(async () => ({
        name: 'web-app',
        displayName: 'Web App',
        createdAt: '',
        sourceWorkspaceRef: 'sw-mono-main',
        sourceWorkspace: {
          name: 'sw-mono-main',
          branch: 'main',
          syncConflict: true,
          conflictPaths: ['apps/web/src/App.tsx'],
          attachedProjects: ['web-app', 'api-svc'],
        },
        repository: { ref: 'my-mono', branch: 'main', path: 'apps/web', includePaths: ['pnpm-workspace.yaml'], publishMode: 'direct' },
      })),
      vi.fn(async () => []),
      () => ({ label: 'DEV', tone: 'warning' }),
      vi.fn(), vi.fn(), updateProjectMonorepoConfig,
      safeExternalHref, {}, () => props, () => vi.fn(),
    )

    await new Promise(r => setTimeout(r, 0))
    expect(state.syncConflict.value).toBe(true)
    expect(state.syncConflictMessage.value).toContain('apps/web/src/App.tsx')
    expect(state.attachedProjectCount.value).toBe(2)
    expect(state.isMonorepoDirty.value).toBe(false)

    state.repoIncludePaths.value = 'pnpm-workspace.yaml\npackages/ui/**'
    state.repoPublishMode.value = 'pullRequest'
    expect(state.isMonorepoDirty.value).toBe(true)
    await state.saveMonorepo()
    expect(updateProjectMonorepoConfig).toHaveBeenCalledWith(
      props.api.ctx,
      'web-app',
      expect.objectContaining({
        branch: 'main',
        path: 'apps/web',
        includePaths: ['pnpm-workspace.yaml', 'packages/ui/**'],
        publishMode: 'pullRequest',
      }),
      'u1',
    )
    expect(toast).toHaveBeenCalledWith('ok', 'Repository and development settings updated.')
  })

  it('ProjectSettingsPane omits spec.repository fields when saving development overrides on a repo-less project', async () => {
    const settingsScript = settingsSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
    const compiledSettings = ts.transpileModule(
      settingsScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
      { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
    ).outputText

    const props = reactive({
      store: { project: () => null, refresh: vi.fn(async () => {}) },
      api: { ctx: { cluster: 'c1' } },
      projectName: 'repoless-app',
    })
    const updateProjectMonorepoConfig = vi.fn(async () => ({}))
    const state = new Function(
      'computed', 'onBeforeUnmount', 'ref', 'watch',
      'Check', 'Layers', 'Loader2', 'Sparkles', 'Trash2', 'Unlink',
      'AIWorkbenchPane', 'FormSelect', 'InlineNotification', 'StatusBadge',
      'confirmDialog', 'toast',
      'deleteProject', 'getProjectObject', 'getProjectView', 'listDevelopmentTemplates', 'projectStatusTag', 'setProjectTemplate', 'updateProjectDetails', 'updateProjectMonorepoConfig',
      'safeExternalHref', 'AgentsWorkbenchSection', 'defineProps', 'defineEmits',
      `${compiledSettings}
      return { hasRepository, devInstallCommand, devStartCommand, devWatchPaths, isMonorepoDirty, saveMonorepo }`,
    )(
      computed, () => {}, ref, watch,
      {}, {}, {}, {}, {}, {},
      {}, {}, {}, {},
      vi.fn(async () => true), vi.fn(),
      vi.fn(),
      vi.fn(async () => ({
        metadata: { name: 'repoless-app', uid: 'u2' },
        spec: { displayName: 'Repoless App' },
      })),
      vi.fn(async () => ({
        name: 'repoless-app',
        displayName: 'Repoless App',
        createdAt: '',
      })),
      vi.fn(async () => []),
      () => ({ label: 'DEV', tone: 'warning' }),
      vi.fn(), vi.fn(), updateProjectMonorepoConfig,
      safeExternalHref, {}, () => props, () => vi.fn(),
    )

    await new Promise(r => setTimeout(r, 0))
    expect(state.hasRepository.value).toBe(false)
    expect(state.isMonorepoDirty.value).toBe(false)

    state.devInstallCommand.value = 'pnpm install'
    state.devStartCommand.value = 'pnpm dev'
    state.devWatchPaths.value = 'src/**'
    expect(state.isMonorepoDirty.value).toBe(true)
    await state.saveMonorepo()
    expect(updateProjectMonorepoConfig).toHaveBeenCalledWith(
      props.api.ctx,
      'repoless-app',
      {
        development: {
          installCommand: 'pnpm install',
          startCommand: 'pnpm dev',
          watchPaths: ['src/**'],
        },
      },
      'u2',
    )
  })

  it('ProjectHistoryPane formats scoped repo/branch/path and subpath-only restore copy', async () => {
    const props = reactive({
      api: { ctx: {} },
      projectName: 'web-app',
      active: true,
      refreshTick: 0,
    })
    const confirmDialog = vi.fn(async () => false)
    const state = new Function(
      'computed', 'ref', 'watch',
      'ExternalLink', 'GitBranch', 'Loader2', 'RefreshCw', 'RotateCcw',
      'AITimestamp', 'AIWorkbenchPane', 'InlineNotification', 'StatusBadge',
      'confirmDialog', 'toast', 'AgentsWorkbenchSection',
      'getProjectView', 'restoreProjectCheckpoint', 'safeExternalHref',
      'defineProps', 'defineEmits',
      `${compiledHistory}
      return { trackingDescription, repoPath, repoBranch, syncConflict, restore }`,
    )(
      computed, ref, watch,
      {}, {}, {}, {}, {},
      {}, {}, {}, {},
      confirmDialog, () => {}, {},
      vi.fn(async () => ({
        name: 'web-app',
        displayName: 'Web App',
        createdAt: '',
        sourceRevision: 7,
        sourceWorkspace: { syncConflict: true, conflictPaths: ['apps/web/index.html'] },
        repository: {
          ref: 'my-mono',
          branch: 'main',
          path: 'apps/web',
          commits: [{ commitSHA: 'abcdef1234567890', branch: 'main', message: 'Update web' }],
        },
      })),
      vi.fn(async () => ({})), safeExternalHref,
      () => props, () => vi.fn(),
    )

    await new Promise(r => setTimeout(r, 0))
    expect(state.trackingDescription.value).toBe('Tracking my-mono (main) · apps/web')
    expect(state.syncConflict.value).toBe(true)

    await state.restore({ commitSHA: 'abcdef1234567890' })
    expect(confirmDialog).toHaveBeenCalledWith(expect.objectContaining({
      message: expect.stringContaining('Only files under apps/web/'),
    }))
  })

  it('ProjectHistoryPane omits "· ." for root projects', async () => {
    const props = reactive({
      api: { ctx: {} },
      projectName: 'root-app',
      active: true,
      refreshTick: 0,
    })
    const state = new Function(
      'computed', 'ref', 'watch',
      'ExternalLink', 'GitBranch', 'Loader2', 'RefreshCw', 'RotateCcw',
      'AITimestamp', 'AIWorkbenchPane', 'InlineNotification', 'StatusBadge',
      'confirmDialog', 'toast', 'AgentsWorkbenchSection',
      'getProjectView', 'restoreProjectCheckpoint', 'safeExternalHref',
      'defineProps', 'defineEmits',
      `${compiledHistory}
      return { trackingDescription }`,
    )(
      computed, ref, watch,
      {}, {}, {}, {}, {},
      {}, {}, {}, {},
      vi.fn(async () => false), () => {}, {},
      vi.fn(async () => ({
        name: 'root-app',
        displayName: 'Root App',
        createdAt: '',
        repository: { ref: 'root-repo', branch: 'main', path: '.', commits: [{ commitSHA: '1111111' }] },
      })),
      vi.fn(async () => ({})), safeExternalHref,
      () => props, () => vi.fn(),
    )
    await new Promise(r => setTimeout(r, 0))
    expect(state.trackingDescription.value).toBe('Tracking root-repo (main)')
  })

  it('ProjectSettingsPane surfaces loadError and disables saveMonorepo when both loads fail, validates pullRequestURL, and surfaces SourceWorkspaceReady errors', async () => {
    const settingsScript = settingsSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
    const compiledSettings = ts.transpileModule(
      settingsScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
      { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
    ).outputText

    const props = reactive({
      store: { project: () => null, refresh: vi.fn(async () => {}) },
      api: { ctx: { cluster: 'c1' } },
      projectName: 'broken-app',
    })
    const updateProjectMonorepoConfig = vi.fn(async () => ({}))
    const getProjectObject = vi.fn<() => Promise<unknown>>(async () => { throw new Error('object down') })
    const getProjectView = vi.fn<() => Promise<unknown>>(async () => { throw new Error('view down') })

    const state = new Function(
      'computed', 'onBeforeUnmount', 'ref', 'watch',
      'Check', 'Layers', 'Loader2', 'Sparkles', 'Trash2', 'Unlink',
      'AIWorkbenchPane', 'FormSelect', 'InlineNotification', 'StatusBadge',
      'confirmDialog', 'toast',
      'deleteProject', 'getProjectObject', 'getProjectView', 'listDevelopmentTemplates', 'projectStatusTag', 'setProjectTemplate', 'updateProjectDetails', 'updateProjectMonorepoConfig',
      'safeExternalHref', 'AgentsWorkbenchSection', 'defineProps', 'defineEmits',
      `${compiledSettings}
      return { loadError, monorepoLoaded, isMonorepoDirty, devStartCommand, safePullRequestURL, sourceWorkspaceConditionError, load, saveMonorepo }`,
    )(
      computed, () => {}, ref, watch,
      {}, {}, {}, {}, {}, {},
      {}, {}, {}, {},
      vi.fn(async () => true), vi.fn(),
      vi.fn(), getProjectObject, getProjectView, vi.fn(async () => []),
      () => ({ label: 'DEV', tone: 'warning' }), vi.fn(), vi.fn(), updateProjectMonorepoConfig,
      safeExternalHref, {}, () => props, () => vi.fn(),
    )

    await new Promise(r => setTimeout(r, 0))
    expect(state.loadError.value).toBe('view down')
    expect(state.monorepoLoaded.value).toBe(false)
    state.devStartCommand.value = 'npm start'
    expect(state.isMonorepoDirty.value).toBe(false)
    await state.saveMonorepo()
    expect(updateProjectMonorepoConfig).not.toHaveBeenCalled()

    // Once load succeeds, unsafe pullRequestURL is rejected and SourceWorkspaceReady=False is surfaced.
    getProjectObject.mockResolvedValueOnce({
      metadata: { name: 'broken-app', uid: 'u9' },
      spec: { displayName: 'Broken' },
      status: { conditions: [{ type: 'SourceWorkspaceReady', status: 'False', reason: 'PathOverlap', message: 'overlaps sibling web' }] },
    })
    getProjectView.mockResolvedValueOnce({
      name: 'broken-app',
      displayName: 'Broken',
      createdAt: '',
      sourceWorkspace: { pullRequestURL: 'javascript:alert(1)' },
    })
    await state.load()
    expect(state.loadError.value).toBe('')
    expect(state.monorepoLoaded.value).toBe(true)
    expect(state.safePullRequestURL.value).toBeNull()
    expect(state.sourceWorkspaceConditionError.value).toBe('overlaps sibling web')
    expect(settingsSource).toContain('Save development overrides')
    expect(settingsSource).toContain('v-if="sourceWorkspaceConditionError"')
    expect(settingsSource).not.toContain('v-else-if="sourceWorkspaceConditionError"')
    expect(historySource).toContain('safeExternalHref(commit.commitURL)')
  })

  it('ProjectSettingsPane guards saveMonorepo across A->B->A switch and prevents background hasRepository flip', async () => {
    const settingsScript = settingsSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
    const compiledSettings = ts.transpileModule(
      settingsScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
      { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
    ).outputText

    let resolveSaveA!: () => void
    const refresh = vi.fn(async () => {})
    const toast = vi.fn()
    const props = reactive({
      store: { project: () => null, refresh },
      api: { ctx: { cluster: 'c1' } },
      projectName: 'proj-a',
    })
    const updateProjectMonorepoConfig = vi.fn(() => new Promise<void>(resolve => { resolveSaveA = resolve }))
    const getProjectObject = vi.fn(async (_ctx: unknown, name: string) => ({
      metadata: { name, uid: `u-${name}` },
      spec: { displayName: name },
    }))
    const getProjectView = vi.fn<(_ctx: unknown, name: string) => Promise<Record<string, unknown>>>(async (_ctx: unknown, name: string) => ({
      name,
      displayName: name,
      createdAt: '',
    }))
    const state = new Function(
      'computed', 'onBeforeUnmount', 'ref', 'watch',
      'Check', 'Layers', 'Loader2', 'Sparkles', 'Trash2', 'Unlink',
      'AIWorkbenchPane', 'FormSelect', 'InlineNotification', 'StatusBadge',
      'confirmDialog', 'toast',
      'deleteProject', 'getProjectObject', 'getProjectView', 'listDevelopmentTemplates', 'projectStatusTag', 'setProjectTemplate', 'updateProjectDetails', 'updateProjectMonorepoConfig',
      'safeExternalHref', 'AgentsWorkbenchSection', 'defineProps', 'defineEmits',
      `${compiledSettings}
      return { hasRepository, devStartCommand, isMonorepoDirty, load, saveMonorepo }`,
    )(
      computed, () => {}, ref, watch,
      {}, {}, {}, {}, {}, {},
      {}, {}, {}, {},
      vi.fn(async () => true), toast,
      vi.fn(), getProjectObject, getProjectView, vi.fn(async () => []),
      () => ({ label: 'DEV', tone: 'warning' }), vi.fn(), vi.fn(), updateProjectMonorepoConfig,
      safeExternalHref, {}, () => props, () => vi.fn(),
    )

    await new Promise(r => setTimeout(r, 0))
    expect(state.hasRepository.value).toBe(false)
    state.devStartCommand.value = 'npm run dev'
    expect(state.isMonorepoDirty.value).toBe(true)

    // Background refresh flipping repository presence must not corrupt dirty form state.
    getProjectView.mockResolvedValueOnce({
      name: 'proj-a',
      displayName: 'proj-a',
      createdAt: '',
      repository: { ref: 'new-repo', branch: 'main', path: '.' },
    })
    await state.load()
    expect(state.hasRepository.value).toBe(false)

    // A -> B -> A while saveMonorepo for A is still in-flight must ignore the stale completion.
    const savePromise = state.saveMonorepo()
    props.projectName = 'proj-b'
    await new Promise(r => setTimeout(r, 0))
    props.projectName = 'proj-a'
    await new Promise(r => setTimeout(r, 0))
    resolveSaveA()
    await savePromise
    expect(toast).not.toHaveBeenCalled()
    expect(refresh).not.toHaveBeenCalled()
  })

  it('ProjectIntegrationsPane validates pullRequestURL, hides publish mode when repo-less, and shows watchPaths-only dev overrides', async () => {
    const integrationsScript = integrationsSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
    const compiledIntegrations = ts.transpileModule(
      integrationsScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
      { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
    ).outputText

    const props = reactive({
      store: { toolConnections: { data: [] } },
      api: { ctx: { cluster: 'c1' } },
      projectName: 'watch-only',
      active: true,
    })
    const state = new Function(
      'computed', 'ref', 'watch',
      'Loader2', 'RefreshCw', 'Users', 'Wrench',
      'AIWorkbenchPane', 'InlineNotification', 'StatusBadge',
      'getProjectView', 'useProjectAuthentication',
      'safeExternalHref', 'useStoreRevision', 'AgentsWorkbenchSection', 'defineProps', 'defineEmits',
      `${compiledIntegrations}
      return { safePullRequestURL, hasDevOverrides }`,
    )(
      computed, ref, watch,
      {}, {}, {}, {},
      {}, {}, {},
      vi.fn(async () => ({
        name: 'watch-only',
        displayName: 'Watch Only',
        createdAt: '',
        sourceWorkspace: { pullRequestURL: 'javascript:alert(1)' },
        development: { watchPaths: ['packages/ui/**'] },
      })),
      (opts: UseProjectAuthenticationOptions) => useProjectAuthentication({
        ...opts,
        getAuth: vi.fn(async () => ({ enabled: false, supported: false, supportReason: 'na' })) as never,
        setAuth: vi.fn() as never,
        notify: vi.fn(),
      }),
      safeExternalHref, () => ref(0), {}, () => props, () => vi.fn(),
    )

    await new Promise(r => setTimeout(r, 0))
    expect(state.safePullRequestURL.value).toBeNull()
    expect(state.hasDevOverrides.value).toBe(true)
    expect(integrationsSource).toContain('v-if="projectView?.repository?.ref" class="agents-project-kv__row"')
  })
})
