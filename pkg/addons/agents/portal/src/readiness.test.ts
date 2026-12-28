import { describe, expect, it } from 'vitest'
import { isAgentConditionsReady, pickPreferredAgentName } from '@portal/agentkit/agentSelection'
import { ApiError } from './api'
import { agentReadiness, agentSetupSteps, applyRefusal, isNotReadyAnswer, notReadyText, pickHealthyFallbackAgent, preferredAgentName, readinessPollDelay, refusalHolds } from './readiness'
import type { Agent, Condition } from './types'

function agent(conditions?: Condition[], generation = 1): Agent {
  return {
    metadata: { name: 'helper', generation, resourceVersion: '7' },
    spec: { runtime: { type: 'Model', model: { modelRef: { name: 'gpt' } } } },
    ...(conditions ? { status: { conditions } } : {}),
  } as unknown as Agent
}

const T = (type: string, observedGeneration = 1): Condition => ({ type, status: 'True', reason: 'Valid', observedGeneration })
const F = (type: string, reason: string, message = '', observedGeneration = 1): Condition => ({ type, status: 'False', reason, message, observedGeneration })

const allTrue = ['Validated', 'IdentityReady', 'PermissionsReady', 'ModelUsable', 'ToolConnectionsUsable', 'SkillsResolved', 'ChannelsResolved', 'BackendReady', 'Ready'].map(t => T(t))

describe('agentReadiness', () => {
  it('is loading before the agent is read', () => {
    expect(agentReadiness(undefined)).toMatchObject({ ready: false, state: 'loading' })
  })

  it('treats an agent with no conditions as not ready: identity first', () => {
    expect(agentReadiness(agent())).toMatchObject({ ready: false, state: 'waiting', condition: 'IdentityReady' })
    expect(agentReadiness(agent([]))).toMatchObject({ ready: false, state: 'waiting', condition: 'IdentityReady' })
  })

  it('is ready only when Ready and PermissionsReady are both True', () => {
    expect(agentReadiness(agent(allTrue))).toEqual({ ready: true, state: 'ready', line: '' })
    // An older controller reports Ready without PermissionsReady: not ready.
    const noPermissions = allTrue.filter(c => c.type !== 'PermissionsReady')
    expect(agentReadiness(agent(noPermissions))).toMatchObject({ ready: false, state: 'waiting', condition: 'PermissionsReady', line: 'Setting up permissions…' })
  })

  it('walks identity, then permissions, then the model, then the backend', () => {
    expect(agentReadiness(agent([T('IdentityReady'), F('PermissionsReady', 'IdentityPending'), F('ModelUsable', 'IdentityPending'), F('Ready', 'NotReady')])).condition).toBe('PermissionsReady')
    expect(agentReadiness(agent([T('IdentityReady'), T('PermissionsReady'), { type: 'ModelUsable', status: 'Unknown' }, F('Ready', 'NotReady')])).condition).toBe('ModelUsable')
    expect(agentReadiness(agent([T('IdentityReady'), T('PermissionsReady'), T('ModelUsable'), F('BackendReady', 'Pending'), F('Ready', 'NotReady')])).line).toBe('Waiting for the agent’s runtime…')
  })

  it('shows a reason a person must fix ahead of steps still in progress, with where to fix it', () => {
    const missingModel = agentReadiness(agent([F('IdentityReady', 'IdentityPending'), F('ModelUsable', 'NotFound', 'Model "gpt" is not there'), F('Ready', 'NotReady')]))
    expect(missingModel).toMatchObject({ state: 'blocked', condition: 'ModelUsable', reason: 'NotFound', line: 'Model "gpt" is not there', fix: 'models' })
    const edge = agentReadiness(agent([T('IdentityReady'), T('PermissionsReady'), T('ModelUsable'), F('BackendReady', 'HarnessNotReady', 'LinuxServer "box" does not report the claude-code harness ready'), F('Ready', 'NotReady')]))
    expect(edge).toMatchObject({ state: 'blocked', condition: 'BackendReady', reason: 'HarnessNotReady', fix: 'config', fixLabel: 'Open configuration' })
    const hostAuthDisabled = agentReadiness(agent([T('IdentityReady'), T('PermissionsReady'), T('ModelUsable'), F('BackendReady', 'HarnessHostAuthDisabled', 'Antigravity host login is disabled on box'), F('Ready', 'NotReady')]))
    expect(hostAuthDisabled).toMatchObject({ state: 'blocked', condition: 'BackendReady', reason: 'HarnessHostAuthDisabled', fix: 'config', fixLabel: 'Open configuration' })
    const hostAuthRequired = agentReadiness(agent([T('IdentityReady'), T('PermissionsReady'), T('ModelUsable'), F('BackendReady', 'HarnessHostAuthRequired', 'Run agy acp --login on box'), F('Ready', 'NotReady')]))
    expect(hostAuthRequired).toMatchObject({ state: 'blocked', condition: 'BackendReady', reason: 'HarnessHostAuthRequired', fix: 'config', fixLabel: 'Open configuration' })
    const noModel = agentReadiness(agent([F('Validated', 'InvalidSpec', 'spec.runtime.model.modelRef names no Model'), F('ModelUsable', 'InvalidSpec', 'the agent names no Model')]))
    expect(noModel).toMatchObject({ state: 'blocked', condition: 'ModelUsable', reason: 'InvalidSpec', fix: 'config' })
  })

  it('does not trust conditions written for an older generation', () => {
    const old = allTrue.map(c => ({ ...c, observedGeneration: 1 }))
    expect(agentReadiness(agent(old, 2))).toMatchObject({ ready: false, state: 'waiting', condition: 'IdentityReady' })
    // A stale blocking reason is not shown either: the new spec may fix it.
    expect(agentReadiness(agent([F('ModelUsable', 'NotFound', 'gone', 1)], 2)).state).toBe('waiting')
  })

  it('falls back to Ready itself when every step is True but Ready is not', () => {
    const steps = allTrue.filter(c => c.type !== 'Ready')
    expect(agentReadiness(agent([...steps, F('Ready', 'NotReady')]))).toMatchObject({ state: 'waiting', condition: 'Ready', line: 'Finishing setup…' })
  })
})

