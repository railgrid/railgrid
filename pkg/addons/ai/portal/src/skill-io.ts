// Import and export of a Skill as v1's library did it: a SKILL.md, or a
// .skill.json holding the object (or just its document and resources).

import { parseSkillDocument, skillPackageName } from './skill-document'
import type { Skill, SkillResource } from './types'

export function skillExport(skill: Skill) {
  return {
    apiVersion: 'ai.railgrid.ai/v1alpha1',
    kind: 'Skill',
    metadata: { name: skill.name },
    spec: { document: skill.document, resources: skill.resources.map(resource => ({ name: resource.name, content: resource.content })) },
  }
}

export function importSkillFile(filename: string, text: string): { packageName: string; document: string; resources: SkillResource[] } {
  if (filename.toLowerCase().endsWith('.json')) {
    const value = JSON.parse(text) as { metadata?: { name?: string }; packageName?: string; spec?: { document?: string; resources?: SkillResource[] }; document?: string; resources?: SkillResource[] }
    const document = value.spec?.document ?? value.document
    if (typeof document !== 'string') throw new Error('The import file needs a spec.document or document string.')
    const parsed = parseSkillDocument(document)
    const resources = (value.spec?.resources ?? value.resources ?? []).map(resource => ({ name: String(resource.name ?? ''), content: String(resource.content ?? '') }))
    return { packageName: value.metadata?.name || value.packageName || skillPackageName(parsed.name), document, resources }
  }
  const parsed = parseSkillDocument(text)
  return { packageName: skillPackageName(parsed.name), document: text, resources: [] }
}
