import { beforeEach, describe, expect, it } from 'vitest'
import {
  addCustomFolder,
  applyManualOrderToGroup,
  applyProjectGroupOrder,
  folderFromSession,
  groupAggregateThreads,
  groupAggregateThreadsByMode,
  mergeGroupKeysForManualOrder,
  mergeOrderedKeys,
  pruneProjectGroupOrder,
  pruneThreadManualOrder,
  readCustomFolders,
  readPinnedProjects,
  readProjectGroupOrder,
  readThreadManualOrder,
  removePinnedProject,
  removeThreadKeyFromManualOrder,
  reorderThreadKeys,
  resolveSessionFolder,
  setSessionFolderCache,
  sortAggregateThreads,
  togglePinnedProject,
  writePinnedProjects,
  writeProjectGroupOrder,
  writeThreadManualOrder,
  type AggregateThread,
} from './threadFolders'
import {
  DEFAULT_THREAD_SIDEBAR_PREFS,
  readThreadSidebarPrefs,
  writeThreadSidebarPrefs,
} from './threadSidebarPrefs'
import { latestSessionForProject, latestThreadForProject } from './projectAffinity'
import type { Session } from './types'

function session(id: string, settings?: Record<string, unknown>, project = ''): Session {
  return {
    id,
    title: `Thread ${id}`,
    createdAt: '2026-12-01T10:00:00Z',
    updatedAt: '2026-12-01T10:00:00Z',
    ...(project ? { metadata: { project } } : {}),
    ...(settings ? { settings } : {}),
  } as Session
}

function entry(id: string, opts: { agent?: string; settings?: Record<string, unknown>; project?: string } = {}): AggregateThread {
  const agent = opts.agent ?? 'helper'
  return {
    agentName: agent,
    agentDisplayName: agent,
    session: session(id, opts.settings, opts.project),
  }
}

