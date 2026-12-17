import { describe, expect, it } from 'vitest'
import { catalogTags, creditLine, filterCatalog, nextOverrides, normalizeTags, parseTagInput, readOverrides, routeSkillID, skillAttribution, skillCatalog, skillDetail, skillView, skillRouteName, sourceLabel, userSkillName, withOverrides, MAX_SKILL_OVERRIDES, type SkillView } from './skill-catalog'

function view(patch: Partial<SkillView> & { id: string }): SkillView {
  return { name: patch.id, description: '', source: 'user', tags: [], enabled: true, defaultEnabled: true, editable: true, files: [], ...patch }
}

describe('tags', () => {
  it('normalises as the catalog does: lowercased, invalid dropped, deduplicated, at most 16', () => {
    expect(normalizeTags(['Writing', ' design ', 'writing', 'no spaces', '-lead', 'a'.repeat(33), 42, 'ui-2'])).toEqual(['writing', 'design', 'ui-2'])
    expect(normalizeTags(Array.from({ length: 20 }, (_, i) => `t${i}`))).toHaveLength(16)
    expect(normalizeTags('writing')).toEqual([])
    expect(normalizeTags(undefined)).toEqual([])
  })

  it('reads what a person types, and says which words are not tags', () => {
    expect(parseTagInput('#Slides, design  writing')).toEqual({ tags: ['slides', 'design', 'writing'], invalid: [] })
    expect(parseTagInput('ok bad_tag')).toEqual({ tags: ['ok'], invalid: ['bad_tag'] })
    expect(parseTagInput('  ')).toEqual({ tags: [], invalid: [] })
  })

  it('counts the tags a catalog carries, the commonest first', () => {
    expect(catalogTags([view({ id: 'a', tags: ['design', 'ui'] }), view({ id: 'b', tags: ['design'] }), view({ id: 'c' })])).toEqual([{ tag: 'design', count: 2 }, { tag: 'ui', count: 1 }])
  })
})

describe('the catalog as read', () => {
  it('reads the endpoint answer and tolerates what is missing', () => {
    const catalog = skillCatalog({
      skills: [
        { id: 'system:build-app', name: 'build-app', description: 'Build an app.', source: 'platform', tags: ['apps', 'Code'], enabled: false, defaultEnabled: true, editable: true, files: ['a.md', 7] },
        { id: 'addon:worksuite/worksuite-slides', name: 'worksuite-slides', source: 'addon', addon: 'worksuite', enabled: true },
        { id: 'workspace:mine', editable: true, overrides: ['workspace:mine', 4] },
        { name: 'no id' },
        null,
      ],
      warnings: ['addon: could not be listed', 3],
      catalogDigest: 'abc',
    })
    expect(catalog.catalogDigest).toBe('abc')
    expect(catalog.warnings).toEqual(['addon: could not be listed'])
    expect(catalog.skills).toEqual([
      { id: 'system:build-app', name: 'build-app', description: 'Build an app.', source: 'platform', tags: ['apps', 'code'], enabled: false, defaultEnabled: true, editable: false, files: ['a.md'] },
      { id: 'addon:worksuite/worksuite-slides', name: 'worksuite-slides', description: '', source: 'addon', addon: 'worksuite', tags: [], enabled: true, defaultEnabled: true, editable: false, files: [] },
      { id: 'workspace:mine', name: 'workspace:mine', description: '', source: 'user', tags: [], enabled: true, defaultEnabled: true, editable: true, files: [], overrides: ['workspace:mine'] },
    ])
    expect(skillCatalog(null)).toEqual({ skills: [], warnings: [], catalogDigest: '' })
  })

  it('reads a detail with its instructions and files', () => {
    expect(skillDetail({ id: 'system:x', source: 'platform', content: 'Do it.', resources: [{ path: 'ref/a.md', size: 12 }, { size: 1 }, 'x'] })).toMatchObject({ id: 'system:x', content: 'Do it.', resources: [{ path: 'ref/a.md', size: 12 }] })
    expect(skillDetail({})).toBeNull()
  })

  it('labels a source', () => {
    expect(sourceLabel({ source: 'platform' })).toBe('Platform')
    expect(sourceLabel({ source: 'addon', addon: 'worksuite' })).toBe('Add-on · worksuite')
    expect(sourceLabel({ source: 'addon' })).toBe('Add-on')
    expect(sourceLabel({ source: 'user' })).toBe('Yours')
  })

  it('addresses a workspace skill by its name and the others by their id', () => {
    expect(routeSkillID('review')).toBe('workspace:review')
    expect(routeSkillID('addon:worksuite/worksuite-slides')).toBe('addon:worksuite/worksuite-slides')
    expect(routeSkillID(undefined)).toBe('')
    expect(skillRouteName('workspace:review')).toBe('review')
    expect(skillRouteName('system:build-app')).toBe('system:build-app')
    expect(userSkillName('system:build-app')).toBe('')
  })

  it('filters by words, by any of the tags, and by source', () => {
    const skills = [
      view({ id: 'system:humanizer', name: 'humanizer', description: 'Rewrite prose.', source: 'platform', tags: ['writing'] }),
      view({ id: 'addon:worksuite/worksuite-slides', name: 'worksuite-slides', source: 'addon', addon: 'worksuite', tags: ['slides', 'design'] }),
      view({ id: 'workspace:unslop', name: 'unslop', tags: ['design', 'ui'] }),
    ]
    const ids = (filter: Parameters<typeof filterCatalog>[1]) => filterCatalog(skills, filter).map(skill => skill.id)
    expect(ids({})).toHaveLength(3)
    expect(ids({ tags: ['design'] })).toEqual(['addon:worksuite/worksuite-slides', 'workspace:unslop'])
    expect(ids({ tags: ['writing', 'ui'] })).toEqual(['system:humanizer', 'workspace:unslop'])
    expect(ids({ query: 'WORKSUITE slides' })).toEqual(['addon:worksuite/worksuite-slides'])
    expect(ids({ query: 'design', source: 'user' })).toEqual(['workspace:unslop'])
    expect(ids({ source: 'platform', tags: ['design'] })).toEqual([])
  })
})

