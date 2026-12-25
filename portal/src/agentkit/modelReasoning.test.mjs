import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function loadTS(file) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, name => {
    throw new Error(`unexpected import ${name}`)
  })
  return mod.exports
}

const modelReasoning = await loadTS('modelReasoning.ts')
const modelBrand = await loadTS('modelBrand.ts')

test('reasoningOptionsForModel provides provider/model-aware slider stops', () => {
  assert.deepEqual(
    modelReasoning.reasoningOptionsForModel({ providerType: 'anthropic', modelID: 'claude-opus-4-6' }).map(o => o.value),
    ['low', 'medium', 'high', 'max'],
  )
  assert.deepEqual(
    modelReasoning.reasoningOptionsForModel({ providerType: 'claude-code', modelID: 'opus' }).map(o => o.value),
    ['low', 'medium', 'high', 'max'],
  )
  assert.deepEqual(
    modelReasoning.reasoningOptionsForModel({ providerType: '', modelID: 'claude-sonnet-4-6' }).map(o => o.value),
    ['low', 'medium', 'high', 'max'],
  )
  assert.deepEqual(
    modelReasoning.reasoningOptionsForModel({ providerType: 'openai', modelID: 'gpt-5.2' }).map(o => o.value),
    ['minimal', 'low', 'medium', 'high', 'xhigh'],
  )
  assert.deepEqual(
    modelReasoning.reasoningOptionsForModel({ providerType: 'openai-compatible', modelID: 'deepseek-r1' }).map(o => o.value),
    ['low', 'medium', 'high'],
  )
})

test('reasoningEffortLabel, normalization, and unsupported detection handle defaults and recovery', () => {
  assert.equal(modelReasoning.reasoningEffortLabel(''), 'Model default')
  assert.equal(modelReasoning.reasoningEffortLabel('xhigh'), 'Extra high')
  assert.equal(modelReasoning.reasoningEffortLabel('max'), 'Max')

  assert.deepEqual(
    modelReasoning.normalizeReasoningEffortMap({
      ' gpt-5 ': ' high ',
      bad: 'INVALID VALUE',
      empty: ' ',
    }),
    { 'gpt-5': 'high' },
  )
  assert.equal(modelReasoning.effectiveEffortForModel({ 'gpt-5': 'xhigh' }, 'gpt-5'), 'xhigh')
  assert.equal(modelReasoning.effectiveEffortForModel({ 'gpt-5': 'INVALID' }, 'gpt-5'), '')

  const claudeOpts = modelReasoning.reasoningOptionsForModel({ providerType: 'anthropic', modelID: 'claude-sonnet-4-6' })
  assert.equal(modelReasoning.isUnsupportedReasoningEffort('high', claudeOpts), false)
  assert.equal(modelReasoning.isUnsupportedReasoningEffort('xhigh', claudeOpts), true)
  assert.equal(modelReasoning.isUnsupportedReasoningEffort('', claudeOpts), false)
})

test('detectAIModelBrand identifies provider brands from providerType, modelID, and baseURL', () => {
  assert.equal(modelBrand.detectAIModelBrand({ providerType: 'openai', modelID: 'gpt-5.2' }), 'openai')
  assert.equal(modelBrand.detectAIModelBrand({ providerType: 'anthropic', modelID: 'claude-sonnet-4-6' }), 'anthropic')
  assert.equal(modelBrand.detectAIModelBrand({ providerType: 'google', modelID: 'gemini-3-pro' }), 'google')
  assert.equal(modelBrand.detectAIModelBrand({ modelID: 'deepseek-r1' }), 'deepseek')
  assert.equal(modelBrand.detectAIModelBrand({ modelID: 'grok-4' }), 'xai')
  assert.equal(modelBrand.detectAIModelBrand({ baseURL: 'https://openrouter.ai/api/v1' }), 'openrouter')
  assert.equal(modelBrand.aiProviderBrandLabel('google'), 'Google Gemini')
  assert.equal(modelBrand.harnessNameForProvider('claude-code'), 'claude')
  assert.equal(modelBrand.harnessNameForProvider('codex'), 'codex')
  assert.equal(modelBrand.harnessNameForProvider('antigravity'), 'antigravity')
  assert.equal(modelBrand.harnessNameForProvider('openai'), '')
  assert.equal(modelBrand.providerTypeForHarness('claude'), 'claude-code')
  assert.equal(modelBrand.providerTypeForHarness('claude-code'), 'claude-code')
  assert.equal(modelBrand.providerTypeForHarness('codex'), 'codex')
  assert.equal(modelBrand.providerTypeForHarness('antigravity'), 'antigravity')
  assert.equal(modelBrand.providerTypeForHarness('unknown'), undefined)
})

test('AIAgentModelMenu and brand icon provide unified agent, model, and hover thinking-effort UI', async () => {
  const [menuSource, iconSource, cssSource, stylesSource] = await Promise.all([
    readFile(path.join(here, 'AIAgentModelMenu.vue'), 'utf8'),
    readFile(path.join(here, 'AIProviderBrandIcon.vue'), 'utf8'),
    readFile(path.join(here, 'agent-ui.css'), 'utf8'),
    readFile(path.join(here, 'styles.ts'), 'utf8'),
  ])

  assert.match(menuSource, /Thinking effort/)
  assert.match(menuSource, /@keydown\.right/)
  assert.match(menuSource, /ChevronRight/)
  assert.match(menuSource, /select-model-effort/)
  assert.match(menuSource, /select-agent/)
  assert.doesNotMatch(menuSource, /if \(agent\.runtimeType === 'Harness'\) close\(\)/)
  assert.match(menuSource, /useAnchoredPopover/)
  assert.match(iconSource, /linearGradient/)
  assert.match(cssSource, /\.k-ai-model-menu__panel/)
  assert.match(cssSource, /\.k-ai-model-menu__submenu/)
  const triggerRule = cssSource.match(/\.k-ai-model-menu__trigger\s*\{[^}]*\}/)?.[0] ?? ''
  assert.match(triggerRule, /border:\s*0;/)
  assert.match(triggerRule, /background:\s*transparent;/)
  assert.doesNotMatch(triggerRule, /border-radius:\s*9999px/)
  assert.match(menuSource, /modelsDisabled/)
  assert.match(menuSource, /selectionDisabled/)
  assert.match(menuSource, /selectionDisabledReason/)
  assert.match(menuSource, /agentsLocked/)
  assert.match(menuSource, /modelsLocked/)
  assert.match(menuSource, /data-testid="agent-model-menu-lock-note"/)
  assert.match(menuSource, /activeAgentChoice\?\.ready === false/)
  assert.match(menuSource, /ag\.ready === false/)
  assert.match(menuSource, /if \(modelsLocked\.value\) \{\s*clearHoverFlyouts\(\)/)
  assert.match(menuSource, /v-if="showAgentsSection \|\| showModelsSection"/)
  assert.match(menuSource, /v-if="showAgentsSection \|\| showModelsSection \|\| hasUsage"/)
  assert.equal((menuSource.match(/:disabled="modelsLocked"/g) ?? []).length, 6)
  assert.equal((menuSource.match(/:disabled="agentsLocked"/g) ?? []).length, 1)
  assert.match(cssSource, /--railgrid-agent-ui-version:\s*102;/)
  assert.match(stylesSource, /AGENT_UI_VERSION = 102/)

  const composerSource = await readFile(path.join(here, 'AIComposer.vue'), 'utf8')
  assert.match(composerSource, /k-ai-composer--disabled/)
  assert.doesNotMatch(composerSource, /:aria-disabled="disabled \? 'true' : undefined"/)
})
