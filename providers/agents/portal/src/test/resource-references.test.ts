import { effectScope } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import { agentThreadReturnPath, withAgentThreadOrigin, resolveResourceDestination, type NavigableProviderEntry } from '../portalkit/navigation'
import {
  annotateResourceReferences,
  createNavigableResourceDiscovery,
  stripForgedResourceReferenceAttributes,
  type NavigableResourceEntry,
} from '../agentkit/resourceReferences'
import { useNavigableResources } from '../agentkit/useNavigableResources'
import { sanitizedMarkdownWithCitationsAndResources } from '../vue/chat'

const sampleProviders: NavigableProviderEntry[] = [
  {
    name: 'infrastructure',
    displayName: 'Infrastructure',
    ready: true,
    serving: {
      ui: {
        resourceRoutes: [
          { apiVersion: 'infrastructure.railgrid.ai/v1alpha1', kind: 'Instance', resource: 'instances' },
        ],
      },
    },
  },
  {
    name: 'edges',
    displayName: 'Edges',
    ready: true,
    serving: {
      ui: {
        resourceRoutes: [
          {
            apiVersion: 'edges.railgrid.ai/v1alpha1',
            kind: 'KubernetesCluster',
            resource: 'kubernetesclusters',
            pathTemplate: 'edges/kubernetes/{name}',
          },
        ],
      },
    },
  },
  {
    name: 'code',
    displayName: 'Code',
    ready: true,
    serving: {
      ui: {
        resourceRoutes: [
          { apiVersion: 'code.railgrid.ai/v1alpha1', kind: 'Repository', resource: 'repositories' },
        ],
      },
    },
  },
  {
    name: 'app-studio',
    displayName: 'App Studio',
    ready: true,
    serving: {
      ui: {
        resourceRoutes: [
          { apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'Project', resource: 'projects', pathTemplate: '{name}' },
        ],
      },
    },
  },
]

const scope = { orgUUID: '11111111-1111-1111-1111-111111111111', workspaceUUID: '22222222-2222-2222-2222-222222222222' }

function makeEntry(provider: string, kind: string, resource: string, apiVersion: string, name: string): NavigableResourceEntry {
  const dest = resolveResourceDestination({ provider, apiVersion, kind, resource, name }, sampleProviders, scope)!
  return {
    provider,
    providerDisplayName: sampleProviders.find(p => p.name === provider)?.displayName ?? provider,
    apiVersion,
    kind,
    resource,
    name,
    target: dest.target,
    path: dest.path,
    href: dest.href,
    label: dest.label,
  }
}

describe('resolveResourceDestination', () => {
  it('resolves default <resource>/{name}, custom templates, and core MCPServer routes', () => {
    expect(resolveResourceDestination({
      provider: 'infrastructure',
      apiVersion: 'infrastructure.railgrid.ai/v1alpha1',
      kind: 'Instance',
      resource: 'instances',
      name: 'prod-postgres-01',
    }, sampleProviders, scope)).toEqual({
      target: 'provider',
      provider: 'infrastructure',
      path: 'instances/prod-postgres-01',
      href: '/ui/11111111-1111-1111-1111-111111111111/22222222-2222-2222-2222-222222222222/providers/infrastructure/instances/prod-postgres-01',
      label: 'Instance',
    })

    expect(resolveResourceDestination({
      provider: 'edges',
      apiVersion: 'edges.railgrid.ai/v1alpha1',
      kind: 'KubernetesCluster',
      resource: 'kubernetesclusters',
      name: 'prod-east',
    }, sampleProviders, scope)?.path).toBe('edges/kubernetes/prod-east')

    expect(resolveResourceDestination({
      apiVersion: 'railgrid.ai/v1alpha1',
      kind: 'MCPServer',
      resource: 'mcpservers',
      name: 'default',
    }, sampleProviders, scope)).toEqual({
      target: 'portal',
      path: 'mcp/default',
      href: '/ui/11111111-1111-1111-1111-111111111111/22222222-2222-2222-2222-222222222222/mcp/default',
      label: 'MCP Server',
    })
  })
})

