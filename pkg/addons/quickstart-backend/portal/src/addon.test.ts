import { describe, expect, it } from 'vitest'
import { elementTag, newRota, parseMembers, rotaStatus, type Rota } from './addon'

describe('elementTag', () => {
  const script = (attrs: Record<string, string>) => ({ getAttribute: (name: string) => attrs[name] ?? null })
  it('is the name the console gives the script, or the build name', () => {
    expect(elementTag(script({ 'data-railgrid-element': 'railgrid-addon-addon-1f3a-0123456789ab' }))).toBe('railgrid-addon-addon-1f3a-0123456789ab')
    expect(elementTag(null)).toBe('railgrid-addon-oncall')
  })
})

describe('rotaStatus', () => {
  const rota = (generation: number, observed: number, ready?: string): Rota => ({
    metadata: { name: 'r', generation },
    status: { observedGeneration: observed, conditions: ready ? [{ type: 'Ready', status: ready }] : [] },
  })
  it('is Ready once the shifts are planned for the current spec', () => {
    expect(rotaStatus(rota(2, 2, 'True'))).toBe('Ready')
  })
  it('is Pending while the add-on has not caught up, Failed when it could not plan', () => {
    expect(rotaStatus(rota(3, 2, 'True'))).toBe('Pending')
    expect(rotaStatus(rota(1, 0))).toBe('Pending')
    expect(rotaStatus(rota(1, 0, 'False'))).toBe('Failed')
  })
})

describe('the create form', () => {
  it('reads members from commas and lines, once each', () => {
    expect(parseMembers('alice, bob\ncarol,, alice ')).toEqual(['alice', 'bob', 'carol'])
  })
  it('makes a whole Rota, its start in RFC 3339', () => {
    expect(newRota('platform', ['alice', 'bob'], new Date('2026-12-07T09:00:00.000Z'), 12, 2)).toEqual({
      apiVersion: 'oncall.railgrid.ai/v1alpha1',
      kind: 'Rota',
      metadata: { name: 'platform' },
      spec: { members: [{ name: 'alice' }, { name: 'bob' }], start: '2026-12-07T09:00:00Z', shiftHours: 12, weeks: 2 },
    })
  })
})
