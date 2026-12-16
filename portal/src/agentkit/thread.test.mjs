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
const composer = await load('composer.ts')
const threadView = await load('thread/view.ts', {
  '../composer': composer,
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
    'AgentThreadWorkspace.vue',
    'AgentPicker.vue',
    'AgentSessionPicker.vue',
    'AIConversationDeleteDialog.vue',
    'AIConversationRenameDialog.vue',
    'AIOverflowTitle.vue',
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
    'thread/useWorkspaceAgents.ts',
  ]

  for (const file of vueFiles) {
    const src = await readFile(path.join(here, file), 'utf8')
    assert.doesNotMatch(src, /<style\b/, `${file} must keep CSS in thread.css instead of <style> blocks`)
    assert.doesNotMatch(src, /from\s+['"]@portal\//, `${file} must use relative imports for scaffold vendoring`)
    assert.doesNotMatch(src, /from\s+['"]@\//, `${file} must not use @/ alias imports`)
    assert.doesNotMatch(src, /(?:from|import)\s*\(?\s*"\.\.?\//, `${file} must use single-quoted relative imports for compose-addon-portal.sh`)
  }

  for (const file of tsFiles) {
    const src = await readFile(path.join(here, file), 'utf8')
    assert.doesNotMatch(src, /from\s+['"]@portal\//, `${file} must use relative imports for scaffold vendoring`)
    assert.doesNotMatch(src, /from\s+['"]@\//, `${file} must not use @/ alias imports`)
    assert.doesNotMatch(src, /(?:from|import)\s*\(?\s*"\.\.?\//, `${file} must use single-quoted relative imports for compose-addon-portal.sh`)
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

test('buildGenerativeUIHTML places CSP and runtime in leading trusted <head> before all HTML5 edge cases', () => {
  const cases = [
    '<!-- <head> --><html><head><title>x</title></head><body><iframe srcdoc="x"></iframe></body></html>',
    '<!--><body><iframe srcdoc="pwn"></iframe><!-- --><html><head></head><body></body></html>',
    '<!-- x --!><body><iframe srcdoc="pwn"></iframe><!-- --><html><head></head><body></body></html>',
    '<head \' ><body><iframe srcdoc="pwn"></iframe></body>',
    '\uFEFF<!doctype html><html><head></head><body><p>bom</p></body></html>',
    '<html><head></head><body><textarea></body></textarea><script>const tag = "</body>";</script></body></html>',
    '<div id="v">fragment</div>',
  ]
  for (const input of cases) {
    const out = genUIHost.buildGenerativeUIHTML(input, { theme: 'dark', placement: 'inline' })
    const headClose = out.indexOf('</head>')
    const metaPos = out.indexOf('http-equiv="Content-Security-Policy"')
    const runtimePos = out.indexOf('<script data-railgrid-ui-host>')
    assert.ok(out.startsWith('<!doctype html><html class="dark"><head><meta charset="utf-8">'), `missing trusted preamble for: ${input}`)
    assert.ok(metaPos > 0 && metaPos < headClose, `CSP meta must precede </head> for: ${input}`)
    assert.ok(runtimePos > metaPos && runtimePos < headClose, `runtime script must precede </head> for: ${input}`)
    assert.equal(out.includes('\uFEFF'), false, 'BOM must be stripped')
    assert.equal(out.match(/<!doctype\b/gi)?.length, 1, 'exactly one doctype should be emitted')
  }
})

test('AgentKit components, styles, and accessibility markers match Round 1 & 2 guarantees', async () => {
  const markdownSrc = await readFile(path.join(here, 'AgentMarkdown.vue'), 'utf8')
  assert.doesNotMatch(markdownSrc, /citationIndex\.size > 0/, 'AgentMarkdown must always run renderAssistantReply to downgrade unverified #resource= links')

  const refsSrc = await readFile(path.join(here, 'AIResourceReferences.vue'), 'utf8')
  assert.match(refsSrc, /citedObjectDisplayName\(ref\.object\)/, 'AIResourceReferences must display tool-supplied labels before falling back to raw resource names')

  const threadSrc = await readFile(path.join(here, 'AgentThread.vue'), 'utf8')
  assert.match(threadSrc, /activeSetter !== nextSetter/, 'AgentThread createContextToggle must compare setter identity across shallow context clones')
  assert.match(threadSrc, /props\.thread\.state\.value\.version/, 'AgentThread auto-scroll should track state.version')
  assert.match(threadSrc, /props\.thread\.sessionID\.value/, 'AgentThread auto-scroll should reset on sessionID switch')
  assert.match(threadSrc, /sameCitationIndex/, 'AgentThread referencesByMessageID should compare citationIndex structurally')
  assert.match(threadSrc, /draft\.value = text/, 'AgentThread submitDraft should restore draft when send or steer fails')
  assert.match(threadSrc, /cancelRequested/, 'AgentThread should render stopping state when interrupt was requested')
  assert.match(threadSrc, /continuing\.value/, 'AgentThread Continue button must guard concurrent continue clicks')

  const requestCardSrc = await readFile(path.join(here, 'AgentRequestCard.vue'), 'utf8')
  assert.match(requestCardSrc, /<span :id="`\$\{id\}-question-heading`" class="k-ai-request-card__heading-title">/, 'Question heading ID must exclude nav controls')
  assert.match(requestCardSrc, /:id="`\$\{id\}-reply-error`"/, 'Error paragraph must have ID for aria-describedby')
  assert.match(requestCardSrc, /:aria-invalid="replyTooLong\(activeQuestion\.id\) \|\| undefined"/, 'Custom answer input must expose aria-invalid')
  assert.match(requestCardSrc, /k-ai-request-card__skipped/, 'Multi-question card must show Skipped feedback')
  assert.match(requestCardSrc, /:aria-labelledby="`\$\{id\}-single-prompt`"/, 'Single-question choices fieldset must link prompt label')

  const threadCss = await readFile(path.join(here, 'thread.css'), 'utf8')
  assert.match(threadCss, /\.k-ai-request-card__form,\s*\.k-ai-request-card__choices\s*\{\s*display:\s*grid;/, '.k-ai-request-card__form must keep display: grid')
  assert.equal(threadCss.match(/\.k-ai-request-card__heading-title\b/g)?.length, 1, 'heading-title rule must appear once')
  assert.match(threadCss, /\.k-ai-request-card__choice:focus-within\b/, 'Radio choice card needs visible keyboard focus ring')
  assert.match(threadCss, /\.k-ai-genui--workbench\s*\{[\s\S]*grid-template-rows:\s*auto minmax\(0, 1fr\)/, 'Workbench GenUI frame needs explicit grid-template-rows')
  assert.match(threadCss, /:where\(\s*\.addon-page > \.flex-col > :has\(\.k-ai-thread--full-bleed\)/, 'Full-bleed ancestor flex rules must use zero-specificity :where()')

  const stylesSrc = await readFile(path.join(here, 'styles.ts'), 'utf8')
  const agentUICss = await readFile(path.join(here, 'agent-ui.css'), 'utf8')
  assert.match(stylesSrc, /export const AGENT_UI_VERSION = 84\b/)
  assert.match(agentUICss, /--railgrid-agent-ui-version:\s*84;/)
  assert.match(threadCss, /\.k-ai-thread-workspace--full-bleed\b/)
  assert.match(threadCss, /\.k-ai-picker-popover\b/)
  assert.match(threadCss, /\.k-ai-dialog\b/)
  assert.doesNotMatch(threadCss, /:where\(\.(?:k-modal|k-input)\b/, 'thread.css must not emit unlayered .k-modal* or .k-input overrides')

  const deleteDialogSrc = await readFile(path.join(here, 'AIConversationDeleteDialog.vue'), 'utf8')
  assert.doesNotMatch(deleteDialogSrc, /focus\(\)\s*\?\?/, 'AIConversationDeleteDialog must never use ?? on .focus()')

  const workspaceSrc = await readFile(path.join(here, 'AgentThreadWorkspace.vue'), 'utf8')
  assert.match(workspaceSrc, /v-if="slots\['tool-call'\]"/, 'AgentThreadWorkspace must conditionally forward AgentThread slots so defaults stay intact')
  assert.equal(threadView.sessionDisplayTitle({ title: '  Daily brief  ' }), 'Daily brief')
  assert.equal(threadView.sessionDisplayTitle({ title: '   ' }), 'New chat')
  assert.equal(threadView.sessionDisplayTitle(undefined, 'Fallback'), 'Fallback')
})
