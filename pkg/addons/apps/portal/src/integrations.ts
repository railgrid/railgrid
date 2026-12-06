// A project's integrations with the objects of other add-ons: v1's
// projectIntegrations.ts and the card logic of its ProjectIntegrations.vue,
// for v2's integrations verb (pkg/addons/apps/virtual-workspaces/apps/integrations).
//
// An integration is a binding of the project to another add-on's object;
// its actions are that add-on's verbs on the object ("<resource>/<verb>"),
// each approved by a person after reviewing its contract (schemaDigest).
// What a person approves the project's ServiceAccount may call, on that
// object only; revoking takes it away. The catalog is the verbs the bound
// add-ons serve: an action's name is the verb and its version the object's
// API version ("env/v1alpha1").

import type { RailgridContext } from './types'

export interface ProjectProviderResourceReference {
  name?: string
  apiVersion?: string
  kind?: string
  resource?: string
}

export interface ProjectProviderActionGrant {
  name: string
  version: string
  schemaDigest: string
  grantedBy?: string
  grantedAt?: string
  revoked?: boolean
  revokedBy?: string
  revokedAt?: string
}

export interface ProviderAction {
  id: string
  name: string
  version: string
  displayName?: string
  description?: string
  inputSchema?: unknown
  outputSchema?: unknown
  schemaDigest: string
  executionMode?: string
  readOnly?: boolean
  risk?: string
  idempotency?: string
  consent?: { required?: boolean; prompt?: string; scope?: string }
  deprecation?: { deprecated?: boolean; message?: string }
}

export interface ProviderExportResource {
  name: string
  apiVersion: string
  kind: string
  actions?: ProviderAction[]
}

// ProviderItem is one bound add-on in the catalog.
export interface ProviderItem {
  name: string
  displayName?: string
  ready: boolean
  // ui says the add-on brings pages of its own, which the Providers tab
  // opens.
  ui?: boolean
  mcp?: boolean
  export?: { name: string; resources: ProviderExportResource[] }
}

export interface ProjectIntegration {
  environment: string
  alias: string
  provider: string
  kind: string
  resourceRef?: ProjectProviderResourceReference
  allowedActions: ProjectProviderActionGrant[]
  phase?: string
}

export interface AvailableProjectIntegration {
  environment: string
  alias: string
  provider: string
  kind: string
  resourceRef: ProjectProviderResourceReference
  actions: ProviderAction[]
  phase: string
}

export interface ProjectIntegrationsDiscoveryIssue {
  code: string
  message: string
  provider?: string
  resource?: string
}

export interface ProjectIntegrationsDiscovery {
  state: 'available' | 'partial' | 'unavailable'
  issues: ProjectIntegrationsDiscoveryIssue[]
}

// ProjectIntegrationsRuntime is what the application calls its actions
// with: its address, and whether the project's token reaches its
// development sandbox (and until when the one handed over is good).
export interface ProjectIntegrationsRuntime {
  baseURL?: string
  tokenExpiresAt?: string
  delivered: boolean
  message?: string
}

export interface ProjectIntegrationsResponse {
  items: ProjectIntegration[]
  available: AvailableProjectIntegration[]
  discovery: ProjectIntegrationsDiscovery
  providers: ProviderItem[]
  // listed are the resources ("<group>/<resource>") whose objects the
  // add-on listed for available; the others' the console lists as the
  // person.
  listed: string[]
  runtime: ProjectIntegrationsRuntime
}

export interface ProjectIntegrationCreatePayload {
  environment?: string
  alias: string
  provider: string
  kind: 'providerReference'
  resourceRef: Required<ProjectProviderResourceReference>
  allowedActions: ProjectProviderActionGrant[]
  consentAccepted?: boolean
}

export interface ProjectIntegrationPatchPayload {
  allowedActions: ProjectProviderActionGrant[]
  consentAccepted: true
}

const schemaDigestPattern = /^sha256:[a-f0-9]{64}$/

