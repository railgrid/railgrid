import { describe, expect, it } from 'vitest'
import type { WebhookDelivery } from '../types'
import { deliveryOptionLabel, deliveryOutcomeLabel, deliveryOutcomeTone, deliveryWhat, parseHeaderLines, routeText, webhookURL } from './webhook-deliveries'

const delivery = (over: Partial<WebhookDelivery> = {}): WebhookDelivery => ({
  id: 'd1', webhookName: 'gh', receivedAt: '2026-12-05T10:00:00Z', outcome: 'filtered', bodySize: 0, routes: [], ...over,
})

describe('webhook deliveries', () => {
  it('labels outcomes and tones', () => {
    expect(deliveryOutcomeLabel('noTask')).toBe('No task')
    expect(deliveryOutcomeLabel('weird')).toBe('weird')
    expect(deliveryOutcomeTone('fired')).toBe('success')
    expect(deliveryOutcomeTone('unrouted')).toBe('warning')
  })

  it('reads what a delivery was', () => {
    expect(deliveryWhat({ eventType: 'pull_request', action: 'opened' })).toBe('pull_request · opened')
    expect(deliveryWhat({ contentType: 'application/json; charset=utf-8' })).toBe('application/json')
    expect(routeText({ trigger: 'on-pr', outcome: 'filtered', reason: 'eventType does not match' })).toBe('on-pr filtered: eventType does not match')
  })

  it('names a delivery for one trigger by its route', () => {
    const d = delivery({ eventType: 'push', repository: 'o/r', routes: [{ trigger: 't', outcome: 'fired', runName: 'r1' }] })
    expect(deliveryOptionLabel(d, () => 'now', 't')).toBe('now · push · o/r · fired')
    expect(deliveryOptionLabel(d, () => 'now', 'other')).toBe('now · push · o/r · not routed here')
  })

  it('takes the URL the add-on wrote and parses pasted headers', () => {
    expect(webhookURL({ status: { url: 'https://hooks.example.com/webhooks/c/gh/tok' } })).toBe('https://hooks.example.com/webhooks/c/gh/tok')
    expect(webhookURL(undefined)).toBe('')
    expect(parseHeaderLines('X-GitHub-Event: push\nno colon\nX-A: b: c')).toEqual({ 'X-GitHub-Event': 'push', 'X-A': 'b: c' })
  })
})