describe('agentSetupSteps', () => {
  it('always lists identity and permissions, and the rest as reported', () => {
    expect(agentSetupSteps(agent()).map(s => [s.type, s.state])).toEqual([['IdentityReady', 'current'], ['PermissionsReady', 'pending']])
    const steps = agentSetupSteps(agent([T('IdentityReady'), F('PermissionsReady', 'IdentityPending'), F('ModelUsable', 'IdentityPending'), T('Validated')]))
    expect(steps.map(s => [s.label, s.state])).toEqual([['Identity', 'done'], ['Permissions', 'current'], ['Model', 'pending'], ['Configuration', 'done']])
  })
})

describe('the 409 refusal', () => {
  it('tells a not-ready refusal from a turn already running', () => {
    expect(isNotReadyAnswer(new ApiError(409, 'not ready: PermissionsReady is False'))).toBe(true)
    expect(isNotReadyAnswer(new ApiError(409, 'agent helper is not ready: waiting for its role', 'not_ready'))).toBe(true)
    expect(isNotReadyAnswer(new ApiError(409, 'not_ready: PermissionsReady: the role is not in force yet'))).toBe(true)
    expect(isNotReadyAnswer(new ApiError(409, 'a turn is already running', 'turn_active'))).toBe(false)
    expect(isNotReadyAnswer(new ApiError(500, 'not ready'))).toBe(false)
    expect(isNotReadyAnswer(null)).toBe(false)
    expect(notReadyText(new ApiError(409, 'not ready: identity'))).toBe('not ready: identity')
  })

  it('holds a ready-looking agent until it changes or the hold runs out', () => {
    const ready = agentReadiness(agent(allTrue))
    const refusal = { message: 'not ready: permissions', resourceVersion: '7', until: 1000 }
    expect(applyRefusal(ready, refusal, '7')).toMatchObject({ ready: false, state: 'waiting', line: 'not ready: permissions' })
    expect(applyRefusal(ready, refusal, '8')).toBe(ready)
    expect(applyRefusal(ready, null, '7')).toBe(ready)
    expect(refusalHolds(refusal, '7', 999)).toBe(true)
    expect(refusalHolds(refusal, '7', 1000)).toBe(false)
    expect(refusalHolds(refusal, '8', 0)).toBe(false)
  })
})

