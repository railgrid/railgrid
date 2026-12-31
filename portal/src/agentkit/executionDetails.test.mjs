import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { renderToString } from '@vue/server-renderer'
import ts from 'typescript'
import * as vue from 'vue'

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

const activity = await load('activity.ts')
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
const threadActivity = await load('thread/activity.ts', {
  '../activity': activity,
  '../agentClient': agentClient,
})

async function loadExecutionDetailsComponent() {
  const sfcSource = await readFile(path.join(here, 'AIExecutionDetails.vue'), 'utf8')
  const { descriptor } = parse(sfcSource, { filename: 'AIExecutionDetails.vue' })
  const compiled = compileScript(descriptor, {
    id: 'test-execution-details',
    inlineTemplate: true,
    isProd: true,
  })
  const { outputText } = ts.transpileModule(compiled.content, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const iconStub = name => vue.defineComponent({
    name,
    render() {
      return vue.h('svg', { 'data-icon': name })
    },
  })
  const modules = {
    vue,
    'lucide-vue-next': {
      Check: iconStub('Check'),
      ChevronRight: iconStub('ChevronRight'),
      Copy: iconStub('Copy'),
      CircleHelp: iconStub('CircleHelp'),
      ExternalLink: iconStub('ExternalLink'),
      Loader2: iconStub('Loader2'),
      Maximize2: iconStub('Maximize2'),
      Minimize2: iconStub('Minimize2'),
      Terminal: iconStub('Terminal'),
      WrapText: iconStub('WrapText'),
      X: iconStub('X'),
    },
    './styles': { ensureAgentUIStyles() {} },
    './activity': activity,
    '../portalkit/clipboard': { copyTextToClipboard: async () => true },
  }
  const mod = { exports: {} }
  const require = name => {
    if (!(name in modules)) throw new Error(`unexpected import ${name}`)
    return modules[name]
  }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, require)
  return mod.exports.default
}

const AIExecutionDetails = await loadExecutionDetailsComponent()

test('formatToolPayload keeps compact JSON structured and unwraps multiline/long prose values', () => {
  assert.equal(activity.formatToolPayload(undefined), '')
  assert.equal(activity.formatToolPayload(''), '')
  assert.equal(activity.formatToolPayload('   \n\t  '), '')

  // Compact object stays pretty-printed JSON.
  assert.equal(
    activity.formatToolPayload('{"query":"SELECT 1","limit":10}'),
    '{\n  "query": "SELECT 1",\n  "limit": 10\n}',
  )

  // Single-key multiline prose (e.g., exit_plan_mode) unwraps cleanly.
  assert.equal(
    activity.formatToolPayload(JSON.stringify({ plan: '### Step 1\nDo thing\n- item' })),
    'plan:\n### Step 1\nDo thing\n- item',
  )

  // Single-key long single-line string (> 160 chars) also unwraps cleanly.
  const longLine = 'a'.repeat(175)
  assert.equal(
    activity.formatToolPayload(JSON.stringify({ summary: longLine })),
    `summary:\n${longLine}`,
  )

  // Mixed scalars, multiline string, and nested object group cleanly.
  const mixed = activity.formatToolPayload(JSON.stringify({
    path: 'src/app.ts',
    dryRun: false,
    empty: null,
    blank: '',
    content: 'line 1\nline 2',
    meta: { retries: 2 },
    tail: 'done',
  }))
  assert.equal(
    mixed,
    'path: src/app.ts\ndryRun: false\nempty: null\nblank: ""\n\ncontent:\nline 1\nline 2\n\nmeta:\n{\n  "retries": 2\n}\n\ntail: done',
  )

  // JSON string unwraps directly.
  assert.equal(activity.formatToolPayload(JSON.stringify('first\nsecond')), 'first\nsecond')

  // Arrays and primitives stay formatted JSON.
  assert.equal(activity.formatToolPayload('[1,2]'), '[\n  1,\n  2\n]')
  assert.equal(activity.formatToolPayload('42'), '42')

  // Non-JSON text passes through verbatim.
  assert.equal(activity.formatToolPayload('plain text\nline 2'), 'plain text\nline 2')
})