function isObject(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === 'object' && !Array.isArray(value)
}

function isDiscovery(value: unknown): value is ProjectIntegrationsDiscovery {
  if (!isObject(value)) return false
  return (value.state === 'available' || value.state === 'partial' || value.state === 'unavailable') && Array.isArray(value.issues)
}

// normalizeIntegrationsResponse checks the list's shape: an answer that is
// not one is an error, never an empty project.
export function normalizeIntegrationsResponse(body: unknown): ProjectIntegrationsResponse {
  if (!isObject(body) || !Array.isArray(body.items) || !Array.isArray(body.available) || !isDiscovery(body.discovery)) {
    throw new Error('The integrations answer is malformed.')
  }
  const runtime = isObject(body.runtime) ? body.runtime as unknown as ProjectIntegrationsRuntime : { delivered: false }
  return {
    items: (body.items as ProjectIntegration[]).map((item) => ({ ...item, allowedActions: item.allowedActions ?? [] })),
    available: (body.available as AvailableProjectIntegration[]).map((item) => ({ ...item, actions: item.actions ?? [] })),
    discovery: body.discovery,
    providers: Array.isArray(body.providers) ? body.providers as ProviderItem[] : [],
    listed: Array.isArray(body.listed) ? (body.listed as unknown[]).filter((v): v is string => typeof v === 'string') : [],
    runtime: { ...runtime, delivered: runtime.delivered === true },
  }
}

// ---- the catalog ------------------------------------------------------------------

// BoundProviderAction is one action paired with the exported resource it is
// a verb of.
export interface BoundProviderAction {
  apiVersion: string
  kind: string
  resource: string
  action: ProviderAction
}

// providerBoundActions is every action of one add-on, each with its
// resource's coordinate. A resource missing any of it is skipped: an action
// nothing can be addressed on is not one to grant.
export function providerBoundActions(provider: ProviderItem): BoundProviderAction[] {
  const out: BoundProviderAction[] = []
  for (const resource of provider.export?.resources ?? []) {
    const apiVersion = typeof resource.apiVersion === 'string' ? resource.apiVersion.trim() : ''
    const kind = typeof resource.kind === 'string' ? resource.kind.trim() : ''
    const name = typeof resource.name === 'string' ? resource.name.trim() : ''
    if (!apiVersion || !kind || !name) continue
    for (const action of resource.actions ?? []) out.push({ apiVersion, kind, resource: name, action })
  }
  return out
}

// catalogActionsFor is the catalog's actions on the resource ref addresses,
// of the add-on provider.
export function catalogActionsFor(providers: ProviderItem[], provider: string, ref?: ProjectProviderResourceReference): ProviderAction[] {
  if (!ref) return []
  return providerBoundActions(providers.find((p) => p.name === provider) ?? { name: provider, ready: false })
    .filter((bound) => bound.apiVersion === ref.apiVersion && bound.resource === ref.resource)
    .map((bound) => bound.action)
}

// ProviderTool is one add-on the Providers tab opens: its own pages, in the
// console.
export interface ProviderTool {
  id: string
  name: string
  title: string
  subtitle: string
}

export function providerTools(providers: ProviderItem[], query = ''): ProviderTool[] {
  const search = query.trim().toLowerCase()
  return providers
    .filter((provider) => provider.ready && provider.ui)
    .map((provider) => {
      const actions = providerBoundActions(provider).length
      const kinds = new Set((provider.export?.resources ?? []).map((r) => r.kind)).size
      return {
        id: provider.name,
        name: provider.name,
        title: provider.displayName || provider.name,
        subtitle: actions ? `${actions} action${actions === 1 ? '' : 's'} on ${kinds} kind${kinds === 1 ? '' : 's'}` : 'Open its pages',
      }
    })
    .filter((tool) => !search || `${tool.title} ${tool.name} ${tool.subtitle}`.toLowerCase().includes(search))
    .sort((a, b) => a.title.localeCompare(b.title))
}

// ---- cards --------------------------------------------------------------------------

