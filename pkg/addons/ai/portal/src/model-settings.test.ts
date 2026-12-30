import { describe, expect, it } from 'vitest'
import { collectEdgeHarnessCatalog, collectEdgeHarnessModels, summarizeEdgeHarnesses } from './api'
import { draftOf, emptyDraft, settingsOf } from './model-settings'
import { modelName, reasoningEffortOptions, uniqueName } from './reasoning'
import type { Model } from './types'

describe('settingsOf', () => {
  it('turns a draft into the API settings, empty fields unset', () => {
    const { settings, errors } = settingsOf({ ...emptyDraft('GPT 5'), reasoningEffort: 'high', contextWindow: '400,000', inputPerMillion: '$1.25' })
    expect(errors).toEqual({})
    expect(settings).toEqual({ displayName: 'GPT 5', reasoningEffort: 'high', wire: '', contextWindow: 400000, maxOutputTokens: undefined, price: { inputPerMillion: '1.25', outputPerMillion: undefined } })
  })

  it('refuses what the API refuses', () => {
    const { settings, errors } = settingsOf({ ...emptyDraft(), contextWindow: '0', maxOutputTokens: 'lots', outputPerMillion: '1.2.3' })
    expect(settings).toBeUndefined()
    expect(Object.keys(errors).sort()).toEqual(['contextWindow', 'maxOutputTokens', 'outputPerMillion'])
  })

  it('round-trips a saved model', () => {
    const model = { name: 'm', provider: 'p', model: 'x', conditions: [], markedDefault: false, isDefault: false, displayName: 'X', reasoningEffort: 'low', wire: 'chat', contextWindow: 1000, price: { outputPerMillion: '10' } } as Model
    const { settings } = settingsOf(draftOf(model))
    expect(settings).toMatchObject({ displayName: 'X', reasoningEffort: 'low', wire: 'chat', contextWindow: 1000, price: { outputPerMillion: '10' } })
  })
})

describe('model names', () => {
  it('derives a DNS name from a model id and keeps it unique', () => {
    expect(modelName('anthropic/Claude-Sonnet 5.5')).toBe('anthropic-claude-sonnet-5.5')
    expect(modelName('///')).toBe('model')
    expect(uniqueName('gpt-5', ['gpt-5', 'gpt-5-2'])).toBe('gpt-5-3')
    expect(uniqueName('gpt-5', [])).toBe('gpt-5')
  })
})

describe('reasoningEffortOptions and collectEdgeHarnessModels', () => {
  it('scopes options to supported levels while preserving custom saved values', () => {
    expect(reasoningEffortOptions(undefined, ['low', 'high', 'xhigh', 'max', 'ultra']).map(o => o.value)).toEqual([
      '', 'low', 'high', 'xhigh', 'max', 'ultra',
    ])
    expect(reasoningEffortOptions('custom_level', ['low', 'high']).map(o => o.label)).toEqual([
      'Automatic (provider default)', 'Low', 'High', 'custom_level (saved value)',
    ])
  })

  it('merges edge harness model metadata across ready edges without dropping fields', () => {
    const merged = collectEdgeHarnessModels([
      {
        status: {
          harnesses: [{
            name: 'antigravity',
            ready: true,
            models: [{ id: 'gemini-4-hydrogen', reasoningEfforts: ['low', 'medium'] }],
          }],
        },
      },
      {
        status: {
          harnesses: [{
            name: 'antigravity',
            ready: true,
            models: [{ id: 'gemini-4-hydrogen', displayName: 'Gemini 4 Hydrogen', reasoningEfforts: ['xhigh', 'high'], defaultReasoningEffort: 'high' }],
          }],
        },
      },
    ])
    expect(merged.antigravity).toEqual([
      {
        id: 'gemini-4-hydrogen',
        displayName: 'Gemini 4 Hydrogen',
        reasoningEfforts: ['low', 'medium', 'high', 'xhigh'],
        defaultReasoningEffort: 'high',
      },
    ])
  })

  it('tracks settling providers only for enabled initializing or login-required edge harnesses', () => {
    expect(collectEdgeHarnessCatalog([])).toEqual({ models: {}, settlingProviders: [] })

    const catalog = collectEdgeHarnessCatalog([
      {
        status: {
          harnesses: [
            { name: 'antigravity', enabled: true, ready: false },
            { name: 'codex', enabled: true, ready: true, hostAuth: 'login_required' },
            { name: 'claude', enabled: true, ready: true, models: [] },
          ],
        },
      },
      {
        status: {
          harnesses: [
            { name: 'claude', enabled: false, ready: false },
          ],
        },
      },
    ])
    expect(catalog).toEqual({
      models: {
        'claude-code': [],
      },
      settlingProviders: ['antigravity', 'codex'],
    })
  })

  it('summarizes ready and login-required edges per CLI provider without double counting', () => {
    expect(summarizeEdgeHarnesses([])).toEqual({ totalEdges: 0, byProvider: {} })

    const summary = summarizeEdgeHarnesses([
      {
        metadata: { name: 'mac-studio' },
        status: {
          harnesses: [
            { name: 'claude', enabled: true, ready: true },
            { name: 'antigravity', enabled: true, ready: true, hostAuth: 'login_required' },
            { name: 'codex', enabled: true, ready: false },
          ],
        },
      },
      {
        metadata: { name: 'linux-dev' },
        status: {
          harnesses: [
            { name: 'claude', enabled: true, ready: true },
            { name: 'claude', enabled: true, ready: true },
            { name: 'antigravity', enabled: false, ready: false },
          ],
        },
      },
    ])

    expect(summary).toEqual({
      totalEdges: 2,
      byProvider: {
        'claude-code': { readyEdges: ['mac-studio', 'linux-dev'], loginRequiredEdges: [], notReadyEdges: [] },
        antigravity: { readyEdges: [], loginRequiredEdges: ['mac-studio'], notReadyEdges: [] },
        codex: { readyEdges: [], loginRequiredEdges: [], notReadyEdges: ['mac-studio'] },
      },
    })
  })
})
