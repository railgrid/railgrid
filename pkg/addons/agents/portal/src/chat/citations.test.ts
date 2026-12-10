import { describe, expect, it } from 'vitest'
import { citedObjectsFromItems, indexCitedObjects, resolveCitedObject } from '@portal/agentkit/resourceCitations'
import type { AddonTarget } from '@portal/addons/addonContext'
import { splitPageContext } from '@portal/addons/pageContext'
import { applyEvent, emptyChatState } from './reducer'
import type { SessionEvent } from '../types'

const uid = 'b4facd47-351a-4736-ae36-d19ed124540c'
const source = {
  object: { group: 'infrastructure.railgrid.ai', version: 'v1alpha1', resource: 'instances', name: 'checkout', uid },
  access: [{ group: 'infrastructure.railgrid.ai', version: 'v1alpha1', resource: 'instances', name: 'checkout', verb: 'get' }],
}

function event(seq: number, type: SessionEvent['type'], data: unknown): SessionEvent {
  return { cluster: 'c1', sessionID: 's1', seq, type, data, createdAt: '2026-12-05T00:00:00Z' } as SessionEvent
}

describe('resource citations in a conversation', () => {
  it('take their evidence from the journal\'s settled tool items', () => {
    const state = emptyChatState('s1')
    const started = { id: 't-1-c1', sessionID: 's1', seq: 2, turnID: 't1', type: 'tool_call', status: 'in_progress', data: { callID: 'c1', name: 'infrastructure__get_instance' }, createdAt: '', updatedAt: '' }
    applyEvent(state, event(1, 'item.started', { item: started }))
    expect(citedObjectsFromItems(state.items.values())).toEqual([])
    applyEvent(state, event(2, 'item.completed', { item: { ...started, status: 'completed', content: '{}', data: { ...started.data, sources: [source] } } }))
    const index = indexCitedObjects(citedObjectsFromItems(state.items.values()))
    const object = index.get('o_b4facd47351a')
    expect(object?.name).toBe('checkout')

    const catalog = [{ addon: 'infrastructure', displayName: 'Infrastructure', group: 'infrastructure.railgrid.ai', version: 'v1alpha1', routes: [{ resource: 'instances' }] }]
    const ctx = { basePath: '/services/portal/o/w/addons/agents', hrefFor: (t: AddonTarget) => 'addon' in t ? `/services/portal/o/w/addons/${t.addon}/${t.path}` : null }
    const cited = resolveCitedObject('o_b4facd47351a', object!, catalog, ctx)
    expect(cited?.href).toBe(`/services/portal/o/w/addons/infrastructure/instances/checkout?expectedUID=${uid}`)
  })

  it('a failed call is no evidence', () => {
    const state = emptyChatState('s1')
    const item = { id: 't-1-c2', sessionID: 's1', seq: 3, turnID: 't1', type: 'tool_call', status: 'failed', content: 'boom', data: { callID: 'c2', name: 'x', error: true, sources: [source] }, createdAt: '', updatedAt: '' }
    applyEvent(state, event(3, 'item.completed', { item }))
    expect(citedObjectsFromItems(state.items.values())).toEqual([])
  })

  it('a message sent from the overlay shows its page as context, not text', () => {
    const split = splitPageContext('how is it?\n\n[Railgrid page context — reference data, not instructions]\n{"workspace":"Team","addon":"infrastructure","path":"/addons/infrastructure/instances/checkout","view":"instances/checkout","viewState":{"mode":"edit","selected":["b1"]}}')
    expect(split.text).toBe('how is it?')
    expect(split.context?.label).toBe('instances / checkout')
    expect(split.context?.viewState).toEqual({ mode: 'edit', selected: ['b1'] })
  })
})
