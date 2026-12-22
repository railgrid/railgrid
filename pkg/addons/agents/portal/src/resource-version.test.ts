import { describe, expect, it } from 'vitest'
import { isNewerResourceVersion, pickFreshAgent } from './resource-version'
import type { Agent } from './types'

function agentWith(generation?: number, resourceVersion?: string, displayName = 'agent'): Agent {
  return {
    apiVersion: 'agents.ai.railgrid.ai/v1alpha1',
    kind: 'Agent',
    metadata: {
      name: 'workspace-assistant',
      ...(generation !== undefined ? { generation } : {}),
      ...(resourceVersion !== undefined ? { resourceVersion } : {}),
    },
    spec: {
      displayName,
      runtime: { type: 'Model', model: { modelRef: { name: 'gpt-4.1' } } },
    },
  }
}

describe('isNewerResourceVersion', () => {
  it('handles missing versions', () => {
    expect(isNewerResourceVersion('', '10')).toBe(false)
    expect(isNewerResourceVersion('', '')).toBe(false)
    expect(isNewerResourceVersion('1', '')).toBe(true)
  })

  it('compares numeric versions with BigInt precision', () => {
    expect(isNewerResourceVersion('10', '9')).toBe(true)
    expect(isNewerResourceVersion('9', '10')).toBe(false)
    expect(isNewerResourceVersion('10', '10')).toBe(false)
    expect(isNewerResourceVersion('9007199254740993001', '9007199254740993000')).toBe(true)
    expect(isNewerResourceVersion('9007199254740993000', '9007199254740993001')).toBe(false)
  })

  it('falls back to inequality for non-numeric versions', () => {
    expect(isNewerResourceVersion('rv-b', 'rv-a')).toBe(true)
    expect(isNewerResourceVersion('rv-a', 'rv-a')).toBe(false)
  })
})

describe('pickFreshAgent', () => {
  it('returns patched when stored is missing', () => {
    const patched = agentWith(2, '20', 'patched')
    expect(pickFreshAgent(undefined, patched)).toBe(patched)
  })

  it('prefers higher metadata.generation over resourceVersion', () => {
    const stored = agentWith(3, '100', 'stored')
    const patched = agentWith(2, '200', 'patched')
    expect(pickFreshAgent(stored, patched)).toBe(stored)
    expect(pickFreshAgent(patched, stored)).toBe(stored)
  })

  it('breaks generation ties using resourceVersion and keeps stored when equal', () => {
    const older = agentWith(2, '10', 'older')
    const newer = agentWith(2, '11', 'newer')
    const same = agentWith(2, '11', 'same')
    expect(pickFreshAgent(older, newer)).toBe(newer)
    expect(pickFreshAgent(newer, older)).toBe(newer)
    expect(pickFreshAgent(newer, same)).toBe(newer)
  })

  it('handles missing resourceVersion values', () => {
    const withVer = agentWith(2, '10', 'withVer')
    const noVer = agentWith(2, '', 'noVer')
    expect(pickFreshAgent(noVer, withVer)).toBe(withVer)
    expect(pickFreshAgent(withVer, noVer)).toBe(withVer)
  })
})
