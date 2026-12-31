import { describe, expect, it } from 'vitest'
import {
  BUILD_SKILL_PRIMED_DRAFT,
  NEW_PROJECT_PRIMED_DRAFT,
  clearSessionProjectCache,
  getSessionProjectCache,
  hasNewProjectDraftHandoff,
  isProjectMutationToolItem,
  isSessionProjectUnlinked,
  latestSessionForProject,
  latestThreadForProject,
  normalizeProjectList,
  offerAgentDraftHandoff,
  offerNewProjectDraftHandoff,
  offerPendingProjectHandoff,
  projectFromSession,
  resolveSessionProject,
  setSessionProjectCache,
  settleSessionUnlinkCache,
  syncSessionProjectFromServer,
  takeAgentDraftHandoff,
  takeNewProjectDraftHandoff,
  takePendingProjectHandoff,
  takePendingProjectTabHandoff,
  touchedProjectsFromSession,
} from './projectAffinity'

describe('projectAffinity', () => {
  it('reads strict 0..1 home project from Session.settings.project and ignores legacy projects / touchedProjects', () => {
    expect(projectFromSession(null)).toBeNull()
    expect(projectFromSession({ settings: {} })).toBeNull()
    expect(projectFromSession({ settings: { project: ' todo-app ' } })).toBe('todo-app')
    expect(projectFromSession({ settings: { projects: ['legacy-a', 'legacy-b'] } })).toBeNull()
    expect(projectFromSession({ settings: { touchedProjects: ['touched-a'] } })).toBeNull()
    expect(projectFromSession({ settings: { project: 'todo-app', projectUnlinked: true } })).toBeNull()
  })

  it('reads touchedProjects strictly from Session.settings.touchedProjects and ignores legacy projects', () => {
    expect(touchedProjectsFromSession(null)).toEqual([])
    expect(touchedProjectsFromSession({ settings: { project: 'a', projects: ['a', 'b', 'c'] } })).toEqual([])
    expect(touchedProjectsFromSession({
      settings: {
        project: 'a',
        projects: ['legacy-read'],
        touchedProjects: [' chicago-weather-hub ', '', 'chicago-weather', 'chicago-weather-hub'],
      },
    })).toEqual(['chicago-weather-hub', 'chicago-weather'])
  })

  it('identifies project-mutating tool items for UI refresh while ignoring read-only calls and schema file reads', () => {
    expect(isProjectMutationToolItem({
      type: 'tool_call',
      status: 'completed',
      data: { name: 'apps__create_project' },
    })).toBe(true)

    expect(isProjectMutationToolItem({
      type: 'tool_call',
      status: 'completed',
      data: { name: 'platform: apps__write_file' },
    })).toBe(true)

    expect(isProjectMutationToolItem({
      type: 'tool_call',
      status: 'completed',
      data: { name: 'MCP Tool apps__select_project_template' },
    })).toBe(true)

    expect(isProjectMutationToolItem({
      type: 'tool_call',
      status: 'completed',
      data: { name: 'mcp__platform__apps__edit_file' },
    })).toBe(true)

    expect(isProjectMutationToolItem({
      type: 'tool_call',
      status: 'in_progress',
      data: { name: 'apps__create_project' },
    })).toBe(false)

    expect(isProjectMutationToolItem({
      type: 'tool_call',
      status: 'completed',
      data: { name: 'apps__create_project', error: true },
    })).toBe(false)

    expect(isProjectMutationToolItem({
      type: 'tool_call',
      status: 'completed',
      data: { name: 'apps__write_file', error: 'conflict' },
    })).toBe(false)

    for (const readTool of [
      'apps__list_projects',
      'apps__get_project',
      'apps__list_files',
      'apps__read_file',
      'apps__development_status',
      'apps__development_logs',
      'apps__list_checkpoints',
      'MCP Tool apps__get_project',
      'File ../../../../antigravity-home/.gemini/antigravity-cli/mcp/platform/apps__create_project.json',
    ]) {
      expect(isProjectMutationToolItem({
        type: 'tool_call',
        status: 'completed',
        data: { name: readTool },
      })).toBe(false)
    }
  })

  it('picks latest session for a project strictly by home project, skipping side-questions, hidden sessions, and touchedProjects', () => {
    setSessionProjectCache('c1', 'assistant', 's2', 'todo-app')
    const latest = latestSessionForProject('c1', 'assistant', 'todo-app', [
      { id: 's1', updatedAt: '2026-12-09T10:00:00Z', settings: { project: 'todo-app' } },
      { id: 's2', updatedAt: '2026-12-09T12:00:00Z' },
      { id: 'sq-newer', updatedAt: '2026-12-10T12:00:00Z', settings: { kind: 'side-question', project: 'todo-app', parentSessionId: 's2' } },
      { id: 'touched-newer', updatedAt: '2026-12-11T12:00:00Z', settings: { touchedProjects: ['todo-app'], projects: ['todo-app'] } },
    ])
    expect(latest).toBe('s2')

    expect(latestSessionForProject('c1', 'assistant', 'todo-app', [
      { id: 'sq-only', updatedAt: '2026-12-10T12:00:00Z', settings: { kind: 'side-question', project: 'todo-app', parentSessionId: 's2' } },
    ])).toBeNull()

    expect(latestSessionForProject('c1', 'assistant', 'todo-app', [
      { id: 's1', updatedAt: '2026-12-09T10:00:00Z', settings: { project: 'todo-app' } },
      { id: 'hidden-newer', updatedAt: '2026-12-10T12:00:00Z', settings: { project: 'todo-app', hidden: true } },
    ])).toBe('s1')
  })

  it('offers a one-shot primed draft for new projects with trailing space per cluster', () => {
    expect(NEW_PROJECT_PRIMED_DRAFT).toBe('Create a new project ')
    offerNewProjectDraftHandoff('c1')
    expect(hasNewProjectDraftHandoff('c1')).toBe(true)
    expect(hasNewProjectDraftHandoff('c2')).toBe(false)
    expect(takeNewProjectDraftHandoff('c2')).toBeUndefined()
    expect(takeNewProjectDraftHandoff('c1')).toBe('Create a new project ')
    expect(hasNewProjectDraftHandoff('c1')).toBe(false)
    expect(takeNewProjectDraftHandoff('c1')).toBeUndefined()
  })

  it('offers and consumes one-shot primed draft scoped to cluster and agent', () => {
    offerAgentDraftHandoff('c1', 'antigravity', BUILD_SKILL_PRIMED_DRAFT)
    expect(takeAgentDraftHandoff('c2', 'antigravity')).toBeUndefined()
    expect(takeAgentDraftHandoff('c1', 'other-agent')).toBeUndefined()
    expect(takeAgentDraftHandoff('c1', 'antigravity')).toBe(BUILD_SKILL_PRIMED_DRAFT)
    expect(takeAgentDraftHandoff('c1', 'antigravity')).toBeUndefined()
  })

  it('writes an explicit cleared tombstone on unlink so stale session.settings.project is overridden', () => {
    setSessionProjectCache('c1', 'assistant', 's-unlink', 'todo-app')
    expect(resolveSessionProject('c1', 'assistant', { id: 's-unlink', settings: { project: 'todo-app' } })).toBe('todo-app')

    setSessionProjectCache('c1', 'assistant', 's-unlink', null)
    expect(getSessionProjectCache('c1', 'assistant', 's-unlink')).toBeNull()
    expect(resolveSessionProject('c1', 'assistant', { id: 's-unlink', settings: { project: 'todo-app' } })).toBeNull()
  })

  it('offers and consumes one-shot pending project handoff per cluster', () => {
    offerPendingProjectHandoff('c1', 'pto-tracker')
    expect(takePendingProjectHandoff('c2')).toBeUndefined()
    expect(takePendingProjectHandoff('c1')).toBe('pto-tracker')
    expect(takePendingProjectHandoff('c1')).toBeUndefined()
    expect(takePendingProjectTabHandoff('c1')).toBeUndefined()

    offerPendingProjectHandoff('c1', 'billing-ui', { initialTab: 'code' })
    expect(takePendingProjectTabHandoff('c2')).toBeUndefined()
    expect(takePendingProjectHandoff('c1')).toBe('billing-ui')
    expect(takePendingProjectTabHandoff('c1')).toBe('code')
    expect(takePendingProjectTabHandoff('c1')).toBeUndefined()
  })

  it('tracks explicit projectUnlinked state and preserves unlink tombstones across stale server syncs', () => {
    expect(projectFromSession({ settings: { project: 'todo-app', projectUnlinked: true } })).toBeNull()
    expect(isSessionProjectUnlinked('c1', 'assistant', { id: 's-srv', settings: { projectUnlinked: true } })).toBe(true)

    setSessionProjectCache('c1', 'assistant', 's-local', null)
    expect(isSessionProjectUnlinked('c1', 'assistant', { id: 's-local', settings: {} })).toBe(true)
    syncSessionProjectFromServer('c1', 'assistant', { id: 's-local', settings: { project: 'todo-app' } })
    expect(getSessionProjectCache('c1', 'assistant', 's-local')).toBeNull()

    syncSessionProjectFromServer('c1', 'assistant', { id: 's-srv', settings: { projectUnlinked: true } })
    expect(getSessionProjectCache('c1', 'assistant', 's-srv')).toBeNull()

    // Once the server confirms the unlink (or settleSessionUnlinkCache runs), a subsequent
    // server-side binding replaces the unlink tombstone cleanly.
    settleSessionUnlinkCache('c1', 'assistant', 's-local')
    syncSessionProjectFromServer('c1', 'assistant', {
      id: 's-local',
      settings: { project: 'rebound-app' },
    })
    expect(resolveSessionProject('c1', 'assistant', { id: 's-local', settings: {} })).toBe('rebound-app')
    syncSessionProjectFromServer('c1', 'assistant', {
      id: 's-srv',
      settings: { project: 'rebound-app-2' },
    })
    expect(resolveSessionProject('c1', 'assistant', { id: 's-srv', settings: {} })).toBe('rebound-app-2')

    // Pending optimistic bind survives a stale empty poll response until server confirms,
    // and then a later server move to a folder or cleared settings evicts the cached project.
    setSessionProjectCache('c1', 'assistant', 's-bind', 'optimistic-app')
    syncSessionProjectFromServer('c1', 'assistant', { id: 's-bind', settings: {} })
    expect(resolveSessionProject('c1', 'assistant', { id: 's-bind', settings: {} })).toBe('optimistic-app')
    // Folder assignment always wins over an unconfirmed cached project.
    syncSessionProjectFromServer('c1', 'assistant', { id: 's-bind', settings: { folder: 'Work' } })
    expect(resolveSessionProject('c1', 'assistant', { id: 's-bind', settings: { folder: 'Work' } })).toBeNull()

    // Confirmed server bind is evicted once another tab clears settings.project without projectUnlinked.
    setSessionProjectCache('c1', 'assistant', 's-evict', 'confirmed-app')
    syncSessionProjectFromServer('c1', 'assistant', { id: 's-evict', settings: { project: 'confirmed-app' } })
    syncSessionProjectFromServer('c1', 'assistant', { id: 's-evict', settings: {} })
    expect(getSessionProjectCache('c1', 'assistant', 's-evict')).toBeNull()
    expect(resolveSessionProject('c1', 'assistant', { id: 's-evict', settings: {} })).toBeNull()

    // Rollback pattern (clear + sync) restores cached project without arming pendingLocalBinds.
    setSessionProjectCache('c1', 'assistant', 's-rb', 'target-app')
    clearSessionProjectCache('c1', 'assistant', 's-rb')
    syncSessionProjectFromServer('c1', 'assistant', { id: 's-rb', settings: { project: 'orig-app' } })
    expect(resolveSessionProject('c1', 'assistant', { id: 's-rb', settings: {} })).toBe('orig-app')
    syncSessionProjectFromServer('c1', 'assistant', { id: 's-rb', settings: {} })
    expect(getSessionProjectCache('c1', 'assistant', 's-rb')).toBeNull()
  })

  it('normalizes and deduplicates project lists', () => {
    expect(normalizeProjectList([' chicago-weather-hub ', '', 'chicago-weather', 'chicago-weather-hub'])).toEqual([
      'chicago-weather-hub',
      'chicago-weather',
    ])
  })
})

describe('latestThreadForProject', () => {
  it('picks the newest non-side-question thread of the project', () => {
    const entries = [
      { agentName: 'a', session: { id: 'old', updatedAt: '2026-12-16T10:00:00Z', settings: { project: 'p' } } },
      { agentName: 'a', session: { id: 'side', updatedAt: '2026-12-16T12:00:00Z', settings: { project: 'p', kind: 'side-question' } } },
      { agentName: 'a', session: { id: 'hidden', updatedAt: '2026-12-16T12:30:00Z', settings: { project: 'p', hidden: true } } },
      { agentName: 'b', session: { id: 'new', updatedAt: '2026-12-16T11:00:00Z', settings: { project: 'p' } } },
      { agentName: 'a', session: { id: 'other', updatedAt: '2026-12-16T13:00:00Z', settings: { project: 'q' } } },
    ]
    const projectOf = (e: { session: { settings?: Record<string, unknown> } }) => (e.session.settings?.project as string) ?? null
    expect(latestThreadForProject('p', entries, projectOf)?.session.id).toBe('new')
    expect(latestThreadForProject('none', entries, projectOf)).toBeNull()
  })
})
