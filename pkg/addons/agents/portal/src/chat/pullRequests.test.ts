import { describe, expect, it, vi } from 'vitest'
import {
  formatPullRequestNumber,
  openPullRequestExternal,
  pullRequestStateLabel,
} from './reducer'
import { parsePullRequestURL } from '@portal/agentkit/thread/pullRequests'

describe('thread pull request helpers', () => {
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
    expect(parsePullRequestURL('https://gitlab.acme.internal/org/sub/repo/-/merge_requests/42/diffs')).toMatchObject({
      provider: 'gitlab',
      owner: 'org/sub',
      repo: 'repo',
      number: 42,
      url: 'https://gitlab.acme.internal/org/sub/repo/-/merge_requests/42',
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
    // Reject backslashes and RFC 2606 example/test hosts (parity with Go).
    expect(parsePullRequestURL('https://gitlab.acme.internal/org/sub/api/-/merge_requests/99\\foo')).toBeNull()
    expect(parsePullRequestURL('https://gitlab.acme.internal/org/sub/api/-/merge_requests/99\\')).toBeNull()
    expect(parsePullRequestURL('https://gitlab.example.com/org/sub/api/-/merge_requests/99')).toBeNull()
    expect(parsePullRequestURL('https://example.org/org/repo/pull/1')).toBeNull()
    expect(parsePullRequestURL('https://git.example.net/org/repo/pull/1')).toBeNull()
    expect(parsePullRequestURL('https://git.example/org/repo/pull/1')).toBeNull()
    expect(parsePullRequestURL('https://foo.invalid/org/repo/pull/1')).toBeNull()
    expect(parsePullRequestURL('https://foo.test/org/repo/pull/1')).toBeNull()
    expect(parsePullRequestURL('javascript:alert(1)')).toBeNull()
    expect(parsePullRequestURL('https://github.com/org/repo/issues/12')).toBeNull()
    expect(formatPullRequestNumber({ provider: 'github', number: 1412 })).toBe('#1412')
    expect(formatPullRequestNumber({ provider: 'gitlab', number: 42 })).toBe('!42')
    expect(pullRequestStateLabel('merged')).toBe('Merged')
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