describe('readinessPollDelay', () => {
  it('backs off and settles', () => {
    expect(readinessPollDelay(0)).toBe(1000)
    expect(readinessPollDelay(3)).toBeGreaterThan(readinessPollDelay(1))
    expect(readinessPollDelay(50)).toBe(15000)
  })
})

describe('preferredAgentName and pickHealthyFallbackAgent', () => {
  const named = (name: string, conditions?: Condition[]): Agent => ({
    ...agent(conditions),
    metadata: { name, generation: 1, resourceVersion: '7' },
  })

  it('prefers assistant, then workspace-assistant, then the first agent', () => {
    const a = named('alpha', allTrue)
    const ws = named('workspace-assistant', allTrue)
    const asst = named('assistant', allTrue)

    expect(preferredAgentName([])).toBe('')
    expect(preferredAgentName([a, ws, asst])).toBe('assistant')
    expect(preferredAgentName([a, ws])).toBe('workspace-assistant')
    expect(preferredAgentName([a])).toBe('alpha')
  })

  it('returns empty string when no agents are ready', () => {
    expect(pickHealthyFallbackAgent([])).toBe('')
    expect(pickHealthyFallbackAgent([named('broken', [F('ModelUsable', 'NotFound')])])).toBe('')
  })

  it('applies preferredAgentName ordering only across ready agents', () => {
    const a = named('alpha', allTrue)
    const ws = named('workspace-assistant', allTrue)
    const asst = named('assistant', allTrue)
    const broken = named('broken', [F('ModelUsable', 'NotFound')])
    const brokenAssistant = named('assistant', [F('ModelUsable', 'NotFound')])

    expect(pickHealthyFallbackAgent([broken, a, ws, asst])).toBe('assistant')
    expect(pickHealthyFallbackAgent([brokenAssistant, a, ws])).toBe('workspace-assistant')
    expect(pickHealthyFallbackAgent([broken, a])).toBe('alpha')
  })

  it('agrees with shared pickPreferredAgentName + isAgentConditionsReady across ready, degraded, and stale lists', () => {
    const cases: Agent[][] = [
      [],
      [named('alpha', allTrue), named('workspace-assistant', allTrue), named('assistant', allTrue)],
      [named('alpha', allTrue), named('workspace-assistant', allTrue), named('assistant', [F('ModelUsable', 'NotFound')])],
      [named('alpha', [F('Ready', 'NotReady')]), named('assistant', [T('Ready')])], // missing PermissionsReady
      [
        { ...named('assistant', allTrue.map(c => ({ ...c, observedGeneration: 1 }))), metadata: { name: 'assistant', generation: 2, resourceVersion: '7' } },
        named('alpha', allTrue),
      ],
      [named('alpha', [F('Ready', 'NotReady')]), named('assistant', [F('Ready', 'NotReady')])],
    ]
    for (const list of cases) {
      const overlayPick = pickPreferredAgentName(
        list.map(a => ({ name: a.metadata.name, ready: isAgentConditionsReady(a.status?.conditions, a.metadata.generation) })),
      )
      const addonPick = pickHealthyFallbackAgent(list) || preferredAgentName(list)
      expect(overlayPick).toBe(addonPick)
    }
  })
})
