import { describe, expect, it } from 'vitest'
import { createSkillDocument, parseSkillDocument, validateSkillResources } from './skill-document'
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
    expect(validateSkillResources(document, [{ name: '', content: '' }, { name: ' a.md ', content: 'x' }])).toEqual([{ name: 'a.md', content: 'x' }])
  })
})
