// The machines a harness agent runs on: the edges add-on's LinuxServers,
// MacOSServers, and WindowsServers. A picker names one by its key: a Linux
// server by its bare name, a Mac as "MacOSServer/<name>", and a Windows host
// as "WindowsServer/<name>". An edge's name has no slash, so they never meet.

import type { EdgeServer } from './types'

export const LINUX_SERVER = 'LinuxServer'
export const MACOS_SERVER = 'MacOSServer'
export const WINDOWS_SERVER = 'WindowsServer'

export type EdgeKind = typeof LINUX_SERVER | typeof MACOS_SERVER | typeof WINDOWS_SERVER

// EDGE_RESOURCES is each kind's resource in edges.railgrid.ai.
export const EDGE_RESOURCES: Record<EdgeKind, string> = {
  [LINUX_SERVER]: 'linuxservers',
  [MACOS_SERVER]: 'macosservers',
  [WINDOWS_SERVER]: 'windowsservers',
}

export function isEdgeKind(kind: string | undefined): kind is EdgeKind {
  return kind === LINUX_SERVER || kind === MACOS_SERVER || kind === WINDOWS_SERVER
}

// edgeKey is the picker's value for a kind and name.
export function edgeKey(kind: string | undefined, name: string): string {
  if (!name) return ''
  if (kind === MACOS_SERVER || kind === WINDOWS_SERVER) return `${kind}/${name}`
  return name
}

// edgeKeyOf is the picker's value for an edge as listed.
export function edgeKeyOf(edge: EdgeServer): string {
  return edgeKey(edge.kind, edge.metadata.name)
}

// edgeRefOf is the edgeRef a picker's value stands for.
export function edgeRefOf(key: string): { kind: EdgeKind; name: string } {
  const slash = key.indexOf('/')
  if (slash > 0) {
    const prefix = key.slice(0, slash)
    if (prefix === MACOS_SERVER || prefix === WINDOWS_SERVER) return { kind: prefix, name: key.slice(slash + 1) }
  }
  return { kind: LINUX_SERVER, name: key }
}

// edgeWiring is a template's edge wiring for a picker's value: "<Kind>/<name>".
export function edgeWiring(key: string): string {
  if (!key) return ''
  const ref = edgeRefOf(key)
  return `${ref.kind}/${ref.name}`
}

// edgeLabel names an edge for a person: a Mac or Windows host says what it is.
export function edgeLabel(key: string): string {
  const ref = edgeRefOf(key)
  if (ref.kind === MACOS_SERVER) return `${ref.name} (Mac)`
  if (ref.kind === WINDOWS_SERVER) return `${ref.name} (Windows)`
  return ref.name
}

// edgeDetailPath is the edges add-on portal sub-path for one machine
// (matches pkg/addons/edges/portal/src/routes.ts).
export function edgeDetailPath(kind: string | undefined, name: string): string {
  if (!name) return ''
  return `${kind === MACOS_SERVER ? 'mac' : 'server'}/${encodeURIComponent(name)}`
}
