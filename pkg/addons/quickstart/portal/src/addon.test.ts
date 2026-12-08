import { describe, expect, it } from 'vitest'
import { elementTag, greetingStatus, newGreeting, type Greeting } from './addon'

describe('elementTag', () => {
  const script = (attrs: Record<string, string>) => ({ getAttribute: (name: string) => attrs[name] ?? null })
  it('is the name the console gives the script', () => {
    expect(elementTag(script({ 'data-railgrid-element': 'railgrid-addon-addon-1f3a-0123456789ab' }))).toBe('railgrid-addon-addon-1f3a-0123456789ab')
  })
  it('falls back to the build name without one', () => {
    expect(elementTag(null)).toBe('railgrid-addon-quickstart')
    expect(elementTag(script({}))).toBe('railgrid-addon-quickstart')
    expect(elementTag(script({ 'data-railgrid-element': '  ' }))).toBe('railgrid-addon-quickstart')
  })
})

describe('greetingStatus', () => {
  const greeting = (generation: number, observed: number, ready: string): Greeting => ({
    metadata: { name: 'g', generation },
    status: { observedGeneration: observed, conditions: [{ type: 'Ready', status: ready }] },
  })
  it('is Ready once the message is written for the current spec', () => {
    expect(greetingStatus(greeting(2, 2, 'True'))).toBe('Ready')
  })
  it('is Pending while the add-on has not caught up', () => {
    expect(greetingStatus(greeting(3, 2, 'True'))).toBe('Pending')
    expect(greetingStatus(greeting(1, 1, 'False'))).toBe('Pending')
    expect(greetingStatus({ metadata: { name: 'g' } })).toBe('Pending')
  })
  it('is Deleting once deletion started', () => {
    expect(greetingStatus({ metadata: { name: 'g', deletionTimestamp: '2026-01-01T00:00:00Z' } })).toBe('Deleting')
  })
})

it('newGreeting is a whole object of the API', () => {
  expect(newGreeting('hi', 'World')).toEqual({
    apiVersion: 'quickstart.railgrid.ai/v1alpha1',
    kind: 'Greeting',
    metadata: { name: 'hi' },
    spec: { name: 'World' },
  })
})
