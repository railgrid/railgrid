import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import { agentThreadReturnPath, withAgentThreadOrigin, type NavigableProviderEntry } from '../portalkit/navigation'
import {
  indexCitedObjects,
  objectCitationRef,
  resolveCitedObject,
  type CitedObject,
} from '../agentkit/resourceCitations'
import { isStoredMessageID, renderAssistantMarkdown, transcriptCitationEvidence } from '../vue/chat'
import { hashFor, parseHash } from '../router'
import type { ChatMessage } from '../types'

const providers: NavigableProviderEntry[] = [
  {
    name: 'infrastructure',
    displayName: 'Infrastructure',
    ready: true,
    serving: { ui: { resourceRoutes: [{ apiVersion: 'infrastructure.railgrid.ai/v1alpha1', kind: 'Instance', resource: 'instances' }] } },
  },
  {
    name: 'edges',
    displayName: 'Edges',
    ready: true,
    serving: {
      ui: {
        resourceRoutes: [{
          apiVersion: 'edges.railgrid.ai/v1alpha1', kind: 'KubernetesCluster', resource: 'kubernetesclusters', pathTemplate: 'edges/kubernetes/{name}',
        }],
      },
    },
  },
]
const org = '11111111-1111-4111-8111-111111111111'
const workspace = '22222222-2222-4222-8222-222222222222'
const scope = { orgUUID: org, workspaceUUID: workspace }

const checkout: CitedObject = {
  group: 'infrastructure.railgrid.ai', version: 'v1alpha1', resource: 'instances', name: 'checkout', uid: '1a2b3c4d-5e6f-4000-8000-000000000001',
}
const CHECKOUT_REF = 'o_1a2b3c4d5e6f'

function render(markdown: string, objects: CitedObject[] = [checkout], decorate?: (path: string) => string) {
  return renderAssistantMarkdown(markdown, [], { index: indexCitedObjects(objects), providers, scope, decorate })
}

// The same vectors resulttypes.ObjectCitationRef is tested against.
const sharedRefs = JSON.parse(readFileSync(
  resolve(__dirname, '../../../../../test/fixtures/resource-citation-refs.json'), 'utf8',
)) as { cases: { uid: string; ref: string }[] }

describe('objectCitationRef', () => {
  it('matches the backend derivation on the shared vectors', () => {
    expect(sharedRefs.cases.length).toBeGreaterThan(0)
    for (const { uid, ref } of sharedRefs.cases) expect(objectCitationRef(uid), uid).toBe(ref)
  })
})

describe('renderResourceCitations', () => {
  it('links a cited name to the object the conversation read', () => {
    const { html, references } = render(`[checkout](#resource=${CHECKOUT_REF}) is crash-looping.`)
    const doc = new DOMParser().parseFromString(html, 'text/html')
    const link = doc.querySelector<HTMLAnchorElement>('a.k-ai-resource-link')!
    expect(link.textContent).toBe('checkout')
    // The destination checks this UID, however the link is opened.
    expect(link.getAttribute('href')).toBe(`/ui/${org}/${workspace}/providers/infrastructure/instances/checkout?expectedUID=${checkout.uid}`)
    expect(link.dataset.railgridCitation).toBe(CHECKOUT_REF)
    expect(link.hasAttribute('target')).toBe(false)
    expect(references).toHaveLength(1)
    expect(references[0]).toMatchObject({ provider: 'infrastructure', kind: 'Instance', label: 'Instance', path: `instances/checkout?expectedUID=${checkout.uid}` })
  })

  it('renders an uncited name as plain text', () => {
    // The reference is well formed, but nothing in the transcript read it.
    const { html, references } = render('[payments-secret](#resource=o_ffffffffffff) leaked.')
    expect(html).toContain('payments-secret leaked.')
    expect(html).not.toContain('<a')
    expect(references).toEqual([])
  })

  it('does not link names that only appear in prose', () => {
    const { html } = render('checkout is crash-looping; Instance/checkout and `checkout` too.')
    expect(html).not.toContain('k-ai-resource-link')
  })

  it('keeps the link honest when the model words it as a different object', () => {
    const { html } = render(`[prod-db](#resource=${CHECKOUT_REF}) is fine.`)
    const link = new DOMParser().parseFromString(html, 'text/html').querySelector('a')!
    expect(link.textContent).toBe('checkout')
  })

  it('leaves objects without a route, namespaced objects and ambiguous references as text', () => {
    const secret: CitedObject = { version: 'v1', resource: 'secrets', name: 'db', uid: 'abcdefabcdef-0001' }
    const namespaced: CitedObject = { ...checkout, namespace: 'team', uid: '999999999999-0001' }
    const clash: CitedObject = { ...checkout, name: 'other', uid: '1a2b3c4d-5e6f-4000-8000-000000000002' }
    const { html } = render(
      '[db](#resource=o_abcdefabcdef) [team](#resource=o_999999999999) [x](#resource=' + CHECKOUT_REF + ')',
      [secret, namespaced, checkout, clash],
    )
    expect(html).not.toContain('<a')
    expect(html).toContain('db team x')
  })

  it('discards citation markup the model writes itself', () => {
    const { html } = renderAssistantMarkdown(
      '<a href="https://evil.test" class="k-ai-resource-link" data-railgrid-citation="o_1a2b3c4d5e6f">checkout</a>',
      [],
      { index: indexCitedObjects([checkout]), providers, scope },
    )
    const link = new DOMParser().parseFromString(html, 'text/html').querySelector('a')!
    expect(link.classList.contains('k-ai-resource-link')).toBe(false)
    expect(link.hasAttribute('data-railgrid-citation')).toBe(false)
  })

  it('carries the return-to-message origin on the link', () => {
    const { references } = render(`[checkout](#resource=${CHECKOUT_REF})`, [checkout],
      path => withAgentThreadOrigin(path, 'scout', 'thread-1', 'msg-7'))
    const href = new URL(references[0].href, 'https://railgrid.test')
    expect(agentThreadReturnPath(href.searchParams.get('fromAgentThread')))
      .toBe('/providers/agents/#/agents/scout/chat?thread=thread-1&message=msg-7')
    expect(href.searchParams.get('expectedUID')).toBe(checkout.uid)
    expect(references[0].path).toBe(`instances/checkout?expectedUID=${checkout.uid}&fromAgentThread=scout%2Fthread-1%2Fmsg-7`)
  })
})

