// What the Services and Seeds pages share that is not a request: the names
// they accept, the manifests they start from, and how a service's own API is
// read from its discovery documents and addressed.
import { SERVICE_WORKSPACE_PREFIX } from '@/lib/managementApi'

// nameProblem says why a name cannot name a platform service or a seed, or ''.
// A service's name is a segment of its workspace's path.
export function nameProblem(name: string): string {
  if (!name) return ''
  if (name.length > 63) return 'Use at most 63 characters.'
  if (!/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/.test(name)) return 'Use lowercase letters, digits and hyphens, starting and ending with a letter or digit.'
  return ''
}

export function serviceManifest(name: string, displayName: string): string {
  return JSON.stringify({
    apiVersion: 'management.railgrid.ai/v1alpha1',
    kind: 'SystemWorkspace',
    metadata: { name },
    spec: displayName.trim() ? { displayName: displayName.trim() } : {},
  })
}

// starterSeed is the manifest a new seed starts from; service, when given, is
// the platform service whose API it binds.
export function starterSeed(service = ''): string {
  const name = service || 'my-service'
  return `apiVersion: management.railgrid.ai/v1alpha1
kind: WorkspaceSeed
metadata:
  name: ${name}
spec:
  # Applied to EVERY team workspace once saved and accepted.
  # For one-shot starter-workspace provisioning (including core add-ons):
  # initialWorkspacesOnly: true
  # addons: ["ai", "edges", "agents"]  # list all required dependencies
  bindings:
  - name: ${name}
    export:
      path: ${SERVICE_WORKSPACE_PREFIX}${name}
      name: ${name}.example.com      # the APIExport's name in that workspace
    tenantAccess: ReadOnly           # ReadWrite | ReadOnly | None
    # permissionClaims must match what the export declares, exactly.
    # A claim on secrets or configmaps needs a selector.
    # permissionClaims:
    # - group: ""
    #   resource: secrets
    #   verbs: ["get", "list", "watch"]
    #   selector:
    #     matchLabels:
    #       example.com/owned: "true"
  objects: []
  # - resource: widgets              # plural of the manifest's kind
  #   whenBound:                     # optional: only where this export is bound too
  #   - path: root:railgrid:system:addons:ai
  #     name: ai.providers.railgrid.ai
  #   manifest:
  #     apiVersion: example.com/v1alpha1
  #     kind: Widget
  #     metadata: {name: default, namespace: default}
  #     spec: {}
`
}

// One resource a service's workspace serves.
export interface ServiceResource {
  group: string
  version: string
  resource: string
  kind: string
  namespaced: boolean
  writable: boolean
}

interface DiscoveredResource {
  name?: string
  kind?: string
  namespaced?: boolean
  verbs?: string[] | null
}

// resourcesFrom reads one group version's discovery document: the resources
// that can be listed, without their subresources.
export function resourcesFrom(group: string, version: string, document: { resources?: DiscoveredResource[] | null } | null): ServiceResource[] {
  return (document?.resources ?? [])
    .filter(r => r?.name && !r.name.includes('/') && (r.verbs ?? []).includes('list'))
    .map(r => ({
      group,
      version,
      resource: r.name as string,
      kind: r.kind ?? '',
      namespaced: r.namespaced === true,
      writable: (r.verbs ?? []).includes('create'),
    }))
}

// builtIn says whether a group is Kubernetes' or kcp's own, not the service's.
function builtIn(group: string): boolean {
  return group === '' || group === 'k8s.io' || group.endsWith('.k8s.io') || group.endsWith('.kcp.io')
}

// ownResources drops what is Kubernetes' or kcp's own: what an export's
// virtual workspace serves besides the service's APIs is what its permission
// claims reach in the tenants' workspaces (their Secrets, say), which is not
// the service's to show.
export function ownResources(resources: ServiceResource[]): ServiceResource[] {
  return resources.filter(r => !builtIn(r.group))
}

// sortResources puts the service's own APIs first, then what it is usually
// configured with (Secrets, ConfigMaps), then the rest.
export function sortResources(resources: ServiceResource[]): ServiceResource[] {
  const rank = (r: ServiceResource) => (!builtIn(r.group) ? 0 : r.group === '' ? 1 : 2)
  return [...resources].sort((a, b) => rank(a) - rank(b) || a.group.localeCompare(b.group) || a.resource.localeCompare(b.resource))
}

export function resourceKey(r: Pick<ServiceResource, 'group' | 'version' | 'resource'>): string {
  return `${r.group}/${r.version}/${r.resource}`
}

export function resourceLabel(r: ServiceResource): string {
  return r.group ? `${r.resource}.${r.group}` : r.resource
}

function apiBase(r: Pick<ServiceResource, 'group' | 'version'>): string {
  return r.group ? `/apis/${encodeURIComponent(r.group)}/${encodeURIComponent(r.version)}` : `/api/${encodeURIComponent(r.version)}`
}

// collectionPath is where the objects of a resource are listed (namespace ''
// for all of them) and created.
export function collectionPath(r: ServiceResource, namespace = ''): string {
  const scope = r.namespaced && namespace ? `/namespaces/${encodeURIComponent(namespace)}` : ''
  return `${apiBase(r)}${scope}/${encodeURIComponent(r.resource)}`
}

export function objectPath(r: ServiceResource, namespace: string, name: string): string {
  return `${collectionPath(r, namespace)}/${encodeURIComponent(name)}`
}

