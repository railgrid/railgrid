import ts from 'typescript'
import { computed, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import projectsListSource from './ProjectsList.vue?raw'
import { offerNewProjectDraftHandoff, takeNewProjectDraftHandoff } from '../projectAffinity'

const projectsListScript = projectsListSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const projectsListTemplate = projectsListSource.match(/<template>([\s\S]*)<\/template>/)?.[1] ?? ''

const compiledProjectsList = ts.transpileModule(
  projectsListScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function setupProjectsList(opts?: {
  cluster?: string
  projects?: Array<{ name: string; displayName: string; uid?: string }>
  loaded?: boolean
  hasSnapshot?: boolean
  loading?: boolean
  error?: string | null
  projectsAvailable?: boolean
}) {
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
    ctx: { basePath: '/services/portal', cluster },
  }
  const emit = vi.fn()
  const useStoreRevision = () => ref(0)
  const useAuthorityGuard = () => ({
    captureAuthority: () => ({ store, api }),
    authorityIsCurrent: () => true,
  })
  const readLayoutPreference = () => 'grid'
  const writeLayoutPreference = vi.fn()
  const windowStub = {
    clearTimeout: vi.fn(),
    setTimeout: vi.fn(() => 0),
  }

  const state = new Function(
    'window',
    'computed', 'onBeforeUnmount', 'ref', 'watch',
    'AppWindow', 'ArrowRight', 'ClipboardList', 'LayoutGrid', 'Loader2', 'Plus', 'Search', 'Trash2', 'TrendingUp', 'X',
    'FirstRunGuide', 'InlineNotification', 'LayoutSelector', 'LoadingSkeleton', 'ResourcePage', 'ResourceTable', 'ResourceTableDeleteButton', 'StatusBadge',
    'confirmDialog', 'readLayoutPreference', 'writeLayoutPreference', 'toast',
    'deleteProject', 'getProjectThumbnail', 'getProjectView',
    'offerNewProjectDraftHandoff', 'pathFor', 'useAuthorityGuard', 'useStoreRevision',
    'defineProps', 'defineEmits',
    `${compiledProjectsList}
    return { isFirstRun, PROJECT_STARTERS, startCreateProject }`,
  )(
    windowStub,
    computed, () => {}, ref, watch,
    {}, {}, {}, {}, {}, {}, {}, {}, {}, {},
    {}, {}, {}, {}, {}, {}, {}, {},
    async () => true, readLayoutPreference, writeLayoutPreference, () => {},
    vi.fn(), vi.fn(), vi.fn(),
    offerNewProjectDraftHandoff, () => '', useAuthorityGuard, useStoreRevision,
    () => ({ store, api }), () => emit,
  )

  return { state, store, emit, cluster }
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
})