export interface ProjectIntegrationCardEntry {
  key: string
  state: 'available' | 'connected'
  environment: string
  alias: string
  provider: string
  kind: string
  resourceRef?: ProjectProviderResourceReference
  phase?: string
  integration?: ProjectIntegration
  allowedActions: ProjectProviderActionGrant[]
  catalogActions: ProviderAction[]
}

export type ProjectIntegrationConsentState = 'not-required' | 'pending' | 'granted' | 'revoked' | 'changed' | 'unavailable'

export type ProjectIntegrationConsentRequest =
  | { method: 'create'; body: ProjectIntegrationCreatePayload & { consentAccepted: true } }
  | { method: 'patch'; alias: string; body: ProjectIntegrationPatchPayload }

function integrationResourceIdentity(environment: string, provider: string, resourceRef?: ProjectProviderResourceReference): string | null {
  if (!resourceRef?.name || !resourceRef.apiVersion || !resourceRef.kind || !resourceRef.resource) return null
  return JSON.stringify([environment, provider, resourceRef.apiVersion, resourceRef.kind, resourceRef.resource, resourceRef.name])
}

// projectIntegrationCardEntries is the cards of the Integrations tab: every
// integration, with the catalog's actions on its object, then every
// available object not integrated yet.
export function projectIntegrationCardEntries(
  items: ProjectIntegration[],
  available: AvailableProjectIntegration[],
  providers: ProviderItem[] = [],
): ProjectIntegrationCardEntry[] {
  const connectedIdentities = new Set(
    items.map((item) => integrationResourceIdentity(item.environment, item.provider, item.resourceRef)).filter((id): id is string => id !== null),
  )
  const candidateByBinding = new Map<string, AvailableProjectIntegration>()
  for (const candidate of available) {
    const identity = integrationResourceIdentity(candidate.environment, candidate.provider, candidate.resourceRef)
    const alias = candidate.alias.trim().toLowerCase()
    if (!identity || !alias) continue
    const key = JSON.stringify([identity, alias])
    if (!candidateByBinding.has(key)) candidateByBinding.set(key, candidate)
  }
  const connected: ProjectIntegrationCardEntry[] = items.map((integration) => {
    const identity = integrationResourceIdentity(integration.environment, integration.provider, integration.resourceRef)
    const candidate = identity ? candidateByBinding.get(JSON.stringify([identity, integration.alias.trim().toLowerCase()])) : undefined
    const catalog = catalogActionsFor(providers, integration.provider, integration.resourceRef)
    return {
      key: JSON.stringify(['connected', integration.environment, integration.alias, integration.provider]),
      state: 'connected',
      environment: integration.environment,
      alias: integration.alias,
      provider: integration.provider,
      kind: integration.kind,
      resourceRef: integration.resourceRef,
      phase: integration.phase,
      integration,
      allowedActions: integration.allowedActions ?? [],
      catalogActions: catalog.length ? catalog : candidate?.actions ?? [],
    }
  })
  const seen = new Set<string>()
  const offered: ProjectIntegrationCardEntry[] = []
  for (const candidate of available) {
    const identity = integrationResourceIdentity(candidate.environment, candidate.provider, candidate.resourceRef)
    if (identity && (connectedIdentities.has(identity) || seen.has(identity))) continue
    if (identity) seen.add(identity)
    offered.push({
      key: JSON.stringify(['available', candidate.environment, candidate.alias, candidate.provider]),
      state: 'available',
      environment: candidate.environment,
      alias: candidate.alias,
      provider: candidate.provider,
      kind: candidate.kind,
      resourceRef: candidate.resourceRef,
      allowedActions: [],
      catalogActions: candidate.actions ?? [],
    })
  }
  return [...connected, ...offered]
}

