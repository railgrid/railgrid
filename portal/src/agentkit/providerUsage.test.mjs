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

const providerUsage = await loadTS('providerUsage.ts')
const NOW = Date.parse('2026-12-22T05:00:00Z')

test('mayReportProviderUsage only allows openai-compatible providers', () => {
  assert.equal(providerUsage.mayReportProviderUsage('openai-compatible'), true)
  assert.equal(providerUsage.mayReportProviderUsage('openai'), false)
  assert.equal(providerUsage.mayReportProviderUsage('anthropic'), false)
  assert.equal(providerUsage.mayReportProviderUsage('google'), false)
  assert.equal(providerUsage.mayReportProviderUsage(undefined), false)
})

test('usageWindowLabel derives friendly window titles from periodSeconds and name', () => {
  assert.equal(providerUsage.usageWindowLabel({ name: 'allowance', unit: 'tokens', renewal: 'fixed', periodSeconds: 604800 }), 'Weekly limit')
  assert.equal(providerUsage.usageWindowLabel({ name: 'allowance', unit: 'tokens', renewal: 'fixed', periodSeconds: 18000 }), '5h limit')
  assert.equal(providerUsage.usageWindowLabel({ name: 'allowance', unit: 'tokens', renewal: 'fixed', periodSeconds: 86400 }), 'Daily limit')
  assert.equal(providerUsage.usageWindowLabel({ name: 'allowance', unit: 'tokens', renewal: 'fixed', periodSeconds: 2592000 }), 'Monthly limit')
  assert.equal(providerUsage.usageWindowLabel({ name: 'allowance', unit: 'tokens', renewal: 'fixed', periodSeconds: 172800 }), '2d limit')
  assert.equal(providerUsage.usageWindowLabel({ name: 'credits', unit: 'usd', renewal: 'none' }), 'Credits')
  assert.equal(providerUsage.usageWindowLabel({ name: 'allowance', unit: 'tokens', renewal: 'none' }), 'Allowance')
  assert.equal(providerUsage.usageWindowLabel({ name: 'my_quota-bucket', unit: 'tokens', renewal: 'none' }), 'My quota bucket')
})

test('presentUsageWindow formats % left, tone thresholds, reset lines, and derived values', () => {
  const low = providerUsage.presentUsageWindow({
    name: 'allowance',
    unit: 'tokens',
    renewal: 'fixed',
    periodSeconds: 604800,
    limit: 1000,
    used: 830,
    resetTime: '2026-12-22T16:31:00Z',
  }, NOW)
  assert.equal(low.label, 'Weekly limit')
  assert.equal(low.remainingPercent, 17)
  assert.equal(low.percentText, '17% left')
  assert.equal(low.resetText, 'Resets in 11h 31m')
  assert.equal(low.tone, 'warning')
  assert.equal(low.spent, false)

  const healthy = providerUsage.presentUsageWindow({
    name: 'allowance',
    unit: 'tokens',
    renewal: 'fixed',
    periodSeconds: 18000,
    limit: 1000,
    remaining: 980,
    resetTime: '2026-12-22T09:55:00Z',
  }, NOW)
  assert.equal(healthy.label, '5h limit')
  assert.equal(healthy.remainingPercent, 98)
  assert.equal(healthy.percentText, '98% left')
  assert.equal(healthy.resetText, 'Resets in 4h 55m')
  assert.equal(healthy.tone, 'healthy')

  const full = providerUsage.presentUsageWindow({
    name: 'allowance',
    unit: 'tokens',
    renewal: 'fixed',
    periodSeconds: 604800,
    limit: 1000,
    used: 0,
    resetTime: '2026-12-29T05:00:00Z',
  }, NOW)
  assert.equal(full.remainingPercent, 100)
  assert.equal(full.percentText, '100% left')
  assert.equal(full.resetText, '')
  assert.equal(full.tone, 'healthy')

  const spent = providerUsage.presentUsageWindow({
    name: 'allowance',
    unit: 'tokens',
    renewal: 'continuous',
    limit: 1000,
    used: 1000,
    resetTime: '2026-12-22T07:14:00Z',
  }, NOW)
  assert.equal(spent.remainingPercent, 0)
  assert.equal(spent.percentText, '0% left')
  assert.equal(spent.resetText, 'Refills in 2h 14m')
  assert.equal(spent.tone, 'danger')
  assert.equal(spent.spent, true)

  const tinyLeft = providerUsage.presentUsageWindow({
    name: 'allowance',
    unit: 'tokens',
    renewal: 'continuous',
    limit: 1000,
    remaining: 2,
    resetTime: '2026-12-22T05:40:00Z',
  }, NOW)
  assert.equal(tinyLeft.remainingPercent, 1)
  assert.equal(tinyLeft.percentText, '<1% left')
  assert.equal(tinyLeft.resetText, 'Full again in 40m')
  assert.equal(tinyLeft.tone, 'warning')

  const unlimitedCredits = providerUsage.presentUsageWindow({
    name: 'credits',
    unit: 'usd',
    renewal: 'none',
    used: 3.2,
  }, NOW)
  assert.equal(unlimitedCredits.remainingPercent, null)
  assert.equal(unlimitedCredits.percentText, '$3.20 used')
  assert.equal(unlimitedCredits.resetText, 'Does not renew')
  assert.equal(unlimitedCredits.tone, 'healthy')

  const empty = providerUsage.presentUsageWindow({
    name: 'allowance',
    unit: 'tokens',
    renewal: 'none',
  }, NOW)
  assert.equal(empty, null)

  const limitOnly = providerUsage.presentUsageWindow({
    name: 'allowance',
    unit: 'tokens',
    renewal: 'fixed',
    limit: 1000,
  }, NOW)
  assert.equal(limitOnly, null)

  const unlimitedTokens = providerUsage.presentUsageWindow({
    name: 'allowance',
    unit: 'tokens',
    renewal: 'none',
    used: 5000,
  }, NOW)
  assert.equal(unlimitedTokens.remainingPercent, null)
  assert.equal(unlimitedTokens.percentText, '5K tokens used')
  assert.equal(unlimitedTokens.resetText, 'Does not renew')

  const zeroLimit = providerUsage.presentUsageWindow({
    name: 'allowance',
    unit: 'tokens',
    renewal: 'fixed',
    limit: 0,
    used: 0,
  }, NOW)
  assert.equal(zeroLimit.remainingPercent, 0)
  assert.equal(zeroLimit.percentText, '0% left')
  assert.equal(zeroLimit.tone, 'danger')
  assert.equal(zeroLimit.spent, true)

  const pastReset = providerUsage.presentUsageWindow({
    name: 'allowance',
    unit: 'tokens',
    renewal: 'fixed',
    limit: 100,
    remaining: 10,
    resetTime: '2026-12-22T04:00:00Z',
  }, NOW)
  assert.equal(pastReset.resetText, 'Resets now')
  assert.equal(pastReset.resetTime, undefined)
})

