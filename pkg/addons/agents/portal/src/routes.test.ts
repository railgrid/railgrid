import { describe, expect, it } from 'vitest'
import { activeMenu, parseRoute, pathFor, type Route } from './routes'

describe('routes', () => {
  const cases: [string, Route][] = [
    ['', { kind: 'menu', menu: 'agents' }],
    ['agents', { kind: 'menu', menu: 'agents' }],
    ['threads', { kind: 'threads' }],
    ['threads/~agent/helper', { kind: 'threads', agent: 'helper' }],
    ['threads/s-1', { kind: 'threads', threadID: 's-1' }],
    ['threads/helper/s-1', { kind: 'threads', agent: 'helper', threadID: 's-1' }],
    ['threads/agent/s-1', { kind: 'threads', agent: 'agent', threadID: 's-1' }],
    ['projects', { kind: 'projects-list' }],
    ['projects/pto-tracker', { kind: 'project', name: 'pto-tracker' }],
    ['projects/pto-tracker/publishing', { kind: 'project', name: 'pto-tracker', tab: 'publishing' }],
    ['projects/pto-tracker/settings', { kind: 'project', name: 'pto-tracker', tab: 'settings' }],
    ['create/agent', { kind: 'create', resource: 'agent' }],
    ['create/agent/researcher', { kind: 'create', resource: 'agent', type: 'researcher' }],
    ['create/channel/telegram', { kind: 'create', resource: 'channel', type: 'telegram' }],
    ['create/webhook', { kind: 'create', resource: 'webhook' }],
    ['agents/helper/chat', { kind: 'agent', name: 'helper', tab: 'chat' }],
    ['agents/helper/chat/s-1', { kind: 'agent', name: 'helper', tab: 'chat', threadID: 's-1' }],
    ['agents/helper/projects/pto-tracker/new', { kind: 'agent', name: 'helper', tab: 'chat', newProject: 'pto-tracker' }],
    ['agents/helper/config', { kind: 'agent', name: 'helper', tab: 'config' }],
    ['agents/helper/tools', { kind: 'agent', name: 'helper', tab: 'tools' }],
    ['agents/helper/skills', { kind: 'agent', name: 'helper', tab: 'skills' }],
    ['agents/helper/skills/addon%3Aworksuite-sheets', { kind: 'agent', name: 'helper', tab: 'skills', skillID: 'addon:worksuite-sheets' }],
    ['agents/helper/preview', { kind: 'agent', name: 'helper', tab: 'preview' }],
    ['agents/helper/runs/r-1', { kind: 'agent', name: 'helper', tab: 'runs', runID: 'r-1' }],
    ['agents/helper/schedules/create', { kind: 'automation', resource: 'schedule', agent: 'helper', action: 'create' }],
    ['agents/helper/triggers/on-push/edit', { kind: 'automation', resource: 'trigger', agent: 'helper', action: 'edit', name: 'on-push' }],
    ['activity', { kind: 'menu', menu: 'activity', activityTab: 'runs' }],
    ['inbox', { kind: 'menu', menu: 'activity', activityTab: 'inbox' }],
    ['activity/r-9', { kind: 'run', id: 'r-9' }],
    ['channels/team', { kind: 'edit', resource: 'channel', name: 'team' }],
    ['webhooks/gh', { kind: 'edit', resource: 'webhook', name: 'gh' }],
  ]
  it.each(cases)('parses and prints %j', (path, route) => {
    expect(parseRoute(path)).toEqual(route)
    if (path) expect(pathFor(route)).toBe(path)
  })

  it('opens config for a bare agent and an unknown tab', () => {
    expect(parseRoute('agents/helper')).toEqual({ kind: 'agent', name: 'helper', tab: 'config' })
    expect(parseRoute('agents/helper/nope')).toEqual({ kind: 'agent', name: 'helper', tab: 'config' })
  })

  it('falls back to the agents for anything else', () => {
    expect(parseRoute('models')).toEqual({ kind: 'menu', menu: 'agents' })
    expect(parseRoute('create/toolset')).toEqual({ kind: 'menu', menu: 'agents' })
  })

  it('lights the parent tab of a detail page', () => {
    expect(activeMenu(parseRoute('activity/r-1'))).toBe('activity')
    expect(activeMenu(parseRoute('channels/x'))).toBe('channels')
    expect(activeMenu(parseRoute('agents/a/schedules/create'))).toBe('agents')
    expect(activeMenu(parseRoute('threads/helper/s-1'))).toBe('agents')
    expect(activeMenu(parseRoute('projects'))).toBe('agents')
    expect(activeMenu(parseRoute('projects/pto-tracker'))).toBe('agents')
  })
})