// projectIntegrationConsentState is where an action of a card stands.
export function projectIntegrationConsentState(entry: ProjectIntegrationCardEntry, action: ProviderAction): ProjectIntegrationConsentState {
  if (action.consent?.required !== true) return 'not-required'
  const id = action.id.split('/')
  const valid = id.length === 2 && id[0] === action.name && id[1] === action.version &&
    !!action.name.trim() && !!action.version.trim() && schemaDigestPattern.test(action.schemaDigest) && !action.deprecation?.deprecated
  if (!valid) return 'unavailable'
  if (entry.state === 'available' && !entry.alias.trim()) return 'unavailable'
  if (entry.state === 'connected' && !entry.integration) return 'unavailable'
  const grant = entry.allowedActions.find((allowed) => allowed.name === action.name && allowed.version === action.version)
  if (!grant) return 'pending'
  if (grant.revoked) return 'revoked'
  return grant.schemaDigest === action.schemaDigest ? 'granted' : 'changed'
}

function grantOf(grant: ProjectProviderActionGrant): ProjectProviderActionGrant {
  return { name: grant.name, version: grant.version, schemaDigest: grant.schemaDigest, ...(grant.revoked === undefined ? {} : { revoked: grant.revoked }) }
}

// buildProjectIntegrationConsentRequest is the request that approves one
// action of a card, built only once the person checked consent: attaching
// the object with it, or the integration's declaration with it added.
export function buildProjectIntegrationConsentRequest(entry: ProjectIntegrationCardEntry, action: ProviderAction, consentAccepted: boolean): ProjectIntegrationConsentRequest | null {
  const state = projectIntegrationConsentState(entry, action)
  if (!consentAccepted || state === 'granted' || state === 'unavailable' || state === 'not-required') return null
  const [name, version] = action.id.split('/')
  const selected: ProjectProviderActionGrant = { name, version, schemaDigest: action.schemaDigest }
  if (entry.state === 'connected' && entry.integration) {
    const allowedActions = entry.allowedActions.filter((grant) => grant.name !== name || grant.version !== version).map(grantOf)
    allowedActions.push(selected)
    return { method: 'patch', alias: entry.integration.alias, body: { allowedActions, consentAccepted: true } }
  }
  const ref = entry.resourceRef
  if (entry.state !== 'available' || !ref?.name || !ref.apiVersion || !ref.kind || !ref.resource || !entry.alias.trim() || !entry.provider.trim()) return null
  return {
    method: 'create',
    body: {
      environment: entry.environment,
      alias: entry.alias,
      provider: entry.provider,
      kind: 'providerReference',
      resourceRef: { name: ref.name, apiVersion: ref.apiVersion, kind: ref.kind, resource: ref.resource },
      allowedActions: [selected],
      consentAccepted: true,
    },
  }
}

// buildProjectIntegrationRevokePayload is the integration's declaration
// with one action revoked; null when it has no such action in force.
export function buildProjectIntegrationRevokePayload(integration: ProjectIntegration, actionName: string, actionVersion: string): ProjectIntegrationPatchPayload | null {
  const target = integration.allowedActions.find((action) => action.name === actionName && action.version === actionVersion && !action.revoked)
  if (!target) return null
  return {
    allowedActions: integration.allowedActions.map((action) => grantOf({
      ...action,
      revoked: action.name === actionName && action.version === actionVersion ? true : action.revoked,
    })),
    consentAccepted: true,
  }
}

// catalogActionsForCard is what a card offers to review: every action of an
// available object; of an integration, those that need consent and are not
// granted as they are now.
export function catalogActionsForCard(entry: ProjectIntegrationCardEntry): ProviderAction[] {
  if (entry.state === 'available') return entry.catalogActions
  return entry.catalogActions.filter((action) => action.consent?.required === true && projectIntegrationConsentState(entry, action) !== 'granted')
}

export function projectIntegrationErrorMessage(error: unknown, fallback: string): string {
  const message = error instanceof Error ? error.message : typeof error === 'string' ? error : ''
  return message.trim() || fallback
}

