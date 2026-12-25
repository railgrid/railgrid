import { describe, expect, it, vi } from 'vitest'
import {
  emptyChatState,
  extractPullRequestsFromItems,
  formatPullRequestNumber,
  openPullRequestExternal,
  pullRequestsFromSession,
  pullRequestsOf,
  pullRequestStateLabel,
} from './reducer'
import { parsePullRequestURL } from '@portal/agentkit/thread/pullRequests'
import type { Item } from '../types'

function item(overrides: Partial<Item> & Pick<Item, 'seq' | 'type'>): Item {
  return {
    sessionID: 's1',
    id: `i-${overrides.seq}`,
    status: 'completed',
    createdAt: `2026-12-24T12:00:${String(overrides.seq).padStart(2, '0')}Z`,
    updatedAt: `2026-12-24T12:00:${String(overrides.seq).padStart(2, '0')}Z`,
    ...overrides,
  }
}

describe('thread pull request tracking', () => {
  it('parses and canonicalizes GitHub, GHE, GitLab, and Bitbucket PR URLs', () => {
    expect(parsePullRequestURL('https://github.com/Railgrid/Railgrid/pull/1412/files?w=1#diff-abc).')).toEqual({
      key: 'github:github.com/railgrid/railgrid#1412',
      url: 'https://github.com/Railgrid/Railgrid/pull/1412',
      provider: 'github',
      host: 'github.com',
      owner: 'Railgrid',
      repo: 'Railgrid',
      number: 1412,
    })
    expect(parsePullRequestURL('https://gitlab.example.com/org/sub/repo/-/merge_requests/42/diffs')).toMatchObject({
      provider: 'gitlab',
      owner: 'org/sub',
      repo: 'repo',
      number: 42,
      url: 'https://gitlab.example.com/org/sub/repo/-/merge_requests/42',
    })
    expect(parsePullRequestURL('https://bitbucket.org/acme/widget/pull-requests/9/overview')).toMatchObject({
      provider: 'bitbucket',
      owner: 'acme',
      repo: 'widget',
      number: 9,
      url: 'https://bitbucket.org/acme/widget/pull-requests/9',
    })
    // Parity cases with Go parsePullRequestURL: default ports, IPv6, percent-encoding, Unicode.
    expect(parsePullRequestURL('https://github.com:443/o/r/pull/1')).toEqual({
      key: 'github:github.com/o/r#1',
      url: 'https://github.com/o/r/pull/1',
      provider: 'github',
      host: 'github.com',
      owner: 'o',
      repo: 'r',
      number: 1,
    })
    expect(parsePullRequestURL('http://git.local:80/o/r/pull/1')).toEqual({
      key: 'github:git.local/o/r#1',
      url: 'http://git.local/o/r/pull/1',
      provider: 'github',
      host: 'git.local',
      owner: 'o',
      repo: 'r',
      number: 1,
    })
    expect(parsePullRequestURL('https://github.com:80/o/r/pull/1')).toEqual({
      key: 'github:github.com:80/o/r#1',
      url: 'https://github.com:80/o/r/pull/1',
      provider: 'github',
      host: 'github.com:80',
      owner: 'o',
      repo: 'r',
      number: 1,
    })
    expect(parsePullRequestURL('https://[::1]:443/o/r/pull/1')).toEqual({
      key: 'github:[::1]/o/r#1',
      url: 'https://[::1]/o/r/pull/1',
      provider: 'github',
      host: '[::1]',
      owner: 'o',
      repo: 'r',
      number: 1,
    })
    expect(parsePullRequestURL('https://github.com/my%20org/my%2erepo/pull/1')).toEqual({
      key: 'github:github.com/my%20org/my%2erepo#1',
      url: 'https://github.com/my%20org/my%2erepo/pull/1',
      provider: 'github',
      host: 'github.com',
      owner: 'my%20org',
      repo: 'my%2erepo',
      number: 1,
    })
    expect(parsePullRequestURL('https://github.com/café/repo/pull/1')?.key).toBe('github:github.com/caf%c3%a9/repo#1')
    expect(parsePullRequestURL('https://github.com/caf%c3%a9/repo/pull/1')?.key).toBe('github:github.com/caf%c3%a9/repo#1')
    expect(parsePullRequestURL('https://github.com/o/r%2Fx/pull/1')).toMatchObject({
      key: 'github:github.com/o/r%2fx#1',
      url: 'https://github.com/o/r%2Fx/pull/1',
      owner: 'o',
      repo: 'r%2Fx',
    })
    expect(parsePullRequestURL('javascript:alert(1)')).toBeNull()
    expect(parsePullRequestURL('https://github.com/org/repo/issues/12')).toBeNull()
    expect(formatPullRequestNumber({ provider: 'github', number: 1412 })).toBe('#1412')
    expect(formatPullRequestNumber({ provider: 'gitlab', number: 42 })).toBe('!42')
    expect(pullRequestStateLabel('merged')).toBe('Merged')
  })

  it('tracks titles, states, precedence, and subagent traces across items', () => {
    const items: Item[] = [
      item({
        seq: 1,
        type: 'tool_call',
        data: { name: 'run_command', arguments: { CommandLine: 'gh pr create --draft --title "feat(edges,portal): remove single-edge limit"' } },
        content: 'https://github.com/railgrid/railgrid/pull/1412\n',
      }),
      item({
        seq: 2,
        type: 'agent_message',
        content: 'Check [generic text](https://github.com/railgrid/railgrid/pull/1412) and [#1413](https://github.com/railgrid/railgrid/pull/1413) and [fix sidebar](https://github.com/railgrid/railgrid/pull/1414).',
      }),
      item({
        seq: 3,
        type: 'tool_call',
        data: { name: 'run_command', arguments: { command: 'gh pr view 1412' } },
        content: 'title:\tfeat(edges,portal): remove single-edge limit\nstate:\tOPEN\ndraft:\tfalse\nurl:\thttps://github.com/railgrid/railgrid/pull/1412\n',
      }),
      item({
        seq: 4,
        type: 'tool_call',
        data: { name: 'run_command', arguments: { CommandLine: 'gh pr merge 1412 --squash' } },
        content: 'Merged pull request railgrid/railgrid#1412 (feat(edges,portal): final title)\n',
      }),
      item({
        seq: 5,
        type: 'tool_call',
        data: { name: 'github__get_pull_request', arguments: {} },
        content: JSON.stringify([{ type: 'text', text: JSON.stringify({ html_url: 'https://github.com/railgrid/railgrid/pull/1413', title: 'docs: polish guide', state: 'closed', merged_at: null }) }]),
      }),
      item({
        seq: 6,
        type: 'subagent',
        data: {
          role: 'Reviewer',
          steps: [{
            id: 's1',
            kind: 'tool',
            name: 'run_command',
            status: 'completed',
            args: JSON.stringify({ command: 'gh pr view 99 --json url,title,state' }),
            result: JSON.stringify({ url: 'https://gitlab.example.com/team/api/-/merge_requests/99', title: 'Add rate limit', state: 'OPEN' }),
          }],
          final: 'Also reviewed https://github.com/railgrid/railgrid/pull/1414',
        },
      }),
    ]

    const prs = extractPullRequestsFromItems(items)
    const byNum = new Map(prs.map(pr => [pr.number, pr]))
    expect(byNum.get(1412)).toMatchObject({ title: 'feat(edges,portal): final title', state: 'merged' })
    expect(byNum.get(1413)).toMatchObject({ title: 'docs: polish guide', state: 'closed' })
    expect(byNum.get(1414)?.title).toBe('fix sidebar')
    expect(byNum.get(99)).toMatchObject({ provider: 'gitlab', title: 'Add rate limit', state: 'open' })
    // Most recently seen first (1414 and 99 at seq 6).
    expect(prs[0].lastSeenSeq).toBe(6)
  })

  it('guards against bulk gh pr list noise while enriching tracked PRs', () => {
    const base = pullRequestsFromSession({
      settings: {
        pullRequests: [{
          key: 'github:github.com/acme/app#2',
          url: 'https://github.com/acme/app/pull/2',
          provider: 'github',
          host: 'github.com',
          owner: 'acme',
          repo: 'app',
          number: 2,
          state: 'open',
        }],
      },
    })
    const bulk = item({
      seq: 10,
      type: 'tool_call',
      data: { name: 'github__list_pull_requests', arguments: {} },
      content: JSON.stringify([
        { html_url: 'https://github.com/acme/app/pull/1', title: 'One', state: 'open' },
        { html_url: 'https://github.com/acme/app/pull/2', title: 'Two Enriched', state: 'merged' },
        { html_url: 'https://github.com/acme/app/pull/3', title: 'Three', state: 'open' },
        { html_url: 'https://github.com/acme/app/pull/4', title: 'Four', state: 'open' },
      ]),
    })
    const state = emptyChatState('s1')
    state.session = {
      id: 's1',
      createdBy: 'u1',
      visibility: 'private',
      eventSeq: 1,
      itemSeq: 10,
      createdAt: '2026-12-24T12:00:00Z',
      updatedAt: '2026-12-24T12:00:10Z',
      settings: { pullRequests: base },
    }
    state.items.set(bulk.id, bulk)
    const prs = pullRequestsOf(state)
    expect(prs).toHaveLength(1)
    expect(prs[0]).toMatchObject({ number: 2, title: 'Two Enriched', state: 'merged' })
  })

  it('openPullRequestExternal opens only http(s) URLs in a new safe tab', () => {
    const prevWindow = (globalThis as { window?: unknown }).window
    const openSpy = vi.fn()
    ;(globalThis as { window?: unknown }).window = { open: openSpy }
    try {
      openPullRequestExternal({ url: 'https://github.com/railgrid/railgrid/pull/1451' })
      openPullRequestExternal({ url: 'http://git.local/o/r/pull/2' })
      openPullRequestExternal({ url: 'javascript:alert(1)' })
      openPullRequestExternal({ url: '' })
      expect(openSpy).toHaveBeenCalledTimes(2)
      expect(openSpy).toHaveBeenNthCalledWith(1, 'https://github.com/railgrid/railgrid/pull/1451', '_blank', 'noopener,noreferrer')
      expect(openSpy).toHaveBeenNthCalledWith(2, 'http://git.local/o/r/pull/2', '_blank', 'noopener,noreferrer')
    } finally {
      if (prevWindow === undefined) {
        delete (globalThis as { window?: unknown }).window
      } else {
        (globalThis as { window?: unknown }).window = prevWindow
      }
    }
  })
})
