import { describe, expect, it } from 'vitest'
import {
  MODEL_PROVIDER_ANTIGRAVITY,
  MODEL_PROVIDER_CLAUDE_CODE,
  MODEL_PROVIDER_CODEX,
  harnessLabel,
  harnessName,
  harnessProblem,
  supportsHarnessReasoningEffort,
} from './agent-config'
import type { EdgeServer, HarnessStatus } from './types'

function edgeWithHarness(harnesses: HarnessStatus[]): EdgeServer {
  return {
    kind: 'LinuxServer',
    metadata: { name: 'box' },
    spec: {},
    status: { harnesses },
  } as EdgeServer
}

describe('antigravity harness config helpers', () => {
  it('maps antigravity label, name, and reasoning effort support', () => {
    expect(harnessLabel(MODEL_PROVIDER_ANTIGRAVITY)).toBe('Antigravity')
    expect(harnessName(MODEL_PROVIDER_ANTIGRAVITY)).toBe('antigravity')
    expect(supportsHarnessReasoningEffort(MODEL_PROVIDER_ANTIGRAVITY)).toBe(true)
    expect(supportsHarnessReasoningEffort(MODEL_PROVIDER_CODEX)).toBe(true)
    expect(supportsHarnessReasoningEffort(MODEL_PROVIDER_CLAUDE_CODE)).toBe(false)
  })

  it('reports host auth blockers for antigravity host-mode providers', () => {
    const disabledEdge = edgeWithHarness([{ name: 'antigravity', detected: true, enabled: true, ready: true, hostAuth: 'disabled' }])
    expect(harnessProblem(disabledEdge, MODEL_PROVIDER_ANTIGRAVITY, false)).toBe('')
    expect(harnessProblem(disabledEdge, MODEL_PROVIDER_ANTIGRAVITY, true)).toContain('host login is disabled')

    const loginRequiredEdge = edgeWithHarness([{ name: 'antigravity', detected: true, enabled: true, ready: true, hostAuth: 'login_required' }])
    expect(harnessProblem(loginRequiredEdge, MODEL_PROVIDER_ANTIGRAVITY, true)).toContain('railgrid-agent harness login antigravity')

    const readyEdge = edgeWithHarness([{ name: 'antigravity', detected: true, enabled: true, ready: true, hostAuth: 'ready' }])
    expect(harnessProblem(readyEdge, MODEL_PROVIDER_ANTIGRAVITY, true)).toBe('')
  })
})