export function projectIntegrationMatchesSearch(entry: ProjectIntegrationCardEntry, query: string, providers: Array<{ name: string; displayName?: string }>): boolean {
  const search = query.trim().toLowerCase()
  if (!search) return true
  const provider = providers.find((candidate) => candidate.name === entry.provider)
  return [entry.resourceRef?.name, entry.alias, entry.provider, provider?.displayName, entry.resourceRef?.kind, entry.kind]
    .some((value) => value?.toLowerCase().includes(search))
}

// projectIntegrationsAuthorityKey is the scope an integrations read belongs
// to: the project, the workspace and the person. A token refresh or a new
// context object for the same scope does not change it.
export function projectIntegrationsAuthorityKey(ctx: RailgridContext | null, projectName: string): string {
  return JSON.stringify([projectName.trim(), ctx?.cluster ?? '', ctx?.orgUUID ?? '', ctx?.workspaceUUID ?? '', ctx?.user?.id || ctx?.user?.email || ''])
}

export function projectIntegrationsRequestIsCurrent(requestSerial: number, requestAuthority: string, currentSerial: number, currentAuthority: string): boolean {
  return requestSerial === currentSerial && requestAuthority === currentAuthority
}

// ---- objects the catalog offers but the add-on cannot list --------------------------

// An object of a catalog resource, as the person lists it.
export interface ListedObject {
  metadata?: { name?: string; deletionTimestamp?: string; labels?: Record<string, string> }
}

const aliasPart = /[^a-z0-9_-]+/g

// integrationAlias is a free alias for an object: its name made an
// identifier, else prefixed with its add-on, else numbered.
export function integrationAlias(provider: string, name: string, used: Set<string>): string {
  const clean = (s: string) => {
    let out = s.toLowerCase().replace(aliasPart, '-').replace(/^[-_]+|[-_]+$/g, '')
    if (!/^[a-z]/.test(out)) out = `x-${out}`
    return out.replace(/[-_]+$/g, '').slice(0, 63).replace(/[-_]+$/g, '')
  }
  let base = clean(name)
  if (!used.has(base)) return base
  base = clean(`${provider}-${name}`)
  if (!used.has(base)) return base
  for (let n = 2; ; n++) {
    const suffix = `-${n}`
    const candidate = base.slice(0, 63 - suffix.length) + suffix
    if (!used.has(candidate)) return candidate
  }
}

// listedCandidates are the objects a person listed of each catalog resource
// that the server did not offer (its export does not reach their kind), as
// available integrations with every action of the resource. The server
// checks the person's access when they approve one.
export function listedCandidates(
  providers: ProviderItem[],
  listed: Array<{ provider: string; resource: ProviderExportResource; objects: ListedObject[] }>,
  items: ProjectIntegration[],
  available: AvailableProjectIntegration[],
  projectName: string,
): AvailableProjectIntegration[] {
  const used = new Set<string>([...items.map((i) => i.alias.toLowerCase()), ...available.map((a) => a.alias.toLowerCase())])
  const known = new Set<string>()
  for (const entry of [...items, ...available]) {
    const id = integrationResourceIdentity('', entry.provider, entry.resourceRef)
    if (id) known.add(id)
  }
  const out: AvailableProjectIntegration[] = []
  for (const { provider, resource, objects } of listed) {
    if (!providers.some((p) => p.name === provider && p.ready) || !(resource.actions ?? []).length) continue
    for (const object of objects) {
      const name = object.metadata?.name?.trim()
      if (!name || object.metadata?.deletionTimestamp || object.metadata?.labels?.['apps.ai.railgrid.ai/project'] === projectName) continue
      const ref = { name, apiVersion: resource.apiVersion, kind: resource.kind, resource: resource.name }
      const id = integrationResourceIdentity('', provider, ref)
      if (!id || known.has(id)) continue
      known.add(id)
      const alias = integrationAlias(provider, name, used)
      used.add(alias)
      out.push({ environment: 'development', alias, provider, kind: 'providerReference', resourceRef: ref, actions: resource.actions ?? [], phase: 'Available' })
    }
  }
  return out
}
