import { describe, expect, it } from 'vitest'
import { elementTag, guestbookStatus, newGuestbook, statusTone, type Guestbook } from './addon'

describe('elementTag', () => {
  const script = (attrs: Record<string, string>) => ({ getAttribute: (name: string) => attrs[name] ?? null })
  it('is the name the console gives the script', () => {
    expect(elementTag(script({ 'data-railgrid-element': 'railgrid-addon-addon-1f3a-0123456789ab' }))).toBe('railgrid-addon-addon-1f3a-0123456789ab')
  })
  it('falls back to the build name without one', () => {
    expect(elementTag(null)).toBe('railgrid-addon-guestbook')
    expect(elementTag(script({ 'data-railgrid-element': '  ' }))).toBe('railgrid-addon-guestbook')
  })
})

describe('guestbookStatus', () => {
  const book = (generation: number, observed: number, ready: string): Guestbook => ({
    metadata: { name: 'g', generation },
    status: { observedGeneration: observed, conditions: [{ type: 'Ready', status: ready }] },
  })
  it('is Open or Closed once the add-on has seen the current spec', () => {
    expect(guestbookStatus(book(2, 2, 'True'))).toBe('Open')
    expect(guestbookStatus(book(2, 2, 'False'))).toBe('Closed')
  })
  it('is Pending while the add-on has not caught up', () => {
    expect(guestbookStatus(book(3, 2, 'True'))).toBe('Pending')
    expect(guestbookStatus({ metadata: { name: 'g' } })).toBe('Pending')
  })
  it('is Deleting once deletion started', () => {
    expect(guestbookStatus({ metadata: { name: 'g', deletionTimestamp: '2026-01-01T00:00:00Z' } })).toBe('Deleting')
  })
  it('has a tone for each', () => {
    expect([statusTone('Open'), statusTone('Closed'), statusTone('Pending'), statusTone('Deleting')]).toEqual(['success', 'muted', 'warning', 'danger'])
  })
})

it('newGuestbook is a whole object of the API', () => {
  expect(newGuestbook('offsite', 'Team offsite')).toEqual({
    apiVersion: 'guestbook.railgrid.ai/v1alpha1',
    kind: 'Guestbook',
    metadata: { name: 'offsite' },
    spec: { title: 'Team offsite' },
  })
})
