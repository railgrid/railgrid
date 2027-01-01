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
    if (name in modules) return modules[name]
    if (file === 'thread/reducer.ts' && name === './question') return questionMod
    throw new Error(`unexpected import ${name}`)
  }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, require)
  return mod.exports
}

const questionMod = await load('thread/question.ts')

const links = await load('../addons/addonLinks.ts')
const nav = await load('../portalkit/navigation.ts')
const citations = await load('resourceCitations.ts', {
  '../addons/addonLinks': links,
  '../portalkit/navigation': nav,
})
const sseStream = await load('../portalkit/sseStream.ts')
const sse = await load('thread/sse.ts', { '../../portalkit/sseStream': sseStream })
const agentClient = await load('agentClient.ts', {
  './resourceCitations': citations,
  './thread/sse': sse,
})
const baseActivity = await load('activity.ts')
const activity = await load('thread/activity.ts', { '../agentClient': agentClient, '../activity': baseActivity })
const composer = await load('composer.ts')
const conversation = await load('conversation.ts')
const threadView = await load('thread/view.ts', {
  '../composer': composer,
  '../conversation': { formatAIMessageAuthor: () => '' },
  './reducer': { isTurnActive: () => false },
})
const sessionFreshness = await load('thread/sessionFreshness.ts')
const pullRequests = await load('thread/pullRequests.ts')
const threadQuestion = await load('thread/question.ts')
const genUIHost = await load('generativeUIHost.ts')

test('generativeUIHost builds CSP-isolated HTML, bounds height, and enforces RPC lifecycle', () => {
  assert.equal(genUIHost.boundedGenerativeUIHeight(40, false), genUIHost.GENERATIVE_UI_INLINE_MIN_HEIGHT)
  assert.equal(genUIHost.boundedGenerativeUIHeight(1200, false), genUIHost.GENERATIVE_UI_INLINE_MAX_HEIGHT_DESKTOP)
  assert.equal(genUIHost.boundedGenerativeUIHeight(600, true), genUIHost.GENERATIVE_UI_INLINE_MAX_HEIGHT_MOBILE)
  assert.equal(genUIHost.boundedGenerativeUIHeight(Number.NaN, false), null)

  const doc = genUIHost.buildGenerativeUIHTML('<div id="chart">Sales</div>', { theme: 'light', placement: 'inline' })
  assert.match(doc, /Content-Security-Policy/)
  assert.match(doc, /class="light"/)
  assert.match(doc, /--font-sans:\s*"Instrument Sans Variable"/)
  assert.match(doc, /--font-mono:\s*"IBM Plex Mono"/)
  assert.match(doc, /ui\/notifications\/size-changed/)
  assert.match(doc, /<div id="chart">Sales<\/div>/)

  const withFonts = genUIHost.buildGenerativeUIHTML('<p>ok</p>', {
    theme: 'dark',
    placement: 'workbench',
    fontFaceCss: '@font-face { font-family: "Instrument Sans Variable"; src: url("data:font/woff2;base64,AAAA") format("woff2"); } </style><script>bad()</script>',
  })
  assert.match(withFonts, /data:font\/woff2;base64,AAAA/)
  assert.doesNotMatch(withFonts, /<\/style><script>bad\(\)<\/script>/)
  assert.match(withFonts, /<\\\/style>/)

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

test('resolveHostFontFaceCss resolves relative URLs against sheet.href, filters Latin subsets, and retries empty results', async () => {
  class FakeCSSFontFaceRule {
    constructor(props) { this.props = props }
    get style() {
      return { getPropertyValue: (name) => this.props[name] ?? '' }
    }
  }
  const origWindow = globalThis.window
  const origDocument = globalThis.document
  const origFetch = globalThis.fetch
  const origRule = globalThis.CSSFontFaceRule
  try {
    const fetchedUrls = []
    let failFetch = true
    const latinRule = new FakeCSSFontFaceRule({
      'font-family': '"Instrument Sans Variable"',
      'font-style': 'normal',
      'font-weight': '400 700',
      'font-display': 'swap',
      'unicode-range': 'U+0000-00FF, U+2000-206F',
      src: 'url("./instrument-sans-latin.woff2") format("woff2-variations")',
    })
    const cssomLatinMonoRule = new FakeCSSFontFaceRule({
      'font-family': '"IBM Plex Mono"',
      'font-style': 'normal',
      'font-weight': '400',
      'font-display': 'swap',
      'unicode-range': 'U+0-FF, U+131',
      src: 'url("./ibm-plex-mono-latin.woff2") format(woff2)',
    })
    const cyrillicRule = new FakeCSSFontFaceRule({
      'font-family': '"IBM Plex Mono"',
      'font-style': 'normal',
      'font-weight': '400',
      'font-display': 'swap',
      'unicode-range': 'U+0400-045F',
      src: 'url("./ibm-plex-mono-cyrillic.woff2") format("woff2")',
    })
    globalThis.CSSFontFaceRule = FakeCSSFontFaceRule
    globalThis.window = { location: { href: 'https://console.example/org/ws/addons/agents/threads/1', origin: 'https://console.example' } }
    globalThis.document = {
      styleSheets: [{ href: 'https://console.example/assets/index-abc.css', cssRules: [latinRule, cssomLatinMonoRule, cyrillicRule] }],
    }
    globalThis.fetch = async (url) => {
      fetchedUrls.push(url)
      if (failFetch) return { ok: false }
      return { ok: true, arrayBuffer: async () => new Uint8Array([1, 2, 3, 4]).buffer }
    }

    genUIHost.resetHostFontFaceCssCache()
    const first = await genUIHost.resolveHostFontFaceCss()
    assert.equal(first, '')
    assert.deepEqual(fetchedUrls, [
      'https://console.example/assets/instrument-sans-latin.woff2',
      'https://console.example/assets/ibm-plex-mono-latin.woff2',
    ])

    failFetch = false
    const second = await genUIHost.resolveHostFontFaceCss()
    assert.match(second, /font-family: "Instrument Sans Variable"/)
    assert.match(second, /format\("woff2-variations"\)/)
    assert.match(second, /font-family: "IBM Plex Mono"/)
    assert.match(second, /format\("woff2"\)/)
    assert.match(second, /data:font\/woff2;base64,AQIDBA==/)
    assert.equal(fetchedUrls.length, 4)
    assert.ok(fetchedUrls.every(u => u.endsWith('-latin.woff2')))
  } finally {
    genUIHost.resetHostFontFaceCssCache()
    globalThis.window = origWindow
    globalThis.document = origDocument
    globalThis.fetch = origFetch
    globalThis.CSSFontFaceRule = origRule
  }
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
    'markdownRuntime.ts',
    'richMarkdown.ts',
    'generativeUIHost.ts',
    'thread/index.ts',
    'thread/types.ts',
    'thread/sse.ts',
    'thread/reducer.ts',
    'thread/sessionFreshness.ts',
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
  assert.match(threadSrc, /v-else-if="hasAssistantContent\(message\)"/, 'AgentThread must skip empty assistant turn wrappers')
  assert.doesNotMatch(threadSrc, /\bcanContinue\b|\bcontinueTurn\b|\bonContinue\b/, 'AgentThread must not render the removed Continue button')

  const requestCardSrc = await readFile(path.join(here, 'AgentRequestCard.vue'), 'utf8')
  assert.match(requestCardSrc, /<span :id="`\$\{id\}-question-heading`" class="k-ai-request-card__heading-title">/, 'Question heading ID must exclude nav controls')
  assert.match(requestCardSrc, /:id="`\$\{id\}-reply-error`"/, 'Error paragraph must have ID for aria-describedby')
  assert.match(requestCardSrc, /:aria-invalid="replyTooLong\(activeQuestion\.id\) \|\| undefined"/, 'Custom answer input must expose aria-invalid')
  assert.match(requestCardSrc, /k-ai-request-card__skipped/, 'Multi-question card must show Skipped feedback')
  assert.match(requestCardSrc, /:aria-labelledby="`\$\{id\}-single-prompt`"/, 'Single-question choices fieldset must link prompt label')
  assert.doesNotMatch(requestCardSrc, /<strong>/, 'Option labels should not be bolded')
  assert.match(requestCardSrc, /import\s+\{[^}]*\bfocusQuestionCustomInput\b[^}]*\bhandleQuestionKeydown\b[^}]*\}\s+from\s+'\.\/thread\/question'/, 'AgentRequestCard must reuse shared question helpers')
  assert.match(requestCardSrc, /class="k-ai-request-card k-ai-request-card--question"[\s\S]*?@keydown="handleCardKeydown"/, 'Keydown listener must sit on the question section so shortcuts keep working when heading is focused')
  assert.doesNotMatch(requestCardSrc, /<form[^>]*@keydown=/, 'Keydown listener must not sit only on inner form')

  const threadCss = await readFile(path.join(here, 'thread.css'), 'utf8')
  assert.match(threadCss, /\.k-ai-request-card__form,\s*\.k-ai-request-card__choices\s*\{\s*display:\s*grid;/, '.k-ai-request-card__form must keep display: grid')
  assert.equal(threadCss.match(/\.k-ai-request-card__heading-title\b/g)?.length, 1, 'heading-title rule must appear once')
  assert.match(threadCss, /\.k-ai-request-card__choice:focus-within\b/, 'Radio choice card needs visible keyboard focus ring')
  assert.match(threadCss, /\.k-ai-genui--workbench\s*\{[\s\S]*grid-template-rows:\s*auto minmax\(0, 1fr\)/, 'Workbench GenUI frame needs explicit grid-template-rows')
  assert.match(threadCss, /:where\(\s*\.addon-page > \.flex-col > :has\(\.k-ai-thread--full-bleed\)/, 'Full-bleed ancestor flex rules must use zero-specificity :where()')

  const stylesSrc = await readFile(path.join(here, 'styles.ts'), 'utf8')
  const agentUICss = await readFile(path.join(here, 'agent-ui.css'), 'utf8')
  assert.match(stylesSrc, /export const AGENT_UI_VERSION = 111\b/)
  assert.match(agentUICss, /--railgrid-agent-ui-version:\s*111;/)
  assert.match(agentUICss, /\.k-ai-message:has\(\.k-ai-timestamp :focus-visible, \.k-ai-message-hover-action:focus-visible\)/)
  assert.doesNotMatch(agentUICss, /\.k-ai-message:focus-within\s+\.k-ai-message-hover-action\b/)
  assert.match(agentUICss, /\.k-ai-prose\s*\{[^}]*overflow:\s*visible;/)
  assert.doesNotMatch(agentUICss, /\.k-ai-prose\s*\{[^}]*overflow-x:\s*auto/)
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

test('question keyboard and custom-input helpers handle post-Next heading focus, guards, and Enter', () => {
  const focusRadio0 = []
  const focusRadio1 = []
  let textFocusCount = 0
  const fakeContainer = {
    querySelectorAll: () => [
      { focus: () => focusRadio0.push(1) },
      { focus: () => focusRadio1.push(1) },
    ],
    querySelector: () => ({ focus: () => { textFocusCount++ } }),
  }
  const makeEvent = (overrides = {}) => {
    let prevented = false
    return {
      event: {
        key: '1',
        metaKey: false,
        ctrlKey: false,
        altKey: false,
        target: { tagName: 'H3' },
        currentTarget: fakeContainer,
        preventDefault: () => { prevented = true },
        ...overrides,
      },
      wasPrevented: () => prevented,
    }
  }

  const selected = []
  let enters = 0
  const run = (overrides, opts = {}) => {
    const { event, wasPrevented } = makeEvent(overrides)
    threadQuestion.handleQuestionKeydown(event, {
      disabled: false,
      optionsCount: 2,
      onSelect: idx => selected.push(idx),
      onEnter: () => { enters++ },
      ...opts,
    })
    return wasPrevented()
  }

  // Works when focus rests on the heading outside <form> (post-Next state)
  assert.equal(run({ key: '2', target: { tagName: 'SPAN' } }), true)
  assert.deepEqual(selected, [1])
  assert.equal(focusRadio1.length, 1)

  // N+1 focuses custom input; out-of-range digit and optionsCount: 0 do nothing
  assert.equal(run({ key: '3' }), true)
  assert.equal(textFocusCount, 1)
  assert.equal(run({ key: '4' }), false)
  assert.equal(run({ key: '1' }, { optionsCount: 0 }), false)
  assert.deepEqual(selected, [1])

  // Text input, textarea, contentEditable, and modifier keys are ignored
  assert.equal(run({ key: '1', target: { tagName: 'INPUT', type: 'text' } }), false)
  assert.equal(run({ key: '1', target: { tagName: 'TEXTAREA' } }), false)
  assert.equal(run({ key: '1', target: { tagName: 'DIV', isContentEditable: true } }), false)
  assert.equal(run({ key: '1', metaKey: true }), false)
  assert.equal(run({ key: '1', ctrlKey: true }), false)
  assert.equal(run({ key: '1', altKey: true }), false)
  assert.deepEqual(selected, [1])

  // Enter only triggers onEnter on a radio input, not on a button or heading
  assert.equal(run({ key: 'Enter', target: { tagName: 'BUTTON' } }), false)
  assert.equal(run({ key: 'Enter', target: { tagName: 'H3' } }), false)
  assert.equal(run({ key: 'Enter', target: { tagName: 'INPUT', type: 'radio' } }), true)
  assert.equal(enters, 1)

  // Disabled state returns early for both digits and Enter
  assert.equal(run({ key: '1' }, { disabled: true }), false)
  assert.equal(run({ key: 'Enter', target: { tagName: 'INPUT', type: 'radio' } }, { disabled: true }), false)
  assert.deepEqual(selected, [1])
  assert.equal(enters, 1)

  // focusQuestionCustomInput ignores input/button clicks and focuses text input otherwise
  let customFocused = 0
  const customContainer = { querySelector: () => ({ focus: () => { customFocused++ } }) }
  threadQuestion.focusQuestionCustomInput({ target: { tagName: 'INPUT' }, currentTarget: customContainer })
  threadQuestion.focusQuestionCustomInput({ target: { tagName: 'SPAN', closest: sel => sel === 'button' ? {} : null }, currentTarget: customContainer })
  assert.equal(customFocused, 0)
  threadQuestion.focusQuestionCustomInput({ target: { tagName: 'SPAN', closest: () => null }, currentTarget: customContainer })
  assert.equal(customFocused, 1)
})

test('reducer folds item.updated, extracts top-level and grandchild subagents, and markdown resolves conversation:// links safely', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s1')
  reducer.applyEvent(state, {
    sessionID: 's1', seq: 1, turnID: 't1', itemID: 'sa-t1-sub1', type: 'item.started', createdAt: '2026-12-16T00:00:01Z',
    data: {
      item: {
        cluster: 'c1', sessionID: 's1', seq: 1, id: 'sa-t1-sub1', turnID: 't1', type: 'subagent', status: 'in_progress',
        createdAt: '2026-12-16T00:00:01Z', updatedAt: '2026-12-16T00:00:01Z',
        data: { id: 'sub1', role: 'Researcher', agentType: 'research', status: 'running', prompt: 'Check README' },
      },
    },
  })
  reducer.applyEvent(state, {
    sessionID: 's1', seq: 2, turnID: 't1', itemID: 'sa-t1-sub1', type: 'item.updated', createdAt: '2026-12-16T00:00:02Z',
    data: {
      item: {
        cluster: 'c1', sessionID: 's1', seq: 1, id: 'sa-t1-sub1', turnID: 't1', type: 'subagent', status: 'in_progress',
        createdAt: '2026-12-16T00:00:01Z', updatedAt: '2026-12-16T00:00:02Z',
        data: {
          id: 'sub1', conversationID: 'conv-1', role: 'Researcher', agentType: 'research', status: 'running',
          steps: [{ id: 'tc-1', kind: 'tool', name: 'read_file', status: 'in_progress' }],
        },
      },
    },
  })
  reducer.applyEvent(state, {
    sessionID: 's1', seq: 3, turnID: 't1', itemID: 'sa-t1-sub2', type: 'item.completed', createdAt: '2026-12-16T00:00:03Z',
    data: {
      item: {
        cluster: 'c1', sessionID: 's1', seq: 2, id: 'sa-t1-sub2', turnID: 't1', type: 'subagent', status: 'completed',
        content: 'Nested ok', createdAt: '2026-12-16T00:00:03Z', updatedAt: '2026-12-16T00:00:03Z',
        data: { id: 'sub2', parentSubagentID: 'sub1', role: 'Grandchild', status: 'completed', final: 'Nested ok' },
      },
    },
  })
  reducer.applyEvent(state, {
    sessionID: 's1', seq: 4, turnID: 't1', itemID: 'sa-t1-sub1', type: 'item.completed', createdAt: '2026-12-16T00:00:04Z',
    data: {
      item: {
        cluster: 'c1', sessionID: 's1', seq: 1, id: 'sa-t1-sub1', turnID: 't1', type: 'subagent', status: 'completed',
        content: 'Done!', createdAt: '2026-12-16T00:00:01Z', updatedAt: '2026-12-16T00:00:04Z',
        data: {
          id: 'sub1', conversationID: 'conv-1', role: 'Researcher', agentType: 'research', status: 'completed',
          steps: [{ id: 'tc-1', kind: 'tool', name: 'read_file', status: 'completed', result: 'hi', durationMs: 42 }],
          final: 'Done!', durationMs: 3000,
        },
      },
    },
  })

  const subs = reducer.subagentsOf(state)
  assert.equal(subs.length, 2)
  assert.equal(subs[0].status, 'completed')
  assert.equal(subs[0].conversationID, 'conv-1')
  assert.equal(subs[0].durationMS, 3000)
  assert.equal(subs[0].steps[0].durationMS, 42)
  assert.equal(subs[1].parentSubagentID, 'sub1')

  // Grandchild sub2 is omitted from the root turn trace (shown inside sub1 & launcher).
  const messages = reducer.project(state)
  const assistant = messages.find(m => m.role === 'assistant')
  assert.ok(assistant)
  assert.equal(assistant.progress.trace.length, 1)
  assert.equal(assistant.progress.trace[0].kind, 'subagent')
  assert.equal(assistant.progress.trace[0].subagent.id, 'sub1')

  const markdownSrc = await readFile(path.join(here, 'markdown.ts'), 'utf8')
  assert.match(markdownSrc, /removeAttribute\('data-railgrid-subagent'\)/)
  assert.match(markdownSrc, /classList\.remove\('k-ai-subagent-link'\)/)
  assert.match(markdownSrc, /rewriteConversationLinks/)
  assert.match(markdownSrc, /wrapScrollableTables/)

  const cssSrc = await readFile(path.join(here, 'agent-ui.css'), 'utf8')
  const cardIdx = cssSrc.indexOf('.k-ai-launcher__card {')
  const indentedIdx = cssSrc.indexOf('.k-ai-launcher__card--indented {')
  assert.ok(cardIdx >= 0 && indentedIdx > cardIdx, '.k-ai-launcher__card--indented must follow .k-ai-launcher__card')
  const paletteIdx = cssSrc.indexOf('.k-ai-launcher--palette {')
  assert.ok(paletteIdx > indentedIdx, '.k-ai-launcher--palette must follow base launcher rules')
  const paletteCss = cssSrc.slice(paletteIdx, cssSrc.indexOf('.k-model-collection {'))
  assert.doesNotMatch(paletteCss, /border-radius:\s*9999px/, 'palette launcher must use sharp Violet Circuit radii, never pills')
  assert.match(paletteCss, /--color-accent-glow/)
  assert.match(paletteCss, /prefers-reduced-motion:\s*reduce/)
  const launcherVueSrc = await readFile(path.join(here, 'AIWorkbenchLauncher.vue'), 'utf8')
  assert.match(launcherVueSrc, /'cards' \| 'rows' \| 'palette'/)
  assert.match(launcherVueSrc, /\$slots\['search-actions'\]/)
  assert.match(launcherVueSrc, /backLabel\?: string/)
  assert.match(launcherVueSrc, /role="isPalette \? 'combobox' : undefined"|:role="isPalette \? 'combobox' : undefined"/)
  assert.match(launcherVueSrc, /:role="isPalette \? 'listbox' : undefined"/)
  assert.match(launcherVueSrc, /:role="isPalette \? 'option' : undefined"/)
  assert.match(launcherVueSrc, /k-ai-search k-ai-launcher__search/)
  assert.match(launcherVueSrc, /\.k-ai-launcher__search-actions, \.k-ai-launcher__back, \.k-ai-launcher__search-clear/)
  assert.match(launcherVueSrc, /v-if="isPalette && showKeyboardHints" class="k-ai-launcher__footer"/)
  assert.match(launcherVueSrc, /showKeyboardHints: false/)
  assert.doesNotMatch(launcherVueSrc, /@mouseenter=.*activeIndex/)
  assert.match(launcherVueSrc, /if \(props\.canDismiss\)/)
  assert.match(launcherVueSrc, /v-if="flatItems\.length"/)
  assert.match(cssSrc, /\.k-ai-launcher\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);[^}]*min-width:\s*0;/)
  assert.match(cssSrc, /\.k-ai-launcher__list\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);[^}]*min-width:\s*0;/)
  assert.match(cssSrc, /\.k-ai-launcher__section\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);[^}]*min-width:\s*0;/)
  assert.match(cssSrc, /\.k-ai-launcher__copy\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);[^}]*min-width:\s*0;/)
  assert.match(cssSrc, /\.k-ai-launcher__card\s*\{[^}]*min-width:\s*0;[^}]*max-width:\s*100%;/)
  assert.match(cssSrc, /\.k-ai-launcher__empty\s*\{[^}]*overflow-wrap:\s*anywhere;/)
  assert.match(cssSrc, /\.k-ai-launcher__search-row\s*\{[^}]*flex-wrap:\s*nowrap;/)
  assert.doesNotMatch(cssSrc, /\.k-ai-launcher__search-row\s*\{[^}]*flex-wrap:\s*wrap;/)
  assert.match(cssSrc, /@container ai-workbench-pane \(max-width: 520px\)\s*\{\s*\.k-ai-launcher--palette \.k-ai-launcher__search-actions \.k-ai-launcher__configure-btn\s*\{[^}]*width:\s*36px;[^}]*min-width:\s*36px;[^}]*padding:\s*0;\s*\}\s*\.k-ai-launcher--palette \.k-ai-launcher__search-actions \.k-ai-launcher__configure-icon\s*\{\s*display:\s*block;\s*\}\s*\.k-ai-launcher--palette \.k-ai-launcher__search-actions \.k-ai-launcher__configure-label,\s*\.k-ai-launcher--palette \.k-ai-launcher__search-actions \.k-ai-launcher__configure-arrow\s*\{\s*display:\s*none;\s*\}\s*\}/)
  assert.match(cssSrc, /@media \(hover: none\), \(any-pointer: coarse\)[\s\S]*?@container ai-workbench-pane \(max-width: 520px\)\s*\{\s*\.k-ai-launcher--palette \.k-ai-launcher__search-actions \.k-ai-launcher__configure-btn\s*\{[^}]*width:\s*44px;[^}]*min-width:\s*44px;/)
  assert.match(cssSrc, /\.k-ai-launcher__search > input::-webkit-search-cancel-button/)
  assert.match(cssSrc, /\.k-ai-prose \.k-ai-table-scroll\s*\{/)
  assert.match(cssSrc, /\.k-ai-prose img\s*\{\s*max-width:\s*100%;/)
})

