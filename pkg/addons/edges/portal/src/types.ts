import type { Component } from 'vue'
import { Boxes, Laptop, Monitor, Server } from 'lucide-vue-next'
import type { AddonContext } from '@portal/addons/addonContext'

// EdgesContext is what the console tells the element (its `railgridContext`).
export type EdgesContext = AddonContext

// EdgeKind is one of the kinds of edge, as the UI names it in its addresses
// ("kubernetes/<name>", "server/<name>", "mac/<name>", "windows/<name>").
export type EdgeKind = 'kubernetes' | 'server' | 'mac' | 'windows'

// label is the short name ("Kubernetes edge"); target is what an agent runs
// on, as a sentence names it.
export const KINDS: Record<EdgeKind, { resource: string; kind: string; label: string; target: string }> = {
  kubernetes: { resource: 'kubernetesclusters', kind: 'KubernetesCluster', label: 'Kubernetes', target: 'Kubernetes cluster' },
  server: { resource: 'linuxservers', kind: 'LinuxServer', label: 'Linux', target: 'Linux host' },
  mac: { resource: 'macosservers', kind: 'MacOSServer', label: 'macOS', target: 'Mac' },
  windows: { resource: 'windowsservers', kind: 'WindowsServer', label: 'Windows', target: 'Windows host' },
}

// KIND_ICONS is the icon each kind is shown with.
export const KIND_ICONS: Record<EdgeKind, Component> = { kubernetes: Boxes, server: Server, mac: Laptop, windows: Monitor }

export function isEdgeKind(value: string): value is EdgeKind {
  return Object.prototype.hasOwnProperty.call(KINDS, value)
}

// isServer says the kind is a machine: a Linux host, a Mac, or a Windows host,
// reached over SSH and offering coding harnesses.
export function isServer(kind: EdgeKind): boolean {
  return kind === 'server' || kind === 'mac' || kind === 'windows'
}

// offersSSH says a shell can be opened on the edge: a Linux host always, a
// Mac or Windows host once its agent reported that sshd answers.
export function offersSSH(edge: Pick<Edge, 'kind' | 'object'>): boolean {
  if (edge.kind === 'server') return true
  if (edge.kind !== 'mac' && edge.kind !== 'windows') return false
  const status = edge.object.status
  return !!(edge.object.spec?.sshHostKey || status?.sshHostKey || status?.sshCredentials)
}

export interface Condition {
  type: string
  status: string
  reason?: string
  message?: string
  lastTransitionTime?: string
}

// EdgeObject is a KubernetesCluster, a LinuxServer, a MacOSServer, or a
// WindowsServer as kcp serves it.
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
    harness?: {
      mode?: string
      enabled?: string[]
      disabledHostAuthHarnesses?: string[]
      permissionMode?: HarnessPermissionMode | string
      allowedTools?: string[]
    }
    folders?: EdgeFolderSpec[]
    folderSets?: EdgeFolderSetSpec[]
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
    folders?: EdgeFolderStatus[]
    conditions?: Condition[]
  }
}

export type EdgeFolderMode = 'worktree' | 'direct'

export interface EdgeFolderSpec {
  id: string
  displayName?: string
  path: string
  defaultMode?: EdgeFolderMode
  allowDirect?: boolean
  description?: string
}

export interface EdgeFolderSetSpec {
  id: string
  displayName?: string
  primaryFolderId: string
  additionalFolderIds?: string[]
}

export interface EdgeFolderStatus {
  id: string
  path?: string
  ready: boolean
  isGitRepo?: boolean
  defaultBranch?: string
  currentBranch?: string
  allowDirect?: boolean
  defaultMode?: EdgeFolderMode | ''
  reason?: string
}

export type HarnessPermissionMode = 'acceptEdits' | 'bypassPermissions'

// HarnessStatus is one coding harness as a Linux host's or a Mac's agent
// reports it.
export interface HarnessStatus {
  name: string
  detected: boolean
  enabled: boolean
  ready: boolean
  hostAuth?: 'disabled' | 'login_required' | 'ready' | string
  version?: string
  reasons?: string[]
}

// Edge is an edge as the pages show it.
export interface Edge {
  kind: EdgeKind
  name: string
  // key is unique across the kinds: "<kind>/<name>", also its address.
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
