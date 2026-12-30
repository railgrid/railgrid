import { describe, expect, it } from 'vitest'
import {
  buildMoveSessionSettings,
  buildThreadHref,
  formatHoverUpdatedTime,
  formatTranscriptMarkdown,
  isSessionCreator,
  threadKey,
} from './threadActions'

describe('threadActions helpers', () => {
  it('formats hover timestamps and thread keys cleanly', () => {
    expect(threadKey('general-assistant', 's-1')).toBe('general-assistant:s-1')
    expect(formatHoverUpdatedTime(undefined)).toBe('')
    expect(formatHoverUpdatedTime('not-a-date')).toBe('')
    const sameYear = formatHoverUpdatedTime('2026-12-09T17:35:00Z', new Date('2026-12-10T10:00:00Z'))
    expect(sameYear).toMatch(/^Updated Dec 9/)
    const prevYear = formatHoverUpdatedTime('2025-11-02T17:35:00Z', new Date('2026-12-10T10:00:00Z'))
    expect(prevYear).toMatch(/2025/)
  })

  it('builds thread deep links from hrefFor or basePath', () => {
    expect(
      buildThreadHref(
        { basePath: '/org/ws/addons/agents', hrefFor: target => ('addon' in target ? `/org/ws/addons/${target.addon}/${target.path}` : null) },
        'agent a',
        's/1',
      ),
    ).toContain('/org/ws/addons/agents/threads/agent%20a/s%2F1')

    expect(
      buildThreadHref(
        { basePath: '/org/ws/addons/agents/' },
        'general-assistant',
        's-2',
      ),
    ).toContain('/org/ws/addons/agents/threads/general-assistant/s-2')
  })

  it('formats transcript markdown with user and final assistant turns while skipping commentary', () => {
    const md = formatTranscriptMarkdown(
      { id: 's-1', title: 'Deploy Tilt' },
      [
        { sessionID: 's-1', seq: 1, id: 'i-1', type: 'user_message', status: 'completed', content: 'Check status', createdAt: '', updatedAt: '' },
        { sessionID: 's-1', seq: 2, id: 'i-2', type: 'agent_message', phase: 'commentary', status: 'completed', content: 'Thinking...', createdAt: '', updatedAt: '' },
        { sessionID: 's-1', seq: 3, id: 'i-3', type: 'tool_call', status: 'completed', content: '{}', createdAt: '', updatedAt: '' },
        { sessionID: 's-1', seq: 4, id: 'i-4', type: 'agent_message', phase: 'final', status: 'completed', content: 'All healthy.', createdAt: '', updatedAt: '' },
      ],
    )
    expect(md).toBe('# Deploy Tilt\n\n## User\n\nCheck status\n\n## Assistant\n\nAll healthy.')
  })

  it('computes move settings cleanly across projects, folders, and unfiled state while preserving effort overrides', () => {
    const base = {
      settings: {
        project: 'cat-club',
        reasoningEffortByModel: { 'gpt-6-luna': 'high' },
      },
    }

    expect(buildMoveSessionSettings(base, 'cat-club', { kind: 'folder', name: 'Work' })).toEqual({
      folder: 'Work',
      projectUnlinked: true,
      reasoningEffortByModel: { 'gpt-6-luna': 'high' },
    })

    expect(buildMoveSessionSettings(
      { settings: { folder: 'Work', projectUnlinked: true, reasoningEffortByModel: { 'gpt-6-luna': 'high' } } },
      null,
      { kind: 'project', name: 'dog-club' },
    )).toEqual({
      project: 'dog-club',
      projects: ['dog-club'],
      reasoningEffortByModel: { 'gpt-6-luna': 'high' },
    })

    expect(buildMoveSessionSettings(base, 'cat-club', { kind: 'none' })).toEqual({
      projectUnlinked: true,
      reasoningEffortByModel: { 'gpt-6-luna': 'high' },
    })
  })

  it('clears hidden when explicitly placing a session into a project or folder, while leaving unfiled state intact', () => {
    const hiddenSession = {
      settings: {
        hidden: true,
        reasoningEffortByModel: { 'gpt-6-luna': 'high' },
      },
    }

    expect(buildMoveSessionSettings(hiddenSession, null, { kind: 'project', name: 'todo-app' })).toEqual({
      project: 'todo-app',
      projects: ['todo-app'],
      reasoningEffortByModel: { 'gpt-6-luna': 'high' },
    })

    expect(buildMoveSessionSettings(hiddenSession, null, { kind: 'folder', name: 'Work' })).toEqual({
      folder: 'Work',
      reasoningEffortByModel: { 'gpt-6-luna': 'high' },
    })

    expect(buildMoveSessionSettings(hiddenSession, null, { kind: 'none' })).toEqual({
      hidden: true,
      reasoningEffortByModel: { 'gpt-6-luna': 'high' },
    })
  })

  it('matches session creator case-insensitively across rbacIdentity, email, and id while ignoring channel/ and system: prefixes', () => {
    const me = { id: 'U-1', email: 'Alice@Example.com', rbacIdentity: 'railgrid:user:u-1' }
    expect(isSessionCreator('RAILGRID:USER:U-1', me)).toBe(true)
    expect(isSessionCreator('oidc:alice@example.com', me)).toBe(true)
    expect(isSessionCreator('dex:u-1', me)).toBe(true)
    expect(isSessionCreator('channel/slack:alice@example.com', me)).toBe(false)
    expect(isSessionCreator('channel/slack:u-1', me)).toBe(false)
    expect(isSessionCreator('system:serviceaccount:default:alice', { id: 'alice' })).toBe(false)
    expect(isSessionCreator('system:serviceaccount:default:u-1', me)).toBe(false)
    expect(isSessionCreator('', me)).toBe(false)
  })
})