describe('isStoredMessageID', () => {
  it('accepts transcript ids and rejects live, client-local ones', () => {
    expect(isStoredMessageID('mbb58ee57-74d4-49ee-8811-1aeab6bd109d')).toBe(true)
    expect(isStoredMessageID('a2')).toBe(false)
    expect(isStoredMessageID('u1')).toBe(false)
    expect(isStoredMessageID('active-run-r1')).toBe(false)
    expect(agentThreadReturnPath(new URL(withAgentThreadOrigin('/x', 'scout', 'thread-1'), 'https://r.test').searchParams.get('fromAgentThread')))
      .toBe('/providers/agents/#/agents/scout/chat?thread=thread-1')
  })
})

describe('transcriptCitationEvidence', () => {
  it('collects attachments and tool sources with their UIDs', () => {
    const messages = [
      {
        id: 'u1', role: 'user', content: 'look', tools: [],
        contextResources: [{
          provider: 'edges',
          resourceRef: { apiVersion: 'edges.railgrid.ai/v1alpha1', kind: 'KubernetesCluster', resource: 'kubernetesclusters', name: 'prod' },
          uid: 'cccccccccccc-1',
        }],
      },
      {
        id: 'a1', role: 'assistant', content: '', tools: [{
          id: 't1', name: 'get_instance', pending: false,
          sources: [{ object: { ...checkout }, access: [{ version: 'v1alpha1', resource: 'instances', verb: 'get' }] }],
        }],
      },
    ] as unknown as ChatMessage[]
    const index = indexCitedObjects(transcriptCitationEvidence(messages))
    expect(index.get(CHECKOUT_REF)?.name).toBe('checkout')
    const prod = index.get('o_cccccccccccc')!
    expect(prod).toMatchObject({ provider: 'edges', kind: 'KubernetesCluster', group: 'edges.railgrid.ai', version: 'v1alpha1' })
    expect(resolveCitedObject('o_cccccccccccc', prod, providers, scope)?.path).toBe('edges/kubernetes/prod?expectedUID=cccccccccccc-1')
  })
})

describe('chat route', () => {
  it('round-trips the message a citation returns to', () => {
    const route = parseHash('#/agents/scout/chat?thread=thread-1&message=msg-7')
    expect(route).toEqual({ kind: 'agent', name: 'scout', tab: 'chat', threadID: 'thread-1', messageID: 'msg-7' })
    expect(hashFor(route)).toBe('#/agents/scout/chat?thread=thread-1&message=msg-7')
    expect(parseHash('#/agents/scout/chat?message=msg-7')).toEqual({ kind: 'agent', name: 'scout', tab: 'chat' })
  })
})
