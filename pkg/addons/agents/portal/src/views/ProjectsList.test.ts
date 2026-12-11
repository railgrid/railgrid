import ts from 'typescript'
import { computed, reactive, ref, watch } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import projectsListSource from './ProjectsList.vue?raw'

const listScript = projectsListSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const compiledList = ts.transpileModule(
  listScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function mountProjectsList(deps: {
  projects: Array<Record<string, unknown>>
  getProjectView: ReturnType<typeof vi.fn>
  layout?: 'grid' | 'table'
}) {
  let unmountCb: (() => void) | undefined
  const emit = vi.fn()
  const store = reactive({
    projects: { data: deps.projects, loaded: true, loading: false, hasSnapshot: true, error: '' },
    projectsAvailable: true,
    refresh: vi.fn(async () => {}),
  })
  const props = reactive({
    store,
    api: { cluster: 'root:org:ws', ctx: { basePath: '/services/portal/o/w/addons/agents' } },
  })
  const state = new Function(
    'computed', 'onBeforeUnmount', 'ref', 'watch',
    'AppWindow', 'Blocks', 'Loader2', 'Plus', 'Search', 'Trash2', 'X',
    'InlineNotification', 'LayoutSelector', 'LoadingSkeleton', 'ResourcePage', 'ResourceTable', 'ResourceTableDeleteButton', 'StatusBadge',
    'confirmDialog', 'readLayoutPreference', 'writeLayoutPreference', 'toast',
    'deleteProject', 'getProjectThumbnail', 'getProjectView',
    'offerNewProjectDraftHandoff', 'offerPendingProjectHandoff',
    'pathFor',
    'useAuthorityGuard', 'useStoreRevision',
    'ProjectAddonDialog',
    'defineProps', 'defineEmits',
    `${compiledList}
    return { openProject, addonDialogProject, developmentAddons, openingProjectKey, projectLayout }`,
  )(
    computed, (cb: () => void) => { unmountCb = cb }, ref, watch,
    {}, {}, {}, {}, {}, {}, {},
    {}, {}, {}, {}, {}, {}, {},
    vi.fn(async () => true), () => deps.layout ?? 'grid', vi.fn(), vi.fn(),
    vi.fn(async () => {}), vi.fn(async () => new Blob()), deps.getProjectView,
    vi.fn(), vi.fn(),
    (route: { name?: string }) => `projects/${route.name ?? ''}`,
    () => ({
      captureAuthority: () => ({ store: props.store, api: props.api }),
      authorityIsCurrent: () => true,
    }),
    () => ref(0),
    {},
    () => props, () => emit,
  )
  return { state, emit, unmount: () => unmountCb?.() }
}

async function flushMicrotasks(ticks = 6): Promise<void> {
  for (let i = 0; i < ticks; i += 1) {
    await Promise.resolve()
  }
}

describe('ProjectsList openProject negative-cache and race guards', () => {
  beforeEach(() => {
    vi.stubGlobal('window', {
      clearTimeout: globalThis.clearTimeout.bind(globalThis),
      setTimeout: globalThis.setTimeout.bind(globalThis),
    })
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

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

    const { state, emit, unmount } = mountProjectsList({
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

    const { state, emit, unmount } = mountProjectsList({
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
    const { state, emit, unmount } = mountProjectsList({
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
