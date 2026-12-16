import type { AddonTarget } from '@portal/addons/addonContext'
import type { DevelopmentProcess, ProjectDevelopmentAddon } from '../../projectsApi'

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

// pickServerProcess is the sandbox process that serves the add-on: the
// component named "addon" (the add-on Templates' name for it), else the only
// or first one.
export function pickServerProcess(processes: Record<string, DevelopmentProcess> | null | undefined): DevelopmentProcess | null {
  if (!processes) return null
  if (processes.addon) return processes.addon
  const names = Object.keys(processes).sort()
  return names.length ? processes[names[0]] : null
}

// addonPreviewStatus is where a development add-on stands. server, when
// known, is its sandbox's process: a request can be Ready while the code in
// the sandbox does not start, and then no binding ever comes.
export function addonPreviewStatus(
  addon: ProjectDevelopmentAddon | null | undefined,
  server?: DevelopmentProcess | null,
): AddonPreviewStatus {
  if (!addon) return { label: 'Pending', tone: 'muted', detail: '' }
  if (addon.binding === 'Bound' && addon.addon) {
    return {
      label: 'Bound',
      tone: 'success',
      detail: 'Bound in this workspace. Open it to use its Console pages, kinds, and verbs.',
    }
  }
  if (addon.phase === 'Failed' || addon.problem) {
    // The problem itself is shown once, as the card's notification.
    return {
      label: 'Needs attention',
      tone: addon.phase === 'Failed' ? 'danger' : 'warning',
      detail: 'The development add-on could not be set up; see below.',
    }
  }
  if (addon.phase === 'Deleting') {
    return { label: 'Deleting', tone: 'warning', detail: 'The development add-on is deleting.' }
  }
  if (addon.binding === 'WaitingForPublication' || addon.phase === 'Ready') {
    if (server?.error) {
      return {
        label: 'Sandbox starting',
        tone: 'warning',
        detail: 'The sandbox is not reachable yet; a new sandbox can take a few minutes while it pulls its image. The add-on is bound here once its server starts.',
      }
    }
    if (server?.configured && !server.running) {
      return {
        label: 'Server stopped',
        tone: 'danger',
        detail: 'The add-on\'s server is not running, so the add-on cannot be published or bound. Its last log lines are below: fix the code (or ask the assistant to), and the sandbox starts it again on the next change.',
      }
    }
    if (server?.running && !server.portReachable) {
      return { label: 'Server starting', tone: 'warning', detail: 'The add-on\'s server is starting. The add-on is bound here once it has published it.' }
    }
    if (server?.running) {
      return { label: 'Publishing', tone: 'warning', detail: 'The add-on\'s server is running; the add-on is bound here within a few seconds.' }
    }
    return {
      label: 'Waiting for server',
      tone: 'warning',
      detail: 'Waiting for the sandbox to start the add-on\'s server, which publishes the add-on so this workspace can bind it.',
    }
  }
  if (addon.phase) {
    return { label: addon.phase, tone: 'warning', detail: 'Provisioning the development add-on…' }
  }
  return { label: 'Not requested', tone: 'muted', detail: 'Request the development add-on to serve and bind it here.' }
}