test('reducer normalizes multi-turn alias IDs, clears stale error/inferred, and nests cross-turn grandchildren', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s-multi')
  // Turn 1 fails with an error and inferred: true, under ID toolu_1 and conversationID conv-1.
  reducer.applyEvent(state, {
    sessionID: 's-multi', seq: 1, turnID: 't1', itemID: 'sa-t1-toolu1', type: 'item.completed', createdAt: '2026-12-16T00:00:01Z',
    data: {
      item: {
        cluster: 'c1', sessionID: 's-multi', seq: 1, id: 'sa-t1-toolu1', turnID: 't1', type: 'subagent', status: 'failed',
        content: 'timeout', createdAt: '2026-12-16T00:00:01Z', updatedAt: '2026-12-16T00:00:02Z',
        data: { id: 'toolu_1', conversationID: 'conv-1', role: 'Researcher', status: 'failed', error: 'timeout', inferred: true },
      },
    },
  })
  // Turn 2 resumes via SendMessage using new alias ID toolu_2 and conversationID conv-1, succeeding cleanly.
  reducer.applyEvent(state, {
    sessionID: 's-multi', seq: 2, turnID: 't2', itemID: 'sa-t2-toolu2', type: 'item.completed', createdAt: '2026-12-16T00:00:03Z',
    data: {
      item: {
        cluster: 'c1', sessionID: 's-multi', seq: 2, id: 'sa-t2-toolu2', turnID: 't2', type: 'subagent', status: 'completed',
        content: 'Recovered', createdAt: '2026-12-16T00:00:03Z', updatedAt: '2026-12-16T00:00:04Z',
        data: { id: 'toolu_2', conversationID: 'conv-1', role: 'Subagent', status: 'completed', final: 'Recovered' },
      },
    },
  })
  // Grandchild spawned inside Turn 2 references alias ID toolu_2 as parentSubagentID.
  reducer.applyEvent(state, {
    sessionID: 's-multi', seq: 3, turnID: 't2', itemID: 'sa-t2-grand', type: 'item.completed', createdAt: '2026-12-16T00:00:04Z',
    data: {
      item: {
        cluster: 'c1', sessionID: 's-multi', seq: 3, id: 'sa-t2-grand', turnID: 't2', type: 'subagent', status: 'completed',
        content: 'Sub ok', createdAt: '2026-12-16T00:00:04Z', updatedAt: '2026-12-16T00:00:05Z',
        data: { id: 'grand-1', parentSubagentID: 'toolu_2', role: 'Child Worker', status: 'completed', final: 'Sub ok' },
      },
    },
  })

  const subs = reducer.subagentsOf(state)
  assert.equal(subs.length, 2)
  assert.equal(subs[0].id, 'toolu_1')
  assert.equal(subs[0].status, 'completed')
  assert.equal(subs[0].error, undefined, 'stale error from Turn 1 must be cleared on Turn 2')
  assert.equal(subs[0].inferred, undefined, 'stale inferred flag from Turn 1 must be cleared on Turn 2')
  assert.equal(subs[1].parentSubagentID, 'toolu_1', 'grandchild parentSubagentID must normalize to canonical toolu_1')

  const messages = reducer.project(state)
  const turn2Assistant = messages.filter(m => m.role === 'assistant')[1]
  assert.ok(turn2Assistant)
  assert.equal(turn2Assistant.progress.trace.length, 1, 'grandchild must not leak into Turn 2 root trace')
  assert.equal(turn2Assistant.progress.trace[0].subagent.id, 'toolu_1', 'Turn 2 row must click-target canonical toolu_1')
})

test('reducer unwraps Claude hand-back trailers and merges multi-turn subagents cleanly', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const cleaned = reducer.cleanSubagentFinal(
    `<tools-used-before-summary>Bash</tools-used-before-summary>\n  \n[Subagent hand-back] The text below is the final report of a subagent this session delegated to. The report follows:\n  I'm a subagent, and \`date -u\` printed: Wed Dec 16 02:13:14 UTC 2026.\nagentId: a9a2e3eb862e76305 (use SendMessage with to: 'a9a2e3eb862e76305')\n<usage>subagent_tokens: 10907\ntool_uses: 1\nduration_ms: 2183</usage>`,
  )
  assert.equal(cleaned.text, "I'm a subagent, and `date -u` printed: Wed Dec 16 02:13:14 UTC 2026.")
  assert.equal(cleaned.conversationID, 'a9a2e3eb862e76305')
  assert.equal(cleaned.durationMS, 2183)

  const state = reducer.emptyChatState('s2')
  reducer.applyEvent(state, {
    sessionID: 's2', seq: 1, turnID: 't1', itemID: 'sa-t1-toolu1', type: 'item.completed', createdAt: '2026-12-16T02:13:13Z',
    data: {
      item: {
        cluster: 'c1', sessionID: 's2', seq: 1, id: 'sa-t1-toolu1', turnID: 't1', type: 'subagent', status: 'completed',
        createdAt: '2026-12-16T02:13:13Z', updatedAt: '2026-12-16T02:13:15Z',
        data: {
          id: 'toolu1', role: 'Prove subagent spawning', agentType: 'general-purpose', status: 'completed',
          prompt: 'Run date', durationMs: 2194,
          steps: [{ id: 'b1', kind: 'tool', name: 'Bash', status: 'completed', result: 'Wed' }],
          final: `<tools-used-before-summary>Bash</tools-used-before-summary>\n[Subagent hand-back] The report follows:\n  I ran date.\nagentId: a9a2e3eb862e76305\n<usage>duration_ms: 2183</usage>`,
        },
      },
    },
  })
  reducer.applyEvent(state, {
    sessionID: 's2', seq: 2, turnID: 't2', itemID: 'sa-t2-toolu1', type: 'item.completed', createdAt: '2026-12-16T02:13:43Z',
    data: {
      item: {
        cluster: 'c1', sessionID: 's2', seq: 2, id: 'sa-t2-toolu1', turnID: 't2', type: 'subagent', status: 'completed',
        createdAt: '2026-12-16T02:13:43Z', updatedAt: '2026-12-16T02:13:57Z',
        data: {
          id: 'toolu1', role: 'Subagent', status: 'completed', inferred: true, durationMs: 13500,
          steps: [{ id: 'b2', kind: 'tool', name: 'Bash', status: 'completed', result: 'README.md' }],
          final: 'Railgrid is an open-source control plane.',
        },
      },
    },
  })

  const subs = reducer.subagentsOf(state)
  assert.equal(subs.length, 1)
  assert.equal(subs[0].role, 'Prove subagent spawning')
  assert.equal(subs[0].agentType, 'general-purpose')
  assert.equal(subs[0].conversationID, 'a9a2e3eb862e76305')
  assert.equal(subs[0].steps.length, 2)
  assert.equal(subs[0].turns.length, 2)
  assert.equal(subs[0].turns[0].final, 'I ran date.')
  assert.equal(subs[0].turns[1].final, 'Railgrid is an open-source control plane.')
  assert.equal(subs[0].durationMS, 15694)

  const messages = reducer.project(state)
  const turn2Assistant = messages.filter(m => m.role === 'assistant')[1]
  assert.ok(turn2Assistant)
  assert.equal(turn2Assistant.progress.trace[0].kind, 'subagent')
  assert.equal(turn2Assistant.progress.trace[0].subagent.role, 'Prove subagent spawning')
  assert.equal(turn2Assistant.progress.trace[0].subagent.agentType, 'general-purpose')
})

test('projectTurn preserves full alias set across Turn 3+ without leaking grandchildren or splitting rows', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s3')
  // Turn 1 starts toolu_1 with conv-1.
  reducer.applyEvent(state, {
    sessionID: 's3', seq: 1, turnID: 't1', itemID: 'sa-t1-toolu1', type: 'item.completed', createdAt: '2026-12-16T00:00:01Z',
    data: { item: { cluster: 'c1', sessionID: 's3', seq: 1, id: 'sa-t1-toolu1', turnID: 't1', type: 'subagent', status: 'completed', data: { id: 'toolu_1', conversationID: 'conv-1', role: 'Planner', status: 'completed' } } },
  })
  // Turn 2 resumes via alias toolu_2 (same conv-1).
  reducer.applyEvent(state, {
    sessionID: 's3', seq: 2, turnID: 't2', itemID: 'sa-t2-toolu2', type: 'item.completed', createdAt: '2026-12-16T00:00:02Z',
    data: { item: { cluster: 'c1', sessionID: 's3', seq: 2, id: 'sa-t2-toolu2', turnID: 't2', type: 'subagent', status: 'completed', data: { id: 'toolu_2', conversationID: 'conv-1', role: 'Subagent', status: 'completed' } } },
  })
  // Turn 3 has an in_progress item using alias toolu_2 without conversationID yet, plus a grandchild pointing to parent toolu_2.
  reducer.applyEvent(state, {
    sessionID: 's3', seq: 3, turnID: 't3', itemID: 'sa-t3-toolu2', type: 'item.started', createdAt: '2026-12-16T00:00:03Z',
    data: { item: { cluster: 'c1', sessionID: 's3', seq: 3, id: 'sa-t3-toolu2', turnID: 't3', type: 'subagent', status: 'in_progress', data: { id: 'toolu_2', role: 'Subagent', status: 'running' } } },
  })
  reducer.applyEvent(state, {
    sessionID: 's3', seq: 4, turnID: 't3', itemID: 'sa-t3-grand', type: 'item.completed', createdAt: '2026-12-16T00:00:04Z',
    data: { item: { cluster: 'c1', sessionID: 's3', seq: 4, id: 'sa-t3-grand', turnID: 't3', type: 'subagent', status: 'completed', data: { id: 'grand-3', parentSubagentID: 'toolu_2', role: 'Nested', status: 'completed' } } },
  })

  const messages = reducer.project(state)
  const turn3Assistant = messages.filter(m => m.role === 'assistant')[2]
  assert.ok(turn3Assistant)
  assert.equal(turn3Assistant.progress.trace.length, 1, 'grandchild referencing Turn 2 alias must not leak into Turn 3 root trace')
  assert.equal(turn3Assistant.progress.trace[0].subagent.id, 'toolu_1', 'Turn 3 alias row must normalize to canonical toolu_1')
  assert.equal(turn3Assistant.progress.trace[0].subagent.role, 'Planner')
})

