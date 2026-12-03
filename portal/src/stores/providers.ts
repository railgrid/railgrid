import { useTenantStore } from './tenant'
import { scopedPath } from '@/portalkit/navigation'
import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { authFetch } from '@/auth/session'
import { trackEvent } from '@/telemetry/track'

// ProviderDTO is the wire shape returned by the hub's GET /api/providers.
// Keep it aligned with pkg/hub/providers/api.go:providerDTO.
// ProviderScope mirrors pkg/hub/providers.ScopeGlobal / ScopeOrg.
// 'global' = a platform provider railgrid operates; 'org' = one this
// organization registered and runs itself ("bring your own").
export type ProviderScope = 'global' | 'org'

export interface ProviderDTO {
  name: string
  // 'global' for a platform provider, 'org' for one this organization
  // registered and runs itself.
  scope: ProviderScope
  // UUID of the owning organization when scope === 'org'.
  ownerOrg?: string
  // True when this org-owned provider has the same name as a platform
  // provider: the organization's copy is what its users reach, and the
  // platform one is hidden from this catalog.
  shadowsPlatform?: boolean
  displayName: string
  // Short "what is this" blurb from CatalogEntry.spec.description. The
  // catalog cards and the first-run welcome flow render it; may be absent
  // on entries that declare none.
  description?: string
  version?: string
  // Optional grouping key. Matched against CategoryDTO[].name to render
  // a section header in the side nav and catalog page. Empty/missing →
  // entry appears at the top level under "Providers".
  category?: string
  iconURL?: string
  ready: boolean
  // Present only when ready is false. The hub owns and sanitizes these
  // explanations so provider transport details never reach the browser.
  readinessReason?: string
  readinessMessage?: string
  // Builtin = true for first-party providers shipped with the hub
  // binary, regardless of how they surface UI (an in-tree route or a
  // custom-element via embedded assets). Side-nav skips the
  // APIBinding-required gate for these.

  // The four sections below mirror CatalogEntry.spec one for one, with the
  // same JSON names, so this store and `kubectl get catalogentry -o yaml`
  // describe a provider in the same words.

  // What a workspace may call once it enables this provider. Absent for a
  // provider that exports no API of its own — which is what the portal reads
  // as "there is nothing here to enable".
  export?: ProviderExportDTO
  // Everything the provider needs that it does not own, exactly as declared.
  // One consent line per resource in the Enable dialog; an entry naming a
  // provider is also a dependency edge. Nothing here is granted by being
  // declared.
  requires?: ProviderRequirement[]
  // Where the hub reaches the provider. Presence is the signal: `serving.ui`
  // present means it ships a portal UI, `serving.backend` present (even as an
  // empty object) means the hub proxies a backend for it.
  serving?: ProviderServingDTO
  // What the provider asks of the hub itself. Absent when it asks nothing.
  hub?: ProviderHubDTO
  // Hub-generated plain-language summary of what enabling this provider
  // allows it to do.
  consent?: ProviderConsentDTO
}

export interface ConsentSourceDTO {
  group: string
  resource: string
  verbs?: string[]
}

export interface ConsentItemDTO {
  text: string
  sensitive: boolean
  note?: string
  sources: ConsentSourceDTO[]
}

export interface ConsentGroupDTO {
  where: string
  items: ConsentItemDTO[]
}

export interface ProviderConsentDTO {
  groups?: ConsentGroupDTO[]
  footnote?: string
  footnoteSources?: ConsentSourceDTO[]
  technicalCount: number
}

// ProviderExportDTO mirrors CatalogEntry.spec.export: the APIExport a
// workspace binds, plus the resources it serves and the coordinates on them.
export interface ProviderExportDTO {
  // APIExport name a workspace's APIBinding references. Not an API group.
  name: string
  // kcp workspace path hosting the export — hub-derived, and what the Enable
  // flow needs to bind it.
  path?: string
  // API groups the provider actually serves, as read off the APIExport.
  // Usually different from `name`. Empty while the hub has not read it yet.
  apiGroups?: string[]
  // The kinds carrying a verb or an action. A kind with neither is an
  // ordinary CR reached through kcp and is not listed here.
  resources?: ProviderExportResourceDTO[]
}

// ProviderExportResourceDTO is one exported kind with the coordinates on it.
// apiVersion and kind are declared once here rather than on every action, so
// an action's bound resource IS this entry's {apiVersion, kind, name}.
export interface ProviderExportResourceDTO {
  // Plural resource name, as it appears in the path.
  name: string
  apiVersion: string
  kind: string
  // The unversioned calls: streaming, proxying, anything whose request and
  // response are the verb's own business.
  verbs?: ProviderVerbDTO[]
  // The versioned, schema'd calls.
  actions?: ProviderActionDTO[]
}

export interface ProviderVerbDTO {
  name: string
  description?: string
  stream?: boolean
  readOnly?: boolean
  threads?: {
    source?: boolean
    resolveVerb?: string
    readVerb?: string
  }
}

// ProviderActionDTO mirrors pkg/hub/providers/api.go:providerActionDTO. It
// carries discovery and consent metadata only — never a provider transport URL
// or credential.
export interface ProviderActionDTO {
  // "<name>/<version>" — the string grants, consent records and the assistant
  // catalog key on. Derived from name and version, which are published too.
  id: string
  name: string
  version: string
  displayName: string
  description?: string
  inputSchema: unknown
  outputSchema: unknown
  schemaDigest: string
  executionMode: string
  readOnly: boolean
  risk: string
  idempotency: string
  limits: ProviderActionLimits
  consent: ProviderActionConsent
  deprecation?: ProviderActionDeprecation
}

export interface ProviderActionLimits {
  timeoutSeconds?: number
  maxInputBytes?: number
  maxOutputBytes?: number
  maxResultItems?: number
}

export interface ProviderActionConsent {
  required: boolean
  prompt?: string
  scope?: string
}

export interface ProviderActionDeprecation {
  deprecated: boolean
  message?: string
  replacementID?: string
  sunset?: string
}

