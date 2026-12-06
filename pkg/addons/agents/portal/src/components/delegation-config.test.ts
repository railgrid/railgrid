import { describe, expect, it } from 'vitest'
import type { Agent, Run } from '../types'
import { delegateNames, delegatesNext, selfConfigBlock, selfConfigOf, validateSpawnLimit } from './delegation-config'
import { childRunsOf } from './lineage'

function agent(spec: Partial<Agent['spec']> = {}): Agent {
  return { metadata: { name: 'a' }, spec: { displayName: 'A', runtime: { type: 'Model' }, ...spec } } as Agent
}

describe('delegates', () => {
  it('turns a delegate on and off, keeping the order and no duplicates', () => {
    const a = agent({ delegates: [{ name: 'b' }, { name: 'c' }] })
    expect(delegateNames(a)).toEqual(['b', 'c'])
    expect(delegatesNext(a, 'd', true)).toEqual(['b', 'c', 'd'])
    expect(delegatesNext(a, 'b', true)).toEqual(['b', 'c'])
    expect(delegatesNext(a, 'b', false)).toEqual(['c'])
  })

  it('holds the spawn limits to what the schema takes', () => {
    expect(validateSpawnLimit('', 20)).toBe('')
    expect(validateSpawnLimit('20', 20)).toBe('')
    expect(validateSpawnLimit('21', 20)).not.toBe('')
    expect(validateSpawnLimit('0', 8)).not.toBe('')
    expect(validateSpawnLimit('2.5', 8)).not.toBe('')
  })
})

describe('self-configuration', () => {
  it('reads an unset block as off, every scope, approval Unattended', () => {
    expect(selfConfigOf(agent())).toEqual({ enabled: false, scopes: ['Prompt', 'Triggers', 'Memory'], approval: 'Unattended' })
  })

  it('writes the whole block with its scopes spelled out', () => {
    const a = agent({ selfConfiguration: { enabled: true, scopes: [{ name: 'Memory' }], approval: 'Always' } })
    expect(selfConfigBlock(a, { scopes: ['Memory', 'Prompt'] })).toEqual({
      enabled: true, scopes: [{ name: 'Prompt' }, { name: 'Memory' }], approval: 'Always',
    })
    expect(selfConfigBlock(agent(), { enabled: true })).toEqual({
      enabled: true, scopes: [{ name: 'Prompt' }, { name: 'Triggers' }, { name: 'Memory' }], approval: 'Unattended',
    })
  })

  it('refuses an enabled block with no scope', () => {
    expect(selfConfigBlock(agent({ selfConfiguration: { enabled: true } }), { scopes: [] })).toBeNull()
  })
})

describe('lineage', () => {
  it('lists the runs a run handed over, oldest first, by their spec', () => {
    const run = (name: string, parent: string | undefined, at: string) => ({
      metadata: { name, creationTimestamp: at },
      spec: { agentRef: 'b', trigger: 'delegation', ...(parent ? { parentRunRef: { name: parent, agentRef: 'a', sessionID: 's', turnID: 't', callID: 'c' } } : {}) },
    }) as Run
    const got = childRunsOf('p', [run('late', 'p', '2026-12-05T10:00:02Z'), run('other', 'q', '2026-12-05T10:00:00Z'), run('early', 'p', '2026-12-05T10:00:01Z'), run('none', undefined, '')])
    expect(got.map(r => r.metadata.name)).toEqual(['early', 'late'])
  })
})