test('projects reasoning items and subagent reasoning steps into trace without polluting final text', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s-reason')
  reducer.applyEvent(state, {
    sessionID: 's-reason', seq: 1, turnID: 't1', itemID: 'r-1', type: 'item.completed', createdAt: '2026-12-20T01:00:01Z',
    data: { item: { cluster: 'c1', sessionID: 's-reason', seq: 1, id: 'r-1', turnID: 't1', type: 'reasoning', role: 'assistant', status: 'completed', content: 'Checking the branch first.' } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-reason', seq: 2, turnID: 't1', itemID: 'sa-1', type: 'item.completed', createdAt: '2026-12-20T01:00:02Z',
    data: { item: { cluster: 'c1', sessionID: 's-reason', seq: 2, id: 'sa-1', turnID: 't1', type: 'subagent', status: 'completed', data: { id: 'sub-r', role: 'Scout', status: 'completed', steps: [{ id: 'st-r', kind: 'reasoning', text: 'Scanning files' }] } } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-reason', seq: 3, turnID: 't1', itemID: 'm-1', type: 'item.completed', createdAt: '2026-12-20T01:00:03Z',
    data: { item: { cluster: 'c1', sessionID: 's-reason', seq: 3, id: 'm-1', turnID: 't1', type: 'agent_message', role: 'assistant', status: 'completed', content: 'All set.' } },
  })
  const messages = reducer.project(state)
  const assistant = messages.find(m => m.role === 'assistant')
  assert.ok(assistant)
  assert.equal(assistant.content, 'All set.')
  assert.equal(assistant.progress.trace[0].kind, 'reasoning')
  assert.equal(assistant.progress.trace[0].content, 'Checking the branch first.')
  assert.equal(assistant.progress.trace[1].kind, 'subagent')
  assert.equal(assistant.progress.trace[1].subagent.steps[0].kind, 'reasoning')
  assert.equal(assistant.progress.trace[1].subagent.steps[0].text, 'Scanning files')
  assert.equal(assistant.progress.trace[1].subagent.final, undefined)
})

test('reasoning item settles preceding commentary message in chronological order', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s-order')
  reducer.applyEvent(state, {
    sessionID: 's-order', seq: 1, turnID: 't1', itemID: 'm-pre', type: 'item.completed', createdAt: '2026-12-20T01:00:01Z',
    data: { item: { cluster: 'c1', sessionID: 's-order', seq: 1, id: 'm-pre', turnID: 't1', type: 'agent_message', role: 'assistant', status: 'completed', content: 'First commentary.' } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-order', seq: 2, turnID: 't1', itemID: 'r-mid', type: 'item.completed', createdAt: '2026-12-20T01:00:02Z',
    data: { item: { cluster: 'c1', sessionID: 's-order', seq: 2, id: 'r-mid', turnID: 't1', type: 'reasoning', role: 'assistant', status: 'completed', content: 'Second thought.' } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-order', seq: 3, turnID: 't1', itemID: 'm-final', type: 'item.completed', createdAt: '2026-12-20T01:00:03Z',
    data: { item: { cluster: 'c1', sessionID: 's-order', seq: 3, id: 'm-final', turnID: 't1', type: 'agent_message', role: 'assistant', status: 'completed', content: 'Final answer.' } },
  })
  const messages = reducer.project(state)
  const assistant = messages.find(m => m.role === 'assistant')
  assert.ok(assistant)
  assert.equal(assistant.content, 'Final answer.')
  assert.deepEqual(assistant.progress.trace.map(b => [b.kind, b.content]), [
    ['commentary', 'First commentary.'],
    ['reasoning', 'Second thought.'],
  ])
})

test('ephemeral seq 0 reasoning orders via afterSeq, synthesizes on late-join delta, leaves cursors untouched, and settles on turn end', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s-eph')
  reducer.applyEvent(state, {
    sessionID: 's-eph', seq: 1, turnID: 't1', type: 'turn.started', createdAt: '2026-12-20T01:00:00Z',
    data: { turn: { id: 't1', sessionID: 's-eph', actor: 'alice', status: 'running', createdAt: '2026-12-20T01:00:00Z' } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-eph', seq: 2, turnID: 't1', itemID: 'u1', type: 'item.completed', createdAt: '2026-12-20T01:00:01Z',
    data: { item: { sessionID: 's-eph', seq: 1, id: 'u1', turnID: 't1', type: 'user_message', role: 'user', status: 'completed', content: 'Run check' } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-eph', seq: 3, turnID: 't1', itemID: 'tc1', type: 'item.completed', createdAt: '2026-12-20T01:00:03Z',
    data: { item: { sessionID: 's-eph', seq: 2, id: 'tc1', turnID: 't1', type: 'tool_call', status: 'completed', content: 'ok', data: { callID: 'c1', name: 'read_file' } } },
  })
  // Reasoning arrives with afterSeq: 1 so it belongs between u1 (seq 1) and tc1 (seq 2).
  reducer.applyEvent(state, {
    sessionID: 's-eph', seq: 0, turnID: 't1', itemID: 'r1', type: 'item.started', createdAt: '2026-12-20T01:00:02Z',
    data: { item: { sessionID: 's-eph', seq: 0, id: 'r1', turnID: 't1', type: 'reasoning', role: 'assistant', status: 'in_progress', content: '', data: { afterSeq: 1 } } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-eph', seq: 0, turnID: 't1', itemID: 'r1', type: 'item.delta', createdAt: '2026-12-20T01:00:02Z',
    data: { delta: 'Before tool', type: 'reasoning', afterSeq: 1 },
  })
  // Late-join reasoning delta with no prior item.started synthesizes an in_progress item.
  reducer.applyEvent(state, {
    sessionID: 's-eph', seq: 0, turnID: 't1', itemID: 'r2', type: 'item.delta', createdAt: '2026-12-20T01:00:04Z',
    data: { delta: 'After tool', type: 'reasoning', afterSeq: 2 },
  })

  assert.equal(state.lastSeq, 3)
  assert.equal(reducer.oldestItemSeq(state), 1)
  let assistant = reducer.project(state).find(m => m.role === 'assistant')
  assert.deepEqual(assistant.progress.trace.map(b => b.kind), ['reasoning', 'tool', 'reasoning'])
  assert.equal(assistant.progress.trace[0].content, 'Before tool')
  assert.equal(assistant.progress.trace[0].pending, true)
  assert.equal(assistant.progress.trace[2].content, 'After tool')
  assert.equal(assistant.progress.trace[2].pending, true)

  // Turn completes without ephemeral item.completed arriving -> pending clears.
  reducer.applyEvent(state, {
    sessionID: 's-eph', seq: 4, turnID: 't1', type: 'turn.completed', createdAt: '2026-12-20T01:00:05Z',
    data: { turn: { id: 't1', sessionID: 's-eph', actor: 'alice', status: 'completed', createdAt: '2026-12-20T01:00:00Z' } },
  })
  assistant = reducer.project(state).find(m => m.role === 'assistant')
  assert.equal(assistant.progress.trace[0].pending, undefined)
  assert.equal(assistant.progress.trace[2].pending, undefined)

  // Late ephemeral item.started and item.delta after turn completion are ignored.
  reducer.applyEvent(state, {
    sessionID: 's-eph', seq: 0, turnID: 't1', itemID: 'r-late-start', type: 'item.started', createdAt: '2026-12-20T01:00:06Z',
    data: { item: { sessionID: 's-eph', seq: 0, id: 'r-late-start', turnID: 't1', type: 'reasoning', role: 'assistant', status: 'in_progress', content: 'late' } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-eph', seq: 0, turnID: 't1', itemID: 'r-late-delta', type: 'item.delta', createdAt: '2026-12-20T01:00:06Z',
    data: { delta: 'late delta', type: 'reasoning', afterSeq: 2 },
  })
  assert.equal(state.items.has('r-late-start'), false)
  assert.equal(state.items.has('r-late-delta'), false)
})

test('applyTurn settles ephemeral reasoning and resumed-turn afterSeq places reasoning in second segment', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s-eph-resume')
  reducer.applyTurn(state, { id: 't1', sessionID: 's-eph-resume', actor: 'alice', status: 'running', createdAt: '2026-12-20T01:00:00Z' })
  reducer.applyEvent(state, {
    sessionID: 's-eph-resume', seq: 1, turnID: 't1', itemID: 'u1', type: 'item.completed', createdAt: '2026-12-20T01:00:01Z',
    data: { item: { sessionID: 's-eph-resume', seq: 1, id: 'u1', turnID: 't1', type: 'user_message', role: 'user', status: 'completed', content: 'Start' } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-eph-resume', seq: 2, turnID: 't1', itemID: 'q1', type: 'item.completed', createdAt: '2026-12-20T01:00:02Z',
    data: { item: { sessionID: 's-eph-resume', seq: 2, id: 'q1', turnID: 't1', type: 'input', status: 'completed', content: 'Pick?', data: { id: 'req1', sessionID: 's-eph-resume', turnID: 't1', kind: 'input', state: 'resolved', prompt: 'Pick?', response: { answer: 'A' }, createdAt: '2026-12-20T01:00:02Z' } } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-eph-resume', seq: 0, turnID: 't1', itemID: 'r-after-q', type: 'item.delta', createdAt: '2026-12-20T01:00:03Z',
    data: { delta: 'Using option A', type: 'reasoning', afterSeq: 2 },
  })

  let projected = reducer.project(state)
  assert.equal(projected.length, 3) // user, resolved question reply, post-question assistant (empty pre-question segment omitted)
  assert.equal(projected[1].questionPrompt, 'Pick?')
  assert.equal(projected[2].progress.trace[0].content, 'Using option A')
  assert.equal(projected[2].progress.trace[0].pending, true)

  reducer.applyTurn(state, { id: 't1', sessionID: 's-eph-resume', actor: 'alice', status: 'completed', createdAt: '2026-12-20T01:00:00Z' })
  projected = reducer.project(state)
  assert.equal(projected[2].progress.trace[0].pending, undefined)
})

test('ephemeral subagent_reasoning deltas merge at afterStepID, append/replace, ignore settled subagents/terminal turns, and preserve cursors', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s-sub-eph')
  reducer.applyEvent(state, {
    sessionID: 's-sub-eph', seq: 1, turnID: 't1', type: 'turn.started', createdAt: '2026-12-20T01:00:00Z',
    data: { turn: { id: 't1', sessionID: 's-sub-eph', actor: 'alice', status: 'running', createdAt: '2026-12-20T01:00:00Z' } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-sub-eph', seq: 2, turnID: 't1', itemID: 'sa-t1-sub1', type: 'item.started', createdAt: '2026-12-20T01:00:01Z',
    data: { item: { sessionID: 's-sub-eph', seq: 1, id: 'sa-t1-sub1', turnID: 't1', type: 'subagent', status: 'in_progress', data: { id: 'sub1', role: 'Scout', status: 'running', steps: [{ id: 'st-t1', kind: 'tool', name: 'read_file', status: 'completed' }, { id: 'st-m1', kind: 'message', text: 'Done.' }] } } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-sub-eph', seq: 0, turnID: 't1', itemID: 'sa-t1-sub1', type: 'item.delta', createdAt: '2026-12-20T01:00:02Z',
    data: { type: 'subagent_reasoning', stepID: 'st-r0', afterStepID: '', delta: 'Plan first' },
  })
  reducer.applyEvent(state, {
    sessionID: 's-sub-eph', seq: 0, turnID: 't1', itemID: 'sa-t1-sub1', type: 'item.delta', createdAt: '2026-12-20T01:00:03Z',
    data: { type: 'subagent_reasoning', stepID: 'st-r1', afterStepID: 'st-t1', delta: 'Check ' },
  })
  reducer.applyEvent(state, {
    sessionID: 's-sub-eph', seq: 0, turnID: 't1', itemID: 'sa-t1-sub1', type: 'item.delta', createdAt: '2026-12-20T01:00:04Z',
    data: { type: 'subagent_reasoning', stepID: 'st-r1', afterStepID: 'st-t1', delta: 'results' },
  })
  reducer.applyEvent(state, {
    sessionID: 's-sub-eph', seq: 0, turnID: 't1', itemID: 'sa-t1-sub1', type: 'item.delta', createdAt: '2026-12-20T01:00:05Z',
    data: { type: 'subagent_reasoning', stepID: 'st-r0', afterStepID: '', delta: 'Revised plan', replace: true },
  })

  assert.equal(state.lastSeq, 2)
  assert.equal(reducer.oldestItemSeq(state), 1)
  const subs = reducer.subagentsOf(state)
  assert.equal(subs.length, 1)
  assert.deepEqual(subs[0].steps.map(s => [s.id, s.kind, s.text ?? s.name]), [
    ['st-r0', 'reasoning', 'Revised plan'],
    ['st-t1', 'tool', 'read_file'],
    ['st-r1', 'reasoning', 'Check results'],
    ['st-m1', 'message', 'Done.'],
  ])
  const projected = reducer.project(state).find(m => m.role === 'assistant')
  assert.equal(projected.progress.trace[0].subagent.steps.length, 4)

  // Settled subagent ignores subsequent ephemeral subagent_reasoning deltas.
  reducer.applyEvent(state, {
    sessionID: 's-sub-eph', seq: 3, turnID: 't1', itemID: 'sa-t1-sub1', type: 'item.completed', createdAt: '2026-12-20T01:00:06Z',
    data: { item: { sessionID: 's-sub-eph', seq: 1, id: 'sa-t1-sub1', turnID: 't1', type: 'subagent', status: 'completed', data: { id: 'sub1', role: 'Scout', status: 'completed', steps: [{ id: 'st-t1', kind: 'tool', name: 'read_file', status: 'completed' }, { id: 'st-m1', kind: 'message', text: 'Done.' }] } } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-sub-eph', seq: 0, turnID: 't1', itemID: 'sa-t1-sub1', type: 'item.delta', createdAt: '2026-12-20T01:00:07Z',
    data: { type: 'subagent_reasoning', stepID: 'st-r2', afterStepID: 'st-m1', delta: 'too late' },
  })
  assert.equal(reducer.subagentsOf(state)[0].steps.some(s => s.id === 'st-r2'), false)

  // Terminal turn ignores deltas even if subagent item isn't settled locally.
  reducer.applyEvent(state, {
    sessionID: 's-sub-eph', seq: 4, turnID: 't1', type: 'turn.completed', createdAt: '2026-12-20T01:00:08Z',
    data: { turn: { id: 't1', sessionID: 's-sub-eph', actor: 'alice', status: 'completed', createdAt: '2026-12-20T01:00:00Z' } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-sub-eph', seq: 0, turnID: 't1', itemID: 'sa-t1-sub2', type: 'item.delta', createdAt: '2026-12-20T01:00:09Z',
    data: { type: 'subagent_reasoning', stepID: 'st-r3', afterStepID: '', delta: 'after turn' },
  })
  assert.equal(state.ephemeralSubagentReasoning.has('sa-t1-sub2'), false)
})

test('dedupeRenderUI drops redundant receipt-less render_ui ACP rows when a ui receipt exists', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s-ui-dedupe')
  reducer.applyEvent(state, {
    sessionID: 's-ui-dedupe', seq: 1, turnID: 't1', itemID: 'tc-acp', type: 'item.completed', createdAt: '2026-12-20T01:00:01Z',
    data: { item: { cluster: 'c1', sessionID: 's-ui-dedupe', seq: 1, id: 'tc-acp', turnID: 't1', type: 'tool_call', status: 'completed', content: 'ok', data: { name: 'mcp__platform__render_ui', arguments: '{}' } } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-ui-dedupe', seq: 2, turnID: 't1', itemID: 'tc-receipt', type: 'item.completed', createdAt: '2026-12-20T01:00:02Z',
    data: { item: { cluster: 'c1', sessionID: 's-ui-dedupe', seq: 2, id: 'tc-receipt', turnID: 't1', type: 'tool_call', status: 'completed', content: 'rendered', data: { name: 'render_ui', arguments: '{}', ui: { id: 'demo', title: 'Demo', html: '<div>hi</div>', placement: 'inline' } } } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-ui-dedupe', seq: 3, turnID: 't1', itemID: 'tc-failed', type: 'item.completed', createdAt: '2026-12-20T01:00:03Z',
    data: { item: { cluster: 'c1', sessionID: 's-ui-dedupe', seq: 3, id: 'tc-failed', turnID: 't1', type: 'tool_call', status: 'failed', content: 'bad html', data: { name: 'platform: render_ui', arguments: '{}' } } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-ui-dedupe', seq: 4, turnID: 't1', itemID: 'tc-pending', type: 'item.started', createdAt: '2026-12-20T01:00:04Z',
    data: { item: { cluster: 'c1', sessionID: 's-ui-dedupe', seq: 4, id: 'tc-pending', turnID: 't1', type: 'tool_call', status: 'in_progress', content: '', data: { name: 'Run render_ui', arguments: '{}' } } },
  })
  const messages = reducer.project(state)
  const assistant = messages.find(m => m.role === 'assistant')
  assert.ok(assistant)
  assert.deepEqual(assistant.tools.map(t => t.id), ['tc-receipt', 'tc-failed', 'tc-pending'])
  assert.deepEqual(assistant.progress.trace.filter(e => e.kind === 'tool').map(e => e.tool.id), ['tc-receipt', 'tc-failed', 'tc-pending'])
})

test('dedupeRenderUI preserves unmatched widget ids, cancelled calls, and non-platform render_ui', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s-ui-dedupe-strict')
  reducer.applyEvent(state, {
    sessionID: 's-ui-dedupe-strict', seq: 1, turnID: 't1', itemID: 'tc-a', type: 'item.completed', createdAt: '2026-12-20T01:00:01Z',
    data: { item: { cluster: 'c1', sessionID: 's-ui-dedupe-strict', seq: 1, id: 'tc-a', turnID: 't1', type: 'tool_call', status: 'completed', content: 'ok', data: { name: 'platform: render_ui', arguments: JSON.stringify({ id: 'a' }) } } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-ui-dedupe-strict', seq: 2, turnID: 't1', itemID: 'tc-a-receipt', type: 'item.completed', createdAt: '2026-12-20T01:00:02Z',
    data: { item: { cluster: 'c1', sessionID: 's-ui-dedupe-strict', seq: 2, id: 'tc-a-receipt', turnID: 't1', type: 'tool_call', status: 'completed', content: 'rendered', data: { name: 'render_ui', arguments: '{}', ui: { id: 'a', title: 'A', html: '<div>a</div>', placement: 'inline' } } } },
  })
  // Widget "b" has no live receipt event yet -> must NOT be dropped just because "a" exists.
  reducer.applyEvent(state, {
    sessionID: 's-ui-dedupe-strict', seq: 3, turnID: 't1', itemID: 'tc-b-no-receipt', type: 'item.completed', createdAt: '2026-12-20T01:00:03Z',
    data: { item: { cluster: 'c1', sessionID: 's-ui-dedupe-strict', seq: 3, id: 'tc-b-no-receipt', turnID: 't1', type: 'tool_call', status: 'completed', content: 'ok', data: { name: 'mcp__platform__render_ui', arguments: JSON.stringify({ id: 'b' }) } } },
  })
  // Cancelled call -> must be preserved.
  reducer.applyEvent(state, {
    sessionID: 's-ui-dedupe-strict', seq: 4, turnID: 't1', itemID: 'tc-cancelled', type: 'item.completed', createdAt: '2026-12-20T01:00:04Z',
    data: { item: { cluster: 'c1', sessionID: 's-ui-dedupe-strict', seq: 4, id: 'tc-cancelled', turnID: 't1', type: 'tool_call', status: 'cancelled', content: 'stopped', data: { name: 'render_ui', arguments: '{}' } } },
  })
  // Another MCP server's render_ui -> must be preserved.
  reducer.applyEvent(state, {
    sessionID: 's-ui-dedupe-strict', seq: 5, turnID: 't1', itemID: 'tc-other-server', type: 'item.completed', createdAt: '2026-12-20T01:00:05Z',
    data: { item: { cluster: 'c1', sessionID: 's-ui-dedupe-strict', seq: 5, id: 'tc-other-server', turnID: 't1', type: 'tool_call', status: 'completed', content: 'ok', data: { name: 'other__render_ui', arguments: '{}' } } },
  })
  const messages = reducer.project(state)
  const assistant = messages.find(m => m.role === 'assistant')
  assert.ok(assistant)
  assert.deepEqual(assistant.tools.map(t => t.id), ['tc-a-receipt', 'tc-b-no-receipt', 'tc-cancelled', 'tc-other-server'])
})

test('dedupeRenderUI unwraps outer envelope arguments.id and normalizes widget id', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s-ui-dedupe-env')
  reducer.applyEvent(state, {
    sessionID: 's-ui-dedupe-env', seq: 1, turnID: 't1', itemID: 'tc-env', type: 'item.completed', createdAt: '2026-12-20T01:00:01Z',
    data: { item: { cluster: 'c1', sessionID: 's-ui-dedupe-env', seq: 1, id: 'tc-env', turnID: 't1', type: 'tool_call', status: 'completed', content: 'ok', data: { name: 'platform: render_ui', arguments: JSON.stringify({ id: 'call_outer_123', arguments: { id: 'My Widget' } }) } } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-ui-dedupe-env', seq: 2, turnID: 't1', itemID: 'tc-env-receipt', type: 'item.completed', createdAt: '2026-12-20T01:00:02Z',
    data: { item: { cluster: 'c1', sessionID: 's-ui-dedupe-env', seq: 2, id: 'tc-env-receipt', turnID: 't1', type: 'tool_call', status: 'completed', content: 'rendered', data: { name: 'render_ui', arguments: '{}', ui: { id: 'my-widget', title: 'My Widget', html: '<div>ok</div>', placement: 'inline' } } } },
  })
  const messages = reducer.project(state)
  const assistant = messages.find(m => m.role === 'assistant')
  assert.ok(assistant)
  assert.deepEqual(assistant.tools.map(t => t.id), ['tc-env-receipt'])
})

test('dedupeRenderUI handles Antigravity MCP Tool render_ui envelope and ignores other servers', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s-ui-dedupe-agy')
  reducer.applyEvent(state, {
    sessionID: 's-ui-dedupe-agy', seq: 1, turnID: 't1', itemID: 'tc-agy-platform', type: 'item.completed', createdAt: '2026-12-20T01:00:01Z',
    data: { item: { cluster: 'c1', sessionID: 's-ui-dedupe-agy', seq: 1, id: 'tc-agy-platform', turnID: 't1', type: 'tool_call', status: 'completed', content: 'ok', data: { name: 'MCP Tool render_ui', arguments: JSON.stringify({ ServerName: 'platform', ToolName: 'render_ui', Arguments: { id: 'smoke-antigravity' } }) } } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-ui-dedupe-agy', seq: 2, turnID: 't1', itemID: 'tc-agy-other', type: 'item.completed', createdAt: '2026-12-20T01:00:02Z',
    data: { item: { cluster: 'c1', sessionID: 's-ui-dedupe-agy', seq: 2, id: 'tc-agy-other', turnID: 't1', type: 'tool_call', status: 'completed', content: 'ok', data: { name: 'MCP Tool render_ui', arguments: JSON.stringify({ ServerName: 'other', ToolName: 'render_ui', Arguments: { id: 'smoke-antigravity' } }) } } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-ui-dedupe-agy', seq: 3, turnID: 't1', itemID: 'tc-agy-receipt', type: 'item.completed', createdAt: '2026-12-20T01:00:03Z',
    data: { item: { cluster: 'c1', sessionID: 's-ui-dedupe-agy', seq: 3, id: 'tc-agy-receipt', turnID: 't1', type: 'tool_call', status: 'completed', content: 'rendered', data: { name: 'render_ui', arguments: '{}', ui: { id: 'smoke-antigravity', title: 'Smoke antigravity', html: '<div>ok</div>', placement: 'inline' } } } },
  })
  const messages = reducer.project(state)
  const assistant = messages.find(m => m.role === 'assistant')
  assert.ok(assistant)
  assert.deepEqual(assistant.tools.map(t => t.id), ['tc-agy-other', 'tc-agy-receipt'])
})

test('annotationsOf projects valid preview annotations and mergeOptimistic preserves them', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const view = await load('thread/view.ts', { '../composer': composer, '../conversation': conversation, './reducer': reducer })
  const state = reducer.emptyChatState('s-ann-1')
  const valid = {
    id: 'ann-1',
    projectName: 'demo-app',
    comment: 'Change color',
    documentID: 'doc-1',
    pagePath: '/todos',
    viewport: { width: 1280, height: 720 },
    target: { tag: 'button', locator: '#add', locatorStrategy: 'css' },
    attachmentID: 'att-1',
  }
  reducer.applyEvent(state, {
    sessionID: 's-ann-1', seq: 1, turnID: 't1', itemID: 'u-1', type: 'item.completed', createdAt: '2026-12-24T00:00:01Z',
    data: {
      item: {
        cluster: 'c1', sessionID: 's-ann-1', seq: 1, id: 'u-1', turnID: 't1', type: 'user_message', status: 'completed',
        content: 'Address my preview annotations.',
        data: {
          attachments: ['att-1'],
          annotations: [valid, valid, { id: 'bad', comment: '', pagePath: '//evil', viewport: { width: 1, height: 1 }, target: {} }],
        },
      },
    },
  })
  const messages = reducer.project(state)
  const userMsg = messages.find(m => m.role === 'user')
  assert.ok(userMsg)
  assert.equal(userMsg.annotations?.length, 1)
  assert.equal(userMsg.annotations[0].id, 'ann-1')
  assert.equal(userMsg.annotations[0].projectName, 'demo-app')
  assert.equal(userMsg.annotations[0].attachmentID, 'att-1')

  const merged = view.mergeOptimistic(messages, [{
    id: 'u-opt',
    content: 'Address my preview annotations.',
    createdAt: '2026-12-24T00:00:02Z',
    turnID: 't2',
    annotations: [valid],
  }])
  const optMsg = merged.find(m => m.id === 'u-opt')
  assert.ok(optMsg)
  assert.equal(optMsg.annotations?.[0]?.id, 'ann-1')
})

test('project splits steered messages chronologically and keeps late steers before the turn conclusion', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s-steer')
  const turnBase = { id: 't1', sessionID: 's-steer', actor: 'alice', status: 'completed', createdAt: '2026-12-25T10:00:00Z', workedMS: 1200, usage: { inputTokens: 12, outputTokens: 8, usdMicros: 50 } }
  reducer.applyEvent(state, {
    sessionID: 's-steer', seq: 1, turnID: 't1', type: 'turn.started', createdAt: '2026-12-25T10:00:00Z',
    data: { turn: { ...turnBase, status: 'running', workedMS: undefined, usage: undefined } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-steer', seq: 2, turnID: 't1', itemID: 'in-1', type: 'item.completed', createdAt: '2026-12-25T10:00:01Z',
    data: { item: { sessionID: 's-steer', seq: 1, id: 'in-1', turnID: 't1', type: 'user_message', status: 'completed', content: 'Check service', createdAt: '2026-12-25T10:00:01Z', updatedAt: '2026-12-25T10:00:01Z' } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-steer', seq: 3, turnID: 't1', itemID: 'tc-1', type: 'item.completed', createdAt: '2026-12-25T10:00:02Z',
    data: { item: { sessionID: 's-steer', seq: 2, id: 'tc-1', turnID: 't1', type: 'tool_call', status: 'completed', content: 'ok', data: { callID: 'c1', name: 'inspect' }, createdAt: '2026-12-25T10:00:02Z', updatedAt: '2026-12-25T10:00:02Z' } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-steer', seq: 4, turnID: 't1', itemID: 'st-1', type: 'turn.steered', createdAt: '2026-12-25T10:00:03Z',
    data: { item: { sessionID: 's-steer', seq: 3, id: 'st-1', turnID: 't1', type: 'user_message', status: 'completed', content: 'Focus on errors', data: { steer: true }, createdAt: '2026-12-25T10:00:03Z', updatedAt: '2026-12-25T10:00:03Z' } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-steer', seq: 5, turnID: 't1', itemID: 'm-final', type: 'item.completed', createdAt: '2026-12-25T10:00:04Z',
    data: { item: { sessionID: 's-steer', seq: 4, id: 'm-final', turnID: 't1', type: 'agent_message', status: 'completed', phase: 'final', content: 'No errors found.', createdAt: '2026-12-25T10:00:04Z', updatedAt: '2026-12-25T10:00:04Z' } },
  })
  reducer.applyEvent(state, {
    sessionID: 's-steer', seq: 6, turnID: 't1', type: 'turn.completed', createdAt: '2026-12-25T10:00:05Z',
    data: { turn: turnBase },
  })
  assert.deepEqual(
    reducer.project(state).map(m => [m.role, m.content, Boolean(m.steer)]),
    [
      ['user', 'Check service', false],
      ['assistant', '', false],
      ['user', 'Focus on errors', true],
      ['assistant', 'No errors found.', false],
    ],
  )

  const lateState = reducer.emptyChatState('s-steer-late')
  reducer.applyEvent(lateState, {
    sessionID: 's-steer-late', seq: 1, turnID: 't2', type: 'turn.completed', createdAt: '2026-12-25T10:01:05Z',
    data: { turn: { ...turnBase, id: 't2', sessionID: 's-steer-late' } },
  })
  reducer.applyEvent(lateState, {
    sessionID: 's-steer-late', seq: 2, turnID: 't2', itemID: 'in-2', type: 'item.completed', createdAt: '2026-12-25T10:01:01Z',
    data: { item: { sessionID: 's-steer-late', seq: 1, id: 'in-2', turnID: 't2', type: 'user_message', status: 'completed', content: 'Start', createdAt: '2026-12-25T10:01:01Z', updatedAt: '2026-12-25T10:01:01Z' } },
  })
  reducer.applyEvent(lateState, {
    sessionID: 's-steer-late', seq: 3, turnID: 't2', itemID: 'm-2', type: 'item.completed', createdAt: '2026-12-25T10:01:02Z',
    data: { item: { sessionID: 's-steer-late', seq: 2, id: 'm-2', turnID: 't2', type: 'agent_message', status: 'completed', phase: 'final', content: 'Done.', createdAt: '2026-12-25T10:01:02Z', updatedAt: '2026-12-25T10:01:02Z' } },
  })
  reducer.applyEvent(lateState, {
    sessionID: 's-steer-late', seq: 4, turnID: 't2', itemID: 'st-2', type: 'turn.steered', createdAt: '2026-12-25T10:01:03Z',
    data: { item: { sessionID: 's-steer-late', seq: 3, id: 'st-2', turnID: 't2', type: 'user_message', status: 'completed', content: 'Late steer', data: { steer: true }, createdAt: '2026-12-25T10:01:03Z', updatedAt: '2026-12-25T10:01:03Z' } },
  })
  reducer.applyEvent(lateState, {
    sessionID: 's-steer-late', seq: 5, turnID: 't2', itemID: 'r-blank', type: 'item.completed', createdAt: '2026-12-25T10:01:04Z',
    data: { item: { sessionID: 's-steer-late', seq: 4, id: 'r-blank', turnID: 't2', type: 'reasoning', status: 'completed', content: '   \n', createdAt: '2026-12-25T10:01:04Z', updatedAt: '2026-12-25T10:01:04Z' } },
  })
  reducer.applyEvent(lateState, {
    sessionID: 's-steer-late', seq: 6, turnID: 't2', itemID: 'ap-canceled', type: 'item.completed', createdAt: '2026-12-25T10:01:04Z',
    data: { item: { sessionID: 's-steer-late', seq: 5, id: 'ap-canceled', turnID: 't2', type: 'approval', status: 'completed', data: { id: 'req-c', sessionID: 's-steer-late', turnID: 't2', kind: 'approval', state: 'canceled', createdAt: '2026-12-25T10:01:04Z' }, createdAt: '2026-12-25T10:01:04Z', updatedAt: '2026-12-25T10:01:04Z' } },
  })
  const lateMessages = reducer.project(lateState)
  assert.deepEqual(
    lateMessages.map(m => [m.role, m.content, Boolean(m.steer)]),
    [
      ['user', 'Start', false],
      ['user', 'Late steer', true],
      ['assistant', 'Done.', false],
    ],
  )
  assert.equal(lateMessages[2].progress.durationMS, 1200)

  for (const status of ['pending', 'running', 'waiting', 'stopping']) {
    assert.equal(conversation.isAITurnProgressActive(status), true, `expected ${status} to be active`)
  }
  for (const status of ['completed', 'failed', 'interrupted', 'aborted', undefined]) {
    assert.equal(conversation.isAITurnProgressActive(status), false, `expected ${status} to be inactive`)
  }

  const activeSteerState = reducer.emptyChatState('s-steer-active')
  reducer.applyEvent(activeSteerState, {
    sessionID: 's-steer-active', seq: 1, turnID: 't3', type: 'turn.started', createdAt: '2026-12-25T10:02:00Z',
    data: { turn: { ...turnBase, id: 't3', sessionID: 's-steer-active', status: 'running', workedMS: undefined, usage: undefined } },
  })
  reducer.applyEvent(activeSteerState, {
    sessionID: 's-steer-active', seq: 2, turnID: 't3', itemID: 'in-3', type: 'item.completed', createdAt: '2026-12-25T10:02:01Z',
    data: { item: { sessionID: 's-steer-active', seq: 1, id: 'in-3', turnID: 't3', type: 'user_message', status: 'completed', content: 'Run checks', createdAt: '2026-12-25T10:02:01Z', updatedAt: '2026-12-25T10:02:01Z' } },
  })
  reducer.applyEvent(activeSteerState, {
    sessionID: 's-steer-active', seq: 3, turnID: 't3', itemID: 'tc-3', type: 'item.started', createdAt: '2026-12-25T10:02:02Z',
    data: { item: { sessionID: 's-steer-active', seq: 2, id: 'tc-3', turnID: 't3', type: 'tool_call', status: 'in_progress', data: { callID: 'c3', name: 'run_cmd' }, createdAt: '2026-12-25T10:02:02Z', updatedAt: '2026-12-25T10:02:02Z' } },
  })
  reducer.applyEvent(activeSteerState, {
    sessionID: 's-steer-active', seq: 4, turnID: 't3', itemID: 'st-3', type: 'turn.steered', createdAt: '2026-12-25T10:02:03Z',
    data: { item: { sessionID: 's-steer-active', seq: 3, id: 'st-3', turnID: 't3', type: 'user_message', status: 'completed', content: 'Also check lint', data: { steer: true }, createdAt: '2026-12-25T10:02:03Z', updatedAt: '2026-12-25T10:02:03Z' } },
  })
  const activeSteerMessages = reducer.project(activeSteerState)
  assert.deepEqual(
    activeSteerMessages.map(m => [m.role, Boolean(m.steer)]),
    [
      ['user', false],
      ['assistant', false],
      ['user', true],
    ],
  )
  assert.equal(activeSteerMessages[1].streaming, true)
  assert.equal(activeSteerMessages[1].progress.status, 'running')

  // Post-steer update_focus meta tool suppresses an empty trailing Working segment.
  reducer.applyEvent(activeSteerState, {
    sessionID: 's-steer-active', seq: 5, turnID: 't3', itemID: 'tc-focus', type: 'item.completed', createdAt: '2026-12-25T10:02:04Z',
    data: { item: { sessionID: 's-steer-active', seq: 4, id: 'tc-focus', turnID: 't3', type: 'tool_call', status: 'completed', data: { callID: 'cf', name: 'update_focus', arguments: JSON.stringify({ focus: 'Checking lint' }) }, createdAt: '2026-12-25T10:02:04Z', updatedAt: '2026-12-25T10:02:04Z' } },
  })
  const afterMetaSteer = reducer.project(activeSteerState)
  assert.deepEqual(
    afterMetaSteer.map(m => [m.role, Boolean(m.steer)]),
    [
      ['user', false],
      ['assistant', false],
      ['user', true],
    ],
  )
  assert.equal(afterMetaSteer.filter(m => m.role === 'assistant' && conversation.isAITurnProgressActive(m.progress?.status)).length, 1)
  assert.equal(afterMetaSteer[1].progress.focus, 'Checking lint')

  // Once visible post-steer work arrives while the pre-steer tool is still pending,
  // only the trailing segment stays active and the earlier segment sets turnActive: true.
  reducer.applyEvent(activeSteerState, {
    sessionID: 's-steer-active', seq: 6, turnID: 't3', itemID: 'tc-post', type: 'item.started', createdAt: '2026-12-25T10:02:05Z',
    data: { item: { sessionID: 's-steer-active', seq: 5, id: 'tc-post', turnID: 't3', type: 'tool_call', status: 'in_progress', data: { callID: 'cp', name: 'run_lint' }, createdAt: '2026-12-25T10:02:05Z', updatedAt: '2026-12-25T10:02:05Z' } },
  })
  const afterPostSteer = reducer.project(activeSteerState)
  assert.equal(afterPostSteer.filter(m => m.role === 'assistant' && conversation.isAITurnProgressActive(m.progress?.status)).length, 1)
  assert.equal(afterPostSteer[1].streaming, false)
  assert.equal(afterPostSteer[1].progress.status, 'completed')
  assert.equal(afterPostSteer[1].progress.turnActive, true)
  assert.equal(afterPostSteer[1].progress.startedAt, undefined)
  assert.equal(afterPostSteer[1].progress.focus, undefined)
  assert.equal(afterPostSteer[3].streaming, true)
  assert.equal(afterPostSteer[3].progress.status, 'running')
})

test('AIConversationRail and AgentThreadWorkspace surface waiting-question icon with accent dot', async () => {
  const [railSrc, workspaceSrc, cssSrc] = await Promise.all([
    readFile(path.join(here, 'AIConversationRail.vue'), 'utf8'),
    readFile(path.join(here, 'AgentThreadWorkspace.vue'), 'utf8'),
    readFile(path.join(here, 'agent-ui.css'), 'utf8'),
  ])

  assert.match(railSrc, /\bCircleHelp\b/, 'AIConversationRail must import and render CircleHelp')
  assert.match(railSrc, /'is-waiting-question': thread\.status === 'waiting-question'/)
  assert.match(railSrc, /thread\.status !== 'active' && thread\.status !== 'waiting-question'/, 'unread dot must be suppressed while waiting on a question')
  assert.match(railSrc, /v-else-if="thread\.status === 'waiting-question'"/)
  assert.match(railSrc, /k-ai-conversation-rail__item-question-dot/)
  assert.match(railSrc, /data-testid="conversation-rail-question-icon"/)

  assert.match(workspaceSrc, /activeRequestKindForTurn\(liveTurn, props\.thread\.pendingRequests\.value\)/)
  assert.match(workspaceSrc, /isWaitingOnQuestion\(turnStatus, requestKind\)/)
  assert.match(workspaceSrc, /isWaitingQuestion \? 'waiting-question' : isTurnActive \? 'active' : undefined/)

  assert.match(cssSrc, /\.k-ai-conversation-rail__item-question\s*\{/)
  assert.match(cssSrc, /\.k-ai-conversation-rail__item-question-dot\s*\{/)
  assert.match(cssSrc, /\.k-ai-conversation-rail__item\.is-waiting-question\s+\.k-ai-conversation-rail__item-select/)
})

test('activeRequestKindForTurn, isWaitingOnQuestion, and AgentThreadWorkspace railThreads resolve waiting state accurately', async () => {
  const [{ computed, ref }, types, workspaceSrc] = await Promise.all([
    import('vue'),
    load('thread/types.ts', {}),
    readFile(path.join(here, 'AgentThreadWorkspace.vue'), 'utf8'),
  ])

  const { activeRequestKindForTurn, isWaitingOnQuestion } = types

  assert.equal(activeRequestKindForTurn(null, [{ turnID: 't1', kind: 'input' }]), undefined)
  assert.equal(activeRequestKindForTurn(undefined, [{ turnID: 't1', kind: 'input' }]), undefined)
  assert.equal(activeRequestKindForTurn({ id: 't1', status: 'running' }, [{ turnID: 't1', kind: 'input' }]), undefined)
  assert.equal(activeRequestKindForTurn({ id: 't1', status: 'queued' }, [{ turnID: 't1', kind: 'input' }]), undefined)
  assert.equal(activeRequestKindForTurn({ id: 't1', status: 'completed' }, [{ turnID: 't1', kind: 'input' }]), undefined)
  assert.equal(activeRequestKindForTurn({ id: 't1', status: 'waiting' }, []), undefined)
  assert.equal(activeRequestKindForTurn({ id: 't1', status: 'waiting' }, [{ turnID: 't1', kind: 'input' }]), 'input')
  assert.equal(
    activeRequestKindForTurn(
      { id: 't2', status: 'waiting' },
      [{ turnID: 't1', kind: 'input' }, { turnID: 't2', kind: 'approval' }],
    ),
    'approval',
  )
  assert.equal(
    activeRequestKindForTurn(
      { id: 't2', status: 'waiting' },
      [{ turnID: 't2', kind: 'input' }, { turnID: 't2', kind: 'approval' }],
    ),
    'approval',
  )
  assert.equal(
    activeRequestKindForTurn(
      { id: 't2', status: 'waiting' },
      [{ turnID: 't1', kind: 'input' }],
    ),
    'input',
  )

  assert.equal(isWaitingOnQuestion('waiting', 'input'), true)
  assert.equal(isWaitingOnQuestion('waiting', 'approval'), false)
  assert.equal(isWaitingOnQuestion('waiting', undefined), false)
  assert.equal(isWaitingOnQuestion('running', 'input'), false)
  assert.equal(isWaitingOnQuestion(undefined, 'input'), false)

  const railThreadsMatch = workspaceSrc.match(/const railThreads = computed[\s\S]*?\n\)\n/)
  assert.ok(railThreadsMatch, 'failed to extract railThreads computed from AgentThreadWorkspace.vue')
  const { outputText } = ts.transpileModule(railThreadsMatch[0], {
    compilerOptions: { target: ts.ScriptTarget.ES2022 },
  })
  const sessions = ref([
    { id: 's-current', title: 'Current', createdAt: '', updatedAt: '', activeTurnStatus: 'running' },
    { id: 's-bg-q', title: 'BG Question', createdAt: '', updatedAt: '', activeTurnStatus: 'waiting', activeRequestKind: 'input' },
    { id: 's-bg-a', title: 'BG Approval', createdAt: '', updatedAt: '', activeTurnStatus: 'waiting', activeRequestKind: 'approval' },
    { id: 's-bg-r', title: 'BG Running', createdAt: '', updatedAt: '', activeTurnStatus: 'running' },
    { id: 's-bg-i', title: 'BG Idle', createdAt: '', updatedAt: '' },
  ])
  const sessionID = ref('s-current')
  const loading = ref(false)
  const error = ref('')
  const activeTurn = ref({ id: 't-cur', status: 'waiting' })
  const pendingRequests = ref([
    { turnID: 't-old', kind: 'input' },
    { turnID: 't-cur', kind: 'approval' },
  ])
  const props = { thread: { sessions, sessionID, loading, error, activeTurn, pendingRequests } }
  const railThreads = new Function(
    'computed', 'props', 'sessionDisplayTitle', 'activeRequestKindForTurn', 'isWaitingOnQuestion',
    `${outputText}\nreturn railThreads`,
  )(computed, props, s => s.title || s.id, activeRequestKindForTurn, isWaitingOnQuestion)

  const statusById = () => Object.fromEntries(railThreads.value.map(item => [item.id, item.status]))

  assert.deepEqual(statusById(), {
    's-current': 'active',
    's-bg-q': 'waiting-question',
    's-bg-a': 'active',
    's-bg-r': 'active',
    's-bg-i': undefined,
  })

  pendingRequests.value = [
    { turnID: 't-old', kind: 'approval' },
    { turnID: 't-cur', kind: 'input' },
  ]
  assert.equal(statusById()['s-current'], 'waiting-question')

  // While loading, fall back to session summary fields instead of stale live turn/pending state.
  loading.value = true
  sessions.value = sessions.value.map(s =>
    s.id === 's-current' ? { ...s, activeTurnStatus: 'waiting', activeRequestKind: 'input' } : s,
  )
  activeTurn.value = { id: 't-cur', status: 'waiting' }
  pendingRequests.value = [{ turnID: 't-cur', kind: 'approval' }]
  assert.equal(statusById()['s-current'], 'waiting-question')
})

test('mobile bottom sheet, dvh, touch launcher focus guard, and modal Tab traps are wired', async () => {
  const sheetSrc = await readFile(path.join(here, 'AIMobileSheet.vue'), 'utf8')
  const agentUICss = await readFile(path.join(here, 'agent-ui.css'), 'utf8')
  const launcherSrc = await readFile(path.join(here, 'AIWorkbenchLauncher.vue'), 'utf8')
  const branchesSrc = await readFile(path.join(here, 'ConfigureBranchesModal.vue'), 'utf8')
  const localProjectSrc = await readFile(path.join(here, 'LocalProjectModal.vue'), 'utf8')
  const composerSrc = await readFile(path.join(here, 'AIConversationComposer.vue'), 'utf8')
  const tabsSrc = await readFile(path.join(here, 'AIWorkbenchTabs.vue'), 'utf8')

  assert.match(sheetSrc, /class="k-ai-mobile-sheet k-ai-mobile-sheet--framed"/)
  assert.match(sheetSrc, /role="dialog"/)
  assert.match(sheetSrc, /trapTabInContainer/)
  assert.match(sheetSrc, /isEscapeDismissEvent\(event\)/)
  assert.match(agentUICss, /\.k-ai-mobile-sheet\s*\{[\s\S]*overflow-y:\s*auto;/)
  assert.match(agentUICss, /\.k-ai-mobile-sheet--framed\s*\{\s*overflow:\s*hidden;/)
  assert.match(agentUICss, /100dvh/)
  assert.match(launcherSrc, /isTouchOrMobileViewport\(\)/)
  assert.match(launcherSrc, /!props\.autoFocus \|\| !props\.active \|\| !props\.showSearch \|\| isTouchOrMobileViewport\(\)/)
  assert.match(branchesSrc, /<ModalDialog\b/)
  assert.match(localProjectSrc, /<ModalDialog\b/)
  assert.match(composerSrc, /removeBtn\.tabIndex = -1/)
  assert.doesNotMatch(composerSrc, /removeBtn\.textContent = '×'/)
  assert.match(tabsSrc, /role="list"/)
  assert.match(tabsSrc, /handleMobileClose/)
})

test('splitSearchHighlights splits token-prefix and punctuation matches safely, and AIConversationRail renders snippets', async () => {
  const ai = await load('ai.ts')
  assert.deepEqual(ai.splitSearchHighlights('Updated PR #1446 (commit 3a8cdb01b).', '144 3a8cd'), [
    { text: 'Updated PR #', match: false },
    { text: '144', match: true },
    { text: '6 (commit ', match: false },
    { text: '3a8cd', match: true },
    { text: 'b01b).', match: false },
  ])
  assert.deepEqual(ai.splitSearchHighlights('Wait what???', '???'), [
    { text: 'Wait what', match: false },
    { text: '???', match: true },
  ])
  assert.deepEqual(ai.splitSearchHighlights('Nothing here', ''), [
    { text: 'Nothing here', match: false },
  ])
  assert.deepEqual(ai.splitSearchHighlights('<b>tag</b> 1446', '1446'), [
    { text: '<b>tag</b> ', match: false },
    { text: '1446', match: true },
  ])

  const railSrc = await readFile(path.join(here, 'AIConversationRail.vue'), 'utf8')
  assert.match(railSrc, /'search-change'/)
  assert.match(railSrc, /splitSearchHighlights/)
  assert.match(railSrc, /k-ai-conversation-rail__item-snippet/)
  assert.match(railSrc, /labels\.searching/)

  const workspaceSrc = await readFile(path.join(here, 'AgentThreadWorkspace.vue'), 'utf8')
  assert.match(workspaceSrc, /@search-change="handleRailSearchChange"/)
  assert.match(workspaceSrc, /searchSessions\(/)
})

test('useTurnWorkDuration avoids clock skew on live transitions while seeding reloads from runningSince', async () => {
  const { computed, effectScope, nextTick, ref, shallowRef, watch } = await import('vue')
  const { useTurnWorkDuration } = await load('turn-work-duration.ts', {
    './clock': { useReactiveNow: () => ref(Date.now()) },
    vue: { computed, shallowRef, watch },
  })

  const now = Date.now()
  // (a) Live transition pending -> running with a skewed server runningSince (60s behind client clock)
  // must stay client-monotonic and NOT jump by 60s.
  const liveTurn = ref({
    id: 't-live',
    status: 'pending',
    measuredMs: 0,
    runningSince: undefined,
  })
  const scopeA = effectScope()
  try {
    const durationA = scopeA.run(() => useTurnWorkDuration(() => liveTurn.value))
    assert.equal(durationA.value, undefined)
    liveTurn.value = {
      id: 't-live',
      status: 'running',
      measuredMs: 0,
      runningSince: new Date(now - 60_000).toISOString(),
    }
    await nextTick()
    assert.equal(durationA.value, undefined, 'skewed runningSince on same-turn transition must not inflate elapsed duration')
  } finally {
    scopeA.stop()
  }

  // (b) Fresh mount (e.g. page reload) onto an already-running turn seeds elapsed duration from measuredMs + (now - runningSince).
  const scopeB = effectScope()
  try {
    const reloadedTurn = ref({
      id: 't-reloaded',
      status: 'running',
      measuredMs: 5_000,
      runningSince: new Date(now - 12_000).toISOString(),
    })
    const durationB = scopeB.run(() => useTurnWorkDuration(() => reloadedTurn.value))
    assert.ok(durationB.value >= 16_500 && durationB.value <= 20_000, `expected seeded duration ~17s, got ${durationB.value}`)
  } finally {
    scopeB.stop()
  }
})

test('sessionFreshness compares RFC3339Nano timestamps chronologically and merges sessions monotonically', async () => {
  assert.ok(sessionFreshness.compareTimestamps('2026-12-26T01:27:32.5Z', '2026-12-26T01:27:32Z') > 0)
  assert.ok(sessionFreshness.compareTimestampsDesc('2026-12-26T01:27:32.5Z', '2026-12-26T01:27:32Z') < 0)
  assert.ok(sessionFreshness.compareTimestamps('2026-12-26T01:27:32.0000002Z', '2026-12-26T01:27:32.0000001Z') > 0)
  assert.equal(sessionFreshness.compareTimestamps('2026-12-26T02:27:32+01:00', '2026-12-26T01:27:32Z'), 0)

  const fresh = {
    id: 's1', createdBy: 'u1', visibility: 'private', title: 'Fresh',
    eventSeq: 10, itemSeq: 4, createdAt: '2026-12-26T01:00:00Z', updatedAt: '2026-12-26T01:27:32.5Z',
  }
  const stale = {
    id: 's1', createdBy: 'u1', visibility: 'private', title: 'Stale',
    eventSeq: 4, itemSeq: 2, activeTurnID: 't1', activeTurnStatus: 'running',
    createdAt: '2026-12-26T01:00:00Z', updatedAt: '2026-12-26T01:27:32Z',
  }

  // Merging stale onto fresh preserves fresh metadata and counters.
  const kept = sessionFreshness.mergeSessionMonotonic(fresh, stale)
  assert.equal(kept.updatedAt, fresh.updatedAt)
  assert.equal(kept.eventSeq, 10)
  assert.equal(kept.itemSeq, 4)
  assert.equal(kept.title, 'Fresh')
  assert.equal(kept.activeTurnID, undefined)

  // Merging fresh onto stale with replaceActiveTurn clears stale running state.
  const hydrated = sessionFreshness.mergeSessionMonotonic(stale, fresh, { replaceActiveTurn: true })
  assert.equal(hydrated.updatedAt, fresh.updatedAt)
  assert.equal(hydrated.eventSeq, 10)
  assert.equal(hydrated.itemSeq, 4)
  assert.equal(hydrated.title, 'Fresh')
  assert.equal(hydrated.activeTurnID, undefined)
  assert.equal(hydrated.activeTurnStatus, undefined)

  // Optimistic row stamped by a fast client clock (eventSeq === 0, itemSeq === 0)
  // must never block server metadata or poison subsequent merges with client clock skew.
  const optimisticFastClock = {
    id: 's-opt', createdBy: 'u1', visibility: 'private',
    eventSeq: 0, itemSeq: 0,
    createdAt: '2026-12-26T02:01:00Z', updatedAt: '2026-12-26T02:01:00Z',
  }
  const serverInitialZero = {
    id: 's-opt', createdBy: 'u1', visibility: 'shared', title: 'Created on server',
    activeTurnID: 't-1', activeTurnStatus: 'running',
    eventSeq: 0, itemSeq: 0,
    createdAt: '2026-12-26T02:00:00Z', updatedAt: '2026-12-26T02:00:00Z',
  }
  const mergedZero = sessionFreshness.mergeSessionMonotonic(optimisticFastClock, serverInitialZero)
  assert.equal(mergedZero.visibility, 'shared')
  assert.equal(mergedZero.title, 'Created on server')
  assert.equal(mergedZero.activeTurnID, 't-1')
  assert.equal(mergedZero.activeTurnStatus, 'running')

  const serverProgressed = {
    id: 's-opt', createdBy: 'u1', visibility: 'shared', title: 'Server running',
    activeTurnID: 't-1', activeTurnStatus: 'running',
    eventSeq: 1, itemSeq: 1,
    createdAt: '2026-12-26T02:00:00Z', updatedAt: '2026-12-26T02:00:01Z',
  }
  const mergedProgressed = sessionFreshness.mergeSessionMonotonic(optimisticFastClock, serverProgressed)
  assert.equal(mergedProgressed.visibility, 'shared')
  assert.equal(mergedProgressed.title, 'Server running')
  assert.equal(mergedProgressed.activeTurnID, 't-1')
  assert.equal(mergedProgressed.activeTurnStatus, 'running')
  assert.equal(mergedProgressed.eventSeq, 1)
  assert.equal(mergedProgressed.itemSeq, 1)
  assert.equal(mergedProgressed.updatedAt, '2026-12-26T02:00:01Z')
  assert.equal(sessionFreshness.pickFresherSession(optimisticFastClock, serverProgressed)?.eventSeq, 1)

  // Reducer advances session.updatedAt and eventSeq on new events without regressing.
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s1')
  reducer.applySnapshot(state, { session: stale, turns: [], items: [], requests: [], eventSeq: 4 })
  reducer.applyEvent(state, {
    sessionID: 's1', seq: 5, turnID: 't2', type: 'turn.completed',
    createdAt: '2026-12-26T01:27:32.5Z',
    data: { turn: { id: 't2', sessionID: 's1', actor: 'u1', status: 'completed', createdAt: '2026-12-26T01:27:32Z' } },
  })
  assert.equal(state.session.updatedAt, '2026-12-26T01:27:32.5Z')
  assert.equal(state.session.eventSeq, 5)
  assert.equal(state.sessionMetadataVersion ?? 0, 0)
})

test('settleMessages retains phase: final across trailing tool calls and skips suppressed meta-tools', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })

  // 1. Persisted final answer with lower seq than a trailing tool_call stays as assistant.content.
  const s1 = reducer.emptyChatState('s-final-before-tool')
  reducer.applyTurn(s1, { id: 't1', sessionID: 's-final-before-tool', actor: 'alice', status: 'completed', createdAt: '2026-12-25T10:00:00Z' })
  reducer.applyItems(s1, [
    { sessionID: 's-final-before-tool', seq: 1, id: 'u1', turnID: 't1', type: 'user_message', role: 'user', status: 'completed', content: 'ship it', createdAt: '2026-12-25T10:00:01Z' },
    { sessionID: 's-final-before-tool', seq: 2, id: 'm1', turnID: 't1', type: 'agent_message', role: 'assistant', status: 'completed', phase: 'final', content: 'Opened PR #1464.', createdAt: '2026-12-25T10:00:02Z' },
    { sessionID: 's-final-before-tool', seq: 3, id: 'tc1', turnID: 't1', type: 'tool_call', role: 'assistant', status: 'completed', content: 'ok', data: { callID: 'c1', name: 'Commit, push, and create GitHub PR' }, createdAt: '2026-12-25T10:00:03Z' },
  ])
  const a1 = reducer.project(s1).find(m => m.role === 'assistant')
  assert.equal(a1.content, 'Opened PR #1464.')
  assert.deepEqual(a1.progress.trace.map(b => b.kind), ['tool'])
  assert.equal(a1.tools.length, 1)

  // 2. Unphased and commentary messages before a tool_call still demote to trace commentary.
  const s2 = reducer.emptyChatState('s-commentary')
  reducer.applyTurn(s2, { id: 't1', sessionID: 's-commentary', actor: 'alice', status: 'completed', createdAt: '2026-12-25T10:00:00Z' })
  reducer.applyItems(s2, [
    { sessionID: 's-commentary', seq: 1, id: 'm1', turnID: 't1', type: 'agent_message', role: 'assistant', status: 'completed', content: 'Checking first.', createdAt: '2026-12-25T10:00:01Z' },
    { sessionID: 's-commentary', seq: 2, id: 'm2', turnID: 't1', type: 'agent_message', role: 'assistant', status: 'completed', phase: 'commentary', content: 'Running tool.', createdAt: '2026-12-25T10:00:02Z' },
    { sessionID: 's-commentary', seq: 3, id: 'tc1', turnID: 't1', type: 'tool_call', role: 'assistant', status: 'completed', content: 'ok', data: { callID: 'c1', name: 'run' }, createdAt: '2026-12-25T10:00:03Z' },
  ])
  const a2 = reducer.project(s2).find(m => m.role === 'assistant')
  assert.equal(a2.content, '')
  assert.deepEqual(a2.progress.trace.map(b => [b.kind, b.content]), [
    ['commentary', 'Checking first.'],
    ['commentary', 'Running tool.'],
    ['tool', undefined],
  ])

  // 3. A newer final message after a tool_call promotes the newer answer and moves the earlier one to commentary.
  const s3 = reducer.emptyChatState('s-two-finals')
  reducer.applyTurn(s3, { id: 't1', sessionID: 's-two-finals', actor: 'alice', status: 'completed', createdAt: '2026-12-25T10:00:00Z' })
  reducer.applyItems(s3, [
    { sessionID: 's-two-finals', seq: 1, id: 'm1', turnID: 't1', type: 'agent_message', role: 'assistant', status: 'completed', phase: 'final', content: 'Old summary.', createdAt: '2026-12-25T10:00:01Z' },
    { sessionID: 's-two-finals', seq: 2, id: 'tc1', turnID: 't1', type: 'tool_call', role: 'assistant', status: 'completed', content: 'ok', data: { callID: 'c1', name: 'run' }, createdAt: '2026-12-25T10:00:02Z' },
    { sessionID: 's-two-finals', seq: 3, id: 'm2', turnID: 't1', type: 'agent_message', role: 'assistant', status: 'completed', phase: 'final', content: 'New summary.', createdAt: '2026-12-25T10:00:03Z' },
  ])
  const a3 = reducer.project(s3).find(m => m.role === 'assistant')
  assert.equal(a3.content, 'New summary.')
  assert.deepEqual(a3.progress.trace.map(b => [b.kind, b.content]), [
    ['tool', undefined],
    ['commentary', 'Old summary.'],
  ])

  // 4. Suppressed meta-tools (update_focus, update_steps) do not demote a preceding unphased/streaming message.
  const s4 = reducer.emptyChatState('s-meta-no-settle')
  reducer.applyTurn(s4, { id: 't1', sessionID: 's-meta-no-settle', actor: 'alice', status: 'running', createdAt: '2026-12-25T10:00:00Z' })
  reducer.applyItems(s4, [
    { sessionID: 's-meta-no-settle', seq: 1, id: 'm1', turnID: 't1', type: 'agent_message', role: 'assistant', status: 'in_progress', content: 'Streaming answer...', createdAt: '2026-12-25T10:00:01Z' },
    { sessionID: 's-meta-no-settle', seq: 2, id: 'tc-f', turnID: 't1', type: 'tool_call', role: 'assistant', status: 'completed', data: { callID: 'c-f', name: 'MCP Tool update_focus', arguments: '{"focus":"Wrapping up"}' }, createdAt: '2026-12-25T10:00:02Z' },
    { sessionID: 's-meta-no-settle', seq: 3, id: 'tc-s', turnID: 't1', type: 'tool_call', role: 'assistant', status: 'completed', data: { callID: 'c-s', name: 'update_steps', arguments: '{}' }, createdAt: '2026-12-25T10:00:03Z' },
  ])
  const a4 = reducer.project(s4).find(m => m.role === 'assistant')
  assert.equal(a4.content, 'Streaming answer...')
  assert.equal(a4.progress.trace.length, 0)
  assert.equal(a4.tools.length, 0)
  assert.equal(a4.progress.focus, 'Wrapping up')
})

test('AIConversationStatus is retired and all active lifecycle states fold into AITurnProgress', async () => {
  const agentThreadSrc = await readFile(path.join(here, 'AgentThread.vue'), 'utf8')
  const agentChatSrc = await readFile(path.resolve(here, '../../../pkg/addons/agents/portal/src/views/AgentChat.vue'), 'utf8')
  const turnProgressSrc = await readFile(path.join(here, 'AITurnProgress.vue'), 'utf8')
  const conversationCss = await readFile(path.join(here, 'conversation.css'), 'utf8')
  const composeScript = await readFile(path.resolve(here, '../../../hack/compose-addon-portal.sh'), 'utf8')

  assert.doesNotMatch(agentThreadSrc, /AIConversationStatus/)
  assert.doesNotMatch(agentChatSrc, /AIConversationStatus/)
  assert.doesNotMatch(composeScript, /AIConversationStatus/)
  assert.doesNotMatch(conversationCss, /k-ai-conversation-status/)
  assert.doesNotMatch(conversationCss, /k-ai-conversation-pulse/)

  // AgentThread renders streaming turns even before tools/text arrive and when showActivity is false.
  assert.match(agentThreadSrc, /function hasAssistantContent\(message: ChatMessage\): boolean[\s\S]*?message\.streaming/)
  assert.match(agentThreadSrc, /v-if="message\.streaming \|\| \(showActivity && message\.tools\.length\)" #progress/)
  assert.match(agentThreadSrc, /:has-details="showActivity \? message\.tools\.length > 0 : false"/)
  assert.match(agentThreadSrc, /:label="progressLabelFor\(message\)"/)
  assert.match(agentThreadSrc, /:status-announcement="progressAnnouncementFor\(message\)"/)
  assert.match(agentThreadSrc, /aiTurnProgressLifecycleOverride/)

  // Shared lifecycle override helper covers stopping, waiting, reconnecting, and focus pulse.
  assert.equal(conversation.isAITurnProgressFocusActive('pending'), true)
  assert.equal(conversation.isAITurnProgressFocusActive('running'), true)
  assert.equal(conversation.isAITurnProgressFocusActive('stopping'), true)
  assert.equal(conversation.isAITurnProgressFocusActive('waiting'), false)
  assert.equal(conversation.isAITurnProgressFocusActive('completed'), false)
  assert.deepEqual(conversation.aiTurnProgressLifecycleOverride('stopping', { reconnecting: true }), { focus: 'Stopping…', announcement: 'Stopping…' })
  assert.deepEqual(conversation.aiTurnProgressLifecycleOverride('running', { reconnecting: true }), { focus: 'Reconnecting…', announcement: 'Reconnecting…' })
  assert.deepEqual(conversation.aiTurnProgressLifecycleOverride('waiting', { waitingOn: 'approval', reconnecting: true }), { label: 'Waiting for approval', focus: '', announcement: 'Waiting for approval' })
  assert.deepEqual(conversation.aiTurnProgressLifecycleOverride('waiting', { waitingOn: 'question' }), { label: 'Waiting for your answer', focus: '', announcement: 'Waiting for your answer' })
  assert.deepEqual(conversation.aiTurnProgressLifecycleOverride('running'), { announcement: '' })
  assert.deepEqual(conversation.aiTurnProgressLifecycleOverride('completed', { reconnecting: true }), { announcement: '' })

  // AgentChat forwards live turn overrides and renders transient Starting… handoff without mutating messages.
  assert.match(agentChatSrc, /:stopping="Boolean\(message\.streaming && composerStopping\)"/)
  assert.match(agentChatSrc, /:reconnecting="Boolean\(message\.streaming && followStatus === 'reconnecting'\)"/)
  assert.match(agentChatSrc, /:waiting-on="message\.streaming \? activeWaitingOn : undefined"/)
  assert.match(agentChatSrc, /v-if="handoffOptimistic && !turn"/)
  assert.match(agentChatSrc, /<AITurnProgress status="pending" focus="Starting…" :has-details="false" status-announcement="Starting…" \/>/)

  // AITurnProgress shimmers focus on pending/running/stopping (not waiting) and announces discrete transitions.
  assert.match(turnProgressSrc, /statusAnnouncement\?: string/)
  assert.match(turnProgressSrc, /const isFocusActive = computed\(\(\) => isAITurnProgressFocusActive\(props\.status\)\)/)
  assert.match(turnProgressSrc, /:class="\{ 'is-running': isFocusActive, 'k-ai-shimmer-text': isFocusActive \}"/)
  assert.match(
    turnProgressSrc,
    /<span v-if="statusAnnouncement" class="k-ai-sr-only" role="status" aria-live="polite" aria-atomic="true">\{\{ statusAnnouncement \}\}<\/span>\s*<span v-else-if="announce" class="k-ai-sr-only" role="status">\{\{ progressLabel \}\}<\/span>/,
  )
})

test('x.agents.pull_requests increments pullRequestsVersion while item.delta does not', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s-pr-ver')
  assert.equal(state.pullRequestsVersion ?? 0, 0)
  reducer.applyEvent(state, { sessionID: 's-pr-ver', seq: 0, turnID: 't1', type: 'item.delta', data: { delta: 'hello' }, createdAt: '2026-12-29T12:00:00Z' })
  assert.equal(state.pullRequestsVersion ?? 0, 0)
  reducer.applyEvent(state, { sessionID: 's-pr-ver', seq: 0, turnID: '', type: 'x.agents.pull_requests', data: {}, createdAt: '2026-12-29T12:00:01Z' })
  assert.equal(state.pullRequestsVersion, 1)
  assert.equal(pullRequests.parsePullRequestURL('https://gitlab.example.com/org/sub/api/-/merge_requests/99'), null)
  assert.equal(pullRequests.parsePullRequestURL('https://gitlab.acme.internal/org/sub/api/-/merge_requests/99\\foo'), null)
  assert.equal(pullRequests.parsePullRequestURL('https://gitlab.acme.internal/org/sub/api/-/merge_requests/99\\'), null)
  assert.equal(pullRequests.parsePullRequestURL('https://gitlab.acme.internal/org/sub/api/-/merge_requests/99')?.key, 'gitlab:gitlab.acme.internal/org/sub/api#99')
})

test('mergeOptimistic keeps user message above Thinking placeholder across applyTurn and item.completed', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const view = await load('thread/view.ts', { '../composer': composer, '../conversation': conversation, './reducer': reducer })
  const state = reducer.emptyChatState('s-opt-order')

  // Turn 1: POST .../turn resolves before user_message arrives.
  const t1 = { id: 't1', sessionID: 's-opt-order', actor: 'alice', status: 'running', createdAt: '2026-12-30T16:00:00Z' }
  reducer.applyTurn(state, t1)
  const pending1 = [{ id: 'opt-1', content: 'First message', createdAt: '2026-12-30T16:00:00Z', turnID: 't1' }]
  const turn1Optimistic = view.mergeOptimistic(reducer.project(state), pending1)
  assert.deepEqual(
    turn1Optimistic.map(m => ({ id: m.id, role: m.role })),
    [{ id: 'opt-1', role: 'user' }, { id: 'turn:t1', role: 'assistant' }],
  )

  // Turn 1 user_message arrives: order stays [user, assistant] with no duplicate.
  reducer.applyEvent(state, {
    sessionID: 's-opt-order', seq: 1, turnID: 't1', itemID: 'in-t1', type: 'item.completed', createdAt: '2026-12-30T16:00:01Z',
    data: { item: { cluster: 'c1', sessionID: 's-opt-order', seq: 1, id: 'in-t1', turnID: 't1', type: 'user_message', status: 'completed', content: 'First message' } },
  })
  const turn1Settled = view.mergeOptimistic(reducer.project(state), pending1)
  assert.deepEqual(
    turn1Settled.map(m => ({ id: m.id, role: m.role })),
    [{ id: 'in-t1', role: 'user' }, { id: 'turn:t1', role: 'assistant' }],
  )

  // Turn 1 completes; Turn 2 starts before its user_message arrives.
  reducer.applyTurn(state, { ...t1, status: 'completed' })
  reducer.applyTurn(state, { id: 't2', sessionID: 's-opt-order', actor: 'alice', status: 'running', createdAt: '2026-12-30T16:01:00Z' })
  const pending2 = [{ id: 'opt-2', content: 'Second message', createdAt: '2026-12-30T16:01:00Z', turnID: 't2' }]
  const turn2Optimistic = view.mergeOptimistic(reducer.project(state), pending2)
  assert.deepEqual(
    turn2Optimistic.map(m => ({ id: m.id, role: m.role })),
    [
      { id: 'in-t1', role: 'user' },
      { id: 'turn:t1', role: 'assistant' },
      { id: 'opt-2', role: 'user' },
      { id: 'turn:t2', role: 'assistant' },
    ],
  )
  assert.equal(turn2Optimistic.find(m => m.id === 'opt-2')?.optimistic, true)
})

test('isOwnMessageAuthor and authorLabel resolve self, directory names, and fallbacks', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const view = await load('thread/view.ts', { '../composer': composer, '../conversation': conversation, './reducer': reducer })
  const me = { id: 'u-1', email: 'Alice@Example.com', rbacIdentity: 'railgrid:alice-id' }
  const directory = [
    { userId: 'u-1', email: 'alice@example.com', displayName: 'Alice A', rbacIdentity: 'railgrid:alice-id' },
    { userId: 'u-2', email: 'bob@example.com', displayName: '  Bob Builder  ', rbacIdentity: 'oidc:bob-sub' },
    { userId: 'u-3', email: 'carol@example.com', displayName: '   ' },
    { userId: 'u-4' },
  ]

  // Optimistic sends are always self.
  assert.equal(view.isOwnMessageAuthor('railgrid:someone-else', me, { visibility: 'shared', optimistic: true }), true)
  assert.equal(view.isOwnMessageAuthor('', null, { visibility: 'shared', optimistic: true }), true)

  // Missing actor is self only in private threads.
  assert.equal(view.isOwnMessageAuthor('', me, { visibility: 'private' }), true)
  assert.equal(view.isOwnMessageAuthor('   ', me, { visibility: 'shared' }), false)
  assert.equal(view.isOwnMessageAuthor(undefined, me), false)

  // Case-insensitive exact and :suffix matching on rbacIdentity, email, and id.
  assert.equal(view.isOwnMessageAuthor('RAILGRID:ALICE-ID', me), true)
  assert.equal(view.isOwnMessageAuthor('oidc:alice@example.com', me), true)
  assert.equal(view.isOwnMessageAuthor('u-1', me), true)
  assert.equal(view.isOwnMessageAuthor('tenant:u-1', me), true)
  assert.equal(view.isOwnMessageAuthor('malice@example.com', me), false)
  assert.equal(view.isOwnMessageAuthor('channel/slack:alice@example.com', me), false)
  assert.equal(view.isOwnMessageAuthor('CHANNEL/slack:u-1', me), false)
  assert.equal(view.isOwnMessageAuthor('system:serviceaccount:default:u-1', me), false)
  assert.equal(view.isOwnMessageAuthor('SYSTEM:serviceaccount:default:alice@example.com', me), false)
  assert.equal(view.isOwnMessageAuthor('channel/slack:alice-id', { id: 'u-1', rbacIdentity: 'channel/slack:alice-id' }), true)
  assert.equal(view.isOwnMessageAuthor('system:serviceaccount:default:u-1', { id: 'u-1', rbacIdentity: 'system:serviceaccount:default:u-1' }), true)
  assert.equal(view.isOwnMessageAuthor('railgrid:bob-sub', { id: '   ', email: '', rbacIdentity: '' }), false)

  // authorLabel returns 'You' for self/empty (except shared empty actor -> 'Unknown sender'), directory displayName/email for others, or formatted actor fallback.
  assert.equal(view.authorLabel('', me, directory), 'You')
  assert.equal(view.authorLabel('', me, directory, { visibility: 'private' }), 'You')
  assert.equal(view.authorLabel('', me, directory, { visibility: 'shared' }), 'Unknown sender')
  assert.equal(view.authorLabel('', me, directory, { visibility: 'shared', optimistic: true }), 'You')
  assert.equal(view.authorLabel('channel/slack:bob@example.com', me, directory, { visibility: 'shared' }), 'channel/slack:bob@example.com')
  assert.equal(view.authorLabel('system:serviceaccount:default:u-1', me, directory, { visibility: 'shared' }), 'system:serviceaccount:default:u-1')
  assert.equal(view.authorLabel('system:serviceaccount:default:u-2', me, directory, { visibility: 'shared' }), 'system:serviceaccount:default:u-2')
  assert.equal(view.authorLabel('oidc:alice@example.com', me, directory), 'You')
  assert.equal(view.authorLabel('railgrid:alice-id', me, directory), 'You')
  assert.equal(view.authorLabel('OIDC:BOB-SUB', me, directory), 'Bob Builder')
  assert.equal(view.authorLabel('oidc:bob@example.com', me, directory), 'Bob Builder')
  assert.equal(view.authorLabel('u-2', me, directory), 'Bob Builder')
  assert.equal(view.authorLabel('railgrid:carol@example.com', me, directory), 'carol@example.com')
  assert.equal(view.authorLabel('u-4', me, directory), 'u-4')
  assert.equal(view.authorLabel('railgrid:Dana', me, directory), 'Dana')
  assert.equal(view.authorLabel('oidc:dave@example.com', me), 'oidc:dave@example.com')
})

test('reducer prefers steered item data.actor over turn.actor', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const state = reducer.emptyChatState('s-steer-actor')
  reducer.applyTurn(state, { id: 't1', sessionID: 's-steer-actor', actor: 'railgrid:alice', status: 'running', createdAt: '2026-12-30T17:00:00Z' })
  reducer.applyItems(state, [
    { sessionID: 's-steer-actor', seq: 1, id: 'u1', turnID: 't1', type: 'user_message', role: 'user', status: 'completed', content: 'Start', createdAt: '2026-12-30T17:00:00Z' },
    { sessionID: 's-steer-actor', seq: 2, id: 's1', turnID: 't1', type: 'user_message', role: 'user', status: 'completed', content: 'Steer by Bob', data: { steer: true, actor: '  railgrid:bob  ' }, createdAt: '2026-12-30T17:00:01Z' },
    { sessionID: 's-steer-actor', seq: 3, id: 's2', turnID: 't1', type: 'user_message', role: 'user', status: 'completed', content: 'Blank steer actor', data: { steer: true, actor: '   ' }, createdAt: '2026-12-30T17:00:02Z' },
  ])
  const users = reducer.project(state).filter(m => m.role === 'user')
  assert.deepEqual(
    users.map(m => ({ id: m.id, steer: Boolean(m.steer), actorID: m.actorID })),
    [
      { id: 'u1', steer: false, actorID: 'railgrid:alice' },
      { id: 's1', steer: true, actorID: 'railgrid:bob' },
      { id: 's2', steer: true, actorID: 'railgrid:alice' },
    ],
  )
})

test('AIMessage, AIConversationTurn, AgentThread, and agent-ui.css wire binary self bubble styling', async () => {
  const aiMessageSrc = await readFile(path.join(here, 'AIMessage.vue'), 'utf8')
  const turnSrc = await readFile(path.join(here, 'AIConversationTurn.vue'), 'utf8')
  const threadSrc = await readFile(path.join(here, 'AgentThread.vue'), 'utf8')
  const cssSrc = await readFile(path.join(here, 'agent-ui.css'), 'utf8')
  const threadCssSrc = await readFile(path.join(here, 'thread.css'), 'utf8')

  assert.match(aiMessageSrc, /self\?:\s*boolean/)
  assert.match(aiMessageSrc, /self:\s*false/)
  assert.match(aiMessageSrc, /'k-ai-message--user-self':\s*role === 'user' && self/)
  assert.match(aiMessageSrc, /<span class="k-ai-message-copy-feedback k-ai-message-hover-action" role="status" aria-live="polite">\{\{ copyStatus \}\}<\/span>/)
  assert.match(cssSrc, /\.k-ai-message--copy-error \.k-ai-message-hover-action\s*\{\s*opacity:\s*1;\s*\}/)

  assert.match(turnSrc, /self:\s*\{\s*type:\s*Boolean,\s*default:\s*false\s*\}/)
  assert.match(turnSrc, /self:\s*props\.self/)

  assert.match(threadSrc, /import\s+\{\s*enrichUserWithDirectory,\s*isOwnMessageAuthor\s*\}\s+from\s+'\.\/thread\/view'/)
  assert.match(threadSrc, /import\s+\{\s*useWorkspaceDirectory\s*\}\s+from\s+'\.\.\/portalkit\/workspaceDirectory'/)
  assert.match(threadSrc, /const directory = useWorkspaceDirectory\(\(\) => props\.thread\.ctx\.value\)/)
  assert.match(threadSrc, /const currentUserWithRbac = computed\(\(\) =>\s*enrichUserWithDirectory\(/)
  assert.match(threadSrc, /const activeSessionVisibility = computed/)
  assert.match(threadSrc, /:self="isOwnMessageAuthor\(message\.actorID, currentUserWithRbac, \{ visibility: activeSessionVisibility, optimistic: message\.optimistic \}\)"/)

  assert.match(cssSrc, /\.k-ai-message--user-self \.k-ai-message__content--bubble\s*\{\s*background:\s*#5b3fd4;\s*border-color:\s*#6a4ee0;\s*color:\s*#ffffff;\s*\}/)
  assert.match(cssSrc, /html\.light \.k-ai-message--user-self \.k-ai-message__content--bubble\s*\{\s*background:\s*var\(--color-accent, #6b48e8\);\s*border-color:\s*var\(--color-accent, #6b48e8\);\s*color:\s*#ffffff;\s*\}/)
  assert.match(cssSrc, /\.k-ai-message--user-self \.k-ai-message__content--bubble ::selection,\s*\.k-ai-message--user-self \.k-ai-message__content--bubble::selection\s*\{\s*background:\s*rgba\(255, 255, 255, 0\.28\);\s*color:\s*#ffffff;\s*\}/)
  assert.match(threadCssSrc, /\.k-ai-message--user-self \.k-ai-thread__question-prompt\s*\{\s*color:\s*rgba\(255, 255, 255, 0\.78\);\s*\}/)
})

test('enrichUserWithDirectory enriches by userId or email and preserves existing rbacIdentity', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const view = await load('thread/view.ts', { '../composer': composer, '../conversation': conversation, './reducer': reducer })
  const members = [
    { userId: 'u-1', email: 'alice@example.com', rbacIdentity: '  oidc:sub-alice  ' },
    { userId: 'u-2', email: 'bob@example.com', rbacIdentity: 'railgrid:bob-sub' },
  ]
  assert.equal(view.enrichUserWithDirectory(null, members), null)
  assert.deepEqual(
    view.enrichUserWithDirectory({ id: 'U-1', email: 'other@example.com' }, members),
    { id: 'U-1', email: 'other@example.com', rbacIdentity: 'oidc:sub-alice' },
  )
  assert.deepEqual(
    view.enrichUserWithDirectory({ id: 'missing', email: 'BOB@Example.com' }, members),
    { id: 'missing', email: 'BOB@Example.com', rbacIdentity: 'railgrid:bob-sub' },
  )
  const existing = { id: 'u-1', email: 'alice@example.com', rbacIdentity: 'existing:id' }
  assert.equal(view.enrichUserWithDirectory(existing, members), existing)
  const noMatch = { id: 'u-9', email: 'carol@example.com' }
  assert.equal(view.enrichUserWithDirectory(noMatch, members), noMatch)
  assert.equal(view.enrichUserWithDirectory(noMatch, []), noMatch)
})

test('mergeOptimistic skips collaborator streaming tail turns in shared sessions', async () => {
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness })
  const view = await load('thread/view.ts', { '../composer': composer, '../conversation': conversation, './reducer': reducer })
  const alice = { id: 'u-alice', email: 'alice@example.com', rbacIdentity: 'oidc:alice-sub' }
  const turns = new Map([
    ['t-bob', { actor: 'railgrid:bob-sub' }],
    ['t-alice', { actor: 'oidc:alice-sub' }],
  ])
  const bobTail = [{ id: 'turn:t-bob', role: 'assistant', content: '', createdAt: '2026-12-30T18:00:00Z', turnID: 't-bob', streaming: true, tools: [] }]
  const aliceTail = [{ id: 'turn:t-alice', role: 'assistant', content: '', createdAt: '2026-12-30T18:00:00Z', turnID: 't-alice', streaming: true, tools: [] }]
  const pending = [{ id: 'opt-1', content: 'Alice question', createdAt: '2026-12-30T18:00:01Z', actorID: 'alice@example.com' }]

  assert.deepEqual(
    view.mergeOptimistic(bobTail, pending, { turns, user: alice, visibility: 'shared' }).map(m => m.id),
    ['turn:t-bob', 'opt-1'],
  )
  assert.deepEqual(
    view.mergeOptimistic(aliceTail, pending, { turns, user: alice, visibility: 'shared' }).map(m => m.id),
    ['opt-1', 'turn:t-alice'],
  )
})

test('reducer attaches supersededQuestions only when input is canceled with superseded: true', async () => {
  const [composer, conversation, pullRequests, sessionFreshness, question] = await Promise.all([
    load('composer.ts', {}),
    load('conversation.ts', {}),
    load('thread/pullRequests.ts', {}),
    load('thread/sessionFreshness.ts', {}),
    load('thread/question.ts', {}),
  ])
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness, './question': question })
  const baseReq = {
    id: 'q1', sessionID: 's-sup', turnID: 't1', kind: 'input', prompt: 'Which env?',
    payload: { questions: [{ id: 'env', prompt: 'Which env?' }] },
    state: 'pending', createdAt: '2026-12-31T21:00:01Z',
  }
  const supReq = { ...baseReq, state: 'canceled', response: { superseded: true }, resolvedAt: '2026-12-31T21:00:05Z' }
  const state = reducer.emptyChatState('s-sup')
  reducer.applySnapshot(state, {
    eventSeq: 4,
    turns: [{ id: 't1', sessionID: 's-sup', actor: 'alice', status: 'completed', result: { superseded: true }, createdAt: '2026-12-31T21:00:00Z' }],
    items: [
      { sessionID: 's-sup', seq: 1, id: 'u1', turnID: 't1', type: 'user_message', role: 'user', status: 'completed', content: 'deploy', createdAt: '2026-12-31T21:00:00Z', updatedAt: '2026-12-31T21:00:00Z' },
      { sessionID: 's-sup', seq: 2, id: 'q-item', turnID: 't1', type: 'input', status: 'completed', content: 'Which env?', data: supReq, createdAt: '2026-12-31T21:00:01Z', updatedAt: '2026-12-31T21:00:05Z' },
    ],
    requests: [supReq],
  })
  const msgs = reducer.project(state)
  assert.equal(msgs.length, 2)
  assert.equal(msgs[1].role, 'assistant')
  assert.equal(msgs[1].approval, undefined)
  assert.equal(msgs[1].progress.status, 'completed')
  assert.deepEqual(msgs[1].supersededQuestions, ['Which env?'])

  // Regular canceled input (Stop) does NOT attach supersededQuestions.
  const stopReq = { ...baseReq, state: 'canceled', response: null, resolvedAt: '2026-12-31T21:00:05Z' }
  const stopState = reducer.emptyChatState('s-stop')
  reducer.applySnapshot(stopState, {
    eventSeq: 2,
    turns: [{ id: 't1', sessionID: 's-stop', actor: 'alice', status: 'interrupted', createdAt: '2026-12-31T21:00:00Z' }],
    items: [
      { sessionID: 's-stop', seq: 1, id: 'u1', turnID: 't1', type: 'user_message', role: 'user', status: 'completed', content: 'deploy', createdAt: '2026-12-31T21:00:00Z', updatedAt: '2026-12-31T21:00:00Z' },
      { sessionID: 's-stop', seq: 2, id: 'q-item', turnID: 't1', type: 'input', status: 'completed', content: 'Which env?', data: stopReq, createdAt: '2026-12-31T21:00:01Z', updatedAt: '2026-12-31T21:00:05Z' },
    ],
    requests: [stopReq],
  })
  const stopAssistant = reducer.project(stopState).find(m => m.role === 'assistant')
  assert.equal(stopAssistant?.supersededQuestions, undefined)
})

test('reducer marks focusBeforeSubagents across live events, child item.updated, completion, and snapshot reload', async () => {
  const [composer, conversation, pullRequests, sessionFreshness, question] = await Promise.all([
    load('composer.ts', {}),
    load('conversation.ts', {}),
    load('thread/pullRequests.ts', {}),
    load('thread/sessionFreshness.ts', {}),
    load('thread/question.ts', {}),
  ])
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness, './question': question })
  const S = 's-sub-focus'
  const at = s => `2026-12-31T21:00:${String(s).padStart(2, '0')}Z`
  const state = reducer.emptyChatState(S)

  reducer.applySnapshot(state, {
    eventSeq: 1,
    turns: [{ id: 't1', sessionID: S, actor: 'alice', status: 'running', createdAt: at(0) }],
    items: [{ sessionID: S, seq: 1, id: 'u1', turnID: 't1', type: 'user_message', role: 'user', status: 'completed', content: 'go', createdAt: at(0), updatedAt: at(0) }],
    requests: [],
  })

  // 1. Pre-subagent x.agents.focus becomes stale once subagents start.
  reducer.applyEvent(state, { sessionID: S, seq: 2, turnID: 't1', type: 'x.agents.focus', data: { focus: 'Scaffolding' }, createdAt: at(2) })
  reducer.applyEvent(state, {
    sessionID: S, seq: 3, turnID: 't1', itemID: 'sa-1', type: 'item.started', createdAt: at(3),
    data: { item: { sessionID: S, seq: 2, id: 'sa-1', turnID: 't1', type: 'subagent', status: 'in_progress', data: { id: 'sub-1', role: 'Portal Engineer', status: 'running', steps: [] }, createdAt: at(3), updatedAt: at(3) } },
  })
  reducer.applyEvent(state, {
    sessionID: S, seq: 4, turnID: 't1', itemID: 'sa-2', type: 'item.started', createdAt: at(4),
    data: { item: { sessionID: S, seq: 3, id: 'sa-2', turnID: 't1', type: 'subagent', status: 'in_progress', data: { id: 'sub-2', role: 'Store Engineer', status: 'running', steps: [] }, createdAt: at(4), updatedAt: at(4) } },
  })
  let msg = reducer.project(state).find(m => m.role === 'assistant')
  assert.equal(msg?.progress?.focus, 'Scaffolding')
  assert.equal(msg?.progress?.focusBeforeSubagents, true)

  // 2. Post-subagent explicit x.agents.focus clears focusBeforeSubagents, and child item.updated does NOT invalidate it.
  reducer.applyEvent(state, { sessionID: S, seq: 5, turnID: 't1', type: 'x.agents.focus', data: { focus: 'Monitoring Wave 1' }, createdAt: at(5) })
  reducer.applyEvent(state, {
    sessionID: S, seq: 6, turnID: 't1', itemID: 'sa-1', type: 'item.updated', createdAt: at(6),
    data: { item: { sessionID: S, seq: 2, id: 'sa-1', turnID: 't1', type: 'subagent', status: 'in_progress', data: { id: 'sub-1', role: 'Portal Engineer', status: 'running', steps: [{ id: 'st-1', kind: 'tool', name: 'edit_file', status: 'in_progress' }] }, createdAt: at(3), updatedAt: at(6) } },
  })
  msg = reducer.project(state).find(m => m.role === 'assistant')
  assert.equal(msg?.progress?.focus, 'Monitoring Wave 1')
  assert.equal(msg?.progress?.focusBeforeSubagents, undefined)

  // 3. Completing one subagent refreshes subagentLifecycleMeta so the earlier explicit focus yields.
  reducer.applyEvent(state, {
    sessionID: S, seq: 7, turnID: 't1', itemID: 'sa-2', type: 'item.completed', createdAt: at(7),
    data: { item: { sessionID: S, seq: 3, id: 'sa-2', turnID: 't1', type: 'subagent', status: 'completed', data: { id: 'sub-2', role: 'Store Engineer', status: 'completed', steps: [] }, createdAt: at(4), updatedAt: at(7) } },
  })
  msg = reducer.project(state).find(m => m.role === 'assistant')
  assert.equal(msg?.progress?.focusBeforeSubagents, true)

  // 4. Snapshot reload without eventSeq on subagentLifecycleMeta falls back to timestamps.
  const snapState = reducer.emptyChatState(S)
  reducer.applySnapshot(snapState, {
    eventSeq: 10,
    turns: [{ id: 't1', sessionID: S, actor: 'alice', status: 'running', createdAt: at(0) }],
    items: [
      { sessionID: S, seq: 1, id: 'u1', turnID: 't1', type: 'user_message', role: 'user', status: 'completed', content: 'go', createdAt: at(0), updatedAt: at(0) },
      { sessionID: S, seq: 2, id: 'sa-1', turnID: 't1', type: 'subagent', status: 'in_progress', data: { id: 'sub-1', role: 'Portal Engineer', status: 'running', steps: [] }, createdAt: at(5), updatedAt: at(5) },
    ],
    events: [{ sessionID: S, seq: 0, turnID: 't1', type: 'x.agents.focus', data: { focus: 'Scaffolding' }, createdAt: at(2) }],
    requests: [],
  })
  const snapMsg = reducer.project(snapState).find(m => m.role === 'assistant')
  assert.equal(snapMsg?.progress?.focusBeforeSubagents, true)

  // 5. x.agents.focus with clear:true deletes focuses and focusMeta on both applyEvent and applySnapshot.
  reducer.applyEvent(state, { sessionID: S, seq: 8, turnID: 't1', type: 'x.agents.focus', data: { focus: '', clear: true }, createdAt: at(8) })
  assert.equal(state.focuses?.has('t1'), false)
  assert.equal(state.focusMeta?.has('t1'), false)
  assert.equal(reducer.project(state).find(m => m.role === 'assistant')?.progress?.focus, undefined)

  const clearedSnap = reducer.emptyChatState(S)
  reducer.applySnapshot(clearedSnap, {
    eventSeq: 12,
    turns: [{ id: 't1', sessionID: S, actor: 'alice', status: 'running', createdAt: at(0) }],
    items: [{ sessionID: S, seq: 1, id: 'u1', turnID: 't1', type: 'user_message', role: 'user', status: 'completed', content: 'go', createdAt: at(0), updatedAt: at(0) }],
    events: [
      { sessionID: S, seq: 1, turnID: 't1', type: 'x.agents.focus', data: { focus: 'Waiting on Portal Engineer' }, createdAt: at(2) },
      { sessionID: S, seq: 2, turnID: 't1', type: 'x.agents.focus', data: { focus: '', clear: true }, createdAt: at(3) },
    ],
    requests: [],
  })
  assert.equal(clearedSnap.focuses?.has('t1'), false)
  assert.equal(clearedSnap.focusMeta?.has('t1'), false)
  assert.equal(reducer.project(clearedSnap).find(m => m.role === 'assistant')?.progress?.focus, undefined)
})

test('shared subagentFocus and isMetaTurnTool helpers', async () => {
  const [composer, conversation, pullRequests, sessionFreshness, question, subagentFocus] = await Promise.all([
    load('composer.ts', {}),
    load('conversation.ts', {}),
    load('thread/pullRequests.ts', {}),
    load('thread/sessionFreshness.ts', {}),
    load('thread/question.ts', {}),
    load('thread/subagentFocus.ts'),
  ])
  const reducer = await load('thread/reducer.ts', { '../composer': composer, '../conversation': conversation, './pullRequests': pullRequests, './sessionFreshness': sessionFreshness, './question': question })
  assert.equal(reducer.isMetaTurnTool('update_focus'), true)
  assert.equal(reducer.isMetaTurnTool('MCP Tool platform__update_steps'), true)
  assert.equal(reducer.isMetaTurnTool('read_file'), false)

  const sub = (id, role, status = 'running', agentType) => ({
    itemID: id, seq: 1, id, role, status, steps: [], ...(agentType ? { agentType } : {}),
  })
  assert.equal(subagentFocus.formatSubagentWaitingFocus([]), '')
  assert.equal(
    subagentFocus.formatSubagentWaitingFocus([sub('1', 'Vue 3 Portal Engineer')]),
    'Waiting on Vue 3 Portal Engineer',
  )
  assert.equal(
    subagentFocus.formatSubagentWaitingFocus([
      sub('1', 'DAG Engineer'),
      sub('1', 'DAG Engineer'),
      sub('2', 'Vue 3 Portal Engineer'),
    ]),
    'Waiting on 2 subagents · DAG Engineer, Vue 3 Portal Engineer',
  )
  assert.equal(
    subagentFocus.formatSubagentWaitingFocus([
      sub('1', 'Alpha'),
      sub('2', 'Beta'),
      sub('3', 'Gamma'),
      sub('4', 'Delta'),
    ]),
    'Waiting on 4 subagents · Alpha, Beta, +2 more',
  )

  const finished = [sub('1', 'Vue 3 Portal Engineer', 'completed', 'frontend-worker')]
  assert.equal(subagentFocus.isSyntheticSubagentWaitFocus('Waiting on Vue 3 Portal Engineer', finished), true)
  assert.equal(subagentFocus.isSyntheticSubagentWaitFocus('Waiting on Vue 3 Portal Engineer · Editing App.vue', finished), true)
  assert.equal(subagentFocus.isSyntheticSubagentWaitFocus('Waiting on frontend-worker', finished), true)
  assert.equal(subagentFocus.isSyntheticSubagentWaitFocus('Waiting on 2 subagents · Alpha, Beta', finished), true)
  assert.equal(subagentFocus.isSyntheticSubagentWaitFocus('Waiting on subagent', finished), true)
  assert.equal(subagentFocus.isSyntheticSubagentWaitFocus('Waiting on CI approval', finished), false)
  assert.equal(subagentFocus.isSyntheticSubagentWaitFocus('Waiting on Vue 3 Portal Engineer', []), false)
})
