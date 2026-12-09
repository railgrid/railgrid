import { describe, expect, it } from 'vitest'
import {
  extractProjectFromPageContext,
  extractProjectFromToolItem,
  latestSessionForProject,
  projectFromSession,
  setSessionProjectCache,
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

  it('recovers project affinity from pageContext chips when settings is absent', () => {
    expect(extractProjectFromPageContext([
      {
        type: 'user_message',
        content: 'make a todo app\n<railgrid-page-context>{"resource":{"group":"apps.ai.railgrid.ai","version":"v1alpha1","resource":"projects","name":"todo-app"}}</railgrid-page-context>',
      },
    ])).toBe('todo-app')
  })

  it('picks latest session for a project using server settings and reactive cache', () => {
    setSessionProjectCache('c1', 'assistant', 's2', 'todo-app')
    const latest = latestSessionForProject('c1', 'assistant', 'todo-app', [
      { id: 's1', updatedAt: '2026-12-09T10:00:00Z', settings: { project: 'todo-app' } },
      { id: 's2', updatedAt: '2026-12-09T12:00:00Z' },
    ])
    expect(latest).toBe('s2')
  })
})
