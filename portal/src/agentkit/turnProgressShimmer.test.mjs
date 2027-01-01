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

test('AITurnProgress, AIActionRow, and AITranscriptActivity use shared k-ai-shimmer-text class', () => {
  assert.match(turnProgressSource, /quiet\?:\s*boolean/)
  assert.match(turnProgressSource, /const isLabelActive = computed\(\(\) => !props\.quiet && \(isRunning\.value \|\| props\.status === 'stopping'\)\)/)
  assert.equal(
    (turnProgressSource.match(/class="k-ai-turn-progress__label" :class="\{ 'k-ai-shimmer-text': isLabelActive \}"/g) ?? []).length,
    2,
  )
  assert.match(
    turnProgressSource,
    /class="k-ai-turn-progress__focus"\s+:class="\{ 'is-running': isFocusActive, 'k-ai-shimmer-text': isFocusActive \}"/,
  )
  assert.equal(
    (actionRowSource.match(/<span\b[^>]*class="k-ai-action-row__title"><span class="k-ai-action-row__title-text" :class="\{ 'k-ai-shimmer-text': busy \}">\{\{ title \}\}<\/span><\/span>/g) ?? []).length,
    2,
  )
  assert.match(
    transcriptActivitySource,
    /class="k-ai-transcript-activity__summary" :class="\{ 'is-busy': busy, 'k-ai-shimmer-text': busy \}"/,
  )
  const summaryLine = transcriptActivitySource.match(/<span class="k-ai-transcript-activity__summary"[\s\S]*?<\/span>/)?.[0] ?? ''
  assert.ok(summaryLine, 'expected summary element')
  assert.doesNotMatch(summaryLine.slice(1), /<span\b/, 'summary must not nest <span> inside background-clip: text')
})

test('agent-ui.css defines accessible dark/light shimmer tokens and single shared .k-ai-shimmer-text rule', () => {
  assert.match(agentUICss, /:root\s*\{[\s\S]*?--k-ai-shimmer-base:\s*var\(--color-text-secondary,\s*#a7a9c2\);[\s\S]*?--k-ai-shimmer-peak:\s*#ffffff;/)
  assert.match(agentUICss, /html\.light\s*\{[\s\S]*?--k-ai-shimmer-base:\s*var\(--color-text-muted,\s*#60637b\);[\s\S]*?--k-ai-shimmer-peak:\s*var\(--color-text-primary,\s*#14152a\);/)
  assert.doesNotMatch(agentUICss, /#d5d7ea/i, 'light mode peak must preserve readable contrast against #f1f1f6')
  assert.match(
    agentUICss,
    /@keyframes k-ai-label-shimmer\s*\{\s*0%\s*\{\s*background-position:\s*100% 0;\s*\}\s*75%,\s*100%\s*\{\s*background-position:\s*0% 0;\s*\}\s*\}/,
  )
  assert.match(stylesTs, /export const AGENT_UI_VERSION = 111\b/)
  assert.match(agentUICss, /--railgrid-agent-ui-version:\s*111;/)
  assert.match(agentUICss, /\.k-ai-action-row__title-text\s*\{[^}]*display:\s*block;[^}]*width:\s*fit-content;/)
  assert.doesNotMatch(agentUICss, /\.k-ai-action-row__title-text\s*\{[^}]*display:\s*inline-block;/)

  assert.match(agentUICss, /var\(--k-ai-shimmer-base,\s*var\(--color-text-secondary,\s*#a7a9c2\)\)/)
  assert.match(agentUICss, /var\(--k-ai-shimmer-peak,\s*#ffffff\)/)
  assert.match(agentUICss, /@supports \(\(-webkit-background-clip: text\) or \(background-clip: text\)\)\s*\{\s*\.k-ai-shimmer-text\s*\{/)
  assert.match(agentUICss, /animation:\s*k-ai-label-shimmer 2\.2s ease-in-out infinite;/)
  assert.match(agentUICss, /@media \(forced-colors: active\)\s*\{\s*\.k-ai-shimmer-text\s*\{[\s\S]*?-webkit-text-fill-color:\s*currentColor;/)
  assert.match(agentUICss, /@media \(prefers-reduced-motion: reduce\)\s*\{\s*\.k-ai-shimmer-text\s*\{[\s\S]*?animation:\s*none !important;[\s\S]*?background-image:\s*none;[\s\S]*?-webkit-text-fill-color:\s*currentColor;/)
  assert.match(agentUICss, /html\.is-tab-hidden \.k-ai-shimmer-text\s*\{\s*animation-play-state:\s*paused;\s*\}/)
  assert.equal((agentUICss.match(/animation:\s*k-ai-label-shimmer\b/g) ?? []).length, 1, 'shimmer rule should be defined once')
})

test('conversation.css and activity.css do not duplicate shimmer rules', () => {
  assert.doesNotMatch(conversationCss, /k-ai-focus-breathe/)
  assert.doesNotMatch(conversationCss, /k-ai-label-shimmer/)
  assert.doesNotMatch(conversationCss, /-webkit-background-clip:\s*text/)
  assert.match(conversationCss, /\.k-ai-turn-progress__focus\s*\{[^}]*width:\s*fit-content;[^}]*max-width:\s*100%;/)
  assert.doesNotMatch(activityCss, /k-ai-label-shimmer/)
  assert.doesNotMatch(activityCss, /-webkit-background-clip:\s*text/)
})