describe('SkillSettings overrides', () => {
  const on = { id: 'system:build-app', defaultEnabled: true }
  const optIn = { id: 'system:heavy', defaultEnabled: false }

  it('writes an override that differs from the default', () => {
    expect(nextOverrides([], on, false)).toEqual([{ id: 'system:build-app', enabled: false }])
    expect(nextOverrides([], optIn, true)).toEqual([{ id: 'system:heavy', enabled: true }])
  })

  it('drops the override when the switch is the default again, and keeps the others', () => {
    const current = [{ id: 'system:build-app', enabled: false }, { id: 'workspace:mine', enabled: false }]
    expect(nextOverrides(current, on, true)).toEqual([{ id: 'workspace:mine', enabled: false }])
    expect(nextOverrides(current, optIn, false)).toEqual(current)
  })

  it('drops an override written under another name the catalog knows the skill by', () => {
    const slides = { id: 'addon:worksuite/worksuite-slides', defaultEnabled: true, overrides: ['addon:worksuite-slides'] }
    const current = [{ id: 'addon:worksuite-slides', enabled: false }, { id: 'workspace:mine', enabled: false }]
    expect(nextOverrides(current, slides, true)).toEqual([{ id: 'workspace:mine', enabled: false }])
    // Turning it off again writes its own id, and only that.
    expect(nextOverrides(current, slides, false)).toEqual([{ id: 'workspace:mine', enabled: false }, { id: 'addon:worksuite/worksuite-slides', enabled: false }])
    // Without the catalog saying so, a name is never guessed.
    expect(nextOverrides(current, { id: 'addon:worksuite/worksuite-slides', defaultEnabled: true }, true)).toEqual(current)
  })

  it('keeps the rest of the object it updates', () => {
    const current = {
      apiVersion: 'ai.railgrid.ai/v1alpha1', kind: 'SkillSettings',
      metadata: { name: 'default', resourceVersion: '7', uid: 'u1', labels: { team: 'docs' }, annotations: { 'example.com/note': 'kept' } },
      spec: { overrides: [{ id: 'system:build-app', enabled: false }], future: 'field' },
    }
    const next = withOverrides(current, [{ id: 'workspace:mine', enabled: false }])
    expect(next.metadata).toEqual(current.metadata)
    expect(next.spec).toEqual({ overrides: [{ id: 'workspace:mine', enabled: false }], future: 'field' })
    expect(current.spec.overrides).toEqual([{ id: 'system:build-app', enabled: false }])
  })

  it('replaces a stale override of the same skill', () => {
    expect(nextOverrides([{ id: 'system:heavy', enabled: false }], optIn, true)).toEqual([{ id: 'system:heavy', enabled: true }])
  })

  it('refuses to grow past what the object holds', () => {
    const full = Array.from({ length: MAX_SKILL_OVERRIDES }, (_, i) => ({ id: `workspace:s${i}`, enabled: false }))
    expect(() => nextOverrides(full, on, false)).toThrow(/at most 512/)
    expect(nextOverrides(full, { id: 'workspace:s0', defaultEnabled: true }, true)).toHaveLength(MAX_SKILL_OVERRIDES - 1)
  })

  it('reads the overrides of an object, the well-formed ones, each id once', () => {
    expect(readOverrides([{ id: 'a', enabled: false }, { id: 'a', enabled: true }, { id: '', enabled: true }, { id: 'b' }, null, { id: 'c', enabled: true }])).toEqual([{ id: 'a', enabled: false }, { id: 'c', enabled: true }])
    expect(readOverrides(undefined)).toEqual([])
  })
})

describe('attribution', () => {
  it('reads the credit a skill names and drops what is not one', () => {
    const view = skillView({
      id: 'system:humanize', name: 'humanize', source: 'platform',
      attribution: { author: ' Siqi Chen ', license: 'MIT', source: 'https://github.com/blader/humanizer', changes: 'Trimmed.' },
    })
    expect(view?.attribution).toEqual({ author: 'Siqi Chen', license: 'MIT', source: 'https://github.com/blader/humanizer', changes: 'Trimmed.' })
    expect(creditLine(view?.attribution)).toBe('by Siqi Chen · MIT')
    // A source that is not a web address, and text with a line break, are left out.
    expect(skillAttribution({ author: 'a\nb', source: 'javascript:alert(1)' })).toBeUndefined()
    expect(skillAttribution({ license: 'MIT', source: 'https://user:pw@example.com/x' })).toEqual({ license: 'MIT' })
    expect(skillView({ id: 'workspace:mine', source: 'user' })?.attribution).toBeUndefined()
    expect(creditLine(undefined)).toBe('')
  })
})
