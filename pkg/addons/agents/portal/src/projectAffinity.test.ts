import { describe, expect, it } from 'vitest'
import {
  addSessionProjectCache,
  latestThreadForProject,
  extractProjectFromPageContext,
  extractProjectFromToolItem,
  getSessionProjectCache,
  getSessionProjectsCache,
  hasNewProjectDraftHandoff,
  isSessionProjectUnlinked,
  latestSessionForProject,
  BUILD_SKILL_PRIMED_DRAFT,
  NEW_PROJECT_PRIMED_DRAFT,
  normalizeProjectList,
  offerAgentDraftHandoff,
  offerNewProjectDraftHandoff,
  offerPendingProjectHandoff,
  projectFromSession,
  projectsFromSession,
  resolveSessionProject,
  resolveSessionProjects,
  setSessionProjectCache,
  setSessionProjectsCache,
  settleSessionUnlinkCache,
  syncSessionProjectFromServer,
  takeAgentDraftHandoff,
  takeNewProjectDraftHandoff,
  takePendingProjectHandoff,
  takePendingProjectTabHandoff,
} from './projectAffinity'

describe('projectAffinity', () => {
  it('reads project affinity from Session.settings', () => {
    expect(projectFromSession(null)).toBeNull()
    expect(projectFromSession({ settings: {} })).toBeNull()
    expect(projectFromSession({ settings: { project: ' todo-app ' } })).toBe('todo-app')
  })

  it('extracts project creation and mutation signals from completed apps__* tool calls', () => {
    expect(extractProjectFromToolItem({
      type: 'tool_call',
      status: 'completed',
      content: JSON.stringify({ name: 'todo-app', displayName: 'Todo App' }),
      data: { name: 'apps__create_project', arguments: JSON.stringify({ name: 'todo-app' }) },
    })).toEqual({ project: 'todo-app', mutated: true, created: true })

    expect(extractProjectFromToolItem({
      type: 'tool_call',
      status: 'completed',
      content: JSON.stringify({ project: 'todo-app', path: 'src/index.html', version: 'v2' }),
      data: { name: 'apps__write_file', arguments: JSON.stringify({ project: 'todo-app', path: 'src/index.html' }) },
    })).toEqual({ project: 'todo-app', mutated: true, created: false })

    expect(extractProjectFromToolItem({
      type: 'tool_call',
      status: 'completed',
      content: JSON.stringify({ project: 'todo-app', template: 'simple-webapp' }),
      data: { name: 'apps__select_project_template', arguments: JSON.stringify({ project: 'todo-app', template: 'simple-webapp' }) },
    })).toEqual({ project: 'todo-app', mutated: true, created: false })

    expect(extractProjectFromToolItem({
      type: 'tool_call',
      status: 'completed',
      content: JSON.stringify({ files: [] }),
      data: { name: 'apps__list_files', arguments: JSON.stringify({ project: 'todo-app' }) },
    })).toEqual({ project: 'todo-app', mutated: false, created: false })

    expect(extractProjectFromToolItem({
      type: 'tool_call',
      status: 'in_progress',
      content: '',
      data: { name: 'apps__create_project', arguments: JSON.stringify({ name: 'todo-app' }) },
    })).toBeNull()
  })

  it('normalizes ACP harness-prefixed apps__* tool calls and wrapped arguments while rejecting schema file reads', () => {
    // Claude Code: "platform: apps__create_project" with empty args
    expect(extractProjectFromToolItem({
      type: 'tool_call',
      status: 'completed',
      content: JSON.stringify({ displayName: 'Pomodoro Timer', name: 'pomodoro-timer' }),
      data: { name: 'platform: apps__create_project', arguments: '{}' },
    })).toEqual({ project: 'pomodoro-timer', mutated: true, created: true })

    // Codex: nested .arguments wrapper
    expect(extractProjectFromToolItem({
      type: 'tool_call',
      status: 'completed',
      content: '',
      data: {
        name: 'platform: apps__write_file',
        arguments: JSON.stringify({
          server: 'platform',
          tool: 'apps__write_file',
          arguments: { project: 'tip-calculator', path: 'src/main.js' },
        }),
      },
    })).toEqual({ project: 'tip-calculator', mutated: true, created: false })

    // Antigravity: "MCP Tool apps__*" with nested .Arguments wrapper
    expect(extractProjectFromToolItem({
      type: 'tool_call',
      status: 'completed',
      content: '',
      data: {
        name: 'MCP Tool apps__get_project',
        arguments: JSON.stringify({
          ServerName: 'platform',
          ToolName: 'apps__get_project',
          Arguments: { project: 'unit-converter' },
        }),
      },
    })).toEqual({ project: 'unit-converter', mutated: false, created: false })

    // mcp__platform__apps__* prefix
    expect(extractProjectFromToolItem({
      type: 'tool_call',
      status: 'completed',
      content: JSON.stringify({ name: 'notes-app' }),
      data: { name: 'mcp__platform__apps__create_project', arguments: '{}' },
    })).toEqual({ project: 'notes-app', mutated: true, created: true })

    // Outer wrapper with "name" field must still unwrap nested .arguments first
    expect(extractProjectFromToolItem({
      type: 'tool_call',
      status: 'completed',
      content: '',
      data: {
        name: 'platform: apps__write_file',
        arguments: JSON.stringify({
          name: 'apps__write_file',
          arguments: { project: 'real-proj', path: 'index.html' },
        }),
      },
    })).toEqual({ project: 'real-proj', mutated: true, created: false })

    // Antigravity schema file read must NOT match
    expect(extractProjectFromToolItem({
      type: 'tool_call',
      status: 'completed',
      content: JSON.stringify({ name: 'apps__create_project' }),
      data: {
        name: 'File ../../../../antigravity-home/.gemini/antigravity-cli/mcp/platform/apps__create_project.json',
        arguments: JSON.stringify({ Path: '/tmp/apps__create_project.json' }),
      },
    })).toBeNull()
  })

  it('recovers project affinity from pageContext chips when settings is absent', () => {
    expect(extractProjectFromPageContext([
      {
        type: 'user_message',
        content: 'make a todo app\n<railgrid-page-context>{"resource":{"group":"apps.ai.railgrid.ai","version":"v1alpha1","resource":"projects","name":"todo-app"}}</railgrid-page-context>',
      },
    ])).toBe('todo-app')
  })

  it('picks latest session for a project using server settings and reactive cache, skipping side-question sessions', () => {
    setSessionProjectCache('c1', 'assistant', 's2', 'todo-app')
    const latest = latestSessionForProject('c1', 'assistant', 'todo-app', [
      { id: 's1', updatedAt: '2026-12-09T10:00:00Z', settings: { project: 'todo-app' } },
      { id: 's2', updatedAt: '2026-12-09T12:00:00Z' },
      { id: 'sq-newer', updatedAt: '2026-12-10T12:00:00Z', settings: { kind: 'side-question', project: 'todo-app', parentSessionId: 's2' } },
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
    // server-side re-binding replaces the unlink tombstone cleanly.
    settleSessionUnlinkCache('c1', 'assistant', 's-local')
    syncSessionProjectFromServer('c1', 'assistant', {
      id: 's-local',
      settings: { project: 'rebound-app', projects: ['rebound-app'] },
    })
    expect(resolveSessionProjects('c1', 'assistant', { id: 's-local', settings: {} })).toEqual(['rebound-app'])
    syncSessionProjectFromServer('c1', 'assistant', {
      id: 's-srv',
      settings: { project: 'rebound-app-2', projects: ['rebound-app-2'] },
    })
    expect(resolveSessionProjects('c1', 'assistant', { id: 's-srv', settings: {} })).toEqual(['rebound-app-2'])
  })

  it('tracks multiple projects per session, deduplicates cleanly, and matches secondary projects in latestSessionForProject', () => {
    expect(normalizeProjectList([' chicago-weather-hub ', '', 'chicago-weather', 'chicago-weather-hub'])).toEqual([
      'chicago-weather-hub',
      'chicago-weather',
    ])

    const multi = {
      id: 's-multi',
      updatedAt: '2026-12-16T12:00:00Z',
      settings: {
        project: 'chicago-weather',
        projects: ['chicago-weather', 'chicago-weather-hub'],
      },
    }
    expect(projectsFromSession(multi)).toEqual(['chicago-weather', 'chicago-weather-hub'])
    expect(resolveSessionProjects('c1', 'assistant', multi)).toEqual(['chicago-weather', 'chicago-weather-hub'])

    const updated = addSessionProjectCache('c1', 'assistant', 's-multi', 'chicago-weather-hub', projectsFromSession(multi))
    expect(updated).toEqual(['chicago-weather-hub', 'chicago-weather'])
    expect(getSessionProjectsCache('c1', 'assistant', 's-multi')).toEqual(['chicago-weather-hub', 'chicago-weather'])

    expect(latestSessionForProject('c1', 'assistant', 'chicago-weather', [multi])).toBe('s-multi')
    expect(latestSessionForProject('c1', 'assistant', 'chicago-weather-hub', [multi])).toBe('s-multi')

    setSessionProjectsCache('c1', 'assistant', 's-multi', null)
    expect(isSessionProjectUnlinked('c1', 'assistant', multi)).toBe(true)
    expect(resolveSessionProjects('c1', 'assistant', multi)).toEqual([])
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