test('toolCallToExecutionView keeps output and error separate and preserves status metadata', () => {
  const both = threadActivity.toolCallToExecutionView({
    id: 't1',
    name: 'bash',
    result: 'partial',
    error: 'boom',
    pending: false,
    exitCode: 1,
    durationMS: 250,
  })
  assert.deepEqual(both, {
    heading: 'Tool · bash',
    output: ['partial'],
    outputLabel: 'Output',
    error: 'boom',
    status: 'failed',
    exitCode: 1,
    durationMs: 250,
  })

  const errorOnly = threadActivity.toolCallToExecutionView({
    id: 't2',
    name: 'bash',
    error: 'boom',
    pending: false,
  })
  assert.equal(errorOnly.output, undefined)
  assert.equal(errorOnly.outputLabel, undefined)
  assert.equal(errorOnly.error, 'boom')
  assert.equal(errorOnly.status, 'failed')

  const duplicate = threadActivity.toolCallToExecutionView({
    id: 't3',
    name: 'bash',
    result: 'boom',
    error: 'boom',
    pending: false,
  })
  assert.equal(duplicate.output, undefined)
  assert.equal(duplicate.error, 'boom')
  assert.equal(duplicate.status, 'failed')

  const unknown = threadActivity.toolCallToExecutionView({
    id: 't4',
    name: 'bash',
    outcomeUnknown: true,
    durationMS: -5,
    pending: false,
  })
  assert.equal(unknown.status, 'outcome_unknown')
  assert.equal(unknown.durationMs, undefined)
})

