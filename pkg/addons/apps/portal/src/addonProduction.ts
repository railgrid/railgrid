// What the Publishing tab says of an add-on project's production add-on
// (ProjectAddonPromotion, from the promotion verb): whether it is offered to
// the organization's workspaces yet, read off the promotion's steps and the
// production Instance.
import type { ProjectAddonPromotion, ProjectProviderBinding } from './types'

export type AddonCatalogTone = 'muted' | 'warning' | 'danger' | 'success'

export interface AddonCatalogState {
  label: string
  tone: AddonCatalogTone
  detail: string
}

// addonCatalogState is the production add-on's place in the organization's
// catalog. The add-on's server publishes it when it starts, so it is
// published once every step is done and the production Instance is Ready;
// App Studio cannot read the catalog itself.
export function addonCatalogState(addon: ProjectAddonPromotion, production: ProjectProviderBinding | null | undefined): AddonCatalogState {
  if (!addon.request) {
    return {
      label: 'Not requested',
      tone: 'muted',
      detail: 'The first promotion asks for the production add-on, as you. It is offered to the organization\'s workspaces once its server first runs.',
    }
  }
  const failed = addon.steps.find((step) => step.state === 'failed')
  if (failed) return { label: 'Needs attention', tone: 'danger', detail: failed.message || `${failed.name} failed.` }
  const allDone = addon.steps.length > 0 && addon.steps.every((step) => step.state === 'done')
  if (allDone && production?.phase === 'Ready') {
    return {
      label: 'Published',
      tone: 'success',
      detail: 'Its server is running and published the add-on when it started: the organization\'s workspaces bind it from their Add-ons page.',
    }
  }
  const waiting = addon.steps.find((step) => step.state === 'waiting')
  return {
    label: 'Publishing',
    tone: 'warning',
    detail: waiting?.message || 'It is offered to the organization\'s workspaces once its server first runs.',
  }
}