describe('annotateResourceReferences', () => {
  const resources: NavigableResourceEntry[] = [
    makeEntry('infrastructure', 'Instance', 'instances', 'infrastructure.railgrid.ai/v1alpha1', 'prod-postgres-01'),
    makeEntry('edges', 'KubernetesCluster', 'kubernetesclusters', 'edges.railgrid.ai/v1alpha1', 'prod-east'),
    makeEntry('code', 'Repository', 'repositories', 'code.railgrid.ai/v1alpha1', 'billing-api'),
    makeEntry('code', 'Repository', 'repositories', 'code.railgrid.ai/v1alpha1', 'billing'),
    makeEntry('app-studio', 'Project', 'projects', 'ai.railgrid.ai/v1alpha1', 'billing'),
  ]

  it('links qualified Kind/name and backticked verified names while ignoring unverified or stopword tokens', () => {
    const { html, references } = sanitizedMarkdownWithCitationsAndResources(
      'Check Instance/prod-postgres-01, `prod-east`, `billing-api`, `staging-temp`, and `maxConnections: 5`.',
      [],
      {
        resources,
        turnResources: [{ provider: 'edges', kind: 'KubernetesCluster', name: 'prod-east' }],
      },
    )

    const container = document.createElement('div')
    container.innerHTML = html
    const links = [...container.querySelectorAll<HTMLAnchorElement>('a.k-ai-resource-link')]
    expect(links.map(a => `${a.dataset.railgridResourceKind}/${a.dataset.railgridResourceName}`)).toEqual([
      'Instance/prod-postgres-01',
      'KubernetesCluster/prod-east',
      'Repository/billing-api',
    ])
    expect(container.textContent).toContain('staging-temp')
    expect(container.textContent).toContain('maxConnections: 5')
    expect(references).toHaveLength(3)
  })

  it('strips forged data-railgrid-resource-* attributes during sanitization', () => {
    const { html } = sanitizedMarkdownWithCitationsAndResources(
      '<a href="https://evil.test" class="k-ai-resource-link" data-railgrid-resource-provider="infrastructure" data-railgrid-resource-path="instances/forged">forged</a>',
      [],
      { resources },
    )
    const container = document.createElement('div')
    container.innerHTML = html
    const forged = container.querySelector('a')!
    expect(forged.getAttribute('data-railgrid-resource-provider')).toBeNull()
    expect(forged.classList.contains('k-ai-resource-link')).toBe(false)
  })

  it('avoids guessing ambiguous unqualified names unless disambiguated by turn provenance', () => {
    const ambiguous = annotateResourceReferences('<p>Look at <code>billing</code>.</p>', { resources })
    expect(ambiguous.references).toHaveLength(0)

    const disambiguated = annotateResourceReferences('<p>Look at <code>billing</code>.</p>', {
      resources,
      turnResources: [{ provider: 'app-studio', kind: 'Project', name: 'billing' }],
    })
    expect(disambiguated.references).toHaveLength(1)
    expect(disambiguated.references[0].provider).toBe('app-studio')
  })

  it('stripForgedResourceReferenceAttributes removes all resource attributes', () => {
    const el = document.createElement('span')
    el.setAttribute('data-railgrid-resource-provider', 'x')
    el.setAttribute('data-railgrid-resource-path', 'y')
    el.className = 'k-ai-resource-link other'
    stripForgedResourceReferenceAttributes(el)
    expect(el.hasAttribute('data-railgrid-resource-provider')).toBe(false)
    expect(el.hasAttribute('data-railgrid-resource-path')).toBe(false)
    expect(el.className).toBe('other')
  })
})

