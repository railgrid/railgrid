import { describe, expect, it } from 'vitest'
import { formatToolLocation, toolCommand, toolTarget } from './toolExecution'

describe('toolExecution ACP fields', () => {
  it('recognizes kind execute with CommandLine arguments', () => {
    expect(toolCommand({
      id: 'c1',
      name: 'run_command',
      kind: 'execute',
      args: JSON.stringify({ CommandLine: 'echo hello-live' }),
      pending: false,
    })).toBe('echo hello-live')
  })

  it('recognizes kind execute with argv array command', () => {
    expect(toolCommand({
      id: 'c1-arr',
      name: 'exec',
      kind: 'execute',
      args: JSON.stringify({ command: ['go', 'test', './pkg/...'] }),
      pending: false,
    })).toBe('go test ./pkg/...')
    expect(toolCommand({
      id: 'c1-empty-arg',
      name: 'exec',
      kind: 'execute',
      args: JSON.stringify({ command: ['grep', '', 'file.txt'] }),
      pending: false,
    })).toBe("grep '' file.txt")
    expect(toolCommand({
      id: 'c1-only-empty',
      name: 'exec',
      kind: 'execute',
      args: JSON.stringify({ command: [''] }),
      pending: false,
    })).toBeUndefined()
    expect(toolCommand({
      id: 'c1-pipe',
      name: 'exec',
      kind: 'execute',
      args: JSON.stringify({ command: ['rg', 'foo|bar', 'src'] }),
      pending: false,
    })).toBe("rg 'foo|bar' src")
    expect(toolCommand({
      id: 'c1-bash-wrap',
      name: 'exec',
      kind: 'execute',
      args: JSON.stringify({ command: ['bash', '-lc', 'ls|wc'] }),
      pending: false,
    })).toBe('ls|wc')
  })

  it('formats compact and full tool locations', () => {
    expect(formatToolLocation({ path: '/a/b/c/file.ts', line: 42 }, true)).toBe('c/file.ts:42')
    expect(formatToolLocation({ path: '/a/b/c/file.ts', line: 42 }, false)).toBe('/a/b/c/file.ts:42')
    expect(toolTarget({
      id: 'c2',
      name: 'edit_file',
      locations: [
        { path: '/repo/src/app.ts', line: 12 },
        { path: '/repo/src/util.ts' },
      ],
      pending: false,
    })).toBe('src/app.ts:12 +1')
  })
})
