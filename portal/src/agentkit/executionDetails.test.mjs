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

const activity = await load('activity.ts')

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

test('AIExecutionDetails, activity.css, agent-ui.css, and AgentThread follow compact activity contracts', async () => {
  const detailsVue = await readFile(path.join(here, 'AIExecutionDetails.vue'), 'utf8')
  const activityCss = await readFile(path.join(here, 'activity.css'), 'utf8')
  const agentUICss = await readFile(path.join(here, 'agent-ui.css'), 'utf8')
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
  assert.match(detailsVue, /v-if="view\.input && hasOutput"/)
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

  // AgentThread uses AIExecutionDetails as its default tool details view and preserves outcomeUnknown/durationMS/output+error.
  assert.match(threadVue, /import AIExecutionDetails from '\.\/AIExecutionDetails\.vue'/)
  assert.match(threadVue, /<AIExecutionDetails :execution="executionViewFor\(tool\)" variant="activity" \/>/)
  assert.match(threadVue, /tool\.outcomeUnknown[\s\S]*?'outcome_unknown'/)
  assert.match(threadVue, /durationMs/)
  assert.match(threadVue, /if \(formatted\.output\) output\.push\(formatted\.output\)/)
  assert.match(threadVue, /if \(formatted\.error && formatted\.error !== formatted\.output\) output\.push\(formatted\.error\)/)
})