test('summarizeUsageIndicator and worstUsageTone pick the most urgent active window', () => {
  const entries = [
    {
      provider: 'railgrid-cloud',
      usage: {
        supported: true,
        windows: [
          { name: 'allowance', unit: 'tokens', renewal: 'fixed', periodSeconds: 604800, limit: 100, remaining: 17, resetTime: '2026-12-22T16:31:00Z' },
          { name: 'allowance', unit: 'tokens', renewal: 'fixed', periodSeconds: 18000, limit: 100, remaining: 98, resetTime: '2026-12-22T09:55:00Z' },
        ],
      },
    },
    {
      provider: 'openrouter',
      usage: {
        supported: true,
        windows: [
          { name: 'credits', unit: 'usd', renewal: 'fixed', limit: 10, remaining: 0 },
        ],
      },
    },
    {
      provider: 'unsupported',
      usage: {
        supported: false,
        windows: [
          { name: 'allowance', unit: 'tokens', renewal: 'fixed', limit: 100, remaining: 0 },
        ],
      },
    },
  ]

  const indicator = providerUsage.summarizeUsageIndicator(entries, 'railgrid-cloud', NOW)
  assert.deepEqual(indicator, {
    tone: 'warning',
    remainingPercent: 17,
    tooltip: 'railgrid-cloud: 17% left · Resets in 11h 31m',
  })

  assert.equal(providerUsage.summarizeUsageIndicator(entries, 'anthropic', NOW), null)
  assert.equal(providerUsage.summarizeUsageIndicator(entries, 'unsupported', NOW), null)

  const groups = providerUsage.presentProviderUsageGroups(entries, NOW)
  assert.equal(groups.length, 2)
  assert.equal(providerUsage.worstUsageTone(groups), 'danger')
})

