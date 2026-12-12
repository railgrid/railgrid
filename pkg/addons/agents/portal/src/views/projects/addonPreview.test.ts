import { describe, expect, it } from 'vitest'
import { addonPreviewStatus, canRequestDevelopmentAddon, developmentAddonTarget, isAddonBound, shouldPollDevelopmentAddon } from './addonPreview'

describe('addonPreview helpers', () => {
  it('detects bound add-ons and builds add-on navigation targets', () => {
    const bound = { request: 'rr-dev', displayName: 'Renewal Radar (dev)', addon: 'addon-123', phase: 'Ready', binding: 'Bound' }
    expect(isAddonBound(bound)).toBe(true)
    expect(shouldPollDevelopmentAddon(bound)).toBe(false)
    expect(canRequestDevelopmentAddon(bound)).toBe(false)
    expect(developmentAddonTarget(bound)).toEqual({ addon: 'addon-123' })
    expect(addonPreviewStatus(bound)).toMatchObject({ label: 'Bound', tone: 'success' })
  })

  it('polls while converging and stops on failed or blocked requests', () => {
    const waiting = { request: 'rr-dev', displayName: 'Renewal Radar (dev)', addon: 'addon-123', phase: 'Ready', binding: 'WaitingForPublication' }
    expect(isAddonBound(waiting)).toBe(false)
    expect(shouldPollDevelopmentAddon(waiting)).toBe(true)
    expect(canRequestDevelopmentAddon(waiting)).toBe(false)
    expect(addonPreviewStatus(waiting)).toMatchObject({ label: 'Waiting for server', tone: 'warning' })

    const failed = { request: 'rr-dev', displayName: 'Renewal Radar (dev)', phase: 'Failed', problem: 'refused' }
    expect(shouldPollDevelopmentAddon(failed)).toBe(false)
    expect(canRequestDevelopmentAddon(failed)).toBe(true)
    expect(addonPreviewStatus(failed)).toMatchObject({ label: 'Needs attention', tone: 'danger' })

    const unrequested = { request: 'rr-dev', displayName: 'Metric Desk (dev)' }
    expect(canRequestDevelopmentAddon(unrequested)).toBe(true)
    expect(shouldPollDevelopmentAddon(unrequested)).toBe(false)
    expect(addonPreviewStatus(unrequested)).toMatchObject({ label: 'Not requested', tone: 'muted' })

    const pending = { request: 'rr-dev', displayName: 'Slow App (dev)', phase: 'Pending', problem: '' }
    expect(shouldPollDevelopmentAddon(pending)).toBe(true)
    expect(addonPreviewStatus(pending)).toMatchObject({ label: 'Pending', tone: 'warning' })
  })
})
