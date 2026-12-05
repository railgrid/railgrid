import type { AddonContext } from '@portal/addons/addonContext'

// EdgesContext is what the console tells the element (its `railgridContext`).
export type EdgesContext = AddonContext

// EdgeKind is one of the two kinds of edge, as the UI names it in its
// addresses ("kubernetes/<name>", "server/<name>") and as the agent's --kind.
export type EdgeKind = 'kubernetes' | 'server'

// label is the short name ("Kubernetes edge"); target is what an agent runs
// on, as a sentence names it.
export const KINDS: Record<EdgeKind, { resource: string; kind: string; label: string; target: string }> = {
  kubernetes: { resource: 'kubernetesclusters', kind: 'KubernetesCluster', label: 'Kubernetes', target: 'Kubernetes cluster' },
  server: { resource: 'linuxservers', kind: 'LinuxServer', label: 'Linux', target: 'Linux host' },
}

export interface Condition {
  type: string
  status: string
  reason?: string
  message?: string
  lastTransitionTime?: string
}

// EdgeObject is a KubernetesCluster or a LinuxServer as kcp serves it.
export interface EdgeObject {
  apiVersion?: string
  kind?: string
  metadata: {
    name: string
    uid?: string
    resourceVersion?: string
    generation?: number
    creationTimestamp?: string
    deletionTimestamp?: string
    labels?: Record<string, string>
    annotations?: Record<string, string>
    managedFields?: unknown
  }
  spec?: {
    sshPort?: number
    sshUserMapping?: string
    sshHostKeyPolicy?: string
    sshHostKey?: string
    sshCredentialsRef?: { name?: string }
    harness?: { mode?: string; enabled?: string[] }
  }
  status?: {
    phase?: string
    connected?: boolean
    hostname?: string
    agentVersion?: string
    lastHeartbeatTime?: string
    URL?: string
    workspacePath?: string
    sshHostKey?: string
    sshCredentials?: { username?: string }
    harnesses?: HarnessStatus[]
    conditions?: Condition[]
  }
}

// HarnessStatus is one coding harness as a server's agent reports it.
export interface HarnessStatus {
  name: string
  detected: boolean
  enabled: boolean
  ready: boolean
  version?: string
  reasons?: string[]
}

// Edge is an edge as the pages show it.
export interface Edge {
  kind: EdgeKind
  name: string
  // key is unique across both kinds: "<kind>/<name>", also its address.
  key: string
  uid: string
  phase: string
  connected: boolean
  deleting: boolean
  hostname: string
  agentVersion: string
  lastHeartbeat: string | null
  created: string | null
  url: string
  conditions: Condition[]
  // object is what was read, for the pages that show more of it.
  object: EdgeObject
}

export function edgeFrom(kind: EdgeKind, object: EdgeObject): Edge {
  const status = object.status ?? {}
  const deleting = !!object.metadata.deletionTimestamp
  return {
    kind,
    name: object.metadata.name,
    key: `${kind}/${object.metadata.name}`,
    uid: object.metadata.uid ?? '',
    phase: deleting ? 'Deleting' : status.phase ?? '',
    connected: !!status.connected && !deleting,
    deleting,
    hostname: status.hostname ?? '',
    agentVersion: status.agentVersion ?? '',
    lastHeartbeat: status.lastHeartbeatTime ?? null,
    created: object.metadata.creationTimestamp ?? null,
    url: status.URL ?? '',
    conditions: status.conditions ?? [],
    object,
  }
}

// edgeStatus is the one word (or two) an edge's state is shown as. A phase a
// disconnected edge reports is kept, so "Scheduling" is not shown as plain
// "Disconnected".
export function edgeStatus(edge: Pick<Edge, 'connected' | 'phase' | 'deleting'> | null, loading = false): string {
  if (edge?.deleting || edge?.phase === 'Deleting') return 'Deleting'
  if (!edge) return loading ? 'Loading' : 'Unavailable'
  if (edge.connected) return 'Connected'
  const phase = edge.phase.trim()
  if (!phase || phase.toLowerCase() === 'disconnected') return 'Disconnected'
  return `${phase} · disconnected`
}

export type Tone = 'success' | 'warning' | 'danger' | 'muted'

export function statusTone(status: string): Tone {
  const normalized = status.toLowerCase()
  if (normalized === 'connected' || normalized === 'ready') return 'success'
  if (normalized === 'deleting' || normalized === 'loading' || normalized.startsWith('scheduling')) return 'warning'
  if (normalized === 'disconnected' || normalized === 'unavailable') return 'danger'
  return 'muted'
}

// What deleting an edge does, said without implying anything on the edge
// itself is deleted.
export const EDGE_DELETE_MESSAGE = 'Railgrid will no longer be able to reach this edge, and its agent\'s access to this workspace ends. Nothing on the edge itself is removed.'
