import { describe, expect, it } from 'vitest'
import {
  MODEL_PROVIDER_ANTIGRAVITY,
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

describe('antigravity harness config helpers', () => {
  it('maps antigravity label and harness name', () => {
    expect(harnessLabel(MODEL_PROVIDER_ANTIGRAVITY)).toBe('Antigravity')
    expect(harnessName(MODEL_PROVIDER_ANTIGRAVITY)).toBe('antigravity')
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

  it('collects harness modelRef, background, and additional models and resolves edge harness catalog', () => {
    const agent = {
      metadata: { name: 'coder' },
      spec: {
        displayName: 'Coder',
        runtime: {
          type: 'Harness',
          harness: {
            edgeRef: { kind: 'LinuxServer', name: 'box' },
            modelRef: { name: 'agy-hydrogen' },
            background: { name: 'agy-flash' },
            models: [{ name: 'agy-neon' }],
          },
        },
      },
    } as Agent
    expect(agentModels(agent)).toEqual(['agy-hydrogen', 'agy-flash', 'agy-neon'])

    const store = {
      models: {
        data: [{ metadata: { name: 'agy-hydrogen' }, spec: { providerRef: { name: 'antigravity' }, model: 'gemini-4-hydrogen' } }],
      },
      modelProviders: {
        data: [{ metadata: { name: 'antigravity' }, spec: { type: 'antigravity', authMode: 'host' } }],
      },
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
    expect(edgeHarnessModelsForAgent(store, agent)).toEqual([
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