// ProviderRequirement mirrors providersv1alpha1.ProviderRequirement: one group
// the provider needs and does not own, with everything it needs from it.
//
// `provider` is what splits the two kinds of consent the Enable dialog
// collects: an entry that NAMES a provider is a composition (kinds of that
// provider this one creates and manages here, recorded in the workspace's
// Grant and requiring a workspace or org admin), and an entry that names none
// is a platform or core-group claim accepted on the APIBinding itself.
// Everything here is tenant-scoped by definition.
export interface ProviderRequirement {
  // The provider owning `group`, when a provider owns it. Also a dependency
  // edge: it must be enabled in this workspace first.
  provider?: string
  // API group. Absent means the core group.
  group?: string
  resources: ProviderRequiredResource[]
}

// ProviderRequiredResource is one kind — or one "<resource>/<verb>"
// coordinate — the requirement asks for.
export interface ProviderRequiredResource {
  name: string
  // Kubernetes verbs needed on the kind. Always absent for a
  // "<resource>/<verb>" coordinate: the verb IS the capability there, and the
  // generated claim spells every verb.
  verbs?: string[]
  // Narrows the claim from every object of this resource in the workspace to
  // the ones carrying these labels.
  selector?: ProviderLabelSelector
}

export interface ProviderLabelSelector {
  matchLabels?: Record<string, string>
}

// ProviderServingDTO mirrors CatalogEntry.spec.serving. A section the provider
// does not offer is omitted; the declared addresses are deliberately never
// published, because they name in-cluster hosts the browser cannot reach.
export interface ProviderServingDTO {
  ui?: ProviderUIDTO
  // Present exactly when the hub reverse-proxies this provider's backend. It
  // carries no fields: presence IS the answer, so an empty object here means
  // "has a backend", never "missing".
  backend?: ProviderBackendDTO
  selfHosting?: ProviderSelfHostingDTO
}

export interface ProviderCommandDTO {
  name: string
  title: string
  description?: string
  keywords?: string[]
  subPath?: string
  hash?: string
  adminOnly?: boolean
  forEach?: string
}

// ProviderUIDTO is present exactly when the provider has a micro-frontend the
// portal can render.
export interface ProviderUIDTO {
  // When set, the portal renders this Vue Router route in-tree instead of
  // loading /main.js. First-party providers (mcp, kubernetes-edges,
  // server-edges) surface their existing SPA pages this way.
  builtinRoute?: string
  // Places this provider in the portal's Work or Workspace navigation
  // section. Absent or unknown values default to "work".
  navSection?: string
  // Sub-nav entries the side nav renders indented under this provider.
  // Used by providers that span multiple SPA pages (e.g. Kubernetes →
  // Workloads).
  children?: NavChildDTO[]
  // Action-oriented commands contributed to the host command bar and composer
  // `/` palettes.
  commands?: ProviderCommandDTO[]
  // Resource-kind detail route templates surfaced in the catalog API.
  resourceRoutes?: {
    apiVersion: string
    kind: string
    resource: string
    pathTemplate?: string
    label?: string
  }[]
  // Subresource Integrity pin ("sha384-...") the hub computed for
  // /ui/providers/{name}/main.js at registration. The loader sets it as the
  // script's integrity attribute; absent (no pin, or a failed hash fetch)
  // means the bundle loads unpinned with a console warning. Always absent for
  // an org-owned provider: its bundle URL and pin come from the grant the
  // portal requests at load time (providers/providerBundle.ts).
  mainJSIntegrity?: string
}

// ProviderBackendDTO is intentionally empty — see ProviderServingDTO.backend.
export type ProviderBackendDTO = Record<string, never>

export interface ProviderSelfHostingDTO {
  requiredValues?: { name: string; description?: string }[]
  // True when the provider publishes enough deployment metadata for an
  // organization to run its own copy. Drives the Self-Hosting tab.
  supported: boolean
  // Provider-specific setup guidance, shown next to the self-host action.
  docsURL?: string
}

// ProviderHubDTO mirrors CatalogEntry.spec.hub: what the provider asks of the
// hub itself, as opposed to of kcp.
export interface ProviderHubDTO {
  // Hub REST capabilities the provider requests, each with the reason the
  // Enable dialog shows. None applies until a user accepts it there.
  access?: HubAccessRequest[]
  // Inline assistant skill packages the provider publishes. The portal does
  // not render these; App Studio consumes them.
  assistantSkills?: ProviderAssistantSkillDTO[]
}

export interface ProviderAssistantSkillDTO {
  packageName: string
  version: string
  digest: string
  skill: string
  resources?: { path: string; content: string }[]
}

// AcceptedComposition mirrors pkg/hub/restapi.AcceptedComposition. `provider`
// is the DEPENDENCY whose kind is composed, not the provider being enabled.
export interface AcceptedComposition {
  provider: string
  group: string
  resource: string
}

// CompositionState mirrors pkg/hub/restapi.CompositionState.
export interface CompositionState {
  granted?: AcceptedComposition[]
  pending?: AcceptedComposition[]
  implicit?: boolean
}

// ClaimRef mirrors pkg/hub/restapi.ClaimRef: one permission claim by group and
// resource.
export interface ClaimRef {
  group?: string
  resource: string
}

// ClaimState mirrors pkg/hub/restapi.ClaimState — how a binding's accepted
// permission claims stand against what the provider's export declares today.
// The hub keeps a provider's own requirements accepted on its own; what is
// left here needs a person.
export interface ClaimState {
  // Declared by the export, absent from the binding: a composition nobody
  // consented to (lasting), or a claim written moments ago (transient).
  pending?: ClaimRef[]
  // Listed Rejected on the binding; re-enabling offers them again.
  rejected?: ClaimRef[]
  // kcp's explanation when an accepted claim's verbs or selector differ from
  // the export's. Only disabling and re-enabling applies a narrowed scope.
  mismatch?: string
}

