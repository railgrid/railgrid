import { describe, expect, it } from 'vitest'
import {
  MODEL_PROVIDER_ANTIGRAVITY,
  MODEL_PROVIDER_CLAUDE_CODE,
  MODEL_PROVIDER_CODEX,
  agentModels,
  edgeHarnessModelsForAgent,
  harnessLabel,
  harnessName,
  harnessProblem,
} from './agent-config'
import { edgeDetailPath } from './edges'
import type { AppStore } from './store'
import type { Agent, EdgeServer, HarnessStatus } from './types'

function edgeWithHarness(harnesses: HarnessStatus[]): EdgeServer {
  return {
    kind: 'LinuxServer',
    metadata: { name: 'box' },
    spec: {},
    status: { harnesses },
  } as EdgeServer
}

describe('harness config helpers', () => {
  it('maps labels and harness names', () => {
    expect(harnessLabel(MODEL_PROVIDER_CLAUDE_CODE)).toBe('Claude Code')
    expect(harnessName(MODEL_PROVIDER_CLAUDE_CODE)).toBe('claude')
    expect(harnessLabel(MODEL_PROVIDER_CODEX)).toBe('Codex')
    expect(harnessName(MODEL_PROVIDER_CODEX)).toBe('codex')
    expect(harnessLabel(MODEL_PROVIDER_ANTIGRAVITY)).toBe('Antigravity')
    expect(harnessName(MODEL_PROVIDER_ANTIGRAVITY)).toBe('antigravity')
  })

  it('reports host auth blockers for claude, codex, and antigravity host-mode providers', () => {
    for (const [providerType, name, cmd] of [
      [MODEL_PROVIDER_CLAUDE_CODE, 'claude', 'claude auth login'],
      [MODEL_PROVIDER_CODEX, 'codex', 'codex login'],
      [MODEL_PROVIDER_ANTIGRAVITY, 'antigravity', 'agy acp --login'],
    ] as const) {
      const disabledEdge = edgeWithHarness([{ name, detected: true, enabled: true, ready: true, hostAuth: 'disabled' }])
      expect(harnessProblem(disabledEdge, providerType, false)).toBe('')
      expect(harnessProblem(disabledEdge, providerType, true)).toContain('host login is disabled')

      const loginRequiredEdge = edgeWithHarness([{ name, detected: true, enabled: true, ready: true, hostAuth: 'login_required' }])
      expect(harnessProblem(loginRequiredEdge, providerType, true)).toContain(cmd)

      const readyEdge = edgeWithHarness([{ name, detected: true, enabled: true, ready: true, hostAuth: 'ready' }])
      expect(harnessProblem(readyEdge, providerType, true)).toBe('')
    }
  })

  it('collects Model runtime refs only and resolves edge harness catalog directly from harness name', () => {
    const modelAgent = {
      metadata: { name: 'assistant' },
      spec: {
        displayName: 'Assistant',
        runtime: {
          type: 'Model',
          model: {
            modelRef: { name: 'gpt-primary' },
            background: { name: 'gpt-mini' },
            fallbacks: [{ name: 'claude-sonnet' }],
          },
        },
      },
    } as Agent
    expect(agentModels(modelAgent)).toEqual(['gpt-primary', 'gpt-mini', 'claude-sonnet'])

    const harnessAgent = {
      metadata: { name: 'coder' },
      spec: {
        displayName: 'Coder',
        runtime: {
          type: 'Harness',
          harness: {
            edgeRef: { kind: 'LinuxServer', name: 'box' },
            harness: 'antigravity',
            defaultModel: 'gemini-4-hydrogen',
          },
        },
      },
    } as Agent
    expect(agentModels(harnessAgent)).toEqual([])

    const store = {
      models: { data: [] },
      modelProviders: { data: [] },
      edges: {
        data: [
          edgeWithHarness([
            {
              name: 'antigravity',
              detected: true,
              enabled: true,
              ready: true,
              models: [{ id: 'gemini-4-hydrogen', displayName: 'Gemini 4 Hydrogen', reasoningEfforts: ['low', 'medium', 'high', 'xhigh'] }],
            },
          ]),
        ],
      },
    } as unknown as AppStore
    expect(edgeHarnessModelsForAgent(store, harnessAgent)).toEqual([
      { id: 'gemini-4-hydrogen', displayName: 'Gemini 4 Hydrogen', reasoningEfforts: ['low', 'medium', 'high', 'xhigh'] },
    ])
  })

  it('builds edges portal detail paths for LinuxServer and MacOSServer', () => {
    expect(edgeDetailPath('LinuxServer', 'box-1')).toBe('server/box-1')
    expect(edgeDetailPath(undefined, 'box-1')).toBe('server/box-1')
    expect(edgeDetailPath('MacOSServer', 'studio mac')).toBe('mac/studio%20mac')
    expect(edgeDetailPath('LinuxServer', '')).toBe('')
  })
})
