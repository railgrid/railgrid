import type { AddonContext } from '@portal/addons/addonContext'

// EdgesContext is what the console tells the element (its `railgridContext`).
export type EdgesContext = AddonContext

// EdgeKind is one of the two kinds of edge, as the UI names it in its
// addresses: "kubernetes/<name>", "server/<name>".
export type EdgeKind = 'kubernetes' | 'server'

// label names the kind wherever it stands, mid-sentence too: both begin with
// a proper noun.
export const KINDS: Record<EdgeKind, { resource: string; kind: string; label: string; plural: string }> = {
  kubernetes: { resource: 'kubernetesclusters', kind: 'KubernetesCluster', label: 'Kubernetes cluster', plural: 'Kubernetes clusters' },
  server: { resource: 'linuxservers', kind: 'LinuxServer', label: 'Linux server', plural: 'Linux servers' },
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
  metadata: { name: string; uid?: string; creationTimestamp?: string; deletionTimestamp?: string }
  spec?: Record<string, unknown>
  status?: {
    phase?: string
    connected?: boolean
    joinToken?: string
    hostname?: string
    agentVersion?: string
    lastHeartbeatTime?: string
    URL?: string
    sshHostKey?: string
    conditions?: Condition[]
  }
}

// Edge is an edge as the pages show it.
export interface Edge {
  kind: EdgeKind
  name: string
  // key is unique across both kinds: "<kind>/<name>", also its address.
  key: string
  status: string
  connected: boolean
  deleting: boolean
  hostname: string
  agentVersion: string
  lastHeartbeat: string | null
  created: string | null
  joinToken: string
  url: string
  conditions: Condition[]
}

export function edgeFrom(kind: EdgeKind, object: EdgeObject): Edge {
  const status = object.status ?? {}
  const deleting = !!object.metadata.deletionTimestamp
  const connected = !!status.connected
  return {
    kind,
    name: object.metadata.name,
    key: `${kind}/${object.metadata.name}`,
    // An edge nobody has reconciled yet has no phase: it is still being set up.
    status: deleting ? 'Deleting' : connected ? 'Connected' : status.phase || 'Scheduling',
    connected,
    deleting,
    hostname: status.hostname ?? '',
    agentVersion: status.agentVersion ?? '',
    lastHeartbeat: status.lastHeartbeatTime ?? null,
    created: object.metadata.creationTimestamp ?? null,
    joinToken: status.joinToken ?? '',
    url: status.URL ?? '',
    conditions: status.conditions ?? [],
  }
}
