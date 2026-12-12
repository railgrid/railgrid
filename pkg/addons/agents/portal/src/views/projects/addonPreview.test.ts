import { describe, expect, it } from 'vitest'
import { addonPreviewStatus, developmentAddonTarget, isAddonBound, shouldPollDevelopmentAddon } from './addonPreview'

describe('addonPreview helpers', () => {
  it('detects bound add-ons and builds add-on navigation targets', () => {
    const bound = { request: 'rr-dev', displayName: 'Renewal Radar (dev)', addon: 'addon-123', phase: 'Ready', binding: 'Bound' }
    expect(isAddonBound(bound)).toBe(true)
    expect(shouldPollDevelopmentAddon(bound)).toBe(false)
    expect(developmentAddonTarget(bound)).toEqual({ addon: 'addon-123' })
    expect(addonPreviewStatus(bound)).toMatchObject({ label: 'Bound', tone: 'success' })
  })

  it('polls while converging and stops on failed or blocked requests', () => {
    const waiting = { request: 'rr-dev', displayName: 'Renewal Radar (dev)', addon: 'addon-123', phase: 'Ready', binding: 'WaitingForPublication' }
    expect(isAddonBound(waiting)).toBe(false)
    expect(shouldPollDevelopmentAddon(waiting)).toBe(true)
    expect(addonPreviewStatus(waiting)).toMatchObject({ label: 'Waiting for server', tone: 'warning' })

    const failed = { request: 'rr-dev', displayName: 'Renewal Radar (dev)', phase: 'Failed', problem: 'refused' }
    expect(shouldPollDevelopmentAddon(failed)).toBe(false)
    expect(addonPreviewStatus(failed)).toMatchObject({ label: 'Needs attention', tone: 'danger' })
  })
})
