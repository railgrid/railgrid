import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'

const app = readFileSync(new URL('./App.vue', import.meta.url), 'utf8')

describe('AI section tabs', () => {
  it('uses primary tab styling for top-level AI sections', () => {
    expect(app).toContain("import Tabs from '@portal/portalkit/Tabs.vue'")
    const tabsTag = app.match(/<Tabs\b[\s\S]*?\/>/g)?.find((tag) => tag.includes('aria-label="AI sections"'))
    expect(tabsTag).toBeDefined()
    expect(tabsTag).toMatch(/\/>$/)
    expect(tabsTag).not.toContain('k-tabs--compact')
    expect(tabsTag).not.toContain('k-tabs--secondary')
    expect(tabsTag).not.toMatch(/:?variant\s*=\s*["'][^"']*secondary/)
  })
})
