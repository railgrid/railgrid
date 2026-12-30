import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'

const app = readFileSync(new URL('./App.vue', import.meta.url), 'utf8')

describe('On-call section tabs', () => {
  it('uses primary Tabs with hrefs on top-level section routes', () => {
    expect(app).toContain("import Tabs, { type PortalTabItem } from '@portal/portalkit/Tabs.vue'")
    expect(app).toMatch(/href:\s*href\('on-call'\)/)
    expect(app).toMatch(/href:\s*href\('rotas'\)/)
    const tabsTag = app.match(/<Tabs\b[\s\S]*?\/>/g)?.find(tag => tag.includes(':tabs="tabs"'))
    expect(tabsTag).toBeDefined()
    expect(tabsTag).toContain('v-if="showTabs"')
    expect(tabsTag).toContain(':active="activeTab"')
    expect(tabsTag).not.toContain('k-tabs--compact')
    expect(tabsTag).not.toContain('k-tabs--secondary')
    expect(tabsTag).not.toMatch(/:?variant\s*=\s*["'][^"']*secondary/)
  })
})