// objectTemplate is the manifest a new object of the resource starts from.
export function objectTemplate(r: ServiceResource, namespace: string): string {
  const apiVersion = r.group ? `${r.group}/${r.version}` : r.version
  return `apiVersion: ${apiVersion}
kind: ${r.kind}
metadata:
  name: ${''}
${r.namespaced ? `  namespace: ${namespace || 'default'}\n` : ''}${r.kind === 'Secret' ? 'stringData: {}\n' : r.kind === 'ConfigMap' ? 'data: {}\n' : 'spec: {}\n'}`
}

// withoutManagedFields drops metadata.managedFields from a manifest as the
// API server serializes it: bookkeeping nobody edits, and most of the text.
// The block is the lines under "  managedFields:" that are indented deeper
// or continue its list; the server ignores its absence on an update.
export function withoutManagedFields(manifest: string): string {
  const out: string[] = []
  let skipping = false
  let inMetadata = false
  for (const line of manifest.split('\n')) {
    if (skipping) {
      if (line.startsWith('  - ') || line.startsWith('    ') || line === '  -') continue
      skipping = false
    }
    if (line && !line.startsWith(' ')) inMetadata = line === 'metadata:'
    if (inMetadata && line === '  managedFields:') {
      skipping = true
      continue
    }
    out.push(line)
  }
  return out.join('\n')
}

// statusMessage is the hub's (or kcp's) own sentence for a failed request.
export async function statusMessage(resp: Response, fallback: string): Promise<string> {
  try {
    const status = (await resp.clone().json()) as { message?: string } | null
    if (status?.message) return status.message
  } catch {
    // Not a Status: the fallback says what was being done.
  }
  return `${fallback} (HTTP ${resp.status}).`
}

// ===== tenant objects, through an export's virtual workspace =====

// TABLE asks the API server for its printer columns: the ones the resource
// declares, so any service's kinds render without the portal knowing them.
export const TABLE = 'application/json;as=Table;v=v1;g=meta.k8s.io, application/json'

export interface ServiceExport { name: string; endpoints: number }

export function exportsFrom(list: { items?: Array<{ name?: string; endpoints?: number }> | null } | null): ServiceExport[] {
  return (list?.items ?? [])
    .filter(item => item?.name)
    .map(item => ({ name: item.name as string, endpoints: Math.max(0, Number(item.endpoints) || 0) }))
}

export interface TableColumn { key: string; label: string; description: string }

// A row of an object in some tenant's workspace, from the endpoint (shard)
// that served it.
export interface TenantObjectRow {
  key: string
  endpoint: number
  cluster: string
  namespace: string
  name: string
  cells: Record<string, string>
}

interface ServerTable {
  kind?: string
  columnDefinitions?: Array<{ name?: string; description?: string; priority?: number }> | null
  rows?: Array<{ cells?: unknown[] | null; object?: { metadata?: { name?: string; namespace?: string; annotations?: Record<string, string> | null } } }> | null
  items?: Array<{ metadata?: { name?: string; namespace?: string; annotations?: Record<string, string> | null } }> | null
}

// The columns the portal renders itself, whatever the server prints.
const OWN_COLUMNS = new Set(['name', 'namespace'])

function columnKey(name: string): string {
  return `c-${name.toLowerCase().replace(/[^a-z0-9]+/g, '-')}`
}

// tableColumns are the server's printer columns a list shows by default
// (priority 0), without the name and namespace the page renders itself.
export function tableColumns(table: ServerTable | null): TableColumn[] {
  return (table?.columnDefinitions ?? [])
    .filter(c => c?.name && !(c.priority ?? 0) && !OWN_COLUMNS.has(c.name.toLowerCase()))
    .map(c => ({ key: columnKey(c.name as string), label: c.name as string, description: c.description ?? '' }))
}

function cellText(value: unknown): string {
  if (value === null || value === undefined) return ''
  return typeof value === 'object' ? JSON.stringify(value) : String(value)
}

// tableRows reads a server Table (or, from a server that ignored the Accept,
// a plain list) into rows. Which workspace an object lives in is the
// kcp.io/cluster annotation every object carries.
export function tableRows(table: ServerTable | null, endpoint: number): TenantObjectRow[] {
  const definitions = table?.columnDefinitions ?? []
  const objects = table?.kind === 'Table'
    ? (table.rows ?? []).map(row => ({ metadata: row?.object?.metadata, cells: row?.cells ?? [] }))
    : (table?.items ?? []).map(item => ({ metadata: item?.metadata, cells: [] as unknown[] }))
  return objects.map(({ metadata, cells }) => {
    const cluster = metadata?.annotations?.['kcp.io/cluster'] ?? ''
    const namespace = metadata?.namespace ?? ''
    const name = metadata?.name ?? ''
    const byKey: Record<string, string> = {}
    definitions.forEach((c, i) => { if (c?.name) byKey[columnKey(c.name)] = cellText(cells[i]) })
    return { key: `${endpoint}/${cluster}/${namespace}/${name}`, endpoint, cluster, namespace, name, cells: byKey }
  })
}

// workspaceNames maps logical clusters to "Organization / Workspace" from
// the organizations and their workspaces as the management API lists them.
export function workspaceNames(
  organizations: Array<{ metadata?: { name?: string }; spec?: { displayName?: string } }>,
  workspacesByOrg: Record<string, Array<{ metadata?: { name?: string }; spec?: { displayName?: string }; status?: { clusterName?: string } }>>,
): Record<string, string> {
  const names: Record<string, string> = {}
  for (const org of organizations) {
    const orgName = org.spec?.displayName || org.metadata?.name || ''
    for (const ws of workspacesByOrg[org.metadata?.name ?? ''] ?? []) {
      const cluster = ws.status?.clusterName
      if (cluster) names[cluster] = `${orgName} / ${ws.spec?.displayName || ws.metadata?.name || cluster}`
    }
  }
  return names
}
