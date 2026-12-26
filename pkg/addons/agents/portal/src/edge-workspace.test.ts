import { computed, nextTick, ref, watch } from 'vue'
import folderPickerSource from '@portal/portalkit/FolderPathPickerModal.vue?raw'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import appSource from './App.vue?raw'
import branchesModalSource from '@portal/agentkit/ConfigureBranchesModal.vue?raw'
import localProjectModalSource from '@portal/agentkit/LocalProjectModal.vue?raw'
import traySource from '@portal/agentkit/EdgeWorkspaceTray.vue?raw'
import chatSource from './views/AgentChat.vue?raw'
import launcherSource from './views/AgentWorkbenchLauncher.vue?raw'
import threadsSource from './views/ThreadsWorkspace.vue?raw'
import {
  createDefaultAgentWorkbenchState,
  EDGE_WORKSPACE_WORKBENCH_ORDER,
  enrichWorkbenchForEdgeWorkspace,
  isEdgeWorkspaceTab,
  openAgentWorkbenchTab,
  stripEdgeWorkspaceTabs,
  stripProjectWorkbenchTabs,
} from './agent-workbench'
import {
  createAgentsEdgeWorkspaceClient,
  deriveFolderSlug,
  deriveProjectSlug,
  EDGE_CONFLICT_RETRY_MESSAGE,
  edgeFolderCatalogForAgent,
  edgeFolderCatalogForEdge,
  edgeWorkspaceFromSession,
  formatEdgeMutationError,
  localProjectCatalogForEdges,
  localProjectGroupKey,
  localProjectIdentityForSession,
  removeLocalProjectFromSpec,
} from './agent-config'
import { loadEdgeWorkspaceDefault, saveEdgeWorkspaceDefault, stripTransientWorkspaceFields } from './edgeWorkspaceStorage'
import type { AppStore } from './store'
import type { Agent, EdgeServer } from './types'

function makeFixture() {
  const edge: EdgeServer = {
    kind: 'LinuxServer',
    metadata: { name: 'dev-server' },
    spec: {
      folders: [
        { id: 'railgrid', displayName: 'Railgrid', path: '/repos/railgrid', allowDirect: true, defaultMode: 'direct' },
        { id: 'providers', displayName: 'Providers', path: '/repos/providers' },
        { id: 'blocked', path: '/etc' },
      ],
      folderSets: [
        { id: 'valid-set', displayName: 'Railgrid + Providers', primaryFolderId: 'railgrid', additionalFolderIds: ['providers'] },
        { id: 'invalid-set', primaryFolderId: 'railgrid', additionalFolderIds: ['blocked'] },
      ],
    },
    status: {
      folders: [
        { id: 'railgrid', path: '/repos/railgrid', ready: true, isGitRepo: true, currentBranch: 'main', allowDirect: true, defaultMode: 'direct' },
        { id: 'providers', path: '/repos/providers', ready: true, isGitRepo: true, currentBranch: 'dev', allowDirect: false },
        { id: 'blocked', path: '/etc', ready: false, reason: 'outside allowed roots' },
      ],
    },
  }
  const agent = {
    metadata: { name: 'codex' },
    spec: {
      displayName: 'Codex',
      runtime: {
        type: 'Harness',
        harness: { edgeRef: { kind: 'LinuxServer', name: 'dev-server' }, harness: 'codex' },
      },
    },
  } as Agent
  const store = { edges: { data: [edge] } } as unknown as AppStore
  return { edge, agent, store }
}

