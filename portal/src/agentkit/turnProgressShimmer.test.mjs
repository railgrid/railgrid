import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const turnProgressSource = readFileSync(new URL('./AITurnProgress.vue', import.meta.url), 'utf8')
const actionRowSource = readFileSync(new URL('./AIActionRow.vue', import.meta.url), 'utf8')
const transcriptActivitySource = readFileSync(new URL('./AITranscriptActivity.vue', import.meta.url), 'utf8')
const agentUICss = readFileSync(new URL('./agent-ui.css', import.meta.url), 'utf8')
const conversationCss = readFileSync(new URL('./conversation.css', import.meta.url), 'utf8')
const activityCss = readFileSync(new URL('./activity.css', import.meta.url), 'utf8')
const stylesTs = readFileSync(new URL('./styles.ts', import.meta.url), 'utf8')

test('AITurnProgress, AIActionRow, and AITranscriptActivity opt active labels into shimmer', () => {
  assert.match(
    turnProgressSource,
    /class="k-ai-turn-progress__focus"\s+:class="\{ 'is-running': isFocusActive \}"/,
  )
  assert.equal(
    (actionRowSource.match(/<span\b[^>]*class="k-ai-action-row__title"><span class="k-ai-action-row__title-text">\{\{ title \}\}<\/span><\/span>/g) ?? []).length,
    2,
  )
  assert.match(
    transcriptActivitySource,
    /class="k-ai-transcript-activity__summary" :class="\{ 'is-busy': busy \}"/,
  )
  const summaryLine = transcriptActivitySource.match(/<span class="k-ai-transcript-activity__summary"[\s\S]*?<\/span>/)?.[0] ?? ''
  assert.ok(summaryLine, 'expected summary element')
  assert.doesNotMatch(summaryLine.slice(1), /<span\b/, 'summary must not nest <span> inside background-clip: text')
})

test('agent-ui.css defines dark and light shimmer tokens and RouteContext Classic keyframe', () => {
  assert.match(agentUICss, /:root\s*\{[\s\S]*?--k-ai-shimmer-base:\s*var\(--color-text-secondary,\s*#a7a9c2\);[\s\S]*?--k-ai-shimmer-peak:\s*#ffffff;/)
  assert.match(agentUICss, /html\.light\s*\{[\s\S]*?--k-ai-shimmer-base:\s*var\(--color-text-secondary,\s*#454866\);[\s\S]*?--k-ai-shimmer-peak:\s*#d5d7ea;/)
  assert.match(
    agentUICss,
    /@keyframes k-ai-label-shimmer\s*\{\s*0%\s*\{\s*background-position:\s*100% 0;\s*\}\s*75%,\s*100%\s*\{\s*background-position:\s*0% 0;\s*\}\s*\}/,
  )
  assert.match(stylesTs, /export const AGENT_UI_VERSION = 110\b/)
  assert.match(agentUICss, /--railgrid-agent-ui-version:\s*110;/)
  assert.match(agentUICss, /\.k-ai-action-row__title-text\s*\{[^}]*display:\s*block;[^}]*width:\s*fit-content;/)
  assert.doesNotMatch(agentUICss, /\.k-ai-action-row__title-text\s*\{[^}]*display:\s*inline-block;/)
})

test('all three stylesheets apply shimmer with @supports, forced-colors, reduced-motion, and tab-hidden fallbacks', () => {
  for (const [name, css, selector] of [
    ['agent-ui.css', agentUICss, '.k-ai-action-row--busy .k-ai-action-row__title-text'],
    ['conversation.css', conversationCss, '.k-ai-turn-progress__focus.is-running'],
    ['activity.css', activityCss, '.k-ai-transcript-activity__summary.is-busy'],
  ]) {
    assert.ok(css.includes(selector), `${name} must style ${selector}`)
    assert.match(css, /var\(--k-ai-shimmer-base,\s*var\(--color-text-secondary,\s*#a7a9c2\)\)/, `${name} needs --k-ai-shimmer-base fallback`)
    assert.match(css, /var\(--k-ai-shimmer-peak,\s*#ffffff\)/, `${name} needs --k-ai-shimmer-peak fallback`)
    assert.match(css, /@supports \(\(-webkit-background-clip: text\) or \(background-clip: text\)\)/, `${name} needs @supports`)
    assert.match(css, /animation:\s*k-ai-label-shimmer 2\.2s ease-in-out infinite;/, `${name} needs 2.2s shimmer`)
    assert.match(css, /@media \(forced-colors: active\) \{[\s\S]*?-webkit-text-fill-color:\s*currentColor;/, `${name} needs forced-colors fallback`)
    assert.match(css, /@media \(prefers-reduced-motion: reduce\) \{[\s\S]*?animation:\s*none !important;[\s\S]*?background-image:\s*none;[\s\S]*?-webkit-text-fill-color:\s*currentColor;/, `${name} needs reduced-motion fallback`)
    assert.match(css, /html\.is-tab-hidden[\s\S]*?animation-play-state:\s*paused;/, `${name} needs tab-hidden pause`)
  }

  assert.doesNotMatch(conversationCss, /k-ai-focus-breathe/)
  assert.match(conversationCss, /\.k-ai-turn-progress__focus\s*\{[^}]*width:\s*fit-content;[^}]*max-width:\s*100%;/)
  assert.match(conversationCss, /\.k-ai-turn-progress--running \.k-ai-turn-progress__label/)
  assert.match(conversationCss, /\.k-ai-turn-progress--stopping \.k-ai-turn-progress__label/)
})
