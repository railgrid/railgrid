import { describe, expect, it } from 'vitest'
import { normalizePageResource } from './portalkit/page-context'
import { normalizeProviderAgentContext } from './portalkit/agent-context'
import {
  buildEdgeDetailAgentContext,
  buildEdgeDetailPageResource,
  buildEdgesListAgentContext,
  buildServicesListAgentContext,
  buildWorkloadsListAgentContext,
} from './agentContext'
import type { EdgeDetail, EdgeService } from './types'

describe('Edges page context builders', () => {
  it('produces host-valid page resource and agent context for a 32-service edge without secrets or commands', () => {
    const edge: EdgeDetail = {
      name: 'homelab',
      type: 'server',
      uid: 'edge-uid-1',
      connected: true,
      agentVersion: '0.14.0',
      joinToken: 'secret-join-token',
      hostname: 'homelab.lan',
      apiVersion: 'edges.railgrid.ai/v1alpha1',
      kind: 'LinuxServer',
      spec: {},
      rawObject: {},
      conditions: [
        { type: 'UpgradeAvailable', status: 'True', message: 'Upgrade from 0.14.0 with token=xyz' },
      ],
    }

    const services: EdgeService[] = Array.from({ length: 32 }, (_, i) => ({
      name: `svc-${i + 1}`,
      uid: `svc-uid-${i + 1}`,
      edgeName: 'homelab',
      serviceType: i === 0 ? 'jellyfin' : 'generic',
      hasCredentials: true,
      phase: i < 2 ? 'CrashLoop' : 'Ready',
      instructions: 'secret-instructions',
      host: '192.168.1.50',
      conditions: [],
    }))

    const pageRes = buildEdgeDetailPageResource(edge)
    const normalizedPageRes = normalizePageResource(pageRes)
    expect(normalizedPageRes).not.toBeNull()
    expect(normalizedPageRes?.readTool).toBe('get_edge_status')

    const ctx = buildEdgeDetailAgentContext(edge, services, { servicesLoaded: true, servicesUnavailable: false })
    const normalized = normalizeProviderAgentContext(ctx)
    expect(normalized).not.toBeNull()
    expect(normalized?.title).toBe('Edges › homelab')
    expect(normalized?.summary).toContain('Linux server, connected, agent 0.14.0 (upgrade available). 30 of 32 services Ready.')
    expect(normalized?.resources?.[0]?.name).toBe('homelab')
    expect(normalized?.resources?.length).toBe(3) // edge + 2 non-Ready services

    const serialized = JSON.stringify(normalized)
    expect(serialized).not.toContain('secret-join-token')
    expect(serialized).not.toContain('10.0.0.5')
    expect(serialized).not.toContain('192.168.1.50')
    expect(serialized).not.toContain('homelab.lan')
    expect(serialized).not.toContain('secret-instructions')
    expect(serialized).not.toContain('token=xyz')
  })

  it('marks servicesUnavailable when services read fails and validates list contexts', () => {
    const edge: EdgeDetail = {
      name: 'k8s-edge',
      type: 'kubernetes',
      connected: false,
      apiVersion: 'edges.railgrid.ai/v1alpha1',
      kind: 'KubernetesCluster',
      spec: {},
      rawObject: {},
      conditions: [],
    }
    const ctx = buildEdgeDetailAgentContext(edge, [], { servicesLoaded: false, servicesUnavailable: true })
    const normalized = normalizeProviderAgentContext(ctx)
    expect(normalized?.data?.servicesUnavailable).toBe(true)

    expect(normalizeProviderAgentContext(buildEdgesListAgentContext(3))?.title).toBe('Edges')
    expect(normalizeProviderAgentContext(buildServicesListAgentContext(5))?.title).toBe('Edges › Services')
    expect(normalizeProviderAgentContext(buildWorkloadsListAgentContext(2))?.title).toBe('Edges › Workloads')
  })
})