describe('threadFolders', () => {
  beforeEach(() => {
    const store = new Map<string, string>()
    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      value: {
        getItem: (key: string) => store.get(key) ?? null,
        setItem: (key: string, value: string) => { store.set(key, value) },
        removeItem: (key: string) => { store.delete(key) },
      },
    })
  })

  it('extracts and caches session folders cleanly', () => {
    expect(folderFromSession({ settings: { folder: '  Incidents  ' } })).toBe('Incidents')
    expect(folderFromSession({ settings: { folder: '   ' } })).toBeNull()
    expect(folderFromSession(null)).toBeNull()

    const s = session('s-cache', { folder: 'Ops' })
    expect(resolveSessionFolder('c-cache', 'helper', s)).toBe('Ops')

    setSessionFolderCache('c-cache', 'helper', 's-cache', 'Security')
    expect(resolveSessionFolder('c-cache', 'helper', s)).toBe('Security')

    setSessionFolderCache('c-cache', 'helper', 's-cache', null)
    expect(resolveSessionFolder('c-cache', 'helper', s)).toBeNull()
  })

  it('persists custom folders per cluster and user without duplicates', () => {
    expect(readCustomFolders('c-1', 'u-1')).toEqual([])
    expect(addCustomFolder('c-1', 'u-1', 'Triage')).toEqual(['Triage'])
    expect(addCustomFolder('c-1', 'u-1', '  Triage ')).toEqual(['Triage'])
    expect(addCustomFolder('c-1', 'u-1', 'Infra')).toEqual(['Triage', 'Infra'])
    expect(readCustomFolders('c-1', 'u-1')).toEqual(['Triage', 'Infra'])
    expect(readCustomFolders('c-1', 'u-2')).toEqual([])
  })

  it('groups threads by projects first, then custom folders, then No project', () => {
    const items: AggregateThread[] = [
      entry('s-proj', { settings: { project: 'pto-tracker', folder: 'IgnoredWhenProjectSet' } }),
      entry('s-folder', { settings: { folder: 'Architecture' } }),
      entry('s-none', {}),
    ]

    const withoutEmpty = groupAggregateThreads(items, 'c-group', ['Architecture', 'EmptyFolder'])
    expect(withoutEmpty.map(g => [g.kind, g.label, g.items.map(i => i.session.id)])).toEqual([
      ['project', 'pto-tracker', ['s-proj']],
      ['folder', 'Architecture', ['s-folder']],
      ['none', 'No project', ['s-none']],
    ])

    const withEmpty = groupAggregateThreads(items, 'c-group', ['Architecture', 'EmptyFolder'], { includeEmptyFolders: true })
    expect(withEmpty.map(g => [g.kind, g.label, g.items.map(i => i.session.id)])).toEqual([
      ['project', 'pto-tracker', ['s-proj']],
      ['folder', 'Architecture', ['s-folder']],
      ['folder', 'EmptyFolder', []],
      ['none', 'No project', ['s-none']],
    ])
  })

  it('sorts aggregate threads by updated, created, or title', () => {
    const items: AggregateThread[] = [
      {
        agentName: 'helper',
        agentDisplayName: 'Helper',
        session: {
          ...session('s-1'),
          title: 'Zebra task',
          createdAt: '2026-12-03T10:00:00Z',
          updatedAt: '2026-12-03T10:00:00Z',
        },
      },
      {
        agentName: 'helper',
        agentDisplayName: 'Helper',
        session: {
          ...session('s-2'),
          title: 'alpha task',
          createdAt: '2026-12-02T10:00:00Z',
          updatedAt: '2026-12-05T10:00:00Z',
        },
      },
      {
        agentName: 'helper',
        agentDisplayName: 'Helper',
        session: {
          ...session('s-3'),
          title: 'Middle task',
          createdAt: '2026-12-04T10:00:00Z',
          updatedAt: '2026-12-04T10:00:00Z',
        },
      },
    ]

    expect(sortAggregateThreads(items, 'updated').map(e => e.session.id)).toEqual(['s-2', 's-3', 's-1'])
    expect(sortAggregateThreads(items, 'created').map(e => e.session.id)).toEqual(['s-3', 's-1', 's-2'])
    expect(sortAggregateThreads(items, 'title').map(e => e.session.id)).toEqual(['s-2', 's-3', 's-1'])
  })

  it('groups aggregate threads by agent or flat none mode', () => {
    const items: AggregateThread[] = [
      entry('s-1', { agent: 'z-agent' }),
      entry('s-2', { agent: 'a-agent' }),
      entry('s-3', { agent: 'z-agent' }),
    ]

    const byAgent = groupAggregateThreadsByMode(items, 'c-1', [], 'agent')
    expect(byAgent.map(g => [g.kind, g.label, g.items.map(i => i.session.id)])).toEqual([
      ['agent', 'a-agent', ['s-2']],
      ['agent', 'z-agent', ['s-1', 's-3']],
    ])

    const flat = groupAggregateThreadsByMode(items, 'c-1', [], 'none')
    expect(flat.map(g => [g.kind, g.items.map(i => i.session.id)])).toEqual([
      ['flat', ['s-1', 's-2', 's-3']],
    ])
    expect(groupAggregateThreadsByMode([], 'c-1', [], 'none')).toEqual([])

    const visItems: AggregateThread[] = [
      { agentName: 'helper', agentDisplayName: 'Helper', session: { ...session('v-1'), visibility: 'shared' } },
      { agentName: 'helper', agentDisplayName: 'Helper', session: { ...session('v-2'), visibility: 'private' } },
      { agentName: 'helper', agentDisplayName: 'Helper', session: { ...session('v-3'), visibility: 'shared' } },
    ]
    const byVisibility = groupAggregateThreadsByMode(visItems, 'c-1', [], 'visibility')
    expect(byVisibility.map(g => [g.kind, g.visibility, g.label, g.items.map(i => i.session.id)])).toEqual([
      ['visibility', 'private', 'Private', ['v-2']],
      ['visibility', 'shared', 'Shared with workspace', ['v-1', 'v-3']],
    ])
  })

  it('reads, validates, and persists thread sidebar preferences', () => {
    expect(DEFAULT_THREAD_SIDEBAR_PREFS.showProviderIcon).toBe(false)
    expect(readThreadSidebarPrefs('c-prefs', 'u-1')).toEqual(DEFAULT_THREAD_SIDEBAR_PREFS)
    writeThreadSidebarPrefs('c-prefs', 'u-1', {
      groupBy: 'agent',
      sortBy: 'title',
      subtitle: 'project',
      showProviderIcon: false,
      showTimestamp: false,
    })
    expect(readThreadSidebarPrefs('c-prefs', 'u-1')).toEqual({
      groupBy: 'agent',
      sortBy: 'title',
      subtitle: 'project',
      showProviderIcon: false,
      showTimestamp: false,
    })

    writeThreadSidebarPrefs('c-prefs', 'u-1', {
      groupBy: 'project',
      sortBy: 'manual',
      subtitle: 'agent',
      showProviderIcon: true,
      showTimestamp: true,
    })
    expect(readThreadSidebarPrefs('c-prefs', 'u-1').sortBy).toBe('manual')
  })

  it('reorders thread keys, persists manual group order, and places new unordered threads first', () => {
    expect(reorderThreadKeys(['a:1', 'a:2', 'a:3'], 'a:3', 'a:1', 'before')).toEqual(['a:3', 'a:1', 'a:2'])
    expect(reorderThreadKeys(['a:1', 'a:2', 'a:3'], 'a:1', 'a:2', 'after')).toEqual(['a:2', 'a:1', 'a:3'])
    expect(reorderThreadKeys(['a:1', 'a:2'], 'b:9', 'a:2', 'before')).toEqual(['a:1', 'b:9', 'a:2'])

    writeThreadManualOrder('c-order', 'u-1', { 'f:Work': ['helper:2', 'helper:1'] })
    expect(readThreadManualOrder('c-order', 'u-1')).toEqual({ 'f:Work': ['helper:2', 'helper:1'] })

    const items: AggregateThread[] = [
      entry('1', { settings: { folder: 'Work' } }),
      entry('2', { settings: { folder: 'Work' } }),
      entry('3', { settings: { folder: 'Work' } }),
    ]
    const ordered = applyManualOrderToGroup(items, ['helper:2', 'helper:1'])
    expect(ordered.map(e => e.session.id)).toEqual(['3', '2', '1'])

    const grouped = groupAggregateThreadsByMode(items, 'c-order', ['Work'], 'project', {
      sortBy: 'manual',
      manualOrder: { 'f:Work': ['helper:2', 'helper:1'] },
    })
    expect(grouped[0]?.items.map(e => e.session.id)).toEqual(['3', '2', '1'])

    // Hidden/filtered-out keys stay in their saved manual positions when sorting in manual mode,
    // and follow visible items when adopting order from another sort mode.
    expect(
      mergeGroupKeysForManualOrder(['helper:1', 'helper:3'], ['helper:2', 'helper:1'], true),
    ).toEqual(['helper:3', 'helper:2', 'helper:1'])
    expect(
      mergeGroupKeysForManualOrder(['helper:1', 'helper:3'], ['helper:2', 'helper:1'], false),
    ).toEqual(['helper:1', 'helper:3', 'helper:2'])

    const removed = removeThreadKeyFromManualOrder(
      { 'f:Work': ['helper:2', 'helper:1'], 'f:OnlyOne': ['helper:1'] },
      'helper:1',
    )
    expect(removed).toEqual({
      order: { 'f:Work': ['helper:2'] },
      changed: true,
    })

    const pruned = pruneThreadManualOrder(
      {
        'f:Work': ['helper:2', 'helper:deleted', 'helper:1'],
        'f:DeletedFolder': ['helper:9'],
      },
      new Map([['f:Work', new Set(['helper:1', 'helper:2'])]]),
    )
    expect(pruned).toEqual({
      order: { 'f:Work': ['helper:2', 'helper:1'] },
      changed: true,
    })

    writeThreadManualOrder('c-order', 'u-1', {})
    expect(readThreadManualOrder('c-order', 'u-1')).toEqual({})
    expect(globalThis.localStorage.getItem('railgrid:agents:threads:manual-order:c-order:u-1')).toBeNull()
  })

  it('enforces strict 0..1 sidebar home and never duplicates legacy projects or touchedProjects across folders', () => {
    const items: AggregateThread[] = [
      entry('chat-legacy-multi', {
        settings: {
          project: 'chicago-weather-hub',
          projects: ['chicago-weather-hub', 'chicago-weather', 'bob-loblaw-app'],
          touchedProjects: ['chicago-weather'],
        },
      }),
      entry('chat-unscoped-touched', {
        settings: {
          touchedProjects: ['bob-loblaw-app'],
        },
      }),
      entry('chat-folder-touched', {
        settings: {
          folder: 'Research',
          touchedProjects: ['chicago-weather'],
        },
      }),
    ]

    const grouped = groupAggregateThreads(items, 'c-multi', ['Research'], {
      includeEmptyFolders: true,
      workspaceProjects: ['bob-loblaw-app', 'chicago-weather', 'chicago-weather-hub'],
    })
    expect(grouped.map(g => [g.kind, g.label, g.items.map(i => i.session.id)])).toEqual([
      ['project', 'bob-loblaw-app', []],
      ['project', 'chicago-weather', []],
      ['project', 'chicago-weather-hub', ['chat-legacy-multi']],
      ['folder', 'Research', ['chat-folder-touched']],
      ['none', 'No project', ['chat-unscoped-touched']],
    ])
  })

  it('groups edgeWorkspace threads as local-project between hosted projects and folders', () => {
    const items: AggregateThread[] = [
      entry('s-hosted', { settings: { project: 'my-app' } }),
      entry('s-local', { settings: { edgeWorkspace: { primaryFolderId: 'railgrid', mode: 'worktree' } } }),
      entry('s-folder', { settings: { folder: 'Notes' } }),
      entry('s-none'),
    ]
    const resolveLocalProject = (item: AggregateThread) => {
      const ew = (item.session.settings as { edgeWorkspace?: { primaryFolderId?: string } } | undefined)?.edgeWorkspace
      if (!ew?.primaryFolderId) return null
      return {
        key: `lp:dev-server:${ew.primaryFolderId}`,
        projectId: ew.primaryFolderId,
        displayName: 'Railgrid',
        edgeName: 'dev-server',
        isSet: false,
      }
    }

    const withEmpty = groupAggregateThreads(items, 'c-local', ['Notes'], {
      includeEmptyFolders: true,
      workspaceProjects: ['my-app'],
      localProjects: [
        { key: 'lp:dev-server:railgrid', id: 'railgrid', displayName: 'Railgrid', edgeName: 'dev-server' },
        { key: 'lp:dev-server:providers', id: 'providers', displayName: 'Providers', edgeName: 'dev-server' },
      ],
      resolveLocalProject,
    })
    expect(withEmpty.map(g => [g.kind, g.label, g.items.map(i => i.session.id)])).toEqual([
      ['project', 'my-app', ['s-hosted']],
      ['local-project', 'Providers', []],
      ['local-project', 'Railgrid', ['s-local']],
      ['folder', 'Notes', ['s-folder']],
      ['none', 'No project', ['s-none']],
    ])

    const withoutEmpty = groupAggregateThreads(items, 'c-local', ['Notes'], {
      includeEmptyFolders: false,
      localProjects: [
        { key: 'lp:dev-server:providers', id: 'providers', displayName: 'Providers', edgeName: 'dev-server' },
      ],
      resolveLocalProject,
    })
    expect(withoutEmpty.map(g => [g.kind, g.label, g.items.map(i => i.session.id)])).toEqual([
      ['project', 'my-app', ['s-hosted']],
      ['local-project', 'Railgrid', ['s-local']],
      ['folder', 'Notes', ['s-folder']],
      ['none', 'No project', ['s-none']],
    ])
  })

  it('marks removed cloud and local projects and sorts them below live projects when snapshots are known', () => {
    const items: AggregateThread[] = [
      entry('s-old-cloud', { settings: { project: 'aaa-deleted' } }),
      entry('s-live-cloud', { settings: { project: 'zzz-live' } }),
      entry('s-old-local', { settings: { edgeWorkspace: { primaryFolderId: 'gone-repo', mode: 'worktree' } } }),
      entry('s-live-local', { settings: { edgeWorkspace: { primaryFolderId: 'railgrid', mode: 'worktree' } } }),
      entry('s-folder', { settings: { folder: 'Notes' } }),
      entry('s-none'),
    ]
    const resolveLocalProject = (item: AggregateThread) => {
      const ew = (item.session.settings as { edgeWorkspace?: { primaryFolderId?: string } } | undefined)?.edgeWorkspace
      if (!ew?.primaryFolderId) return null
      return {
        key: `lp:dev-server:${ew.primaryFolderId}`,
        projectId: ew.primaryFolderId,
        displayName: ew.primaryFolderId === 'railgrid' ? 'Railgrid' : 'Gone Repo',
        edgeName: 'dev-server',
      }
    }

    const known = groupAggregateThreads(items, 'c-removed', ['Notes'], {
      includeEmptyFolders: true,
      workspaceProjects: ['zzz-live'],
      workspaceProjectsKnown: true,
      localProjects: [
        { key: 'lp:dev-server:railgrid', id: 'railgrid', displayName: 'Railgrid', edgeName: 'dev-server' },
      ],
      localProjectsKnown: true,
      resolveLocalProject,
    })
    expect(known.map(g => [g.kind, g.label, Boolean(g.removed), g.items.map(i => i.session.id)])).toEqual([
      ['project', 'zzz-live', false, ['s-live-cloud']],
      ['local-project', 'Railgrid', false, ['s-live-local']],
      ['project', 'aaa-deleted', true, ['s-old-cloud']],
      ['local-project', 'Gone Repo', true, ['s-old-local']],
      ['folder', 'Notes', false, ['s-folder']],
      ['none', 'No project', false, ['s-none']],
    ])
    expect('removed' in known[0]!).toBe(false)
    expect('removed' in known[1]!).toBe(false)

    // While snapshots are not yet known, never flag project groups as removed.
    const unknown = groupAggregateThreads(items, 'c-removed', ['Notes'], {
      includeEmptyFolders: true,
      workspaceProjects: [],
      workspaceProjectsKnown: false,
      localProjects: [],
      localProjectsKnown: false,
      resolveLocalProject,
    })
    expect(unknown.every(g => !g.removed)).toBe(true)
    expect(unknown.map(g => [g.kind, g.label])).toEqual([
      ['project', 'aaa-deleted'],
      ['project', 'zzz-live'],
      ['local-project', 'Gone Repo'],
      ['local-project', 'Railgrid'],
      ['folder', 'Notes'],
      ['none', 'No project'],
    ])
  })

  it('persists, toggles, deduplicates, and removes pinned projects scoped by cluster and user', () => {
    expect(readPinnedProjects('c-pin', 'u-1')).toEqual([])

    const first = togglePinnedProject('c-pin', 'u-1', 'p:alpha', [])
    expect(first).toEqual(['p:alpha'])
    expect(readPinnedProjects('c-pin', 'u-1')).toEqual(['p:alpha'])
    expect(readPinnedProjects('c-pin', 'u-2')).toEqual([])
    expect(readPinnedProjects('c-other', 'u-1')).toEqual([])

    const second = togglePinnedProject('c-pin', 'u-1', '  lp:LinuxServer:dev:folder:railgrid  ', first)
    expect(second).toEqual(['lp:LinuxServer:dev:folder:railgrid', 'p:alpha'])
    expect(readPinnedProjects('c-pin', 'u-1')).toEqual(['lp:LinuxServer:dev:folder:railgrid', 'p:alpha'])

    // Duplicates are deduplicated cleanly when written.
    writePinnedProjects('c-pin', 'u-1', ['p:alpha', 'p:alpha', '  ', 'p:beta'])
    expect(readPinnedProjects('c-pin', 'u-1')).toEqual(['p:alpha', 'p:beta'])

    // Toggling an existing key unpins it.
    const unpinned = togglePinnedProject('c-pin', 'u-1', 'p:alpha', ['p:alpha', 'p:beta'])
    expect(unpinned).toEqual(['p:beta'])
    expect(readPinnedProjects('c-pin', 'u-1')).toEqual(['p:beta'])

    // Removing the last key clears localStorage entry.
    const emptied = removePinnedProject('c-pin', 'u-1', 'p:beta', unpinned)
    expect(emptied).toEqual([])
    expect(localStorage.getItem('railgrid:agents:threads:pinned-projects:c-pin:u-1')).toBeNull()

    // Removing a missing key is a no-op.
    expect(removePinnedProject('c-pin', 'u-1', 'p:missing', ['p:beta'])).toEqual(['p:beta'])
  })

  it('sorts pinned live hosted and local projects first in pin order without disturbing removed groups, folders, or ungrouped', () => {
    const items: AggregateThread[] = [
      entry('s-c1', { settings: { project: 'alpha' } }),
      entry('s-c2', { settings: { project: 'zebra' } }),
      entry('s-l1', { settings: { edgeWorkspace: { primaryFolderId: 'railgrid' } } }),
      entry('s-l2', { settings: { edgeWorkspace: { primaryFolderId: 'aaa-local' } } }),
      entry('s-old', { settings: { project: 'deleted-app' } }),
      entry('s-folder', { settings: { folder: 'Notes' } }),
      entry('s-none'),
    ]
    const resolveLocalProject = (item: AggregateThread) => {
      const ew = (item.session.settings as { edgeWorkspace?: { primaryFolderId?: string } } | undefined)?.edgeWorkspace
      if (!ew?.primaryFolderId) return null
      return {
        key: `lp:LinuxServer:dev:folder:${ew.primaryFolderId}`,
        projectId: ew.primaryFolderId,
        displayName: ew.primaryFolderId === 'railgrid' ? 'Railgrid' : 'AAA Local',
        edgeName: 'dev',
      }
    }

    const opts = {
      includeEmptyFolders: true,
      workspaceProjects: ['alpha', 'zebra'],
      workspaceProjectsKnown: true,
      localProjects: [
        { key: 'lp:LinuxServer:dev:folder:railgrid', id: 'railgrid', displayName: 'Railgrid', edgeName: 'dev' },
        { key: 'lp:LinuxServer:dev:folder:aaa-local', id: 'aaa-local', displayName: 'AAA Local', edgeName: 'dev' },
      ],
      localProjectsKnown: true,
      resolveLocalProject,
      pinnedProjectKeys: ['lp:LinuxServer:dev:folder:railgrid', 'p:zebra', 'p:deleted-app'],
    }

    const grouped = groupAggregateThreads(items, 'c-pin-sort', ['Notes'], opts)
    expect(grouped.map(g => [g.kind, g.label, Boolean(g.removed)])).toEqual([
      ['local-project', 'Railgrid', false],
      ['project', 'zebra', false],
      ['project', 'alpha', false],
      ['local-project', 'AAA Local', false],
      ['project', 'deleted-app', true],
      ['folder', 'Notes', false],
      ['none', 'No project', false],
    ])

    const byMode = groupAggregateThreadsByMode(items, 'c-pin-sort', ['Notes'], 'project', opts)
    expect(byMode.map(g => g.key)).toEqual(grouped.map(g => g.key))

    // Empty pinnedProjectKeys leaves default order unchanged.
    const unpinned = groupAggregateThreads(items, 'c-pin-sort', ['Notes'], { ...opts, pinnedProjectKeys: [] })
    expect(unpinned.map(g => [g.kind, g.label, Boolean(g.removed)])).toEqual([
      ['project', 'alpha', false],
      ['project', 'zebra', false],
      ['local-project', 'AAA Local', false],
      ['local-project', 'Railgrid', false],
      ['project', 'deleted-app', true],
      ['folder', 'Notes', false],
      ['none', 'No project', false],
    ])
  })

  it('reads, writes, merges, prunes, reorders, and applies project group order alongside pinned projects', () => {
    expect(readProjectGroupOrder('c-proj', 'u-1')).toEqual([])
    writeProjectGroupOrder('c-proj', 'u-1', [' p:zeta ', 'lp:edge:alpha', 'p:zeta', ''])
    expect(readProjectGroupOrder('c-proj', 'u-1')).toEqual(['p:zeta', 'lp:edge:alpha'])
    expect(readProjectGroupOrder('c-proj', 'u-2')).toEqual([])
    expect(readProjectGroupOrder('c-other', 'u-1')).toEqual([])

    globalThis.localStorage.setItem('railgrid:agents:threads:project-order:c-bad:u-1', '{not json')
    expect(readProjectGroupOrder('c-bad', 'u-1')).toEqual([])

    writeProjectGroupOrder('c-proj', 'u-1', [])
    expect(globalThis.localStorage.getItem('railgrid:agents:threads:project-order:c-proj:u-1')).toBeNull()

    expect(reorderThreadKeys(['p:a', 'p:b', 'p:c'], 'p:c', 'p:a', 'before')).toEqual(['p:c', 'p:a', 'p:b'])
    expect(reorderThreadKeys(['p:a', 'p:b', 'p:c'], 'p:a', 'p:b', 'after')).toEqual(['p:b', 'p:a', 'p:c'])

    expect(mergeOrderedKeys(['p:b', 'p:a'], ['p:a', 'p:c', 'p:new'])).toEqual(['p:b', 'p:a', 'p:c', 'p:new'])
    expect(mergeOrderedKeys(['p:a', 'p:b', 'p:c'], [])).toEqual(['p:a', 'p:b', 'p:c'])

    expect(pruneProjectGroupOrder(['p:a', 'p:gone', 'p:b'], new Set(['p:a', 'p:b']))).toEqual({
      order: ['p:a', 'p:b'],
      changed: true,
    })
    expect(pruneProjectGroupOrder(['p:a', 'p:b'], new Set(['p:a', 'p:b']))).toEqual({
      order: ['p:a', 'p:b'],
      changed: false,
    })
    expect(pruneProjectGroupOrder([], new Set(['p:a']))).toEqual({
      order: [],
      changed: false,
    })

    const sampleGroups = [
      { key: 'p:alpha', kind: 'project' as const, label: 'alpha', items: [] },
      { key: 'p:beta', kind: 'project' as const, label: 'beta', items: [] },
      { key: 'lp:dev:railgrid', kind: 'local-project' as const, label: 'Railgrid', items: [] },
    ]
    expect(applyProjectGroupOrder(sampleGroups, ['lp:dev:railgrid', 'p:beta']).map(g => g.key)).toEqual([
      'lp:dev:railgrid',
      'p:beta',
      'p:alpha',
    ])

    const items: AggregateThread[] = [
      entry('s-alpha', { settings: { project: 'alpha' } }),
      entry('s-beta', { settings: { project: 'beta' } }),
      entry('s-pinned-a', { settings: { project: 'pinned-a' } }),
      entry('s-pinned-b', { settings: { project: 'pinned-b' } }),
      entry('s-removed', { settings: { project: 'aaa-removed' } }),
      entry('s-local', { settings: { edgeWorkspace: { primaryFolderId: 'railgrid', mode: 'worktree' } } }),
      entry('s-folder', { settings: { folder: 'Notes' } }),
      entry('s-none'),
    ]
    const resolveLocalProject = (item: AggregateThread) => {
      const ew = (item.session.settings as { edgeWorkspace?: { primaryFolderId?: string } } | undefined)?.edgeWorkspace
      if (!ew?.primaryFolderId) return null
      return {
        key: `lp:dev:${ew.primaryFolderId}`,
        projectId: ew.primaryFolderId,
        displayName: 'Railgrid',
        edgeName: 'dev',
      }
    }

    const grouped = groupAggregateThreads(items, 'c-proj', ['Notes'], {
      includeEmptyFolders: true,
      workspaceProjects: ['alpha', 'beta', 'gamma-new', 'pinned-a', 'pinned-b'],
      workspaceProjectsKnown: true,
      localProjects: [
        { key: 'lp:dev:railgrid', id: 'railgrid', displayName: 'Railgrid', edgeName: 'dev' },
      ],
      localProjectsKnown: true,
      resolveLocalProject,
      pinnedProjectKeys: ['p:pinned-b', 'p:pinned-a'],
      projectOrder: ['lp:dev:railgrid', 'p:beta', 'p:alpha'],
    })
    expect(grouped.map(g => [g.kind, g.key, Boolean(g.removed)])).toEqual([
      ['project', 'p:pinned-b', false],
      ['project', 'p:pinned-a', false],
      ['local-project', 'lp:dev:railgrid', false],
      ['project', 'p:beta', false],
      ['project', 'p:alpha', false],
      ['project', 'p:gamma-new', false],
      ['project', 'p:aaa-removed', true],
      ['folder', 'f:Notes', false],
      ['none', '__none__', false],
    ])

    // Non-project grouping modes ignore projectOrder.
    const byAgent = groupAggregateThreadsByMode(
      [entry('a-1', { agent: 'z-agent' }), entry('a-2', { agent: 'a-agent' })],
      'c-proj',
      [],
      'agent',
      { projectOrder: ['a:z-agent', 'a:a-agent'] },
    )
    expect(byAgent.map(g => g.key)).toEqual(['a:a-agent', 'a:z-agent'])

    const byVis = groupAggregateThreadsByMode(
      [
        { agentName: 'helper', agentDisplayName: 'Helper', session: { ...session('v-1'), visibility: 'shared' } },
        { agentName: 'helper', agentDisplayName: 'Helper', session: { ...session('v-2'), visibility: 'private' } },
      ],
      'c-proj',
      [],
      'visibility',
      { projectOrder: ['v:shared', 'v:private'] },
    )
    expect(byVis.map(g => g.key)).toEqual(['v:private', 'v:shared'])

    const flat = groupAggregateThreadsByMode(
      [entry('n-1')],
      'c-proj',
      [],
      'none',
      { projectOrder: ['p:beta'] },
    )
    expect(flat.map(g => g.key)).toEqual(['__flat__'])
  })

  it('orders RFC3339Nano timestamps chronologically with and without fractional seconds', () => {
    const wholeSecond: AggregateThread = {
      agentName: 'helper',
      agentDisplayName: 'Helper',
      session: {
        ...session('s-whole'),
        title: 'Same Title',
        createdAt: '2026-12-26T01:27:32Z',
        updatedAt: '2026-12-26T01:27:32Z',
      },
    }
    const halfSecond: AggregateThread = {
      agentName: 'helper',
      agentDisplayName: 'Helper',
      session: {
        ...session('s-half'),
        title: 'Same Title',
        createdAt: '2026-12-26T01:27:32.5Z',
        updatedAt: '2026-12-26T01:27:32.5Z',
      },
    }
    const nanoLater: AggregateThread = {
      agentName: 'helper',
      agentDisplayName: 'Helper',
      session: {
        ...session('s-nano'),
        title: 'Same Title',
        createdAt: '2026-12-26T01:27:32.5000001Z',
        updatedAt: '2026-12-26T01:27:32.5000001Z',
      },
    }
    const offsetEarlier: AggregateThread = {
      agentName: 'helper',
      agentDisplayName: 'Helper',
      session: {
        ...session('s-offset'),
        title: 'Same Title',
        createdAt: '2026-12-26T02:27:31.9+01:00',
        updatedAt: '2026-12-26T02:27:31.9+01:00',
      },
    }

    const input = [offsetEarlier, wholeSecond, halfSecond, nanoLater]
    expect(sortAggregateThreads(input, 'updated').map(e => e.session.id)).toEqual([
      's-nano', 's-half', 's-whole', 's-offset',
    ])
    expect(sortAggregateThreads(input, 'created').map(e => e.session.id)).toEqual([
      's-nano', 's-half', 's-whole', 's-offset',
    ])
    expect(sortAggregateThreads(input, 'title').map(e => e.session.id)).toEqual([
      's-nano', 's-half', 's-whole', 's-offset',
    ])

    // projectAffinity selectors also respect RFC3339Nano timestamps within the same second.
    const projEntries: AggregateThread[] = [
      { ...wholeSecond, session: { ...wholeSecond.session, settings: { project: 'alpha' } } },
      { ...halfSecond, session: { ...halfSecond.session, settings: { project: 'alpha' } } },
    ]
    expect(latestThreadForProject('alpha', projEntries, () => 'alpha')?.session.id).toBe('s-half')
    expect(
      latestSessionForProject('c-nano', 'helper', 'alpha', projEntries.map(e => e.session)),
    ).toBe('s-half')
  })
})
