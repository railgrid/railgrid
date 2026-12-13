import { describe, expect, it } from 'vitest'
import { detectModelProvider, providerBrandLabel } from './providerBrand'
import type { Agent, Model, ModelProvider } from './types'

function agent(modelRef: string, harness = false): Agent {
  return {
    metadata: { name: 'a1' },
    spec: {
      displayName: 'A1',
      runtime: harness
        ? { type: 'Harness', harness: { edgeRef: { kind: 'LinuxServer', name: 'e1' }, modelRef: { name: modelRef } } }
        : { type: 'Model', model: { modelRef: { name: modelRef } } },
    },
  } as Agent
}

function model(name: string, providerRef: string, modelId: string): Model {
  return {
    metadata: { name },
    spec: { providerRef: { name: providerRef }, model: modelId },
  } as Model
}

function provider(name: string, type: string, baseURL = ''): ModelProvider {
  return {
    metadata: { name },
    spec: { type, ...(baseURL ? { baseURL } : {}) },
  } as ModelProvider
}

describe('providerBrand', () => {
  it('detects explicit provider types for chat and harness runtimes', () => {
    const models = [
      model('gpt-5', 'p-openai', 'gpt-5'),
      model('claude-max', 'p-claude-code', 'claude'),
      model('codex-pro', 'p-codex', 'codex'),
      model('agy-pro', 'p-antigravity', 'gemini-2.5-pro'),
      model('gemini-pro', 'p-google', 'gemini-2.5-pro'),
    ]
    const providers = [
      provider('p-openai', 'openai'),
      provider('p-claude-code', 'claude-code'),
      provider('p-codex', 'codex'),
      provider('p-antigravity', 'antigravity'),
      provider('p-google', 'google'),
    ]

    expect(detectModelProvider({ agent: agent('gpt-5'), models, modelProviders: providers })).toBe('openai')
    expect(detectModelProvider({ agent: agent('claude-max', true), models, modelProviders: providers })).toBe('anthropic')
    expect(detectModelProvider({ agent: agent('codex-pro', true), models, modelProviders: providers })).toBe('openai')
    expect(detectModelProvider({ agent: agent('agy-pro', true), models, modelProviders: providers })).toBe('google')
    expect(detectModelProvider({ agent: agent('gemini-pro'), models, modelProviders: providers })).toBe('google')
    expect(providerBrandLabel('anthropic')).toBe('Claude')
  })

  it('infers upstream brand for OpenRouter and openai-compatible models plus session overrides', () => {
    const models = [
      model('or-default', 'p-or', 'anthropic/claude-sonnet-4'),
      model('or-llama', 'p-or', 'meta-llama/llama-3.3-70b'),
      model('custom-raw', 'p-or', 'my-private-checkpoint'),
    ]
    const providers = [
      provider('p-or', 'openai-compatible', 'https://openrouter.ai/api/v1'),
    ]

    expect(detectModelProvider({ agent: agent('or-default'), models, modelProviders: providers })).toBe('anthropic')
    expect(detectModelProvider({ agent: agent('or-llama'), models, modelProviders: providers })).toBe('meta')
    expect(detectModelProvider({ agent: agent('custom-raw'), models, modelProviders: providers })).toBe('openrouter')
    expect(
      detectModelProvider({
        sessionModel: 'openai/gpt-5',
        agent: agent('or-default'),
        models,
        modelProviders: providers,
      }),
    ).toBe('openai')
    expect(
      detectModelProvider({
        sessionModel: 'o3-mini',
        models: [],
        modelProviders: [],
      }),
    ).toBe('openai')
  })

  it('returns null when neither provider nor model name gives a recognizable hint', () => {
    expect(detectModelProvider({ sessionModel: 'internal-eval-v1', models: [], modelProviders: [] })).toBeNull()
    expect(detectModelProvider({})).toBeNull()
  })
})
