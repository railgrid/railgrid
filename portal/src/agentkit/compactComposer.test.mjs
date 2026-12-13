import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'

const here = path.resolve(new URL('.', import.meta.url).pathname)

test('compact composer keeps two-row flow layout when model or extra action controls are rendered', async () => {
  const css = await readFile(path.join(here, 'agent-ui.css'), 'utf8')

  // Single-row absolute controls must only apply when there is no model picker / action control.
  assert.match(
    css,
    /\.k-ai-composer--compact:not\(:has\(\.k-ai-composer__actions > \*, \.k-ai-composer__control-group > :not\(\.k-ai-composer__add-control\)\)\)/,
  )

  // With action controls present (e.g., AIAgentModelMenu in the overlay), flow controls stay in row two.
  assert.match(
    css,
    /\.k-ai-composer--compact:has\(\.k-ai-composer__actions > \*, \.k-ai-composer__control-group > :not\(\.k-ai-composer__add-control\)\)[\s\S]*& \.k-ai-composer__controls--flow/,
  )

  // CSS Selectors Level 4 forbids nesting :has() inside :has() or :not(:has()).
  assert.doesNotMatch(
    css,
    /:has\([^)]*:has\(/,
  )
})

test('rich composer caps height with internal scroll and avoids nested scroll in compact bar mode', async () => {
  const css = await readFile(path.join(here, 'agent-ui.css'), 'utf8')

  assert.match(
    css,
    /\.k-ai-composer \.assistant-rich-composer\s*\{[\s\S]*max-height:\s*var\(--k-ai-composer-input-max-height,\s*min\(260px,\s*35dvh\)\);[\s\S]*overflow-y:\s*auto;[\s\S]*overscroll-behavior:\s*contain;/,
  )

  assert.match(
    css,
    /\.k-ai-composer--compact:not\(:has\(\.k-ai-composer__actions > \*, \.k-ai-composer__control-group > :not\(\.k-ai-composer__add-control\)\)\)[\s\S]*& \.assistant-rich-composer\s*\{[\s\S]*max-height:\s*none;[\s\S]*overflow-y:\s*visible;/,
  )
})
