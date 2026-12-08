import { describe, expect, it } from 'vitest'

import { addonCatalogState } from './addonProduction'
import type { ProjectAddonPromotion } from './types'

function addon(steps: ProjectAddonPromotion['steps'], request = 'shop-prod'): ProjectAddonPromotion {
  return { request, displayName: 'Shop', steps, mayPromote: true, bindingNote: '', pagesNote: '', rollbackNote: '' }
}

const done = { name: 'x', state: 'done' as const }

describe('addonCatalogState', () => {
  it('is not requested before the first promotion', () => {
    expect(addonCatalogState(addon([], ''), null).label).toBe('Not requested')
  })

  it('says why a step failed', () => {
    const state = addonCatalogState(addon([done, { name: 'Server kubeconfig written', state: 'failed', message: 'refused' }]), null)
    expect(state).toMatchObject({ label: 'Needs attention', tone: 'danger', detail: 'refused' })
  })

  it('waits on the step that waits, and on the Instance', () => {
    expect(addonCatalogState(addon([done, { name: 'k', state: 'waiting', message: 'writing' }]), null)).toMatchObject({ label: 'Publishing', detail: 'writing' })
    expect(addonCatalogState(addon([done, done, done]), { name: 'prod', provider: 'apps', kind: 'providerResource', phase: 'Pending' }).label).toBe('Publishing')
  })

  it('is published once every step is done and production is Ready', () => {
    expect(addonCatalogState(addon([done, done, done]), { name: 'prod', provider: 'apps', kind: 'providerResource', phase: 'Ready' }).label).toBe('Published')
  })
})
