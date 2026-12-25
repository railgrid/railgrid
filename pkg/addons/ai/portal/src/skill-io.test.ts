import { describe, expect, it } from 'vitest'
import { createSkillDocument, parseSkillDocument, setSkillDocumentTags, validateSkillResources } from './skill-document'
import { importSkillFile, skillExport } from './skill-io'

const document = createSkillDocument('Rollout review', 'Review a rollout before it ships.', 'Check the canary.\n')

describe('skill import and export', () => {
  it('round-trips an exported skill', () => {
    const exported = skillExport({ name: 'rollout-review', document, resources: [{ name: 'refs/a.md', content: 'A' }] })
    const imported = importSkillFile('rollout-review.skill.json', JSON.stringify(exported))
    expect(imported).toEqual({ packageName: 'rollout-review', document, resources: [{ name: 'refs/a.md', content: 'A' }] })
  })

  it('imports a bare SKILL.md, named after its name', () => {
    expect(importSkillFile('SKILL.md', document)).toEqual({ packageName: 'rollout-review', document, resources: [] })
  })

  it('refuses a file without a document', () => {
    expect(() => importSkillFile('x.json', '{"spec":{}}')).toThrow(/document/)
    expect(() => importSkillFile('SKILL.md', 'no frontmatter')).toThrow(/frontmatter/)
  })
})

describe('skill document checks', () => {
  it('parses the frontmatter and refuses unsafe resources', () => {
    expect(parseSkillDocument(document)).toMatchObject({ name: 'Rollout review', description: 'Review a rollout before it ships.' })
    expect(() => validateSkillResources(document, [{ name: '../escape', content: 'x' }])).toThrow(/clean relative paths/)
    expect(() => validateSkillResources(document, [{ name: 'SKILL.md', content: 'x' }])).toThrow(/SKILL\.md/)
    expect(() => validateSkillResources(document, [{ name: 'refs/SKILL.md', content: 'x' }])).toThrow(/SKILL\.md/)
    expect(validateSkillResources(document, [{ name: '', content: '' }, { name: ' a.md ', content: 'x' }])).toEqual([{ name: 'a.md', content: 'x' }])
  })

  it('allows packages up to 1 MiB and rejects larger packages', () => {
    const chunk = 'x'.repeat(60 * 1024)
    const withinLimit = Array.from({ length: 10 }, (_, i) => ({ name: `refs/part-${String(i).padStart(2, '0')}.md`, content: chunk }))
    expect(validateSkillResources(document, withinLimit)).toHaveLength(10)

    const overLimit = Array.from({ length: 18 }, (_, i) => ({ name: `refs/part-${String(i).padStart(2, '0')}.md`, content: chunk }))
    expect(() => validateSkillResources(document, overLimit)).toThrow(/1 MiB or smaller/)
  })
})

describe('skill tags', () => {
  const tagged = '---\nname: "Rollout review"\ndescription: "Review a rollout before it ships."\ntags: [Writing, design, "not a tag", design]\n---\nCheck the canary.\n'

  it('reads the frontmatter tags, normalised, and none when there are none', () => {
    expect(parseSkillDocument(tagged).tags).toEqual(['writing', 'design'])
    expect(parseSkillDocument(document).tags).toEqual([])
    expect(parseSkillDocument('---\nname: a\ndescription: b\ntags: writing\n---\n').tags).toEqual([])
    expect(parseSkillDocument('---\nname: a\ndescription: b\ntags:\n  - slides\n  - {x: 1}\n---\n').tags).toEqual(['slides'])
  })

  it('writes tags into the frontmatter and keeps the rest of the document', () => {
    const next = setSkillDocumentTags(document, ['Slides', 'design', 'slides', 'no good'])
    expect(parseSkillDocument(next)).toEqual({ name: 'Rollout review', description: 'Review a rollout before it ships.', body: 'Check the canary.\n', tags: ['slides', 'design'] })
    expect(next).toContain('tags: [slides, design]')
    expect(setSkillDocumentTags(next, ['writing'])).toContain('tags: [writing]')
  })

  it('removes the key when the last tag goes', () => {
    const cleared = setSkillDocumentTags(tagged, [])
    expect(cleared).not.toContain('tags')
    expect(parseSkillDocument(cleared)).toMatchObject({ name: 'Rollout review', tags: [] })
    expect(setSkillDocumentTags(document, [])).toBe(document)
  })

  it('keeps frontmatter it does not know, and refuses a document it cannot read', () => {
    const extra = '---\nname: a\ndescription: b\nlicense: MIT\n---\nBody\n---\nnot frontmatter\n'
    const next = setSkillDocumentTags(extra, ['code'])
    expect(next).toContain('license: MIT')
    expect(parseSkillDocument(next).body).toBe('Body\n---\nnot frontmatter\n')
    expect(() => setSkillDocumentTags('no frontmatter', ['code'])).toThrow(/frontmatter/)
  })

  it('creates a document with tags', () => {
    expect(parseSkillDocument(createSkillDocument('n', 'd', 'b', ['UI', 'apps'])).tags).toEqual(['ui', 'apps'])
  })

  it('keeps tags through export and import', () => {
    const exported = skillExport({ name: 'rollout-review', document: tagged, resources: [] })
    const imported = importSkillFile('rollout-review.skill.json', JSON.stringify(exported))
    expect(imported.document).toBe(tagged)
    expect(parseSkillDocument(importSkillFile('SKILL.md', tagged).document).tags).toEqual(['writing', 'design'])
  })
})
