import { beforeEach, describe, expect, it } from 'vitest'
import {
  addCustomFolder,
  folderFromSession,
  groupAggregateThreads,
  groupAggregateThreadsByMode,
  readCustomFolders,
  resolveSessionFolder,
  setSessionFolderCache,
  sortAggregateThreads,
  type AggregateThread,
} from './threadFolders'
import {
  DEFAULT_THREAD_SIDEBAR_PREFS,
  readThreadSidebarPrefs,
  writeThreadSidebarPrefs,
} from './threadSidebarPrefs'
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
  })

  it('reads, validates, and persists thread sidebar preferences', () => {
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
  })
})
