import ts from 'typescript'
import { computed, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import projectsListSource from './ProjectsList.vue?raw'
import {
  offerNewProjectDraftHandoff,
  offerPendingProjectHandoff,
  takeNewProjectDraftHandoff,
  takePendingProjectHandoff,
  takePendingProjectTabHandoff,
} from '../projectAffinity'
import { classifyProjectThumbnail, tintTokenStyles } from '../projectThumbnailArchetype'
import { addonPreviewStatus } from './projects/addonPreview'

const projectsListScript = projectsListSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const projectsListTemplate = projectsListSource.match(/<template>([\s\S]*)<\/template>/)?.[1] ?? ''

const compiledProjectsList = ts.transpileModule(
  projectsListScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function setupProjectsList(opts?: {
  cluster?: string
  projects?: Array<Record<string, unknown>>
  loaded?: boolean
  hasSnapshot?: boolean
  loading?: boolean
  error?: string | null
  projectsAvailable?: boolean
  layout?: 'grid' | 'table'
  getProjectView?: ReturnType<typeof vi.fn>
  getProjectThumbnail?: ReturnType<typeof vi.fn>
  listDevelopmentTemplates?: ReturnType<typeof vi.fn>
}) {
  let unmountCb: (() => void) | undefined
  const cluster = opts?.cluster ?? 'root:org:ws'
  const store = reactive({
    projects: {
      data: opts?.projects ?? [],
      loaded: opts?.loaded ?? true,
      hasSnapshot: opts?.hasSnapshot ?? true,
      loading: opts?.loading ?? false,
      error: opts?.error ?? null,
    },
    projectsAvailable: opts?.projectsAvailable ?? true,
    refresh: vi.fn(async () => {}),
  })
  const api = {
    cluster,
    ctx: { basePath: '/', cluster },
  }
  const emit = vi.fn()
  const useStoreRevision = () => ref(0)
  const useAuthorityGuard = () => ({
    captureAuthority: () => ({ store, api }),
    authorityIsCurrent: () => true,
  })
  const readLayoutPreference = () => opts?.layout ?? 'grid'
  const writeLayoutPreference = vi.fn()
  const windowStub = {
    clearTimeout: globalThis.clearTimeout.bind(globalThis),
    setTimeout: globalThis.setTimeout.bind(globalThis),
  }

  const getProjectThumbnailMock = opts?.getProjectThumbnail ?? vi.fn(async () => new Blob())
  const listDevelopmentTemplatesMock = opts?.listDevelopmentTemplates ?? vi.fn(async () => [])

  const state = new Function(
    'window',
    'computed', 'onBeforeUnmount', 'ref', 'watch',
    'AppWindow', 'ArrowRight', 'ClipboardList', 'LayoutGrid', 'Loader2', 'Plus', 'Search', 'Trash2', 'TrendingUp', 'Upload', 'X',
    'LocalProjectModal',
    'FirstRunGuide', 'InlineNotification', 'LayoutSelector', 'LoadingSkeleton', 'ResourcePage', 'ResourceTable', 'ResourceTableDeleteButton', 'StatusBadge',
    'confirmDialog', 'readLayoutPreference', 'writeLayoutPreference', 'toast',
    'codePageHref', 'followAddonLink',
    'createProject', 'createProjectStream', 'deleteProject', 'getProjectThumbnail', 'getProjectView',
    'listCodeConnections', 'listDevelopmentTemplates', 'listImportRepositories', 'registerExistingRepository', 'setProjectTemplate', 'uploadProjectFiles',
    'offerNewProjectDraftHandoff', 'offerPendingProjectHandoff',
    'pathFor', 'useAuthorityGuard', 'useStoreRevision',
    'classifyProjectThumbnail', 'tintTokenStyles', 'ProjectCardThumbnail',
    'ProjectAddonDialog', 'addonPreviewStatus',
    'defineProps', 'defineEmits',
    `${compiledProjectsList}
    return { isFirstRun, PROJECT_STARTERS, startCreateProject, importModalOpen, openImportModal, onProjectImported, openProject, addonDialogProject, developmentAddons, openingProjectKey, projectLayout, cardStatus }`,
  )(
    windowStub,
    computed, (cb: () => void) => { unmountCb = cb }, ref, watch,
    {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {},
    {},
    {}, {}, {}, {}, {}, {}, {}, {},
    async () => true, readLayoutPreference, writeLayoutPreference, () => {},
    () => '/addons/code/connections', vi.fn(),
    vi.fn(), vi.fn(), vi.fn(), getProjectThumbnailMock, opts?.getProjectView ?? vi.fn(),
    vi.fn(), listDevelopmentTemplatesMock, vi.fn(), vi.fn(), vi.fn(), vi.fn(),
    offerNewProjectDraftHandoff, offerPendingProjectHandoff,
    (route: { name?: string }) => `projects/${route.name ?? ''}`, useAuthorityGuard, useStoreRevision,
    classifyProjectThumbnail, tintTokenStyles, {},
    {}, addonPreviewStatus,
    () => ({ store, api }), () => emit,
  )

  return { state, store, emit, cluster, getProjectThumbnailMock, listDevelopmentTemplatesMock, unmount: () => unmountCb?.() }
}

async function flushMicrotasks(ticks = 6): Promise<void> {
  for (let i = 0; i < ticks; i += 1) {
    await Promise.resolve()
  }
}

describe('ProjectsList first-run empty state', () => {
  it('uses canonical simple FirstRunGuide, single primary CTA, valid phrasing content, and sentence-case copy', () => {
    expect(projectsListTemplate).toContain('<FirstRunGuide')
    expect(projectsListTemplate).toContain(':steps="[]"')
    expect(projectsListTemplate).toContain('title="Build your first project"')
    expect(projectsListTemplate).toContain('primary-label="Start a project"')
    expect(projectsListTemplate).toContain('v-if="projectsAvailable && (projectsSlice.hasSnapshot || !!projectsSlice.error) && !isFirstRun"')
    expect(projectsListTemplate).toContain('v-if="projectsAvailable && projects.length > 0"')
    expect(projectsListTemplate).toContain('New project')
    expect(projectsListTemplate).toContain('Start from an idea')
    expect(projectsListTemplate).not.toContain('Studio Projects')
    expect(projectsListTemplate).not.toContain('agents-projects-empty"')
    expect(projectsListTemplate).not.toContain('New Project')

    // First-run state sits ahead of both grid and ResourceTable branches.
    const firstRunIdx = projectsListTemplate.indexOf('v-else-if="isFirstRun"')
    const gridIdx = projectsListTemplate.indexOf('v-else-if="projectLayout === \'grid\'"')
    const tableIdx = projectsListTemplate.indexOf('<ResourceTable')
    expect(firstRunIdx).toBeGreaterThan(-1)
    expect(gridIdx).toBeGreaterThan(firstRunIdx)
    expect(tableIdx).toBeGreaterThan(gridIdx)

    // Starter button contains only phrasing content (no block <div> elements).
    const starterBtnMatch = projectsListTemplate.match(/<button\b[^>]*agents-project-starter-card[\s\S]*?<\/button>/)
    expect(starterBtnMatch).not.toBeNull()
    expect(starterBtnMatch?.[0]).not.toContain('<div')
  })

  it('activates isFirstRun on authoritative or stale empty snapshots only', () => {
    expect(setupProjectsList({ projects: [], hasSnapshot: true, error: null, projectsAvailable: true }).state.isFirstRun.value).toBe(true)
    expect(setupProjectsList({ projects: [], hasSnapshot: true, error: 'refresh failed', projectsAvailable: true }).state.isFirstRun.value).toBe(true)
    expect(setupProjectsList({ projects: [], hasSnapshot: false, loaded: false, error: null, projectsAvailable: true }).state.isFirstRun.value).toBe(false)
    expect(setupProjectsList({ projects: [], hasSnapshot: false, loaded: false, error: 'boom', projectsAvailable: true }).state.isFirstRun.value).toBe(false)
    expect(setupProjectsList({ projects: [], hasSnapshot: true, error: null, projectsAvailable: false }).state.isFirstRun.value).toBe(false)
    expect(setupProjectsList({ projects: [{ name: 'app-1', displayName: 'App 1' }], hasSnapshot: true, error: null, projectsAvailable: true }).state.isFirstRun.value).toBe(false)
  })

  it('hands off default and starter prompts to Threads without auto-sending', () => {
    const { state, emit, cluster } = setupProjectsList({ cluster: 'root:org:first-run-test' })

    state.startCreateProject()
    expect(takeNewProjectDraftHandoff(cluster)).toBe('Create a new project ')
    expect(emit).toHaveBeenLastCalledWith('navigate', { kind: 'threads' })

    expect(state.PROJECT_STARTERS).toHaveLength(3)
    const starter = state.PROJECT_STARTERS[1]
    state.startCreateProject(starter.prompt)
    expect(takeNewProjectDraftHandoff(cluster)).toBe(starter.prompt)
    expect(emit).toHaveBeenLastCalledWith('navigate', { kind: 'threads' })
  })

  it('opens the import modal and hands off imported projects to Threads with the Code tab', () => {
    const { state, emit, cluster } = setupProjectsList({ cluster: 'root:org:import-test' })
    expect(projectsListTemplate).toContain('Import project')
    expect(projectsListTemplate).toContain('secondary-label="Import existing project"')
    expect(projectsListTemplate).toContain('initial-cloud-step="chooser"')

    state.openImportModal()
    expect(state.importModalOpen.value).toBe(true)

    state.onProjectImported('billing-ui', { imported: true })
    expect(state.importModalOpen.value).toBe(false)
    expect(emit).toHaveBeenLastCalledWith('navigate', { kind: 'threads' })
    expect(takePendingProjectHandoff(cluster)).toBe('billing-ui')
    expect(takePendingProjectTabHandoff(cluster)).toBe('code')
  })
})

describe('ProjectsList openProject negative-cache and race guards', () => {
  it('negative-caches non-add-on projects from hydration so clicks navigate without extra view calls', async () => {
    const webProject = {
      name: 'meow-mail',
      uid: 'uid-web',
      displayName: 'Meow Mail',
      template: 'simple-webapp',
      createdAt: '',
    }
    const getProjectView = vi.fn(async () => ({
      name: 'meow-mail',
      uid: 'uid-web',
      displayName: 'Meow Mail',
      template: 'simple-webapp',
      createdAt: '',
    }))

    const { state, emit, unmount } = setupProjectsList({
      projects: [webProject],
      getProjectView,
      layout: 'grid',
    })

    await flushMicrotasks()
    expect(getProjectView).toHaveBeenCalledTimes(1)

    await state.openProject(webProject)
    expect(getProjectView).toHaveBeenCalledTimes(1)
    expect(emit).toHaveBeenCalledWith('navigate', { kind: 'project', name: 'meow-mail' })
    expect(state.addonDialogProject.value).toBeNull()
    unmount()
  })

  it('does not negative-cache blank projects without a template', async () => {
    const blankProject = {
      name: 'blank-proj',
      uid: 'uid-blank',
      displayName: 'Blank Project',
      template: '',
      createdAt: '',
    }
    const getProjectView = vi.fn(async () => ({
      name: 'blank-proj',
      uid: 'uid-blank',
      displayName: 'Blank Project',
      template: '',
      createdAt: '',
    }))

    const { state, emit, unmount } = setupProjectsList({
      projects: [blankProject],
      getProjectView,
      layout: 'grid',
    })

    await flushMicrotasks()
    expect(getProjectView).toHaveBeenCalledTimes(1)

    await state.openProject(blankProject)
    expect(getProjectView).toHaveBeenCalledTimes(2)
    expect(emit).toHaveBeenCalledWith('navigate', { kind: 'project', name: 'blank-proj' })
    unmount()
  })

  it('cancels a slower pending openProject click when another project is clicked next', async () => {
    const projA = {
      name: 'slow-web',
      uid: 'uid-a',
      displayName: 'Slow Web',
      template: 'simple-webapp',
      createdAt: '',
    }
    const projB = {
      name: 'fast-addon',
      uid: 'uid-b',
      displayName: 'Fast Addon',
      template: 'addon-backend',
      createdAt: '',
    }

    let resolveA!: (v: unknown) => void
    const getProjectView = vi.fn((_ctx: unknown, name: string) => {
      if (name === 'slow-web') {
        return new Promise(resolve => { resolveA = resolve })
      }
      return Promise.resolve({
        name: 'fast-addon',
        uid: 'uid-b',
        displayName: 'Fast Addon',
        template: 'addon-backend',
        createdAt: '',
        developmentAddon: {
          request: 'fast-addon-dev',
          displayName: 'Fast Addon (dev)',
          addon: 'addon-b',
          phase: 'Ready',
          binding: 'Bound',
        },
      })
    })

    // Start in table layout so hydrateThumbnails does not pre-fetch projA or projB.
    const { state, emit, unmount } = setupProjectsList({
      projects: [projA, projB],
      getProjectView,
      layout: 'table',
    })

    const clickA = state.openProject(projA)
    const clickB = state.openProject(projB)
    await clickB
    expect(state.addonDialogProject.value).toMatchObject({ name: 'fast-addon' })
    expect(emit).not.toHaveBeenCalled()

    // Late resolution of click A must not overwrite projB's modal or navigate away.
    resolveA({
      name: 'slow-web',
      uid: 'uid-a',
      displayName: 'Slow Web',
      template: 'simple-webapp',
      createdAt: '',
      developmentAddon: {
        request: 'slow-web-dev',
        displayName: 'Slow Web (dev)',
      },
    })
    await clickA
    await flushMicrotasks()

    expect(state.addonDialogProject.value).toMatchObject({ name: 'fast-addon' })
    expect(emit).not.toHaveBeenCalled()
    unmount()
  })
})

describe('ProjectsList archetype thumbnails and template loading', () => {
  it('renders ProjectCardThumbnail instead of the legacy browser wireframe', () => {
    expect(projectsListTemplate).toContain('<ProjectCardThumbnail')
    expect(projectsListTemplate).not.toContain('agents-project-thumb-card__wireframe')
  })

  it('skips listDevelopmentTemplates on empty workspaces and loads templates when projects reference them', async () => {
    const empty = setupProjectsList({ projects: [], layout: 'grid' })
    await flushMicrotasks()
    expect(empty.listDevelopmentTemplatesMock).not.toHaveBeenCalled()
    empty.unmount()

    const withProject = setupProjectsList({
      projects: [{ name: 'worker-1', uid: 'uid-w', displayName: 'Worker 1', template: 'worker', createdAt: '' }],
      getProjectView: vi.fn(async () => ({
        name: 'worker-1',
        uid: 'uid-w',
        displayName: 'Worker 1',
        template: 'worker',
        createdAt: '',
      })),
      layout: 'grid',
    })
    await flushMicrotasks()
    expect(withProject.listDevelopmentTemplatesMock).toHaveBeenCalledTimes(1)
    withProject.unmount()
  })

  it('skips getProjectThumbnail for headless worker projects', async () => {
    const workerProject = {
      name: 'invoice-worker',
      uid: 'uid-worker',
      displayName: 'Invoice Worker',
      template: 'worker',
      createdAt: '',
    }
    const getProjectView = vi.fn(async () => ({
      ...workerProject,
      thumbnail: { available: true, revision: 'stale-rev' },
    }))
    const listDevelopmentTemplates = vi.fn(async () => [{
      name: 'worker',
      browserPreview: false,
      provides: {
        persistence: ['DatabaseConnection'],
        compute: ['Worker'],
        userInterface: ['None'],
      },
    }])

    const { getProjectThumbnailMock, unmount } = setupProjectsList({
      projects: [workerProject],
      getProjectView,
      listDevelopmentTemplates,
      layout: 'grid',
    })

    await flushMicrotasks(10)
    expect(listDevelopmentTemplates).toHaveBeenCalledTimes(1)
    expect(getProjectView).toHaveBeenCalledTimes(1)
    expect(getProjectThumbnailMock).not.toHaveBeenCalled()
    unmount()
  })
})

describe('ProjectsList card status', () => {
  it('shows an add-on project\'s add-on state instead of its sandbox phase', () => {
    const project = { name: 'probe-notes', uid: 'u1', displayName: 'Probe Notes', phase: 'Ready', createdAt: '2026-12-16T00:00:00Z' }
    const plain = { name: 'ops', uid: 'u2', displayName: 'Ops', phase: 'Ready', createdAt: '2026-12-16T00:00:00Z' }
    const { state, unmount } = setupProjectsList({ projects: [project, plain] })
    state.developmentAddons.value = {
      'probe-notes:u1': { request: 'probe-notes-dev', displayName: 'Probe Notes (dev)', addon: 'a', phase: 'Ready', binding: 'WaitingForPublication' },
    }
    expect(state.cardStatus(project)).toEqual({ label: 'Waiting for server', tone: 'warning' })
    expect(state.cardStatus(plain)).toEqual({ label: 'Ready', tone: null })
    unmount()
  })
})
