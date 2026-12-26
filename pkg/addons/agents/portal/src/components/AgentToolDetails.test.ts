import ts from 'typescript'
import { computed, reactive } from 'vue'
import { describe, expect, it } from 'vitest'
import { formatToolPayload } from '@portal/agentkit/activity'
import { redactTechnicalSecrets } from '../failure-presentation'
import { toolCommand, toolOutcome } from '../toolExecution'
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
    'toolCommand',
    'toolOutcome',
    'defineProps',
    'withDefaults',
    'defineEmits',
    `${compiled}\nreturn { execution: execution.value, locationChips: locationChips.value }`,
  )(
    computed,
    formatToolPayload,
    redactTechnicalSecrets,
    toolCommand,
    toolOutcome,
    () => props,
    (p: unknown) => p,
    () => () => undefined,
  ).execution
}

function evaluateLocationChips(tool: ToolCall) {
  const props = reactive({ tool, failed: false })
  return new Function(
    'computed',
    'formatToolPayload',
    'redactTechnicalSecrets',
    'toolCommand',
    'toolOutcome',
    'defineProps',
    'withDefaults',
    'defineEmits',
    `${compiled}\nreturn locationChips.value`,
  )(
    computed,
    formatToolPayload,
    redactTechnicalSecrets,
    toolCommand,
    toolOutcome,
    () => props,
    (p: unknown) => p,
    () => () => undefined,
  )
}

function evaluateDiffTotals(tool: ToolCall) {
  const props = reactive({ tool, failed: false })
  return new Function(
    'computed',
    'formatToolPayload',
    'redactTechnicalSecrets',
    'toolCommand',
    'toolOutcome',
    'defineProps',
    'withDefaults',
    'defineEmits',
    `${compiled}\nreturn diffTotals.value`,
  )(
    computed,
    formatToolPayload,
    redactTechnicalSecrets,
    toolCommand,
    toolOutcome,
    () => props,
    (p: unknown) => p,
    () => () => undefined,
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

  it('deduplicates repeated location chips', () => {
    const chips = evaluateLocationChips({
      id: 't5',
      name: 'read_file',
      locations: [
        { path: 'src/App.vue', line: 10 },
        { path: 'src/App.vue', line: 10 },
        { path: 'src/App.vue', line: 20 },
      ],
      pending: false,
    })
    expect(chips.map((c: { label: string }) => c.label)).toEqual(['App.vue:10', 'App.vue:20'])
  })

  it('returns null diffTotals when diffs have zero additions and deletions', () => {
    expect(evaluateDiffTotals({
      id: 't6',
      name: 'edit_file',
      diffs: [{ path: 'src/App.vue', additions: 0, deletions: 0 }],
      pending: false,
    })).toBeNull()
    expect(evaluateDiffTotals({
      id: 't7',
      name: 'edit_file',
      diffs: [{ path: 'src/App.vue', additions: 2, deletions: 1 }],
      pending: false,
    })).toEqual({ additions: 2, deletions: 1, count: 1 })
  })
})