test('AIExecutionDetails renders output and error separately and keeps arguments-only and approval views clean', async () => {
  const mixedView = threadActivity.toolCallToExecutionView({
    id: 't1',
    name: 'bash',
    result: 'partial',
    error: 'boom',
    pending: false,
  })
  const mixedHtml = await renderToString(vue.createSSRApp(AIExecutionDetails, {
    execution: mixedView,
    variant: 'activity',
  }))
  assert.match(mixedHtml, /<div class="k-ai-execution-details__label">Output<\/div>/)
  assert.match(mixedHtml, /<pre class="k-ai-execution-details__output is-wrapped">partial<\/pre>/)
  assert.match(mixedHtml, /<div class="k-ai-execution-details__label is-error">Error<\/div>/)
  assert.match(mixedHtml, /<pre class="k-ai-execution-details__output is-error is-wrapped">boom<\/pre>/)
  assert.match(mixedHtml, /k-ai-execution-details__meta[\s\S]*Failed/)
  assert.doesNotMatch(mixedHtml, /k-ai-execution-details__no-output/)

  const argsOnlyView = threadActivity.toolCallToExecutionView({
    id: 't2',
    name: 'exit_plan_mode',
    args: JSON.stringify({ plan: '### Step 1\nDo work' }),
    pending: false,
  })
  const argsOnlyHtml = await renderToString(vue.createSSRApp(AIExecutionDetails, {
    execution: argsOnlyView,
    variant: 'activity',
  }))
  assert.match(argsOnlyHtml, /plan:\n### Step 1\nDo work/)
  assert.doesNotMatch(argsOnlyHtml, /k-ai-execution-details__subtoggle/)
  assert.doesNotMatch(argsOnlyHtml, /k-ai-execution-details__label/)
  assert.doesNotMatch(argsOnlyHtml, /No output/)
  assert.doesNotMatch(argsOnlyHtml, /k-ai-execution-details__meta/)

  const fieldsOnlyHtml = await renderToString(vue.createSSRApp(AIExecutionDetails, {
    execution: {
      heading: 'Tool · Update config',
      fields: [
        { label: 'Location', value: 'src/config.ts:12' },
        { label: 'Changes', value: 'src/config.ts (+1 -0)' },
      ],
      status: 'succeeded',
    },
    variant: 'activity',
  }))
  assert.match(fieldsOnlyHtml, /<dl class="k-ai-execution-details__fields">/)
  assert.match(fieldsOnlyHtml, /<dt>Location<\/dt><dd>src\/config\.ts:12<\/dd>/)
  assert.match(fieldsOnlyHtml, /<dt>Changes<\/dt><dd>src\/config\.ts \(\+1 -0\)<\/dd>/)
  assert.doesNotMatch(fieldsOnlyHtml, /No output/)

  const approvalHtml = await renderToString(vue.createSSRApp(AIExecutionDetails, {
    execution: { command: 'git status', status: 'running' },
    variant: 'approval',
  }))
  assert.match(approvalHtml, /k-ai-execution-details--approval/)
  assert.match(approvalHtml, /Command execution/)
  assert.match(approvalHtml, /git status/)
})

test('AIExecutionDetails, activity.css, agent-ui.css, thread.css, and AgentThread follow compact activity contracts', async () => {
  const detailsVue = await readFile(path.join(here, 'AIExecutionDetails.vue'), 'utf8')
  const activityCss = await readFile(path.join(here, 'activity.css'), 'utf8')
  const agentUICss = await readFile(path.join(here, 'agent-ui.css'), 'utf8')
  const threadCss = await readFile(path.join(here, 'thread.css'), 'utf8')
  const threadVue = await readFile(path.join(here, 'AgentThread.vue'), 'utf8')

  // Relative single-quoted imports for compose-addon-portal.sh.
  assert.doesNotMatch(detailsVue, /from\s+['"]@portal\//)
  assert.doesNotMatch(detailsVue, /from\s+['"]@\//)
  assert.doesNotMatch(detailsVue, /from\s+"\.\.?\//)

  // Approval variant remains intact while activity mode drops toolbar & routine footer.
  assert.match(detailsVue, /v-if="variant === 'approval'"/)
  assert.doesNotMatch(detailsVue, /k-ai-execution-details__toolbar/)
  assert.doesNotMatch(detailsVue, /k-ai-execution-details__footer/)
  assert.match(detailsVue, /const wrapOutput = ref\(true\)/)
  assert.match(detailsVue, /v-if="view\.input && \(hasOutput \|\| hasError\)"/)
  assert.match(detailsVue, /k-ai-execution-details__meta/)
  assert.match(detailsVue, /'has-fade-top':\s*fadeTop/)
  assert.match(detailsVue, /'has-fade-bottom':\s*fadeBottom/)
  assert.doesNotMatch(detailsVue, /!expandedViewport && fade(?:Top|Bottom)/)
  assert.match(detailsVue, /flush:\s*'post'/)
  assert.match(detailsVue, /aria-label="Wrap lines"/)
  assert.match(detailsVue, /:aria-label="view\.command \? 'Copy command and output' : 'Copy tool details'"/)
  assert.match(detailsVue, /ResizeObserver/)

  // Bordered card styling is scoped to approval variant only and dead footer CSS is removed.
  const baseBlock = activityCss.match(/\.k-ai-execution-details\s*\{([^}]*)\}/)?.[1] ?? ''
  assert.doesNotMatch(baseBlock, /\bborder\s*:/)
  assert.doesNotMatch(baseBlock, /\bbackground\s*:/)
  assert.doesNotMatch(activityCss, /\.k-ai-execution-details__footer\b/)
  const approvalBlock = activityCss.match(/\.k-ai-execution-details--approval\s*\{([^}]*)\}/)?.[1] ?? ''
  assert.match(approvalBlock, /\bborder\s*:/)
  assert.match(approvalBlock, /\bbackground\s*:/)

  // Bounded scroll viewport with top/bottom fade masks.
  assert.match(activityCss, /\.k-ai-execution-details__viewport\s*\{[^}]*max-height:\s*192px;[^}]*overflow:\s*auto;/s)
  assert.match(activityCss, /\.k-ai-execution-details__viewport\.has-fade-top\s*\{[^}]*mask-image:\s*linear-gradient\(to bottom,\s*transparent 0,\s*black 22px/s)
  assert.match(activityCss, /\.k-ai-execution-details__viewport\.has-fade-bottom\s*\{[^}]*mask-image:\s*linear-gradient\(to bottom,\s*black 0,\s*black calc\(100% - 24px\),\s*transparent 100%\)/s)
  assert.match(activityCss, /\.k-ai-execution-details__viewport\.has-fade-top\.has-fade-bottom\s*\{/)
  assert.match(activityCss, /@media\s*\(any-pointer:\s*coarse\)\s*\{[\s\S]*?\.k-ai-execution-details__controls\s*\{[^}]*position:\s*static;[^}]*box-shadow:\s*none;/)
  assert.match(activityCss, /@media\s*\(pointer:\s*coarse\),\s*\(any-pointer:\s*coarse\)\s*\{[\s\S]*?min-height:\s*44px;/)

  // Inline chevron and compact row cadence on pointer devices.
  const toggleBlock = agentUICss.match(/\.k-ai-action-row__toggle\s*\{([^}]*)\}/)?.[1] ?? ''
  assert.match(toggleBlock, /min-height:\s*24px;/)
  assert.match(toggleBlock, /display:\s*inline-flex;/)
  const chevronBlock = agentUICss.match(/\.k-ai-action-row__chevron\s*\{([^}]*)\}/)?.[1] ?? ''
  assert.doesNotMatch(chevronBlock, /margin-inline-start:\s*auto/)
  assert.match(agentUICss, /@media\s*\(pointer:\s*coarse\),\s*\(any-pointer:\s*coarse\)\s*\{\s*\.k-ai-action-row__toggle\s*\{\s*min-height:\s*44px;\s*\}\s*\}/)

  // Unused thread tool CSS rules are removed while slot list styling remains.
  assert.match(threadCss, /\.k-ai-thread__tool-slot-list\b/)
  assert.doesNotMatch(threadCss, /\.k-ai-thread__tool-(?:details|section|label|pre)\b/)

  // AgentThread delegates default tool details rendering to shared toolCallToExecutionView.
  assert.match(threadVue, /import AIExecutionDetails from '\.\/AIExecutionDetails\.vue'/)
  assert.match(threadVue, /toolCallToExecutionView/)
  assert.match(threadVue, /<AIExecutionDetails :execution="toolCallToExecutionView\(tool\)" variant="activity" \/>/)
})
