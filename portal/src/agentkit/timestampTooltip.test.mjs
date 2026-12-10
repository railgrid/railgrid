import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'

const here = path.resolve(new URL('.', import.meta.url).pathname)

test('AITimestamp configures delayed bottom non-interactive tooltip and ResourceTableActionTooltip enforces it', async () => {
  const [tsSource, tooltipSource] = await Promise.all([
    readFile(path.join(here, 'AITimestamp.vue'), 'utf8'),
    readFile(path.join(here, '../portalkit/ResourceTableActionTooltip.vue'), 'utf8'),
  ])

  assert.match(tsSource, /:open-delay="420"/)
  assert.match(tsSource, /placement="bottom"/)
  assert.match(tsSource, /:interactive="false"/)

  assert.match(tooltipSource, /openDelay\?: number/)
  assert.match(tooltipSource, /placement\?: 'top' \| 'bottom'/)
  assert.match(tooltipSource, /interactive\?: boolean/)
  assert.match(tooltipSource, /openTimer/)
  assert.match(tooltipSource, /cancelOpen\(\)/)
  assert.match(tooltipSource, /props\.placement === 'bottom'/)
  assert.match(tooltipSource, /pointerEvents: 'none'/)
})
