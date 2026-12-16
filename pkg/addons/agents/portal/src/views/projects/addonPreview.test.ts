import { describe, expect, it } from 'vitest'
import { addonPreviewStatus, canRequestDevelopmentAddon, developmentAddonTarget, isAddonBound, pickServerProcess, shouldPollDevelopmentAddon } from './addonPreview'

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

  it('says where the server stands while the add-on waits for it', () => {
    const waiting = { request: 'rr-dev', displayName: 'RR (dev)', addon: 'addon-1', phase: 'Ready', binding: 'WaitingForPublication', message: 'The add-on addon-1 is ready; its server\'s kubeconfig is in the Secret x.' }
    // The request's own Ready message never reads as the add-on being ready.
    expect(addonPreviewStatus(waiting).detail).not.toContain('is ready')
    expect(addonPreviewStatus(waiting, { configured: true, running: false, portReachable: false }).label).toBe('Server stopped')
    expect(addonPreviewStatus(waiting, { configured: true, running: true, portReachable: false }).label).toBe('Server starting')
    expect(addonPreviewStatus(waiting, { configured: true, running: true, portReachable: true }).label).toBe('Publishing')
    expect(addonPreviewStatus(waiting, { configured: false, running: false, portReachable: false, error: 'unreachable' }).label).toBe('Sandbox starting')
  })

  it('does not repeat the problem in the detail, which the card shows once', () => {
    const failed = { request: 'rr-dev', displayName: 'RR (dev)', phase: 'Failed', problem: 'refused because of RBAC' }
    expect(addonPreviewStatus(failed).detail).not.toContain('RBAC')
  })

  it('picks the add-on component as the server', () => {
    const addon = { configured: true, running: true, portReachable: true }
    const other = { configured: true, running: false, portReachable: false }
    expect(pickServerProcess({ web: other, addon })).toBe(addon)
    expect(pickServerProcess({ web: other })).toBe(other)
    expect(pickServerProcess({})).toBeNull()
    expect(pickServerProcess(null)).toBeNull()
  })
})
