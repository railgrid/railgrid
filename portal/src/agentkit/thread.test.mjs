import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function load(file, modules = {}) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  const require = name => {
    if (!(name in modules)) throw new Error(`unexpected import ${name}`)
    return modules[name]
  }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, require)
  return mod.exports
}

const links = await load('../addons/addonLinks.ts')
const nav = await load('../portalkit/navigation.ts')
const citations = await load('resourceCitations.ts', {
  '../addons/addonLinks': links,
  '../portalkit/navigation': nav,
})
const sse = await load('thread/sse.ts')
const agentClient = await load('agentClient.ts', {
  './resourceCitations': citations,
  './thread/sse': sse,
})
const activity = await load('thread/activity.ts', { '../agentClient': agentClient })
const threadView = await load('thread/view.ts', {
  '../conversation': { formatAIMessageAuthor: () => '' },
  './reducer': { isTurnActive: () => false },
})
const genUIHost = await load('generativeUIHost.ts')

test('generativeUIHost builds CSP-isolated HTML, bounds height, and enforces RPC lifecycle', () => {
  assert.equal(genUIHost.boundedGenerativeUIHeight(40, false), genUIHost.GENERATIVE_UI_INLINE_MIN_HEIGHT)
  assert.equal(genUIHost.boundedGenerativeUIHeight(1200, false), genUIHost.GENERATIVE_UI_INLINE_MAX_HEIGHT_DESKTOP)
  assert.equal(genUIHost.boundedGenerativeUIHeight(600, true), genUIHost.GENERATIVE_UI_INLINE_MAX_HEIGHT_MOBILE)
  assert.equal(genUIHost.boundedGenerativeUIHeight(Number.NaN, false), null)

  const doc = genUIHost.buildGenerativeUIHTML('<div id="chart">Sales</div>', { theme: 'light', placement: 'inline' })
  assert.match(doc, /Content-Security-Policy/)
  assert.match(doc, /class="light"/)
  assert.match(doc, /ui\/notifications\/size-changed/)
  assert.match(doc, /<div id="chart">Sales<\/div>/)

  const posted = []
  const sizes = []
  let readyCalls = 0
  const bridge = new genUIHost.GenerativeUIBridge({
    post: msg => posted.push(msg),
    html: doc,
    theme: 'light',
    onSize: h => sizes.push(h),
    onReady: () => { readyCalls++ },
  })

  bridge.setTheme('dark')
  assert.equal(posted.length, 0)

  bridge.handle({ jsonrpc: '2.0', method: 'ui/notifications/sandbox-proxy-ready' })
  bridge.handle({ jsonrpc: '2.0', method: 'ui/notifications/sandbox-proxy-ready' })
  assert.equal(posted.length, 1)
  assert.equal(posted[0].method, 'ui/notifications/sandbox-resource-ready')
  assert.equal(posted[0].params.sandbox, genUIHost.AGENT_UI_SANDBOX_ATTR)

  bridge.handle({ jsonrpc: '2.0', method: 'ui/notifications/initialized' })
  assert.equal(readyCalls, 1)
  assert.equal(posted.length, 2)
  assert.equal(posted[1].method, 'ui/notifications/host-context-changed')
  assert.equal(posted[1].params.theme, 'dark')

  bridge.handle({ jsonrpc: '2.0', method: 'ui/notifications/size-changed', params: { height: 320 } })
  assert.deepEqual(sizes, [320])

  bridge.handle({ jsonrpc: '2.0', id: 7, method: 'tools/call', params: {} })
  assert.equal(posted[2].id, 7)
  assert.equal(posted[2].error.code, -32601)
})

test('toolCallToActivityRow and formatToolDetails map statuses and pretty-print JSON payloads', () => {
  const pendingRow = activity.toolCallToActivityRow({
    id: 'c1',
    name: 'data-warehouse__execute_sql',
    args: '{"query":"SELECT 1"}',
    pending: true,
  })
  assert.equal(pendingRow.status, 'running')
  assert.equal(pendingRow.busy, true)
  assert.equal(pendingRow.expandable, true)

  const pendingDetails = activity.formatToolDetails({
    id: 'c1',
    name: 'data-warehouse__execute_sql',
    args: '{"query":"SELECT 1"}',
    result: '{"shouldHideWhilePending":true}',
    pending: true,
  })
  assert.equal(pendingDetails.args, '{\n  "query": "SELECT 1"\n}')
  assert.equal(pendingDetails.output, '')

  const failedRow = activity.toolCallToActivityRow({
    id: 'c2',
    name: 'bash',
    args: '{"cmd":"false"}',
    error: '{"exit":1}',
    exitCode: 1,
    pending: false,
  })
  assert.equal(failedRow.status, 'failed')
  assert.equal(failedRow.error, true)
  assert.equal(failedRow.exitCode, 1)

  const failedDetails = activity.formatToolDetails({
    id: 'c2',
    name: 'bash',
    error: true,
    pending: false,
  })
  assert.equal(failedDetails.error, 'Tool call failed')
})

