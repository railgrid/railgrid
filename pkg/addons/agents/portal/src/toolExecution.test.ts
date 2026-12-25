import { describe, expect, it } from 'vitest'
import { formatDiffSummary, presentToolActivity, toolCommand } from './toolExecution'

describe('ACP tool execution presentation', () => {
  it('recognizes kind=execute commands using CommandLine or command', () => {
    expect(toolCommand({
      id: '1',
      name: 'go test ./...',
      kind: 'execute',
      args: JSON.stringify({ CommandLine: 'go test ./...' }),
      pending: false,
    })).toBe('go test ./...')
  })

  it('formats read/edit locations with basename and full line range from args', () => {
    const read = presentToolActivity({
      id: 'r1',
      name: 'read_file',
      kind: 'read',
      locations: [{ path: '/repo/pkg/rpc.go', line: 1 }],
      args: JSON.stringify({ Path: '/repo/pkg/rpc.go', StartLine: 1, EndLine: 468 }),
      pending: false,
    }, 'succeeded', 'Completed')
    expect(read.title).toBe('Read rpc.go #L1-468')
    expect(read.iconKey).toBe('read')
    expect(read.category).toBe('inspect')

    const edit = presentToolActivity({
      id: 'e1',
      name: 'edit_file',
      kind: 'edit',
      locations: [{ path: 'portal/src/agentkit/AITranscriptActivity.vue' }],
      diffs: [{ path: 'portal/src/agentkit/AITranscriptActivity.vue', additions: 12, deletions: 4 }],
      pending: false,
    }, 'succeeded', 'Completed')
    expect(edit.title).toBe('Edited AITranscriptActivity.vue')
    expect(edit.outcome).toBe('+12 -4')
    expect(edit.iconKey).toBe('edit')
    expect(edit.category).toBe('edit')
  })

  it('prefers summary titles without doubling verbs and surfaces nonzero exit codes', () => {
    const failed = presentToolActivity({
      id: 'x1',
      name: 'go test ./...',
      title: 'Run unit tests',
      kind: 'execute',
      args: JSON.stringify({ command: 'go test ./...', toolSummary: 'Run unit tests' }),
      exitCode: 1,
      error: 'FAIL',
      pending: false,
    }, 'failed', 'Failed')
    expect(failed.title).toBe('Failed unit tests')
    expect(failed.outcome).toBe('Exited with code 1')
    expect(failed.iconKey).toBe('run')
    expect(failed.category).toBe('run')

    const ok = presentToolActivity({
      id: 'x2',
      name: 'npm test',
      kind: 'execute',
      args: JSON.stringify({ command: 'npm test', description: 'Run portal tests' }),
      exitCode: 0,
      pending: false,
    }, 'succeeded', 'Completed')
    expect(ok.title).toBe('Ran portal tests')
    expect(ok.outcome).toBeUndefined()

    const alreadyVerbed = presentToolActivity({
      id: 'x3',
      name: 'git status',
      title: 'Ran git status',
      kind: 'execute',
      args: JSON.stringify({ command: 'git status' }),
      exitCode: 0,
      pending: false,
    }, 'succeeded', 'Completed')
    expect(alreadyVerbed.title).toBe('Ran git status')
  })

  it('maps search, fetch, think, and switch_mode kinds cleanly', () => {
    expect(presentToolActivity({ id: '1', name: 'rg', title: 'Search ACP updates', kind: 'search', pending: false }, 'succeeded', 'Completed')).toMatchObject({ iconKey: 'search', category: 'inspect', title: 'Search ACP updates' })
    expect(presentToolActivity({ id: '2', name: 'fetch', title: 'Fetch spec', kind: 'fetch', pending: false }, 'succeeded', 'Completed')).toMatchObject({ iconKey: 'fetch', category: 'inspect', title: 'Fetch spec' })
    expect(presentToolActivity({ id: '3', name: 'think', title: 'Plan edits', kind: 'think', pending: false }, 'succeeded', 'Completed')).toMatchObject({ iconKey: 'think', category: 'other', title: 'Plan edits' })
    expect(presentToolActivity({ id: '4', name: 'mode', title: 'Switch to execute', kind: 'switch_mode', pending: false }, 'succeeded', 'Completed')).toMatchObject({ iconKey: 'mode', category: 'other', title: 'Switch to execute' })
  })

  it('summarizes diff counts across files', () => {
    expect(formatDiffSummary([{ path: 'a.ts', additions: 5, deletions: 2 }, { path: 'b.ts', additions: 3 }])).toBe('+8 -2')
    expect(formatDiffSummary([])).toBe('')
  })
})
