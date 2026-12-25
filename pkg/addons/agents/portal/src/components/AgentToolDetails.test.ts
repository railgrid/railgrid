import ts from 'typescript'
import { computed, reactive } from 'vue'
import { describe, expect, it } from 'vitest'
import { formatToolPayload } from '@portal/agentkit/activity'
import { redactTechnicalSecrets } from '../failure-presentation'
import { formatDiffSummary, toolCommand, toolOutcome } from '../toolExecution'
import type { ToolCall } from '../types'
import toolDetailsSource from './AgentToolDetails.vue?raw'

const script = toolDetailsSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const compiled = ts.transpileModule(
  script.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function evaluateExecution(tool: ToolCall, failed = false) {
  const props = reactive({ tool, failed })
  return new Function(
    'computed',
    'formatToolPayload',
    'redactTechnicalSecrets',
    'formatDiffSummary',
    'toolCommand',
    'toolOutcome',
    'defineProps',
    `${compiled}\nreturn execution.value`,
  )(
    computed,
    formatToolPayload,
    redactTechnicalSecrets,
    formatDiffSummary,
    toolCommand,
    toolOutcome,
    () => props,
  )
}

describe('AgentToolDetails', () => {
  it('uses activity variant of AIExecutionDetails', () => {
    expect(toolDetailsSource).toContain('<AIExecutionDetails :execution="execution" variant="activity" />')
    expect(toolDetailsSource).not.toContain('prettyJSON')
  })

  it('unwraps multiline JSON tool arguments without escaped newlines', () => {
    const view = evaluateExecution({
      id: 't1',
      name: 'exit_plan_mode',
      args: JSON.stringify({ plan: '### Root Cause\nFirst line\nSecond line' }),
      pending: false,
    })
    expect(view.heading).toBe('Tool · exit_plan_mode')
    expect(view.inputLabel).toBe('Arguments')
    expect(view.input).toBe('plan:\n### Root Cause\nFirst line\nSecond line')
    expect(view.output).toBeUndefined()
    expect(view.status).toBe('succeeded')
  })

  it('unwraps multiline JSON tool results while preserving compact JSON', () => {
    const rich = evaluateExecution({
      id: 't2',
      name: 'read_file',
      args: JSON.stringify({ path: 'README.md' }),
      result: JSON.stringify({ content: 'alpha\nbeta\ngamma' }),
      pending: false,
    })
    expect(rich.input).toBe('{\n  "path": "README.md"\n}')
    expect(rich.outputLabel).toBe('Output')
    expect(rich.output).toEqual(['content:\nalpha\nbeta\ngamma'])
  })

  it('extracts shell commands and redacts secrets in output', () => {
    const view = evaluateExecution({
      id: 't3',
      name: 'bash',
      args: JSON.stringify({ command: 'echo $TOKEN' }),
      result: 'Authorization: Bearer sk-1234567890abcdefghijklmnop',
      exitCode: 0,
      pending: false,
    })
    expect(view.heading).toBe('Shell')
    expect(view.command).toBe('echo $TOKEN')
    expect(view.input).toBeUndefined()
    expect(view.outputLabel).toBeUndefined()
    expect(view.exitCode).toBe(0)
    expect(view.status).toBe('exited')
    expect(view.output?.[0]).not.toContain('sk-1234567890abcdefghijklmnop')
  })

  it('preserves error output label and failed status', () => {
    const view = evaluateExecution({
      id: 't4',
      name: 'query',
      args: JSON.stringify({ sql: 'SELECT 1' }),
      error: 'permission denied',
      pending: false,
    })
    expect(view.outputLabel).toBe('Error')
    expect(view.output).toEqual(['permission denied'])
    expect(view.status).toBe('failed')
  })

  it('uses ACP title for heading and maps locations and diffs into fields', () => {
    const view = evaluateExecution({
      id: 't5',
      name: 'edit_file',
      title: 'Update config loader',
      locations: [
        { path: 'src/config.ts', line: 12 },
        { path: 'src/env.ts' },
      ],
      diffs: [
        { path: 'src/config.ts', additions: 2, deletions: 1 },
      ],
      pending: false,
    })
    expect(view.heading).toBe('Tool · Update config loader')
    expect(view.fields).toEqual([
      { label: 'Locations', value: 'src/config.ts:12, src/env.ts' },
      { label: 'Changes', value: '+2 -1' },
    ])

    const singleLoc = evaluateExecution({
      id: 't6',
      name: 'read_file',
      locations: [{ path: 'README.md', line: 4 }],
      pending: false,
    })
    expect(singleLoc.fields).toEqual([
      { label: 'Location', value: 'README.md:4' },
    ])
  })
})