test('composable AgentThread UI files follow quickstart bundling and Violet Circuit token rules', async () => {
  const vueFiles = [
    'AgentThread.vue',
    'AgentMarkdown.vue',
    'AgentRequestCard.vue',
    'AgentGenerativeUIView.vue',
  ]
  const tsFiles = [
    'markdown.ts',
    'generativeUIHost.ts',
    'thread/index.ts',
    'thread/types.ts',
    'thread/sse.ts',
    'thread/reducer.ts',
    'thread/follow.ts',
    'thread/view.ts',
    'thread/approval.ts',
    'thread/question.ts',
    'thread/activity.ts',
    'thread/useAgentThread.ts',
  ]

  for (const file of vueFiles) {
    const src = await readFile(path.join(here, file), 'utf8')
    assert.doesNotMatch(src, /<style\b/, `${file} must keep CSS in thread.css instead of <style> blocks`)
    assert.doesNotMatch(src, /from\s+['"]@portal\//, `${file} must use relative imports for scaffold vendoring`)
    assert.doesNotMatch(src, /from\s+['"]@\//, `${file} must not use @/ alias imports`)
  }

  for (const file of tsFiles) {
    const src = await readFile(path.join(here, file), 'utf8')
    assert.doesNotMatch(src, /from\s+['"]@portal\//, `${file} must use relative imports for scaffold vendoring`)
    assert.doesNotMatch(src, /from\s+['"]@\//, `${file} must not use @/ alias imports`)
  }

  const agentThreadSrc = await readFile(path.join(here, 'AgentThread.vue'), 'utf8')
  assert.match(agentThreadSrc, /AIPrimaryAction/, 'AgentThread.vue should use AIPrimaryAction for composer send/stop')
  assert.match(agentThreadSrc, /name="header"/, 'AgentThread.vue should provide a #header toolbar slot')
  assert.match(agentThreadSrc, /fullBleed/, 'AgentThread.vue should support fullBleed negotiation')
  assert.match(agentThreadSrc, /setFullBleed/, 'AgentThread.vue should negotiate ctx.setFullBleed')
  assert.match(agentThreadSrc, /setAssistantOverlay/, 'AgentThread.vue should negotiate ctx.setAssistantOverlay')

  const useAgentThreadSrc = await readFile(path.join(here, 'thread/useAgentThread.ts'), 'utf8')
  assert.match(useAgentThreadSrc, /defaultSessionTitle/, 'useAgentThread.ts should derive a default session title from opening message')
  assert.match(useAgentThreadSrc, /sourceAddon/, 'useAgentThread.ts should tag add-on sessions with settings.sourceAddon')
  assert.match(useAgentThreadSrc, /sessionFilter/, 'useAgentThread.ts should support sessionFilter')

  const threadCss = await readFile(path.join(here, 'thread.css'), 'utf8')
  assert.match(threadCss, /\.k-ai-thread--framed\b/, 'thread.css should style framed AgentThread panels')
  assert.match(threadCss, /\.k-ai-thread--full-bleed\b/, 'thread.css should style full-bleed AgentThread views')
  assert.match(threadCss, /\.k-ai-thread--overlay-hidden\b/, 'thread.css should tighten bottom padding when host overlay is hidden')
  assert.match(threadCss, /\.k-ai-chip\b/, 'thread.css should provide .k-ai-chip prompt chip styling')
  assert.match(threadCss, /padding:\s*12px 20px 72px;/, 'thread.css should reserve 72px bottom FAB clearance when unframed')
  assert.doesNotMatch(threadCss, /var\(--color-border\)/, 'thread.css must use --color-border-subtle or --color-border-default')
})

test('defaultSessionTitle collapses whitespace and truncates safely at 80 runes', () => {
  assert.equal(threadView.defaultSessionTitle('   \n\t  '), '')
  assert.equal(threadView.defaultSessionTitle('  hello\n\tworld   '), 'hello world')

  const longInput = '  ' + '🚀'.repeat(40) + ' ' + 'a'.repeat(50)
  const truncated = threadView.defaultSessionTitle(longInput)
  assert.equal(Array.from(truncated).length, 80)
  assert.equal(truncated, `${'🚀'.repeat(40)} ${'a'.repeat(39)}`)
})
