import type { AgentKitSkill } from './composer'

// filterAssistantSkills keeps the skills every term of query matches. A term
// is looked for in the skill's name, description, id, package, scope and
// tags; a term written #tag is a tag filter, and matches only a skill that
// carries that tag.
export function filterAssistantSkills(
  skills: readonly AgentKitSkill[],
  query: string,
): AgentKitSkill[] {
  const terms = query.trim().toLowerCase().split(/\s+/).filter(Boolean)
  if (!terms.length) return [...skills]
  return skills.filter((skill) => {
    const tags = (skill.tags ?? []).map((tag) => tag.toLowerCase())
    const searchable = [
      skill.name,
      skill.description,
      skill.id,
      skill.packageName,
      skill.scope,
      ...tags,
    ].filter(Boolean).join(' ').toLowerCase()
    return terms.every((term) => (term.length > 1 && term.startsWith('#') ? tags.includes(term.slice(1)) : searchable.includes(term)))
  })
}

// assistantSkillTags is every tag the skills carry, sorted.
export function assistantSkillTags(skills: readonly AgentKitSkill[]): string[] {
  const tags = new Set<string>()
  for (const skill of skills) for (const tag of skill.tags ?? []) tags.add(tag.toLowerCase())
  return [...tags].sort()
}

// toggleSkillTagQuery adds #tag to query, or takes it out if it is there.
export function toggleSkillTagQuery(query: string, tag: string): string {
  const term = `#${tag.toLowerCase()}`
  const terms = query.trim().split(/\s+/).filter(Boolean)
  const without = terms.filter((existing) => existing.toLowerCase() !== term)
  return (without.length === terms.length ? [...terms, term] : without).join(' ')
}
