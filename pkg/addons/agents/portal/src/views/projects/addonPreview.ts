import type { AddonTarget } from '@portal/addons/addonContext'
import type { ProjectDevelopmentAddon } from '../../projectsApi'

export interface AddonPreviewStatus {
  label: string
  tone: 'success' | 'warning' | 'danger' | 'muted'
  detail: string
}

export function isAddonBound(addon: ProjectDevelopmentAddon | null | undefined): boolean {
  return Boolean(addon?.addon && addon?.binding === 'Bound')
}

export function canRequestDevelopmentAddon(addon: ProjectDevelopmentAddon | null | undefined): boolean {
  return Boolean(
    addon &&
    !isAddonBound(addon) &&
    addon.phase !== 'Deleting' &&
    (addon.phase === 'Failed' || Boolean(addon.problem) || !addon.addon),
  )
}

export function shouldPollDevelopmentAddon(addon: ProjectDevelopmentAddon | null | undefined): boolean {
  if (!addon) return false
  if (isAddonBound(addon)) return false
  if (addon.phase === 'Failed' || addon.phase === 'Deleting' || Boolean(addon.problem)) return false
  if (!addon.phase && !addon.addon && !addon.binding) return false
  return true
}

export function developmentAddonTarget(addon: ProjectDevelopmentAddon | null | undefined): AddonTarget {
  return addon?.addon ? { addon: addon.addon } : { console: 'home' }
}

export function addonPreviewStatus(addon: ProjectDevelopmentAddon | null | undefined): AddonPreviewStatus {
  if (!addon) return { label: 'Pending', tone: 'muted', detail: '' }
  if (addon.binding === 'Bound' && addon.addon) {
    return {
      label: 'Bound',
      tone: 'success',
      detail: 'Bound in this workspace. Open it to use its Console pages, kinds, and verbs.',
    }
  }
  if (addon.phase === 'Failed' || addon.problem) {
    return {
      label: 'Needs attention',
      tone: addon.phase === 'Failed' ? 'danger' : 'warning',
      detail: addon.problem || addon.message || 'The development add-on request needs attention.',
    }
  }
  if (addon.phase === 'Deleting') {
    return { label: 'Deleting', tone: 'warning', detail: addon.message || 'The development add-on is deleting.' }
  }
  if (addon.binding === 'WaitingForPublication' || addon.phase === 'Ready') {
    return {
      label: 'Waiting for server',
      tone: 'warning',
      detail: addon.message || 'Waiting for the sandbox to publish the add-on so this workspace can bind it.',
    }
  }
  if (addon.phase) {
    return { label: addon.phase, tone: 'warning', detail: addon.message || 'Provisioning the development add-on…' }
  }
  return { label: 'Not requested', tone: 'muted', detail: 'Request the development add-on to serve and bind it here.' }
}