// EnabledProviderDetail mirrors pkg/hub/restapi.EnabledProviderDetail — which
// APIExport a workspace's binding actually points at.
export interface EnabledProviderDetail {
  defaultAgent?: string
  defaultAgentPending?: boolean
  ready?: boolean
  unavailable?: string
  bindingName: string
  exportPath: string
  exportName?: string
  exportCluster?: string
  boundProvider?: ProviderDTO
  // true when the binding targets this org's own instance rather than the
  // platform's.
  selfHosted: boolean
  // true when the provider was disabled but kcp is still cascade-deleting the
  // bound APIs' resources — the binding stays live (and listed) until then.
  terminating?: boolean
  // kcp's explanation of what is holding a terminating binding open (leftover
  // CR finalizers, failed deletes). A binding in this state never finishes
  // disabling on its own. Absent while deletion progresses normally.
  deletionBlocked?: string
  // The provider's hub capabilities here: in force, and declared but not yet
  // accepted. Absent when the provider requests none.
  hubAccess?: HubAccessState
  // The kinds of other providers this one manages here: in force, and
  // declared but not yet accepted. A pending composition is why a provider
  // that looks enabled cannot create what it is for. Absent when it declares
  // none.
  compositions?: CompositionState
  // Permission claims that still need a person here. Absent when the binding
  // matches the export.
  claims?: ClaimState
}

// CategoryDTO mirrors pkg/hub/providers.Category — the hub publishes its
// canonical category registry so the portal renders matching nav headers
// without hard-coding the list.
export interface CategoryDTO {
  name: string
  icon?: string // lucide-vue-next component name, resolved client-side
  order?: number
}

// NavChildDTO mirrors pkg/hub/providers.NavChild — a sub-nav entry the
// portal renders indented under its parent provider.
export interface NavChildDTO {
  displayName: string
  builtinRoute: string
}

// AcceptedClaim mirrors pkg/hub/restapi.AcceptedClaim: one platform claim the
// user accepted in the Enable dialog, named by the (group, resource) the
// provider declared in spec.requires. Verbs are never sent — the hub reads them
// from the declaration, so a caller cannot widen one by asking.
export interface AcceptedClaim {
  group?: string
  resource: string
}

// HubAccessRequest mirrors providersv1alpha1.ProviderHubAccess: one hub
// capability a provider asks to use with the delegated token it receives.
export interface HubAccessRequest {
  capability: string
  scope: 'org' | 'workspace'
  maxRole?: string
  allowInvite?: boolean
  reason: string
}

// AcceptedHubAccess names one accepted capability by (capability, scope).
export interface AcceptedHubAccess {
  capability: string
  scope: string
}

// HubAccessState mirrors pkg/hub/restapi.HubAccessState.
export interface HubAccessState {
  granted?: AcceptedHubAccess[]
  pending?: AcceptedHubAccess[]
  implicit?: boolean
}

export interface ProviderSetupReview {
  exportPath: string
  exportName: string
  requires?: ProviderRequirement[]
  hubAccess?: HubAccessRequest[]
}

export type ProviderBindingsLoadState = 'idle' | 'loading' | 'ready' | 'error'

interface ProvidersResponse {
  items: ProviderDTO[]
  categories?: CategoryDTO[]
}

