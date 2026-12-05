import { describe, expect, it } from 'vitest'
import { draftOf, emptyDraft, settingsOf } from './model-settings'
import { modelName, uniqueName } from './reasoning'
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