describe('edge workspace workbench tab', () => {
  beforeEach(() => {
    const map = new Map<string, string>()
    vi.stubGlobal('localStorage', {
      getItem: (k: string) => map.get(k) ?? null,
      setItem: (k: string, v: string) => { map.set(k, String(v)) },
      removeItem: (k: string) => { map.delete(k) },
      clear: () => { map.clear() },
    })
  })
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('enriches, opens, and strips unified code tab cleanly for local projects', () => {
    const base = createDefaultAgentWorkbenchState()
    const enriched = enrichWorkbenchForEdgeWorkspace(base, 'code')
    expect(enriched.activeTabID).toBe('code')
    expect(enriched.tabs.some(t => isEdgeWorkspaceTab(t.kind))).toBe(true)

    const opened = openAgentWorkbenchTab(base, 'code')
    expect(opened.activeTabID).toBe('code')
    expect(opened.tabs.some(t => isEdgeWorkspaceTab(t.kind))).toBe(true)

    // Preserves code tab when leaving a hosted project if an edge workspace is active.
    const kept = stripProjectWorkbenchTabs(opened, { keepEdgeWorkspaceTabs: true })
    expect(kept.tabs.some(t => t.kind === 'code')).toBe(true)

    const stripped = stripEdgeWorkspaceTabs(opened)
    expect(stripped.tabs.some(t => isEdgeWorkspaceTab(t.kind))).toBe(false)

    // Preserves code tab when hosted project is still active.
    const keptForProject = stripEdgeWorkspaceTabs(opened, { keepProjectTabs: true })
    expect(keptForProject.tabs.some(t => t.kind === 'code')).toBe(true)
    expect(EDGE_WORKSPACE_WORKBENCH_ORDER).toEqual(['code'])
  })

  it('removes legacy header badge and wires LocalProjectOverviewPopover + EdgeWorkspaceCodePane', () => {
    expect(chatSource).not.toContain('data-edge-workspace-badge')
    expect(chatSource).not.toContain('open-changes')
    expect(threadsSource).toContain('<LocalProjectOverviewPopover')
    expect(threadsSource).toContain('<EdgeWorkspaceCodePane')
    expect(launcherSource).toContain('EDGE_WORKSPACE_WORKBENCH_ORDER')
    expect(launcherSource).toContain('variant="palette"')
  })

  it('builds unified Local Projects and enforces all-member allowDirect on sets', () => {
    const { store, agent } = makeFixture()
    const catalog = edgeFolderCatalogForAgent(store, agent)!
    expect(catalog.folders.map(f => f.id)).toEqual(['railgrid', 'providers'])
    expect(catalog.folderSets.map(s => s.id)).toEqual(['valid-set'])

    expect(catalog.projects.map(p => `${p.kind}:${p.id}`)).toEqual(['set:valid-set', 'folder:railgrid', 'folder:providers'])
    const setProj = catalog.projects[0]
    // Even though primary railgrid has defaultMode=direct and allowDirect=true,
    // sibling providers has allowDirect=false so setProj must default to worktree.
    expect(setProj.allowDirectAll).toBe(false)
    expect(setProj.defaultMode).toBe('worktree')
    expect(setProj.directBlockerName).toBe('Providers')

    const railgridProj = catalog.projects[1]
    expect(railgridProj.allowDirectAll).toBe(true)
    expect(railgridProj.defaultMode).toBe('direct')
  })

  it('derives folder slugs from host paths', () => {
    expect(deriveFolderSlug('/home/user/My_Repo/')).toBe('my_repo')
    expect(deriveFolderSlug('/repos/railgrid')).toBe('railgrid')
  })

  it('persists last-used Local Project while stripping transient worktree/branch fields', () => {
    const { store, agent } = makeFixture()
    const catalog = edgeFolderCatalogForAgent(store, agent)!
    saveEdgeWorkspaceDefault('c1', 'dev-server', {
      folderSetId: 'valid-set',
      primaryFolderId: 'railgrid',
      additionalFolderIds: ['providers'],
      mode: 'direct', // Disallowed by providers sibling; load must clamp to worktree.
      reuseWorkspaceKey: 'ws-old',
      externalWorktreePaths: { railgrid: '/repos/ext' },
      baseRefs: { railgrid: 'feat-x' },
      worktreeLabel: 'ext',
    })
    const loaded = loadEdgeWorkspaceDefault('c1', catalog)
    expect(loaded).toEqual({
      folderSetId: 'valid-set',
      primaryFolderId: 'railgrid',
      additionalFolderIds: ['providers'],
      mode: 'worktree',
    })

    const stripped = stripTransientWorkspaceFields({
      primaryFolderId: 'railgrid',
      mode: 'worktree',
      reuseWorkspaceKey: 'ws-old',
      baseRefs: { railgrid: 'feat-x' },
      worktreeLabel: 'old',
    })
    expect(stripped).toEqual({ primaryFolderId: 'railgrid', mode: 'worktree' })
  })

  it('declares harnessBacked before edgeFolderCatalog and its immediate watcher in AgentChat.vue', () => {
    const harnessIdx = chatSource.indexOf('const harnessBacked = computed(')
    const catalogIdx = chatSource.indexOf('const edgeFolderCatalog = computed(')
    const watchIdx = chatSource.indexOf('edgeWorkspaceInitializedKey.value = key')
    expect(harnessIdx).toBeGreaterThan(-1)
    expect(catalogIdx).toBeGreaterThan(harnessIdx)
    expect(watchIdx).toBeGreaterThan(catalogIdx)
  })

  it('loads the edges slice on /threads and tracks store revision in edgeFolderCatalog', () => {
    const threadsCase = appSource.match(/case 'threads':\s*return \[[^\]]+\]/)?.[0] ?? ''
    expect(threadsCase).toContain("'edges'")
    const catalogBlock = chatSource.match(/const edgeFolderCatalog = computed\(\(\) => \{[\s\S]*?\}\)/)?.[0] ?? ''
    expect(catalogBlock).toContain('revision.value')
  })

  it('uses ConfigureBranchesModal instead of a native select popover in EdgeWorkspaceTray', () => {
    expect(traySource).toContain('<ConfigureBranchesModal')
    expect(traySource).not.toContain('<select')
    expect(traySource).toContain('defaultBaseRefFor')
    expect(branchesModalSource).toContain('Configure Branches')
    expect(branchesModalSource).toContain('Done')
    expect(branchesModalSource).toContain('defaultBaseRefFor')
    expect(branchesModalSource).toContain('Default')
    expect(branchesModalSource).toContain('HEAD')
    expect(branchesModalSource).not.toContain('<select')
  })

  it('resolves workspace Local Projects across edges and session settings', () => {
    const { edge, agent } = makeFixture()
    const localProjects = localProjectCatalogForEdges([edge])
    expect(localProjects.map(p => p.key)).toEqual([
      'lp:LinuxServer:dev-server:set:valid-set',
      'lp:LinuxServer:dev-server:folder:railgrid',
      'lp:LinuxServer:dev-server:folder:providers',
    ])

    const single = localProjectIdentityForSession(
      { agentName: 'codex', session: { settings: { edgeWorkspace: { primaryFolderId: 'railgrid', mode: 'worktree' } } } },
      [agent],
      localProjects,
    )
    expect(single).toEqual({
      key: 'lp:LinuxServer:dev-server:folder:railgrid',
      projectId: 'railgrid',
      displayName: 'Railgrid',
      edgeName: 'dev-server',
      edgeKind: 'LinuxServer',
      isSet: false,
    })

    const setMatch = localProjectIdentityForSession(
      { agentName: 'codex', session: { settings: { edgeWorkspace: { primaryFolderId: 'railgrid', folderSetId: 'valid-set', mode: 'worktree' } } } },
      [agent],
      localProjects,
    )
    expect(setMatch).toEqual({
      key: 'lp:LinuxServer:dev-server:set:valid-set',
      projectId: 'valid-set',
      displayName: 'Railgrid + Providers',
      edgeName: 'dev-server',
      edgeKind: 'LinuxServer',
      isSet: true,
    })

    expect(localProjectIdentityForSession(
      { agentName: 'codex', session: { settings: { project: 'my-app' } } },
      [agent],
      localProjects,
    )).toBeNull()
  })

  it('prevents set/folder and cross-edge key collisions and enforces non-git direct defaults', () => {
    expect(localProjectGroupKey('dev-server', 'app', 'folder', 'LinuxServer'))
      .not.toBe(localProjectGroupKey('dev-server', 'app', 'set', 'LinuxServer'))
    expect(localProjectGroupKey('dev-server', 'app', 'folder', 'LinuxServer'))
      .not.toBe(localProjectGroupKey('dev-server', 'app', 'folder', 'MacOSServer'))
    expect(deriveProjectSlug('Platform / API')).toBe('platform-api')

    const parsed = edgeWorkspaceFromSession({
      settings: {
        edgeWorkspace: {
          primaryFolderId: 'railgrid',
          additionalFolderIds: ['providers', 'railgrid', 'providers', '  '],
          baseRefs: ['not-an-object'],
          externalWorktreePaths: ['not-an-object'],
        },
      },
    })
    expect(parsed).toEqual({
      primaryFolderId: 'railgrid',
      additionalFolderIds: ['providers'],
    })

    // Cross-edge isolation: an agent bound to edge-b must NOT match a project on edge-a.
    const { edge, agent } = makeFixture()
    const agentOnEdgeB = {
      ...agent,
      metadata: { name: 'codex-b' },
      spec: {
        ...agent.spec,
        runtime: {
          type: 'Harness',
          harness: { edgeRef: { kind: 'LinuxServer', name: 'edge-b' }, harness: 'codex' },
        },
      },
    } as Agent
    const resolved = localProjectIdentityForSession(
      { agentName: 'codex-b', session: { settings: { edgeWorkspace: { primaryFolderId: 'railgrid', mode: 'worktree' } } } },
      [agentOnEdgeB],
      localProjectCatalogForEdges([edge]),
    )
    expect(resolved?.edgeName).toBe('edge-b')
    expect(resolved?.key).toBe('lp:LinuxServer:edge-b:folder:railgrid')

    // Non-git primary folder (even with a git sibling) defaults to 'direct' and isGitProject=false.
    const mixedEdge: EdgeServer = {
      kind: 'LinuxServer',
      metadata: { name: 'mixed' },
      spec: {
        folders: [
          { id: 'notes', path: '/notes', allowDirect: true },
          { id: 'repo', path: '/repo', allowDirect: true },
        ],
        folderSets: [
          { id: 'notes-and-repo', primaryFolderId: 'notes', additionalFolderIds: ['repo'] },
        ],
      },
      status: {
        folders: [
          { id: 'notes', path: '/notes', ready: true, isGitRepo: false, allowDirect: true },
          { id: 'repo', path: '/repo', ready: true, isGitRepo: true, allowDirect: true },
        ],
      },
    }
    const mixedCat = edgeFolderCatalogForAgent(
      { edges: { data: [mixedEdge] } } as unknown as AppStore,
      {
        metadata: { name: 'a' },
        spec: { displayName: 'A', runtime: { type: 'Harness', harness: { edgeRef: { kind: 'LinuxServer', name: 'mixed' }, harness: 'codex' } } },
      } as Agent,
    )!
    const mixedSet = mixedCat.projects.find(p => p.kind === 'set')!
    expect(mixedSet.isGitProject).toBe(false)
    expect(mixedSet.defaultMode).toBe('direct')
    expect(loadEdgeWorkspaceDefault('c1', mixedCat)).toBeNull()
    saveEdgeWorkspaceDefault('c1', 'mixed', { primaryFolderId: 'notes', mode: 'worktree' }, 'LinuxServer')
    expect(loadEdgeWorkspaceDefault('c1', mixedCat)).toEqual({ primaryFolderId: 'notes', mode: 'direct' })

    // Mixed set where non-git primary has a sibling with allowDirect=false must NOT default to disabled 'direct'.
    const blockedMixedEdge: EdgeServer = {
      kind: 'LinuxServer',
      metadata: { name: 'mixed-blocked' },
      spec: {
        folders: [
          { id: 'notes', path: '/notes', allowDirect: true },
          { id: 'repo', path: '/repo', allowDirect: false },
        ],
        folderSets: [
          { id: 'notes-repo', primaryFolderId: 'notes', additionalFolderIds: ['repo'] },
        ],
      },
      status: {
        folders: [
          { id: 'notes', path: '/notes', ready: true, isGitRepo: false, allowDirect: true },
          { id: 'repo', path: '/repo', ready: true, isGitRepo: true, allowDirect: false },
        ],
      },
    }
    const blockedCat = edgeFolderCatalogForAgent(
      { edges: { data: [blockedMixedEdge] } } as unknown as AppStore,
      {
        metadata: { name: 'a' },
        spec: { displayName: 'A', runtime: { type: 'Harness', harness: { edgeRef: { kind: 'LinuxServer', name: 'mixed-blocked' }, harness: 'codex' } } },
      } as Agent,
    )!
    const blockedSet = blockedCat.projects.find(p => p.kind === 'set')!
    expect(blockedSet.allowDirectAll).toBe(false)
    expect(blockedSet.defaultMode).toBe('worktree')
  })

  it('supports unified Hosted and Local Projects in EdgeWorkspaceTray', () => {
    expect(traySource).toContain('hostedProjects')
    expect(traySource).toContain('select-hosted-project')
    expect(traySource).toContain('select-local-project-on-edge')
    expect(traySource).toContain('Hosted Projects')
    expect(traySource).toContain('Local Projects')
    expect(traySource).toContain('Railgrid App')
    expect(traySource).toContain('New Project')
    expect(traySource).toContain('canCreateHostedProject')
    expect(traySource).toContain('allowHostedProjectSwitch: true')
    expect(traySource).toContain('ew-tray__gear')
  })

  it('uses unified Cloud + Local Create/Edit Project flow with runtime template selection in LocalProjectModal', () => {
    expect(localProjectModalSource).toContain('Create Project')
    expect(localProjectModalSource).toContain('Railgrid Cloud')
    expect(localProjectModalSource).toContain('data-cloud-project-name')
    expect(localProjectModalSource).toContain('data-cloud-template-field')
    expect(localProjectModalSource).toContain('setHostedProjectTemplate')
    expect(localProjectModalSource).toContain('created-hosted')
    expect(localProjectModalSource).toContain('Select Folder(s)')
    expect(localProjectModalSource).toContain('Add Folder')
    expect(localProjectModalSource).toContain('editingProject')
    expect(localProjectModalSource).toContain('removeProject')
    expect(localProjectModalSource).toContain('<FolderPathPickerModal')
    expect(folderPickerSource).toContain('data-folder-picker-ok')
    expect(folderPickerSource).not.toContain('>Add<')
  })

  it('shows the Railgrid Cloud / Local toggle without a catalog and renders an empty state with Connect an Edge link', () => {
    expect(localProjectModalSource).toContain('const showTargetSwitch = computed(() => !isEditing.value && Boolean(props.canCreateHosted))')
    expect(localProjectModalSource).toContain('v-if="showTargetSwitch"')
    expect(localProjectModalSource).not.toContain('v-if="showTargetSwitch && catalog"')
    expect(localProjectModalSource).toContain("catalog ? `Local · ${catalog.edgeName}` : 'Local'")
    expect(localProjectModalSource).toContain('data-local-edge-empty')
    expect(localProjectModalSource).toContain('data-connect-edge-link')
    expect(localProjectModalSource).toContain('No Edge connected')
    expect(localProjectModalSource).toContain('No Edge attached to this agent')
    expect(localProjectModalSource).toContain('connect a new Edge')
    expect(localProjectModalSource).toContain('emptyFallbackText')
    expect(localProjectModalSource).not.toContain('lp-empty__link--btn')
    expect(localProjectModalSource).toContain("emit('connect-edge', event)")
    expect(localProjectModalSource).toContain(':restore-focus-on-close="!closingForNavigate"')
    expect(localProjectModalSource).toContain('closingForNavigate.value = true')

    expect(traySource).toContain('connectEdgeHref?: string')
    expect(traySource).toContain('hasConnectedEdge?: boolean')
    expect(traySource).toContain("'connect-edge': [event: MouseEvent]")
    expect(traySource).toContain(':connect-edge-href="connectEdgeHref"')
    expect(traySource).toContain(':has-connected-edge="hasConnectedEdge"')
    expect(traySource).toContain('@connect-edge="emit(\'connect-edge\', $event)"')

    expect(chatSource).toContain("edgesPageHref(props.api.ctx, 'connect')")
    expect(chatSource).toContain('const hasConnectedEdge = computed(')
    expect(chatSource).toContain("followAddonLink(props.api.ctx, 'edges', 'connect', event)")
    expect(chatSource).toContain(':connect-edge-href="connectEdgeHref"')
    expect(chatSource).toContain(':has-connected-edge="hasConnectedEdge"')
    expect(chatSource).toContain('@connect-edge="openConnectEdge"')
  })

  it('ensures edges once when the tray appears and updates hasConnectedEdge reactively in AgentChat.vue', async () => {
    const hasConnectedBlock = chatSource.match(/const hasConnectedEdge = computed\(\(\) => \{[\s\S]*?\n\}\)/)?.[0]
    const watchBlock = chatSource.match(/watch\(showEdgeWorkspaceTray,[\s\S]*?\{ immediate: true \}\)/)?.[0]
    expect(hasConnectedBlock).toBeTruthy()
    expect(watchBlock).toBeTruthy()

    const mountWatcher = (opts: { show: boolean; loaded: boolean; loading: boolean; edges?: EdgeServer[] }) => {
      const revision = ref(0)
      const showEdgeWorkspaceTray = ref(opts.show)
      const ensure = vi.fn(async () => {})
      const props = {
        store: {
          edges: {
            loaded: opts.loaded,
            loading: opts.loading,
            data: opts.edges ?? [],
          },
          ensure,
        },
      }
      const hasConnectedEdge = new Function(
        'computed', 'watch', 'revision', 'showEdgeWorkspaceTray', 'props',
        `${hasConnectedBlock}\n${watchBlock}\nreturn hasConnectedEdge`,
      )(computed, watch, revision, showEdgeWorkspaceTray, props) as { value: boolean }
      return { revision, showEdgeWorkspaceTray, ensure, props, hasConnectedEdge }
    }

    // 1. Starts hidden -> does not call ensure; flipping true calls ensure(['edges']) once.
    const hidden = mountWatcher({ show: false, loaded: false, loading: false })
    expect(hidden.ensure).not.toHaveBeenCalled()
    hidden.showEdgeWorkspaceTray.value = true
    await nextTick()
    expect(hidden.ensure).toHaveBeenCalledTimes(1)
    expect(hidden.ensure).toHaveBeenCalledWith(['edges'])

    // 2. Starts visible and unloaded -> calls ensure(['edges']) immediately.
    const immediate = mountWatcher({ show: true, loaded: false, loading: false })
    expect(immediate.ensure).toHaveBeenCalledTimes(1)
    expect(immediate.ensure).toHaveBeenCalledWith(['edges'])

    // 3. Skips ensure while loading or already loaded.
    const loading = mountWatcher({ show: true, loaded: false, loading: true })
    expect(loading.ensure).not.toHaveBeenCalled()
    const loaded = mountWatcher({ show: true, loaded: true, loading: false })
    expect(loaded.ensure).not.toHaveBeenCalled()

    // 4. hasConnectedEdge flips from false to true once edges slice populates.
    expect(immediate.hasConnectedEdge.value).toBe(false)
    immediate.props.store.edges.data = [{ kind: 'LinuxServer', metadata: { name: 'dev-box' }, spec: {}, status: {} }]
    immediate.revision.value += 1
    expect(immediate.hasConnectedEdge.value).toBe(true)
  })

  it('supports includeUnready in edgeFolderCatalogForEdge with status precedence and trimmed/deduped additionalFolderIds', () => {
    const edge: EdgeServer = {
      kind: 'LinuxServer',
      metadata: { name: 'dev-box' },
      spec: {
        folders: [
          { id: 'main', displayName: 'Main', path: '/repos/main', allowDirect: true, defaultMode: 'direct' },
          { id: 'offline', displayName: 'Offline', path: '/repos/offline', allowDirect: true, defaultMode: 'direct' },
        ],
        folderSets: [
          {
            id: 'combo',
            displayName: 'Combo',
            primaryFolderId: 'main',
            additionalFolderIds: [' offline ', 'main', 'offline', '  '],
          },
        ],
      },
      status: {
        folders: [
          // Status explicitly denies direct editing even though spec says true.
          { id: 'main', path: '/repos/main', ready: true, isGitRepo: true, allowDirect: false, defaultMode: 'worktree' },
          // offline has no status entry at all -> falls back to spec.allowDirect (true).
        ],
      },
    }

    const readyOnly = edgeFolderCatalogForEdge(edge)
    expect(readyOnly.projects.map(p => `${p.kind}:${p.id}`)).toEqual(['folder:main'])

    const withUnready = edgeFolderCatalogForEdge(edge, { includeUnready: true })
    expect(withUnready.projects.map(p => `${p.kind}:${p.id}`)).toEqual([
      'set:combo',
      'folder:main',
      'folder:offline',
    ])
    const combo = withUnready.projects.find(p => p.kind === 'set' && p.id === 'combo')!
    expect(combo.additionalFolderIds).toEqual(['offline'])
    expect(combo.folders.map(f => f.id)).toEqual(['main', 'offline'])
    // Status allowDirect: false must win over spec allowDirect: true.
    expect(combo.allowDirectAll).toBe(false)
    expect(combo.directBlockerName).toBe('Main')
    expect(combo.defaultMode).toBe('worktree')

    const offline = withUnready.projects.find(p => p.kind === 'folder' && p.id === 'offline')!
    expect(offline.folders[0]?.ready).toBe(false)
    expect(offline.allowDirectAll).toBe(true)
    expect(offline.defaultMode).toBe('direct')
  })

  it('removes folders with cascade folder-set cleanup and formats 409 conflicts via shared helpers', () => {
    const spec = {
      folders: [
        { id: 'a', path: '/repos/a' },
        { id: 'b', path: '/repos/b' },
        { id: 'c', path: '/repos/c' },
      ],
      folderSets: [
        { id: 's-primary', primaryFolderId: 'a', additionalFolderIds: ['b'] },
        { id: 's-extra', primaryFolderId: 'b', additionalFolderIds: ['a'] },
        { id: 's-unrelated', primaryFolderId: 'b', additionalFolderIds: ['c'] },
      ],
    }

    const setResult = removeLocalProjectFromSpec(spec, { kind: 'set', id: 's-unrelated' })
    expect(setResult.folders.map(f => f.id)).toEqual(['a', 'b', 'c'])
    expect(setResult.folderSets.map(s => s.id)).toEqual(['s-primary', 's-extra'])
    expect(setResult.cascadeRemovedSetIds).toEqual([])

    const folderResult = removeLocalProjectFromSpec(spec, { kind: 'folder', id: 'a' })
    expect(folderResult.folders.map(f => f.id)).toEqual(['b', 'c'])
    expect(folderResult.folderSets.map(s => s.id)).toEqual(['s-unrelated'])
    expect(folderResult.cascadeRemovedSetIds).toEqual(['s-primary', 's-extra'])

    expect(formatEdgeMutationError(Object.assign(new Error('boom'), { status: 409 }), 'fallback')).toBe(EDGE_CONFLICT_RETRY_MESSAGE)
    expect(formatEdgeMutationError(new Error('custom error'), 'fallback')).toBe('custom error')
    expect(formatEdgeMutationError(new Error(''), 'fallback')).toBe('fallback')
    expect(formatEdgeMutationError('nope', 'fallback')).toBe('fallback')
  })

  it('creates a shared EdgeWorkspaceClient in agent-config with empty-agent browse guard and optional hosted creation', async () => {
    const api = {
      ctx: { cluster: 'c-1', fetch: vi.fn() },
      listAgentEdgeWorktrees: vi.fn(async () => ({ worktrees: [] })),
      listAgentEdgeBranches: vi.fn(async () => ({ folderId: 'f', branches: [] })),
      browseAgentEdgeFolders: vi.fn(async () => ({ roots: ['/'], path: '/', entries: [] })),
      updateEdgeLocalProjects: vi.fn(async () => {}),
    }
    const store = { refresh: vi.fn(async () => {}) }

    const localOnly = createAgentsEdgeWorkspaceClient(api as never, store)
    expect(localOnly.createHostedProject).toBeUndefined()
    expect(localOnly.listImportRepositories).toBeUndefined()
    expect(localOnly.listCodeConnections).toBeUndefined()
    expect(localOnly.registerExistingRepository).toBeUndefined()
    expect(localOnly.uploadHostedProjectFiles).toBeUndefined()
    expect(localOnly.refreshProjects).toBeUndefined()
    await expect(localOnly.browseFolders('')).rejects.toThrow(/No harness agent/)
    await localOnly.browseFolders('codex', '/repos')
    expect(api.browseAgentEdgeFolders).toHaveBeenCalledWith('codex', '/repos')
    await localOnly.refreshEdges()
    expect(store.refresh).toHaveBeenCalledWith('edges')

    const withHosted = createAgentsEdgeWorkspaceClient(api as never, store, { allowCreateHosted: true })
    expect(typeof withHosted.createHostedProject).toBe('function')
    expect(typeof withHosted.listImportRepositories).toBe('function')
    expect(typeof withHosted.listCodeConnections).toBe('function')
    expect(typeof withHosted.registerExistingRepository).toBe('function')
    expect(typeof withHosted.uploadHostedProjectFiles).toBe('function')
    expect(typeof withHosted.refreshProjects).toBe('function')
    await withHosted.refreshProjects?.()
    expect(store.refresh).toHaveBeenCalledWith('projects')
  })
})
