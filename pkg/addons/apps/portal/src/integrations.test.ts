import { describe, expect, it } from 'vitest'
import {
  buildProjectIntegrationConsentRequest,
  buildProjectIntegrationRevokePayload,
  catalogActionsForCard,
  integrationAlias,
  listedCandidates,
  normalizeIntegrationsResponse,
  projectIntegrationCardEntries,
  projectIntegrationConsentState,
  providerTools,
  type AvailableProjectIntegration,
  type ProjectIntegration,
  type ProviderAction,
  type ProviderItem,
} from './integrations'

const digest = (c: string) => `sha256:${c.repeat(64)}`
const action = (name: string, d = digest('a')): ProviderAction => ({
  id: `${name}/v1alpha1`, name, version: 'v1alpha1', schemaDigest: d, consent: { required: true },
})
const ref = { name: 'orders-db', apiVersion: 'infrastructure.railgrid.ai/v1alpha1', kind: 'Instance', resource: 'instances' }
const providers: ProviderItem[] = [{
  name: 'infrastructure', displayName: 'Infrastructure', ready: true, ui: true,
  export: { name: 'infrastructure.providers.railgrid.ai', resources: [{ name: 'instances', apiVersion: ref.apiVersion, kind: 'Instance', actions: [action('env'), action('restart')] }] },
}, { name: 'code', ready: true, ui: false, export: { name: 'code', resources: [] } }]

const connected: ProjectIntegration = {
  environment: 'development', alias: 'db', provider: 'infrastructure', kind: 'providerReference', resourceRef: ref,
  allowedActions: [{ name: 'env', version: 'v1alpha1', schemaDigest: digest('a'), grantedBy: 'alice' }], phase: 'Ready',
}

describe('integration cards', () => {
  it('lists integrations with the catalog actions, then objects not integrated yet', () => {
    const available: AvailableProjectIntegration[] = [
      { environment: 'development', alias: 'db', provider: 'infrastructure', kind: 'providerReference', resourceRef: ref, actions: [action('env')], phase: 'Available' },
      { environment: 'development', alias: 'cache', provider: 'infrastructure', kind: 'providerReference', resourceRef: { ...ref, name: 'cache' }, actions: [action('env')], phase: 'Available' },
    ]
    const cards = projectIntegrationCardEntries([connected], available, providers)
    expect(cards.map((c) => [c.state, c.alias])).toEqual([['connected', 'db'], ['available', 'cache']])
    expect(cards[0].catalogActions.map((a) => a.name)).toEqual(['env', 'restart'])
    expect(projectIntegrationConsentState(cards[0], action('env'))).toBe('granted')
    expect(projectIntegrationConsentState(cards[0], action('env', digest('b')))).toBe('changed')
    expect(projectIntegrationConsentState(cards[0], action('restart'))).toBe('pending')
    expect(projectIntegrationConsentState(cards[0], { ...action('x'), schemaDigest: 'nope' })).toBe('unavailable')
    expect(catalogActionsForCard(cards[0]).map((a) => a.name)).toEqual(['restart'])
  })

  it('builds an approval only after consent: a patch of a connected card, a create of an available one', () => {
    const [card, offered] = projectIntegrationCardEntries([connected], [
      { environment: 'development', alias: 'cache', provider: 'infrastructure', kind: 'providerReference', resourceRef: { ...ref, name: 'cache' }, actions: [action('env')], phase: 'Available' },
    ], providers)
    expect(buildProjectIntegrationConsentRequest(card, action('restart'), false)).toBeNull()
    expect(buildProjectIntegrationConsentRequest(card, action('env'), true)).toBeNull()
    const patch = buildProjectIntegrationConsentRequest(card, action('restart'), true)
    expect(patch).toEqual({ method: 'patch', alias: 'db', body: { consentAccepted: true, allowedActions: [
      { name: 'env', version: 'v1alpha1', schemaDigest: digest('a') },
      { name: 'restart', version: 'v1alpha1', schemaDigest: digest('a') },
    ] } })
    const create = buildProjectIntegrationConsentRequest(offered, action('env'), true)
    expect(create?.method).toBe('create')
    expect(create && create.method === 'create' && create.body.resourceRef.name).toBe('cache')
  })

  it('revokes one action and keeps the rest of the declaration', () => {
    expect(buildProjectIntegrationRevokePayload(connected, 'env', 'v1alpha1')).toEqual({
      consentAccepted: true, allowedActions: [{ name: 'env', version: 'v1alpha1', schemaDigest: digest('a'), revoked: true }],
    })
    expect(buildProjectIntegrationRevokePayload(connected, 'restart', 'v1alpha1')).toBeNull()
  })
})

describe('the catalog', () => {
  it('refuses a malformed answer and keeps what is listed', () => {
    expect(() => normalizeIntegrationsResponse({ items: [] })).toThrow()
    const got = normalizeIntegrationsResponse({ items: [], available: [], discovery: { state: 'available', issues: [] }, providers, listed: ['a/b', 3], runtime: { delivered: true } })
    expect(got.listed).toEqual(['a/b'])
    expect(got.runtime.delivered).toBe(true)
  })

  it('offers add-ons with pages in the Providers tab', () => {
    expect(providerTools(providers).map((t) => t.name)).toEqual(['infrastructure'])
    expect(providerTools(providers, 'zzz')).toEqual([])
  })

  it('offers objects the person listed that the add-on did not, once each, with free aliases', () => {
    const resource = providers[0].export!.resources[0]
    const got = listedCandidates(providers, [{ provider: 'infrastructure', resource, objects: [
      { metadata: { name: 'orders-db' } }, { metadata: { name: 'db' } }, { metadata: { name: 'own', labels: { 'apps.ai.railgrid.ai/project': 'shop' } } },
    ] }], [connected], [], 'shop')
    expect(got.map((c) => [c.resourceRef.name, c.alias])).toEqual([['db', 'infrastructure-db']])
    expect(integrationAlias('code', '9lives', new Set())).toBe('x-9lives')
  })
})
