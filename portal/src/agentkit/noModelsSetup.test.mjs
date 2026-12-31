import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const here = path.dirname(fileURLToPath(import.meta.url))
const modelBrandSource = await readFile(path.join(here, 'modelBrand.ts'), 'utf8')
const modelBrandMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(modelBrandSource, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(modelBrandMod, modelBrandMod.exports)

const source = await readFile(path.join(here, 'noModelsSetup.ts'), 'utf8')
const mod = { exports: {} }
new Function('module', 'exports', 'require', ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText)(mod, mod.exports, id => {
  if (id === './modelBrand') return modelBrandMod.exports
  throw new Error(`Unexpected require in noModelsSetup.ts: ${id}`)
})

const { isModelProviderReady, resolveNoModelsSetup, summarizeChatProviders } = mod.exports

test('isModelProviderReady checks strictly for Ready=True condition', () => {
  assert.equal(isModelProviderReady(null), false)
  assert.equal(isModelProviderReady(undefined), false)
  assert.equal(isModelProviderReady({}), false)
  assert.equal(isModelProviderReady({ status: { conditions: [{ type: 'Ready', status: 'False' }] } }), false)
  assert.equal(isModelProviderReady({ status: { conditions: [{ type: 'Synced', status: 'True' }] } }), false)
  assert.equal(isModelProviderReady({ status: { conditions: [{ type: 'Ready', status: 'True' }] } }), true)
})

test('summarizeChatProviders ignores harness providers, picks ready primary, maps Anthropic, detects OpenRouter, and counts extras', () => {
  assert.deepEqual(summarizeChatProviders([]), {
    hasChatProvider: false,
    hasReadyChatProvider: false,
    providerCount: 0,
    providerState: 'none',
    providerLabel: '',
    providerBrand: null,
  })

  assert.deepEqual(
    summarizeChatProviders([{ metadata: { name: 'claude-code' }, spec: { type: 'claude-code' } }]),
    {
      hasChatProvider: false,
      hasReadyChatProvider: false,
      providerCount: 0,
      providerState: 'none',
      providerLabel: '',
      providerBrand: null,
    },
  )

  assert.deepEqual(
    summarizeChatProviders([
      { metadata: { name: 'my-openai' }, spec: { type: 'openai' }, status: { conditions: [{ type: 'Ready', status: 'True' }] } },
    ]),
    {
      hasChatProvider: true,
      hasReadyChatProvider: true,
      providerCount: 1,
      providerState: 'ready',
      providerLabel: 'OpenAI',
      providerBrand: 'openai',
    },
  )

  assert.deepEqual(
    summarizeChatProviders([
      { metadata: { name: 'my-anthropic' }, spec: { type: 'anthropic' }, status: { conditions: [{ type: 'Ready', status: 'True' }] } },
    ]),
    {
      hasChatProvider: true,
      hasReadyChatProvider: true,
      providerCount: 1,
      providerState: 'ready',
      providerLabel: 'Anthropic',
      providerBrand: 'anthropic',
    },
  )

  assert.deepEqual(
    summarizeChatProviders([
      {
        metadata: { name: 'router' },
        spec: { type: 'openai-compatible', baseURL: 'https://openrouter.ai/api/v1' },
        status: { conditions: [{ type: 'Ready', status: 'False' }] },
      },
    ]),
    {
      hasChatProvider: true,
      hasReadyChatProvider: false,
      providerCount: 1,
      providerState: 'unready',
      providerLabel: 'OpenRouter',
      providerBrand: 'openrouter',
    },
  )

  // Authoritative spec.type and spec.baseURL take precedence over provider name
  assert.deepEqual(
    summarizeChatProviders([
      {
        metadata: { name: 'openai-router' },
        spec: { type: 'openai-compatible', baseURL: 'https://openrouter.ai/api/v1' },
        status: { conditions: [{ type: 'Ready', status: 'True' }] },
      },
    ]),
    {
      hasChatProvider: true,
      hasReadyChatProvider: true,
      providerCount: 1,
      providerState: 'ready',
      providerLabel: 'OpenRouter',
      providerBrand: 'openrouter',
    },
  )

  assert.deepEqual(
    summarizeChatProviders([
      {
        metadata: { name: 'claude-backup' },
        spec: { type: 'openai' },
        status: { conditions: [{ type: 'Ready', status: 'True' }] },
      },
    ]),
    {
      hasChatProvider: true,
      hasReadyChatProvider: true,
      providerCount: 1,
      providerState: 'ready',
      providerLabel: 'OpenAI',
      providerBrand: 'openai',
    },
  )

  // Unrecognized unnamed provider yields empty label instead of "Provider"
  assert.deepEqual(
    summarizeChatProviders([
      {
        metadata: { name: '  ' },
        spec: { type: 'custom', baseURL: 'https://llm.internal.example/v1' },
        status: { conditions: [{ type: 'Ready', status: 'True' }] },
      },
    ]),
    {
      hasChatProvider: true,
      hasReadyChatProvider: true,
      providerCount: 1,
      providerState: 'ready',
      providerLabel: '',
      providerBrand: null,
    },
  )

  assert.deepEqual(
    summarizeChatProviders([
      { metadata: { name: 'unready-openai' }, spec: { type: 'openai' }, status: { conditions: [{ type: 'Ready', status: 'False' }] } },
      { metadata: { name: 'ready-google' }, spec: { type: 'google' }, status: { conditions: [{ type: 'Ready', status: 'True' }] } },
      { metadata: { name: 'claude-code' }, spec: { type: 'claude-code' } },
    ]),
    {
      hasChatProvider: true,
      hasReadyChatProvider: true,
      providerCount: 2,
      providerState: 'ready',
      providerLabel: 'Google Gemini +1',
      providerBrand: 'google',
    },
  )
})

test('resolveNoModelsSetup handles zero providers, ready provider, unready provider, multiple providers, and custom agent label', () => {
  assert.deepEqual(
    resolveNoModelsSetup({ hasChatProvider: false }),
    {
      title: 'Connect a model provider to start chatting',
      placeholder: 'Connect a model provider to start chatting…',
      statusText: 'No provider connected',
      ctaLabel: 'Connect provider',
      path: 'create/provider',
    },
  )

  assert.deepEqual(
    resolveNoModelsSetup({ hasChatProvider: true, hasReadyChatProvider: true, providerLabel: 'OpenAI', providerCount: 1 }),
    {
      title: 'Add a model to start chatting',
      placeholder: 'Add a model from OpenAI to start chatting…',
      statusText: 'Ready · 0 models',
      ctaLabel: 'Add a model',
      path: 'create/model',
    },
  )

  assert.deepEqual(
    resolveNoModelsSetup({ hasChatProvider: true, hasReadyChatProvider: true, providerLabel: '', providerCount: 1 }),
    {
      title: 'Add a model to start chatting',
      placeholder: 'Add a model to start chatting…',
      statusText: 'Ready · 0 models',
      ctaLabel: 'Add a model',
      path: 'create/model',
    },
  )

  assert.deepEqual(
    resolveNoModelsSetup({ hasChatProvider: true, hasReadyChatProvider: true, providerLabel: 'OpenAI +1', providerCount: 2 }),
    {
      title: 'Add a model to start chatting',
      placeholder: 'Add a model to start chatting…',
      statusText: 'Ready · 0 models',
      ctaLabel: 'Add a model',
      path: 'create/model',
    },
  )

  assert.deepEqual(
    resolveNoModelsSetup({
      hasChatProvider: true,
      hasReadyChatProvider: false,
      agentLabel: 'Support Bot',
      providerLabel: 'Anthropic',
      providerCount: 1,
    }),
    {
      title: 'Add a model to start chatting',
      placeholder: 'Check your Anthropic connection or add a model so Support Bot can answer prompts…',
      statusText: 'Not ready · 0 models',
      ctaLabel: 'Add a model',
      path: 'create/model',
    },
  )

  assert.equal(
    resolveNoModelsSetup({ hasChatProvider: false, agentLabel: 'Ops Helper' }).placeholder,
    'Connect a model provider so Ops Helper can answer prompts…',
  )
})