test('fetchClusterProviderUsage posts empty input and handles failures cleanly', async () => {
  let seenUrl = ''
  let seenInit = null
  const ok = await providerUsage.fetchClusterProviderUsage(async (url, init) => {
    seenUrl = url
    seenInit = init
    return new Response(JSON.stringify({
      result: {
        supported: true,
        source: 'switchboard',
        windows: [{ name: 'allowance', unit: 'tokens', renewal: 'fixed', limit: 100, remaining: 80 }],
      },
    }), { status: 200 })
  }, 'c-1', 'railgrid-cloud')
  assert.equal(seenUrl, '/clusters/c-1/apis/ai.railgrid.ai/v1alpha1/modelproviders/railgrid-cloud/usage')
  assert.equal(seenInit.method, 'POST')
  assert.equal(seenInit.body, '{"input":{}}')
  assert.equal(ok.supported, true)

  const unsupported = await providerUsage.fetchClusterProviderUsage(async () =>
    new Response(JSON.stringify({ result: { supported: false, windows: [] } }), { status: 200 }),
  'c-1', 'openai')
  assert.equal(unsupported, null)

  const failed = await providerUsage.fetchClusterProviderUsage(async () =>
    new Response('', { status: 403 }),
  'c-1', 'railgrid-cloud')
  assert.equal(failed, null)
})

test('shared helper exports parseSupportedProviderUsage, resolveUsageWindowNumbers, and formatUsageDuration', () => {
  assert.equal(providerUsage.formatUsageDuration(20_000), 'less than a minute')
  assert.equal(providerUsage.formatUsageDuration(20_000, '<1m'), '<1m')
  assert.equal(providerUsage.formatUsageDuration((3 * 60 + 12) * 60_000), '3h 12m')
  assert.equal(providerUsage.formatUsageWait(20_000), '<1m')

  assert.deepEqual(providerUsage.resolveUsageWindowNumbers({ name: 'allowance', unit: 'tokens', renewal: 'fixed', limit: 1000, remaining: 250 }), {
    limit: 1000,
    used: 750,
    remaining: 250,
    spent: false,
  })
  assert.deepEqual(providerUsage.resolveUsageWindowNumbers({ name: 'allowance', unit: 'tokens', renewal: 'fixed', limit: 1000, used: 1000 }), {
    limit: 1000,
    used: 1000,
    remaining: 0,
    spent: true,
  })

  assert.equal(providerUsage.parseSupportedProviderUsage(null), null)
  assert.equal(providerUsage.parseSupportedProviderUsage({ supported: false, windows: [] }), null)
  assert.equal(providerUsage.parseSupportedProviderUsage({ supported: true, windows: 'nope' }), null)
  const parsed = providerUsage.parseSupportedProviderUsage({ supported: true, source: 'switchboard', windows: [] })
  assert.deepEqual(parsed, { supported: true, source: 'switchboard', windows: [] })
})

test('AIAgentModelMenu delegates inline and desktop usage rendering to AIProviderUsageList without internal dividers', async () => {
  const [menuSource, listSource, cssSource] = await Promise.all([
    readFile(path.join(here, 'AIAgentModelMenu.vue'), 'utf8'),
    readFile(path.join(here, 'AIProviderUsageList.vue'), 'utf8'),
    readFile(path.join(here, 'agent-ui.css'), 'utf8'),
  ])
  assert.match(menuSource, /View Usage/)
  assert.match(menuSource, /data-testid="agent-model-menu-usage-indicator"/)
  assert.match(menuSource, /data-testid="agent-model-menu-usage-panel"/)
  assert.match(menuSource, /data-testid="agent-model-menu-refresh-usage"/)
  assert.match(menuSource, /data-testid="agent-model-menu-inline-refresh-usage"/)
  assert.match(menuSource, /data-testid="agent-model-menu-flyout-refresh-usage"/)
  assert.match(menuSource, /aria-haspopup="true"/)
  assert.match(menuSource, /emit\('refresh-usage'\)/)
  assert.match(menuSource, /emit\('inspect-usage'\)/)
  assert.equal((menuSource.match(/<AIProviderUsageList\s+:groups="usageGroups"\s*\/>/g) ?? []).length, 2)
  assert.match(listSource, /k-ai-model-menu__usage-group/)
  assert.match(listSource, /k-ai-model-menu__usage-row/)
  assert.match(listSource, /k-ai-model-menu__usage-ring/)
  assert.doesNotMatch(listSource, /k-ai-model-menu__divider/)
  assert.match(cssSource, /\.k-ai-model-menu__usage-panel\s*\{/)
  assert.match(cssSource, /\.k-ai-model-menu__subhead-refresh\s*\{/)
  const usagePanelBlock = menuSource.match(/data-testid="agent-model-menu-usage-panel"[\s\S]*?<\/aside>/)?.[0] ?? ''
  assert.doesNotMatch(usagePanelBlock, /k-ai-model-menu__divider/)
})