export const useProvidersStore = defineStore('providers', () => {
  const items = ref<ProviderDTO[]>([])
  const categories = ref<CategoryDTO[]>([])
  const loaded = ref(false)
  const loading = ref(false)
  const error = ref<string | null>(null)
  // CatalogEntry responses are organization-scoped: an org's own provider
  // registration can shadow a platform entry with the same name. Keep the
  // scope alongside the data so a late response from the previous org cannot
  // repopulate the new org's catalog.
  const catalogOrgUUID = ref<string | null>(null)
  let catalogRequestSequence = 0
  let catalogRequestOrg: string | null = null
  let catalogErrorOrg: string | null = null

  // bindingNamesByProvider maps provider-name → kcp APIBinding name in the
  // user's tenant workspace. Empty when the provider is not enabled for
  // this user. Used by the Disable button and the catalog status badge.
  const bindingNamesByProvider = ref<Record<string, string>>({})

  // bindingsByProvider says WHICH instance of a provider a workspace is bound
  // to, not just that it is bound. Once an org self-hosts a provider the
  // platform also ships, both compete for one name, and a workspace bound
  // before the switch still points at the platform export — rendering that as
  // plain "Enabled" would tell the user they are running their own instance
  // when they are not.
  const bindingsByProvider = ref<Record<string, EnabledProviderDetail>>({})

  // bindingsWorkspace records which workspace the map above was fetched for,
  // and is the only safe way to read an *empty* map as "nothing is enabled
  // here". Two windows make emptiness ambiguous otherwise: load() flips
  // `loaded` before awaiting refreshBindings. A same-scope refresh intentionally
  // retains the last-known map while it is loading or has errored; an org,
  // workspace, or organization-only transition clears it before the request.
  // Callers that branch on emptiness (the first-run welcome flow) must check
  // this matches the active workspace; callers that only read individual
  // entries (the sidebar, the Disable button) can pair the map with
  // `bindingsStale` when they need to explain that it is non-authoritative.
  const bindingsWorkspace = ref<string | null>(null)
  // Binding reads are a separate finite state machine from the catalog read.
  // ProviderFrame must not interpret an empty map as "unbound" until this
  // projection is ready for the active org/workspace. The request target is
  // retained on errors so a failure for an old workspace cannot be displayed
  // as the current workspace's failure.
  const bindingsLoadState = ref<ProviderBindingsLoadState>('idle')
  const bindingsError = ref<string | null>(null)
  const bindingsOrgUUID = ref<string | null>(null)
  const bindingsRequestOrgUUID = ref<string | null>(null)
  const bindingsRequestWorkspaceUUID = ref<string | null>(null)
  // True while loading or retrying an established projection for the same
  // tenant scope. Consumers can keep rendering the last-known navigation set
  // while showing a non-authoritative refresh/error affordance. A projection
  // from another org/workspace is never marked stale: it is cleared before
  // the new request starts.
  const bindingsStale = ref(false)
  let bindingRequestSequence = 0
  // Provider enables/disables are long-lived writes (the hub may ask us to
  // retry while it provisions the provider workspace). Keep a generation per
  // provider, rather than one global counter, so an enable for one provider
  // cannot supersede an unrelated write for another provider.
  const enableRequestGenerations = new Map<string, number>()
  const disableRequestGenerations = new Map<string, number>()
  // Clearing the per-provider maps on an org reset must also invalidate an
  // action that captured a generation before the clear. Otherwise a new
  // action for the same provider could reuse the same number while a stale
  // completion is still in flight.
  let providerActionEpoch = 0

  type ProviderNavSection = 'work' | 'workspace'

  function normalizeNavSection(value?: string): ProviderNavSection {
    return value === 'workspace' ? 'workspace' : 'work'
  }

  // ProviderNavItem captures one provider entry plus its declared sub-nav.
  // children[] carries the routes the side-nav renders indented under the
  // parent. Used by both the flat AppLayout (bar/floating modes — children
  // get flattened) and the tree layout (vertical sidebar).
  type ProviderNavItem = {
    name: string
    label: string
    to: string
    iconURL: string | null
    version: string
    category: string
    navSection: ProviderNavSection
    children: { label: string; to: string }[]
  }

  // enabledNavItems is the list of providers that should show up in the
  // side nav. Two paths to inclusion:
  //  - Built-in providers (serving.ui.builtinRoute set) always appear — they
  //    ship as part of the portal and don't need a per-user APIBinding.
  //  - Third-party providers appear only when ready, with a UI, AND the
  //    current user has bound their APIExport.
  // The `to` distinguishes them: builtins route to /{builtinRoute},
  // third-party to /providers/{name}.
  const enabledNavItems = computed<ProviderNavItem[]>(() => {
    if (!useTenantStore().workspaceUUID) return []
    // Native bindings remain destinations even if a new org registration
    // shadows their catalog entry or their original provider is unavailable.
    const names = new Set([
      ...Object.keys(bindingNamesByProvider.value),
      ...items.value.filter(p => p.serving?.ui?.builtinRoute).map(p => p.name),
    ])
    return [...names].flatMap((name) => {
      const bound = isEnabled(name)
      const p = workspaceProvider(name) ?? (bound ? undefined : byName(name))
      if (bound && p && !p.serving?.ui) return []
      if (!bound && (!p?.ready || !p.serving?.ui)) return []
      const builtinRoute = p?.serving?.ui?.builtinRoute ?? ''
      const parentTo = scopedPath(builtinRoute ? `/${builtinRoute}` : `/providers/${name}`, useTenantStore())
      return [{
        name,
        label: p?.displayName ?? name,
        to: parentTo,
        iconURL: p?.iconURL ?? null,
        version: p?.version ?? '',
        category: p?.category ?? '',
        navSection: normalizeNavSection(p?.serving?.ui?.navSection),
        children: (p?.serving?.ui?.children ?? []).map(c => ({
          label: c.displayName,
          to: builtinRoute ? scopedPath(`/${c.builtinRoute}`, useTenantStore()) : `${parentTo}/${c.builtinRoute}`,
        })),
      }]
    })
  })

  // workNavItems and workspaceNavItems split enabledNavItems into the shell's
  // two navigation sections, each sorted alphabetically by label (with Agents
  // pinned first in Work). Absent or unknown navSection values fall back to Work.
  const workNavItems = computed<ProviderNavItem[]>(() =>
    enabledNavItems.value
      .filter((item) => item.navSection === 'work')
      .slice()
      .sort((a, b) => {
        if (a.name === 'agents' && b.name !== 'agents') return -1
        if (b.name === 'agents' && a.name !== 'agents') return 1
        return a.label.localeCompare(b.label)
      }),
  )

  const workspaceNavItems = computed<ProviderNavItem[]>(() =>
    enabledNavItems.value
      .filter((item) => item.navSection === 'workspace')
      .slice()
      .sort((a, b) => a.label.localeCompare(b.label)),
  )

  function isEnabled(name: string): boolean {
    return !!bindingNamesByProvider.value[name]
  }

  // isSelfManaged distinguishes providers this organization registered and runs
  // itself from the platform catalog.
  function isSelfManaged(p: ProviderDTO): boolean {
    return p.scope === 'org'
  }

  // selfManaged is the organization's own providers, alphabetical. The catalog
  // page renders these in their own section above the platform catalog: they are
  // operated by the org's own team, so "who do I ask when this breaks" is a
  // different answer than for a platform provider, and that distinction is worth
  // more to a user than any category grouping.
  const selfManaged = computed<ProviderDTO[]>(() =>
    items.value
      .filter(isSelfManaged)
      .slice()
      .sort((a, b) => a.displayName.localeCompare(b.displayName)),
  )

  // selfHostable is the platform catalog filtered to providers that publish a
  // deployment recipe — what the Self-Hosting tab offers to run yourself.
  const selfHostable = computed<ProviderDTO[]>(() =>
    items.value
      .filter((p) => p.serving?.selfHosting?.supported && !isSelfManaged(p))
      .slice()
      .sort((a, b) => a.displayName.localeCompare(b.displayName)),
  )

  // enableable is the set of providers the user can actually turn on in the
  // current workspace: declaring an APIExport to bind. Runtime readiness must
  // not hide a provider before its first binding creates its KCP endpoints.
  //
  // Ordering matches the catalog page: registry categories by declared order,
  // then ad-hoc categories alphabetically, then uncategorized — which puts the
  // foundational ones (Edges, AI) in front of the long tail. The welcome flow
  // leans on that to present a sane reading order without its own ranking.
  const enableable = computed<ProviderDTO[]>(() => {
    const known = new Map(categories.value.map((c) => [c.name, c]))
    const rank = (name: string) => {
      const c = known.get(name)
      // Unknown/ad-hoc categories sort after every registered one, and
      // uncategorized entries after those.
      if (!name) return Number.MAX_SAFE_INTEGER
      return c ? (c.order ?? 0) : Number.MAX_SAFE_INTEGER - 1
    }
    return items.value
      .filter((p) => !!p.export?.name)
      .slice()
      .sort((a, b) => {
        const ca = a.category ?? ''
        const cb = b.category ?? ''
        return (
          rank(ca) - rank(cb) ||
          ca.localeCompare(cb) ||
          a.displayName.localeCompare(b.displayName)
        )
      })
  })

  // hasAnyEnabled answers "has this workspace been set up at all?". False for a
  // fresh workspace, which is what triggers the welcome flow on the dashboard.
  const hasAnyEnabled = computed(() => Object.keys(bindingNamesByProvider.value).length > 0)

  function isDependencySatisfied(name: string): boolean {
    if (isEnabled(name)) {
      const p = workspaceProvider(name)
      const binding = bindingsByProvider.value[name]
      return !!p?.ready && binding?.ready !== false && !binding?.terminating
    }
    const p = byName(name)
    return !!p?.ready && (!p.export?.name || !!p.serving?.ui?.builtinRoute)
  }

  // The providers this one depends on: every spec.requires entry that names
  // one. A group belongs to a single provider, so the same name can appear on
  // several entries and is reported once.
  function providerDependencies(p: ProviderDTO): string[] {
    const names: string[] = []
    for (const requirement of p.requires ?? []) {
      const name = requirement.provider?.trim()
      if (name && !names.includes(name)) names.push(name)
    }
    return names
  }

  function missingDependencies(p: ProviderDTO): string[] {
    return providerDependencies(p).filter((name) => !isDependencySatisfied(name))
  }

  function hasMissingDependencies(p: ProviderDTO): boolean {
    return missingDependencies(p).length > 0
  }

  // isDisabling / deletionBlocked expose the Disable-in-progress state. kcp
  // deletes an APIBinding asynchronously (all CRs of the bound APIs go first),
  // so after a Disable the binding can linger — indefinitely, when a leftover
  // CR finalizer's controller is gone. Without these the catalog re-renders
  // such a binding as plain Enabled and the Disable button looks broken.
  function isDisabling(name: string): boolean {
    return !!bindingsByProvider.value[name]?.terminating
  }

  function deletionBlocked(name: string): string {
    return bindingsByProvider.value[name]?.deletionBlocked ?? ''
  }

  // Hub capabilities an enabled provider declares that nobody here has
  // accepted yet — new in its catalog entry, or declined earlier.
  function pendingHubAccess(name: string): AcceptedHubAccess[] {
    return bindingsByProvider.value[name]?.hubAccess?.pending ?? []
  }

  // Compositions an enabled provider declares that nobody here has accepted
  // yet. Its reconcilers are refused the corresponding identity rules until
  // an admin reviews them, so this is the visible cause of "enabled but it
  // does not do anything".
  function pendingCompositions(name: string): AcceptedComposition[] {
    return bindingsByProvider.value[name]?.compositions?.pending ?? []
  }

  // Permission claims on an enabled provider's binding that the hub will not
  // settle on its own: declared but missing, rejected, or scoped differently
  // from what the export now declares. Re-enabling offers the first two for
  // acceptance; a scope mismatch needs disable and re-enable.
  function claimState(name: string): ClaimState | undefined {
    const c = bindingsByProvider.value[name]?.claims
    if (!c) return undefined
    if (!c.pending?.length && !c.rejected?.length && !c.mismatch) return undefined
    return c
  }

  function dependencyLabel(name: string): string {
    return byName(name)?.displayName ?? name
  }

  function dependencyLabels(names: string[]): string[] {
    return names.map((name) => dependencyLabel(name))
  }

  function clearBindingProjection() {
    bindingNamesByProvider.value = {}
    bindingsByProvider.value = {}
    bindingsWorkspace.value = null
    bindingsOrgUUID.value = null
    bindingsStale.value = false
  }

  function clearBindings(invalidate = true) {
    if (invalidate) bindingRequestSequence++
    clearBindingProjection()
    bindingsLoadState.value = 'idle'
    bindingsError.value = null
    bindingsRequestOrgUUID.value = null
    bindingsRequestWorkspaceUUID.value = null
  }

  // Drop every org-scoped catalog value before starting the next org's read.
  // In-flight requests are fenced by catalogRequestSequence, so a slow old
  // response cannot restore the previous organization's providers.
  function resetForOrganization() {
    catalogRequestSequence++
    providerActionEpoch++
    enableRequestGenerations.clear()
    disableRequestGenerations.clear()
    catalogRequestOrg = null
    loading.value = false
    loaded.value = false
    catalogOrgUUID.value = null
    items.value = []
    categories.value = []
    error.value = null
    catalogErrorOrg = null
    clearBindings()
  }

  async function load(requestedOrgUUID?: string | null, force = false, refreshWorkspaceBindings = true) {
    // App.vue passes the reactive tenant selection when an org switch is
    // already in flight. Reading the tab-local store keeps other callers
    // (including the initial auth bootstrap) compatible while ensuring a
    // same-tick switch cannot start a request under the previous org.
    const targetOrgUUID = requestedOrgUUID === undefined
      ? readTenantSelection().orgUUID
      : requestedOrgUUID
    const hasExplicitOrg = requestedOrgUUID !== undefined
    if (!force && loading.value && catalogRequestOrg === targetOrgUUID) return
    const requestSequence = ++catalogRequestSequence
    catalogRequestOrg = targetOrgUUID
    loading.value = true
    if (catalogErrorOrg !== targetOrgUUID) error.value = null
    try {
      // The catalog is org-scoped, but this request may begin in the same
      // tick as the tenant store's persistence watcher. Pass the captured
      // org directly instead of asking authFetch to read potentially stale
      // document-URL tenant headers before navigation commits.
      const res = await authFetch('/api/providers', {
        headers: targetOrgUUID ? { 'X-Railgrid-Org': targetOrgUUID } : undefined,
      })
      if (!res.ok) {
        throw new Error(`provider list failed: ${res.status} ${res.statusText}`)
      }
      const body = (await res.json()) as ProvidersResponse
      if (
        requestSequence !== catalogRequestSequence ||
        (!hasExplicitOrg && readTenantSelection().orgUUID !== targetOrgUUID)
      ) return
      items.value = body.items ?? []
      categories.value = body.categories ?? []
      catalogOrgUUID.value = targetOrgUUID
      loaded.value = true
      // Best-effort: also refresh the user's enabled set. Failure here
      // doesn't block the catalog from rendering.
      // During an org switch, a catalog read can finish after the active
      // workspace selection changes. Do not issue a binding request under that stale
      // scope; the auth-cluster watcher will refresh once the new workspace
      // selection is resolved.
      const currentSelection = readTenantSelection()
      if (refreshWorkspaceBindings && currentSelection.orgUUID === targetOrgUUID && currentSelection.workspaceMode !== 'organization') {
        await refreshBindings().catch(() => {
          /* surfaced via Disable button being unavailable */
        })
      }
      if (requestSequence !== catalogRequestSequence ||
          (!hasExplicitOrg && readTenantSelection().orgUUID !== targetOrgUUID)) return
      error.value = null
      catalogErrorOrg = null
    } catch (e) {
      if (
        requestSequence !== catalogRequestSequence ||
        (!hasExplicitOrg && readTenantSelection().orgUUID !== targetOrgUUID)
      ) return
      error.value = e instanceof Error ? e.message : String(e)
      catalogErrorOrg = targetOrgUUID
    } finally {
      if (requestSequence === catalogRequestSequence) {
        loading.value = false
        catalogRequestOrg = null
      }
    }
  }

  // refreshBindings hits the server-side endpoint
  // GET /api/orgs/{org}/workspaces/{ws}/providers/enabled
  // which lists APIBindings via the hub's kcp-admin client and returns
  // the provider-name → binding-name map directly.
  //
  // Previously this POST'd to /clusters/{cluster}/apis/.../apibindings,
  // but the kcp user-proxy enforces User.Spec.DefaultCluster BEFORE
  // forwarding — sibling workspaces 403'd silently and the sidebar's
  // enabled-set stayed stuck on the boot-time snapshot. Going through
  // the REST endpoint lets the bootstrapper read as kcp-admin in the
  // target workspace, with tenant.Middleware verifying the caller's
  // Membership upstream.
  async function refreshBindings() {
    const t = readTenantSelection()
    // Every caller gets its own authoritative read. In particular, concurrent
    // successful provider writes must each trigger a post-write resync; a
    // same-target deduplication here would let a later completion merely join
    // an earlier request that started before its write was applied.
    const requestSequence = ++bindingRequestSequence
    const sameRequestScope = bindingsRequestOrgUUID.value === t.orgUUID &&
      bindingsRequestWorkspaceUUID.value === t.workspaceUUID && t.workspaceMode !== 'organization'
    bindingsRequestOrgUUID.value = t.orgUUID
    bindingsRequestWorkspaceUUID.value = t.workspaceUUID
    if (!sameRequestScope) bindingsError.value = null
    // Keep an established projection only while re-reading the exact same
    // org/workspace. This is the last-known navigation state and is safe to
    // retain as explicitly non-authoritative while loading or on error. Any
    // authority boundary (org, workspace, or organization-only mode) must
    // clear before the request so the old binding set cannot leak.
    const retainProjection = !!t.orgUUID && !!t.workspaceUUID &&
      bindingsOrgUUID.value === t.orgUUID &&
      bindingsWorkspace.value === t.workspaceUUID
    if (!retainProjection) clearBindingProjection()
    bindingsStale.value = retainProjection
    // Organization-only mode is intentionally workspace-free. Even if an
    // older tab has not observed the synchronous tenant normalization yet,
    // never probe its stale workspace for enabled bindings.
    if (t.workspaceMode === 'organization' || !t.orgUUID || !t.workspaceUUID) {
      bindingsLoadState.value = 'idle'
      return
    }

    bindingsLoadState.value = 'loading'
    const url = `/api/orgs/${encodeURIComponent(t.orgUUID)}/workspaces/${encodeURIComponent(t.workspaceUUID)}/providers/enabled`
    try {
      const res = await authFetch(url, { tenant: true, headers: { 'X-Railgrid-Org': t.orgUUID, 'X-Railgrid-Workspace': t.workspaceUUID } })
      if (requestSequence !== bindingRequestSequence) return
      if (!sameTenantSelection(t, readTenantSelection())) return
      if (!res.ok) {
        // A definitive denial invalidates the retained projection. Transient
        // errors keep it available for already-mounted consumers.
        if ([401, 403, 404, 410].includes(res.status)) clearBindingProjection()
        throw new Error(`list enabled providers: ${res.status}`)
      }
      const body = (await res.json()) as {
        bindingNamesByProvider?: Record<string, string>
        bindingsByProvider?: Record<string, EnabledProviderDetail>
      }
      if (requestSequence !== bindingRequestSequence) return
      if (!sameTenantSelection(t, readTenantSelection())) return
      bindingNamesByProvider.value = body.bindingNamesByProvider ?? {}
      bindingsByProvider.value = body.bindingsByProvider ?? {}
      bindingsOrgUUID.value = t.orgUUID
      bindingsWorkspace.value = t.workspaceUUID
      bindingsStale.value = false
      bindingsError.value = null
      bindingsLoadState.value = 'ready'
    } catch (e: unknown) {
      // A late failure belongs to the request's captured tenant, not to the
      // workspace now on screen. Keep the active projection untouched and
      // resolve quietly when either the request or tenant selection is stale.
      if (requestSequence !== bindingRequestSequence) return
      if (!sameTenantSelection(t, readTenantSelection())) return
      bindingsLoadState.value = 'error'
      bindingsError.value = e instanceof Error ? e.message : String(e ?? 'Failed to list provider bindings.')
      // Keep the established Promise rejection contract: callers that use
      // refreshBindings directly still receive a current-scope failure, while
      // stale requests are quiet and the finite projection lets UI consumers
      // render a truthful Retry.
      throw e
    }
  }

  // enable hits the server-side endpoint
  // POST /api/orgs/{org}/workspaces/{ws}/providers/{name}/enable
  // which creates the APIBinding via the hub's kcp-admin client.
  //
  // The old implementation POST'd directly to
  // /clusters/{cluster}/apis/apis.kcp.io/v1alpha2/apibindings, but the
  // hub's user-facing kcp proxy enforces User.Spec.DefaultCluster
  // BEFORE forwarding to kcp — every sibling workspace (anything that
  // isn't the user's default) 403'd with "cluster access denied"
  // regardless of the per-workspace RBAC commit #220 grants. Going
  // through the REST endpoint lets the bootstrapper write the binding
  // as kcp-admin on the user's behalf, with the membership check
  // happening at the tenant.Middleware layer.
  //
  // `accept` is the list of permission claims the user explicitly
  // accepted in the confirmation dialog. The server merges this with
  // the provider's declared claims — anything the user didn't accept
  // is sent to kcp as state=Rejected (which prevents the binding from
  // going Bound and surfaces the mismatch cleanly).
  async function enable(
    p: ProviderDTO,
    accept: AcceptedClaim[],
    acceptHubAccess: AcceptedHubAccess[] = [],
    acceptCompositions: AcceptedComposition[] = [],
    setupReview?: ProviderSetupReview,
  ): Promise<void> {
    if (!p.export?.path || !p.export?.name) {
      throw new Error(`${p.name}: provider declares no APIExport to bind`)
    }

    // Capture this tab's resolved selection before starting the mutation.
    const t = readTenantSelection()
    if (!t.orgUUID || !t.workspaceUUID) {
      throw new Error('select an organization and workspace before enabling a provider')
    }
    const enableRequestGeneration = (enableRequestGenerations.get(p.name) ?? 0) + 1
    enableRequestGenerations.set(p.name, enableRequestGeneration)
    const actionEpochAtStart = providerActionEpoch
    const isCurrentEnable = (): boolean =>
      actionEpochAtStart === providerActionEpoch &&
      enableRequestGenerations.get(p.name) === enableRequestGeneration &&
      sameTenantSelection(t, readTenantSelection())

    const body = {
      setupReview,
      acceptedClaims: accept.map((c) => ({ group: c.group ?? '', resource: c.resource })),
      acceptedHubAccess: acceptHubAccess.map((h) => ({ capability: h.capability, scope: h.scope })),
      acceptedCompositions: acceptCompositions.map((c) => ({ provider: c.provider, group: c.group, resource: c.resource })),
    }
    const action = setupReview ? 'setup' : 'enable'
    // Telemetry: an organization's own provider is named by that
    // organization, so only a platform provider is reported by name, and a
    // failure by its HTTP status, never by the response text.
    const tracked = { provider: p.scope === 'global' ? p.name : 'org-provider', flow: action }
    let failedStatus = 'network'
    const url = `/api/orgs/${encodeURIComponent(t.orgUUID)}/workspaces/${encodeURIComponent(t.workspaceUUID)}/providers/${encodeURIComponent(p.name)}/${action}`

    try {
      // A provider that requests edge-proxy access can't be enabled until the
      // catalog controller has provisioned its workspace, so an Enable clicked
      // during that window returns 409 "retry shortly". That's a transient,
      // retryable signal (the enable endpoint is idempotent), so back off and
      // re-try a few times instead of surfacing an error the user has to clear
      // with a manual page refresh. Non-409 failures are terminal — throw at once.
      const backoffMs = [750, 1250, 1750, 2500, 3000] // ~9s total across 6 attempts
      for (let attempt = 0; ; attempt++) {
        // A workspace/org switch or a newer enable invalidates the old write.
        // Do not continue posting a request whose completion can no longer be
        // applied to the visible binding state.
        if (!isCurrentEnable()) return
        const res = await authFetch(url, {
          method: 'POST',
          tenant: true,
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(body),
        })
        if (res.ok) break
        const detail = await res.text().catch(() => '')
        if (!isCurrentEnable()) return
        failedStatus = String(res.status)
        if (res.status === 409) {
          let pendingMessage: string | undefined
          try {
            const status = JSON.parse(detail) as { reason?: string; message?: string } | null
            if (status?.reason === 'ProviderSetupPending') pendingMessage = status.message || 'Resume provider setup from Getting started.'
          } catch { /* Non-Status conflicts retain the ordinary retry behavior. */ }
          if (pendingMessage) throw new Error(pendingMessage)
          if (attempt < backoffMs.length) {
            await new Promise((r) => setTimeout(r, backoffMs[attempt]))
            continue
          }
        }
        if (setupReview && res.status === 412) {
          throw new Error('Requested access changed. Review the updated permissions and try again.')
        }
        throw new Error(`enable ${p.name} failed: ${res.status} ${res.statusText} ${detail}`)
      }
      if (!isCurrentEnable()) return
      // Re-read the server-owned binding projection instead of optimistically
      // mutating the map. The refresh is itself generation-fenced, and if the
      // selection changed while the write completed it cannot retarget the new
      // workspace or expose A's binding under B.
      bindingsStale.value = true
      bindingsLoadState.value = 'loading'
      // Enable owns the authoritative post-write read, including catalog failures
      // and organization-only mode; suppress load's best-effort duplicate.
      await load(t.orgUUID, true, false)
      if (!isCurrentEnable()) return
      await refreshBindings()
    } catch (e: unknown) {
      // A rejected request from an old tenant must not surface after a switch;
      // current-scope failures retain the existing rejection contract.
      if (!isCurrentEnable()) return
      trackEvent('provider_enable_failed', { ...tracked, status: failedStatus })
      throw e
    }
  }

  // Capture the host's resolved selection; localStorage is only a landing preference.
  function readTenantSelection(): {
    orgUUID: string | null
    workspaceUUID: string | null
    workspaceMode: 'workspace' | 'organization'
  } {
    const tenant = useTenantStore()
    return { orgUUID: tenant.orgUUID, workspaceUUID: tenant.workspaceUUID, workspaceMode: tenant.workspaceMode }
  }

  function sameTenantSelection(
    left: ReturnType<typeof readTenantSelection>,
    right: ReturnType<typeof readTenantSelection>,
  ): boolean {
    return left.orgUUID === right.orgUUID &&
      left.workspaceUUID === right.workspaceUUID &&
      left.workspaceMode === right.workspaceMode
  }

  async function disable(p: ProviderDTO): Promise<void> {
    // Capture the tenant before consulting the binding map. The map is only
    // authoritative for the exact org/workspace that produced it; reading a
    // name before this check can post a disable for workspace A after the user
    // has already switched to workspace B.
    const t = readTenantSelection()
    if (!t.orgUUID || !t.workspaceUUID) {
      throw new Error('select an organization and workspace before disabling a provider')
    }
    const bindingProjectionCurrent =
      bindingsLoadState.value === 'ready' &&
      bindingsOrgUUID.value === t.orgUUID &&
      bindingsWorkspace.value === t.workspaceUUID &&
      bindingsRequestOrgUUID.value === t.orgUUID &&
      bindingsRequestWorkspaceUUID.value === t.workspaceUUID
    if (!bindingProjectionCurrent || !sameTenantSelection(t, readTenantSelection())) return

    const bindingName = bindingNamesByProvider.value[p.name]
    if (!bindingName) return
    const disableRequestGeneration = (disableRequestGenerations.get(p.name) ?? 0) + 1
    disableRequestGenerations.set(p.name, disableRequestGeneration)
    const actionEpochAtStart = providerActionEpoch
    const isCurrentDisable = (): boolean =>
      actionEpochAtStart === providerActionEpoch &&
      disableRequestGenerations.get(p.name) === disableRequestGeneration &&
      sameTenantSelection(t, readTenantSelection())

    // Disable = server-side endpoint (mirror of enable). It deletes the
    // APIBinding AND tears down the edge-proxy RBAC grant — the latter
    // needs kcp-admin credentials the tenant doesn't hold, so a direct
    // direct APIBinding delete would leave the grant dangling.
    const url = `/api/orgs/${encodeURIComponent(t.orgUUID)}/workspaces/${encodeURIComponent(t.workspaceUUID)}/providers/${encodeURIComponent(p.name)}/disable`
    try {
      if (!isCurrentDisable()) return
      const res = await authFetch(url, { method: 'POST', tenant: true })
      if (!isCurrentDisable()) return
      // Idempotent server-side; 404 means the route target is already gone.
      if (!res.ok && res.status !== 404) {
        const detail = await res.text().catch(() => '')
        if (!isCurrentDisable()) return
        throw new Error(`disable ${p.name} failed: ${res.status} ${res.statusText} ${detail}`)
      }
      if (!isCurrentDisable()) return
      // Resync from the server rather than deleting the map entry locally: kcp
      // deletes the binding asynchronously (every CR of the bound APIs goes
      // first), so right after a 204 the binding usually still exists — now
      // flagged terminating, possibly with a deletionBlocked reason the card
      // must show. A local delete would render "disabled" for a binding that
      // can be stuck alive indefinitely. This also stops a bogus 404 (e.g. a
      // proxy answering instead of the hub) from silently reading as success.
      await refreshBindings()
    } catch (e: unknown) {
      // Selection changes invalidate the write. Treat that as a quiet no-op;
      // in particular, never surface A's failure or refresh B's bindings.
      if (!isCurrentDisable()) return
      throw e
    }
  }

  function byName(name: string): ProviderDTO | undefined {
    return items.value.find((p) => p.name === name)
  }

  // Workspace rendering follows the actual native binding, while byName
  // remains the merged catalog used for installation and migration choices.
  function workspaceProvider(name: string): ProviderDTO | undefined {
    const selection = useTenantStore()
    if (!isEnabled(name)) return byName(name)
    if (bindingsOrgUUID.value !== selection.orgUUID || bindingsWorkspace.value !== selection.workspaceUUID) return undefined
    const binding = bindingsByProvider.value[name]
    const p = binding?.boundProvider
    if (!p || p.name !== name || !binding.exportPath || p.export?.path !== binding.exportPath ||
      (binding.exportName && p.export?.name !== binding.exportName)) return undefined
    return p
  }

  async function refreshWorkspaceMainJSIntegrity(name: string): Promise<string | null> {
    if (!isEnabled(name)) return refreshMainJSIntegrity(name)
    await refreshBindings()
    return workspaceProvider(name)?.serving?.ui?.mainJSIntegrity ?? null
  }

  // refreshMainJSIntegrity re-reads the catalog and answers with the provider's
  // CURRENT SRI pin, for a bundle whose load the browser just refused.
  //
  // A provider's bundle can be rebuilt without its catalog version changing, so
  // the pin this page holds can describe bytes the hub no longer serves. The
  // hub re-pins from what it actually served the moment a browser asks for the
  // new bundle (pkg/hub/providers/proxy.go), which means the answer to that
  // refused load is already waiting in /api/providers by the time we ask.
  //
  // This is deliberately a plain read rather than load(): load() coalesces with
  // an in-flight catalog request and would hand back the same stale pin that
  // just failed, which the loader reads as "nothing changed, do not retry". The
  // catalog IS refreshed from the response, but only when no other request has
  // started or finished meanwhile, so this can never resurrect another scope's
  // items. Errors propagate: the loader treats a failed refresh as "no retry".
  async function refreshMainJSIntegrity(name: string): Promise<string | null> {
    const targetOrgUUID = readTenantSelection().orgUUID
    const requestSequence = catalogRequestSequence
    const res = await authFetch('/api/providers', {
      headers: targetOrgUUID ? { 'X-Railgrid-Org': targetOrgUUID } : undefined,
    })
    if (!res.ok) {
      throw new Error(`provider list failed: ${res.status} ${res.statusText}`)
    }
    const body = (await res.json()) as ProvidersResponse
    const fresh = body.items ?? []
    if (requestSequence === catalogRequestSequence && catalogOrgUUID.value === targetOrgUUID) {
      items.value = fresh
      categories.value = body.categories ?? []
    }
    return fresh.find((p) => p.name === name)?.serving?.ui?.mainJSIntegrity ?? null
  }

  return {
    items,
    categories,
    loaded,
    loading,
    error,
    catalogOrgUUID,
    bindingNamesByProvider,
    bindingsWorkspace,
    bindingsLoadState,
    bindingsError,
    bindingsOrgUUID,
    bindingsRequestOrgUUID,
    bindingsRequestWorkspaceUUID,
    bindingsStale,
    enabledNavItems,
    workNavItems,
    workspaceNavItems,
    enableable,
    selfManaged,
    selfHostable,
    bindingsByProvider,
    pendingHubAccess,
    pendingCompositions,
    claimState,
    hasAnyEnabled,
    isEnabled,
    isSelfManaged,
    missingDependencies,
    hasMissingDependencies,
    isDisabling,
    deletionBlocked,
    dependencyLabel,
    dependencyLabels,
    load,
    resetForOrganization,
    clearBindings,
    refreshBindings,
    enable,
    disable,
    byName,
    workspaceProvider,
    refreshWorkspaceMainJSIntegrity,
    refreshMainJSIntegrity,
  }
})
