import type { PageResourceHint } from './portalkit/page-context'
import type { ProviderAgentContext, ProviderAgentResource } from './portalkit/agent-context'
import type { EdgeDetail, EdgeService, EdgeType } from './types'

const EDGES_API_VERSION = 'edges.railgrid.ai/v1alpha1'

export function edgeKindForType(type: EdgeType): 'LinuxServer' | 'KubernetesCluster' | 'MacOSServer' {
  if (type === 'kubernetes') return 'KubernetesCluster'
  if (type === 'macos') return 'MacOSServer'
  return 'LinuxServer'
}

export function edgePluralForType(type: EdgeType): 'linuxservers' | 'kubernetesclusters' | 'macosservers' {
  if (type === 'kubernetes') return 'kubernetesclusters'
  if (type === 'macos') return 'macosservers'
  return 'linuxservers'
}

function edgeNounForType(type: EdgeType): string {
  if (type === 'kubernetes') return 'Kubernetes cluster'
  if (type === 'macos') return 'macOS server'
  return 'Linux server'
}

export function edgeAgentResource(name: string, type: EdgeType, uid?: string): ProviderAgentResource {
  return {
    apiVersion: EDGES_API_VERSION,
    kind: edgeKindForType(type),
    resource: edgePluralForType(type),
    name,
    ...(uid ? { uid } : {}),
  }
}

export function serviceAgentResource(service: Pick<EdgeService, 'name' | 'uid'>): ProviderAgentResource {
  return {
    apiVersion: EDGES_API_VERSION,
    kind: 'Service',
    resource: 'services',
    name: service.name,
    ...(service.uid ? { uid: service.uid } : {}),
  }
}

export function workloadAgentResource(name: string): ProviderAgentResource {
  return {
    apiVersion: EDGES_API_VERSION,
    kind: 'EdgeWorkload',
    resource: 'edgeworkloads',
    name,
  }
}

export function buildEdgeDetailPageResource(edge: Pick<EdgeDetail, 'name' | 'type' | 'uid'>): PageResourceHint {
  return {
    apiVersion: EDGES_API_VERSION,
    kind: edgeKindForType(edge.type),
    resource: edgePluralForType(edge.type),
    name: edge.name,
    ...(edge.uid ? { uid: edge.uid } : {}),
    readTool: 'get_edge_status',
  }
}

export function buildEdgeDetailAgentContext(
  edge: EdgeDetail,
  services: EdgeService[],
  options: { servicesLoaded: boolean; servicesUnavailable: boolean },
): ProviderAgentContext {
  const kind = edgeKindForType(edge.type)
  const upgradeAvailable = edge.conditions.some(c => c.type === 'UpgradeAvailable' && c.status === 'True')
  const connected = Boolean(edge.connected)
  const agentVersion = edge.agentVersion?.trim() || undefined

  const parts: string[] = [
    edgeNounForType(edge.type),
    connected ? 'connected' : 'disconnected',
  ]
  if (agentVersion) {
    parts.push(upgradeAvailable ? `agent ${agentVersion} (upgrade available)` : `agent ${agentVersion}`)
  } else if (upgradeAvailable) {
    parts.push('agent upgrade available')
  }

  let sentence = `${parts.join(', ')}.`
  if (options.servicesUnavailable) {
    sentence += ' Services unavailable.'
  } else if (options.servicesLoaded) {
    const readyCount = services.filter(s => s.phase === 'Ready').length
    sentence += ` ${readyCount} of ${services.length} service${services.length === 1 ? '' : 's'} Ready.`
  }

  const nonReady = services.filter(s => s.phase !== 'Ready')
  const ready = services.filter(s => s.phase === 'Ready')
  const orderedServices = [...nonReady, ...ready]

  const resources: ProviderAgentResource[] = [
    edgeAgentResource(edge.name, edge.type, edge.uid),
    ...(!options.servicesUnavailable && options.servicesLoaded
      ? nonReady.slice(0, 31).map(serviceAgentResource)
      : []),
  ]

  const data: ProviderAgentContext['data'] = {
    kind,
    connected,
    ...(agentVersion ? { agentVersion } : {}),
    upgradeAvailable,
  }

  if (options.servicesUnavailable) {
    data.servicesUnavailable = true
  } else if (options.servicesLoaded) {
    data.services = orderedServices.slice(0, 32).map(s => ({
      name: s.name,
      ...(s.serviceType ? { serviceType: s.serviceType } : {}),
      phase: s.phase || 'Detected',
    }))
    if (orderedServices.length > 32) {
      data.servicesTruncated = true
    }
  }

  return {
    version: 1,
    title: `Edges › ${edge.name}`,
    summary: sentence.slice(0, 1024),
    resources,
    data,
  }
}

export function buildEdgesListAgentContext(count: number): ProviderAgentContext {
  return {
    version: 1,
    title: 'Edges',
    summary: `${count} edge${count === 1 ? '' : 's'} in this workspace.`,
  }
}

export function buildServicesListAgentContext(count: number): ProviderAgentContext {
  return {
    version: 1,
    title: 'Edges › Services',
    summary: `${count} service${count === 1 ? '' : 's'} in this workspace.`,
  }
}

export function buildWorkloadsListAgentContext(count: number): ProviderAgentContext {
  return {
    version: 1,
    title: 'Edges › Workloads',
    summary: `${count} workload${count === 1 ? '' : 's'} in this workspace.`,
  }
}