describe('qualified references', () => {
  const agents = { ...makeEntry('code', 'Repository', 'repositories', 'code.railgrid.ai/v1alpha1', 'shared-name'), provider: 'agents', kind: 'Connection', resource: 'connections', apiVersion: 'agents.railgrid.ai/v1alpha1' }
  const code = { ...agents, provider: 'code', apiVersion: 'code.railgrid.ai/v1alpha1' }
  const html = '<p>Connection/shared-name and <code>Connection/shared-name</code></p>'

  it('leaves ambiguous qualified names plain unless coordinates identify one candidate', () => {
    const resources = [agents, code]
    expect(annotateResourceReferences(html, { resources })).toEqual({ html, references: [] })
    const annotated = annotateResourceReferences(html, {
      resources,
      turnResources: [{ kind: code.kind, name: code.name, apiVersion: code.apiVersion, resource: code.resource }],
    })
    expect(annotated.references).toEqual([code])
    expect(annotated.html.match(/data-railgrid-resource-provider="code"/g)).toHaveLength(2)
  })
})

describe('resource discovery', () => {
  function listed(name: string): Response {
    return Response.json({ items: [{ metadata: { name } }] })
  }

  it('retains verified resources and automatically retries only the failed list', async () => {
    vi.useFakeTimers()
    const component = effectScope()
    try {
      let instanceReads = 0
      let mcpReads = 0
      const fetch = vi.fn(async (input: RequestInfo | URL) => {
        if (String(input).endsWith('/instances')) {
          instanceReads++
          return instanceReads === 1 ? new Response('', { status: 503 }) : listed('recovered-cache')
        }
        mcpReads++
        return listed('default')
      })
      const discovery = component.run(() => useNavigableResources(
        () => ({ tenant: 'cluster', fetch }),
        () => sampleProviders.slice(0, 1),
      ))!
      await discovery.refresh()
      expect(discovery.resources.value.map(entry => entry.name)).toEqual(['default'])
      await vi.advanceTimersByTimeAsync(1_000)
      expect(discovery.resources.value.map(entry => entry.name)).toEqual(['default', 'recovered-cache'])
      expect([mcpReads, instanceReads]).toEqual([1, 2])
    } finally {
      component.stop()
      vi.useRealTimers()
    }
  })

  it.each([false, true])('ignores a reset request, including when it completes last (%s)', async oldCompletesLast => {
    const discovery = createNavigableResourceDiscovery()
    const catalog: NavigableProviderEntry[] = []
    let finishOld!: (value: Response) => void
    let finishNew!: (value: Response) => void
    const fetchOld = vi.fn(() => new Promise<Response>(resolve => { finishOld = resolve }))
    const fetchNew = vi.fn(() => new Promise<Response>(resolve => { finishNew = resolve }))
    const old = discovery.read({ tenant: 'cluster', fetch: fetchOld }, catalog)
    discovery.reset()
    const next = discovery.read({ tenant: 'cluster', fetch: fetchNew }, catalog)
    if (!oldCompletesLast) {
      finishOld(listed('retired'))
      expect(await old).toBeUndefined()
      expect(discovery.read({ tenant: 'cluster', fetch: fetchNew }, catalog)).toBe(next)
    }
    finishNew(listed('current'))
    expect((await next)?.entries.map(entry => entry.name)).toEqual(['current'])
    if (oldCompletesLast) {
      finishOld(listed('retired'))
      expect(await old).toBeUndefined()
    }
    const cached = await discovery.read({ tenant: 'cluster', fetch: fetchNew }, catalog)
    expect(cached?.entries.map(entry => entry.name)).toEqual(['current'])
    expect(fetchNew).toHaveBeenCalledOnce()
  })
})

describe('resource return breadcrumb URLs', () => {
  it('adds a scoped origin alongside existing query parameters and builds the exact chat route', () => {
    const href = withAgentThreadOrigin('/ui/workspace/mcp/default?view=tools', 'scout', 'thread-one')
    const destination = new URL(href, 'https://railgrid.test')
    expect(destination.searchParams.get('view')).toBe('tools')
    expect(agentThreadReturnPath(destination.searchParams.get('fromAgentThread')))
      .toBe('/providers/agents/#/agents/scout/chat?thread=thread-one')
    expect(agentThreadReturnPath('scout/../settings')).toBeNull()
    expect(agentThreadReturnPath(['scout/thread-one'])).toBeNull()
  })
})
