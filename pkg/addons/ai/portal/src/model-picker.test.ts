import { describe, expect, it } from 'vitest'
import { providerPreset } from './conn-defs'
import { brandForPreset, defaultEndpointForPreset, filterModelCatalog, planModelCreations, recommendedModelsFor } from './model-picker'

describe('brandForPreset', () => {
  it('maps built-in API and harness presets to canonical brands and returns null for custom', () => {
    expect(brandForPreset('openai')).toBe('openai')
    expect(brandForPreset('codex')).toBe('openai')
    expect(brandForPreset('anthropic')).toBe('anthropic')
    expect(brandForPreset('claude-code')).toBe('anthropic')
    expect(brandForPreset('google')).toBe('google')
    expect(brandForPreset('openrouter')).toBe('openrouter')
    expect(brandForPreset('custom')).toBeNull()
  })
})

describe('defaultEndpointForPreset', () => {
  it('resolves built-in provider defaults and preset overrides', () => {
    expect(defaultEndpointForPreset(providerPreset('openai'))).toBe('https://api.openai.com/v1')
    expect(defaultEndpointForPreset(providerPreset('anthropic'))).toBe('https://api.anthropic.com/v1')
    expect(defaultEndpointForPreset(providerPreset('google'))).toBe('https://generativelanguage.googleapis.com')
    expect(defaultEndpointForPreset(providerPreset('openrouter'))).toBe('https://openrouter.ai/api/v1')
    expect(defaultEndpointForPreset(providerPreset('custom'))).toBe('')
  })
})

describe('recommendedModelsFor', () => {
  it('prefers newer live catalog models when present and falls back cleanly', () => {
    const newerGoogle = ['gemini-2.5-flash', 'gemini-2.5-pro', 'gemini-3.5-flash', 'gemini-4-hydrogen']
    expect(recommendedModelsFor('google', newerGoogle)).toEqual(['gemini-4-hydrogen', 'gemini-3.5-flash', 'gemini-2.5-pro'])

    const newerOpenAI = ['gpt-5.4', 'gpt-6-luna', 'gpt-5', 'gpt-6-astra']
    expect(recommendedModelsFor('openai', newerOpenAI)).toEqual(['gpt-6-luna', 'gpt-6-astra', 'gpt-5.4'])

    const olderOpenAI = ['gpt-4o', 'gpt-5-mini', 'gpt-3.5-turbo', 'gpt-5', 'o4-mini', 'gpt-4.1']
    expect(recommendedModelsFor('openai', olderOpenAI)).toEqual(['gpt-5', 'gpt-5-mini', 'o4-mini'])
  })

  it('never invents models absent from unknown gateway catalogs', () => {
    expect(recommendedModelsFor('openai-compatible', ['llama-3.3-70b', 'qwen3-coder'])).toEqual([])
    expect(recommendedModelsFor('openai', [])).toEqual([])
  })
})

describe('filterModelCatalog', () => {
  const catalog = ['gpt-5', 'gpt-5-mini', 'gpt-4.1', 'o4-mini']
  const recommended = ['gpt-5', 'gpt-5-mini', 'o4-mini']

  it('splits recommended and remaining models without duplicating', () => {
    expect(filterModelCatalog(catalog, '', recommended)).toEqual({
      recommended: ['gpt-5', 'gpt-5-mini', 'o4-mini'],
      others: ['gpt-4.1'],
      customID: null,
    })
  })

  it('filters case-insensitively and omits customID on exact match', () => {
    expect(filterModelCatalog(catalog, ' GPT-5 ', recommended)).toEqual({
      recommended: ['gpt-5', 'gpt-5-mini'],
      others: [],
      customID: null,
    })
  })

  it('surfaces customID for manual unlisted model entry', () => {
    expect(filterModelCatalog(catalog, 'ft:gpt-5:acme', recommended)).toEqual({
      recommended: [],
      others: [],
      customID: 'ft:gpt-5:acme',
    })
  })

  it('deduplicates repeated catalog entries and empty strings while preserving order', () => {
    const dupCatalog = ['gpt-5', ' ', 'llama-3.3', 'gpt-5', 'llama-3.3', 'gpt-5-mini']
    expect(recommendedModelsFor('openai', dupCatalog)).toEqual(['gpt-5', 'gpt-5-mini'])
    expect(filterModelCatalog(dupCatalog, '', ['gpt-5', 'gpt-5'])).toEqual({
      recommended: ['gpt-5'],
      others: ['llama-3.3', 'gpt-5-mini'],
      customID: null,
    })
  })
})

describe('planModelCreations', () => {
  it('assigns collision-free sequential resource names and selected default', () => {
    const planned = planModelCreations(
      [' gpt-5 ', 'openai/gpt-5', 'gpt-5', 'claude-sonnet-4-5'],
      ['gpt-5'],
      { makeDefault: true, defaultID: 'claude-sonnet-4-5' },
    )
    expect(planned).toEqual([
      { id: 'gpt-5', name: 'gpt-5-2', isDefault: false },
      { id: 'openai/gpt-5', name: 'openai-gpt-5', isDefault: false },
      { id: 'claude-sonnet-4-5', name: 'claude-sonnet-4-5', isDefault: true },
    ])
  })

  it('honours customSingleName for a single selection and defaults first when defaultID is absent', () => {
    const planned = planModelCreations(['gpt-5'], ['gpt-5'], {
      makeDefault: true,
      defaultID: 'missing',
      customSingleName: 'team-flagship',
    })
    expect(planned).toEqual([{ id: 'gpt-5', name: 'team-flagship', isDefault: true }])
  })
})
