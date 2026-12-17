// The workspace's skill catalog as the library page reads it: every skill of
// the three sources (the platform's, the bound add-ons', the workspace's
// own), as the hub's MCP service answers it at
// /services/mcp/clusters/<cluster>/skills. What is here is the page's own
// reckoning over that answer: tags, filters, and the overrides a toggle
// writes to SkillSettings/default.

export type SkillSource = 'platform' | 'addon' | 'user'

// SkillAttribution is who a skill is by and on what terms, from its
// frontmatter: the credit the view shows. It is text the skill's author
// wrote, never trusted markup, and source is only ever an http(s) address.
export interface SkillAttribution {
  author?: string
  license?: string
  source?: string
  changes?: string
}

// skillAttribution reads the catalog's attribution of one skill, or nothing
// when it names none.
export function skillAttribution(raw: unknown): SkillAttribution | undefined {
  if (!raw || typeof raw !== 'object') return undefined
  const value = raw as Record<string, unknown>
  const line = (field: unknown, limit: number) => {
    const text = typeof field === 'string' ? field.trim() : ''
    // eslint-disable-next-line no-control-regex
    return text && text.length <= limit && !/[\u0000-\u001f\u007f]/.test(text) ? text : ''
  }
  const out: SkillAttribution = {}
  const author = line(value.author, 128)
  const license = line(value.license, 64)
  const changes = line(value.changes, 512)
  const source = line(value.source, 512)
  if (author) out.author = author
  if (license) out.license = license
  if (changes) out.changes = changes
  if (source) {
    try {
      const address = new URL(source)
      if ((address.protocol === 'https:' || address.protocol === 'http:') && !address.username && !address.password) out.source = address.toString()
    } catch {
      // Not an address: left out.
    }
  }
  return Object.keys(out).length ? out : undefined
}

// creditLine is the short credit of a skill, for a list row: who it is by
// and on what terms.
export function creditLine(attribution: SkillAttribution | undefined): string {
  if (!attribution) return ''
  return [attribution.author ? `by ${attribution.author}` : '', attribution.license ?? ''].filter(Boolean).join(' · ')
}

// SkillView is one skill of the catalog.
export interface SkillView {
  // id is the qualified id, what a SkillSettings override names.
  id: string
  name: string
  description: string
  source: SkillSource
  // addon is the add-on's name, for source addon.
  addon?: string
  tags: string[]
  // attribution is the skill's credit, when its frontmatter gives one.
  attribution?: SkillAttribution
  enabled: boolean
  defaultEnabled: boolean
  // editable is true only for the workspace's own skills.
  editable: boolean
  files: string[]
  // overrides are the ids of the SkillSettings overrides that name the
  // skill, as written there: its id, or another name the catalog knows it by.
  overrides?: string[]
}

export interface SkillCatalog {
  skills: SkillView[]
  warnings: string[]
  catalogDigest: string
}

export interface SkillFile {
  path: string
  size: number
}

// SkillDetail is one skill with its instructions and its files' metadata.
export interface SkillDetail extends SkillView {
  content: string
  resources: SkillFile[]
}

// SkillOverride is one entry of SkillSettings/default spec.overrides.
export interface SkillOverride {
  id: string
  enabled: boolean
}

export const MAX_SKILL_TAGS = 16
export const MAX_SKILL_OVERRIDES = 512
const TAG_PATTERN = /^[a-z0-9][a-z0-9-]{0,31}$/

// RECOMMENDED_TAGS is the vocabulary the platform documents. It is offered,
// not enforced.
export const RECOMMENDED_TAGS: readonly string[] = ['writing', 'design', 'ui', 'slides', 'documents', 'sheets', 'data', 'code', 'apps', 'addons', 'auth', 'planning']

// normalizeTags is the tags in value as the catalog keeps them: lowercased,
// the ones that are not a tag dropped, deduplicated, at most max.
export function normalizeTags(value: unknown, max = MAX_SKILL_TAGS): string[] {
  if (!Array.isArray(value)) return []
  const out: string[] = []
  for (const raw of value) {
    if (typeof raw !== 'string') continue
    const tag = raw.trim().toLowerCase()
    if (!TAG_PATTERN.test(tag) || out.includes(tag)) continue
    out.push(tag)
    if (out.length >= max) break
  }
  return out
}

// parseTagInput reads tags as a person types them: separated by commas or
// spaces, a leading # allowed. invalid are the words that are not a tag.
export function parseTagInput(text: string): { tags: string[]; invalid: string[] } {
  const words = text.split(/[\s,]+/).map(word => word.replace(/^#+/, '').trim()).filter(Boolean)
  const invalid = words.filter(word => !TAG_PATTERN.test(word.toLowerCase()))
  return { tags: normalizeTags(words), invalid }
}

function strings(value: unknown): string[] {
  return Array.isArray(value) ? value.filter((item): item is string => typeof item === 'string') : []
}

function source(value: unknown): SkillSource {
  return value === 'platform' || value === 'addon' ? value : 'user'
}

// skillView reads one entry of the endpoint's answer. An entry without an id
// is not one.
export function skillView(raw: unknown): SkillView | null {
  if (!raw || typeof raw !== 'object') return null
  const value = raw as Record<string, unknown>
  const id = typeof value.id === 'string' ? value.id : ''
  if (!id) return null
  const from = source(value.source)
  const enabled = value.enabled !== false
  return {
    id,
    name: typeof value.name === 'string' && value.name ? value.name : id,
    description: typeof value.description === 'string' ? value.description : '',
    source: from,
    ...(from === 'addon' && typeof value.addon === 'string' && value.addon ? { addon: value.addon } : {}),
    tags: normalizeTags(value.tags),
    ...(skillAttribution(value.attribution) ? { attribution: skillAttribution(value.attribution) } : {}),
    enabled,
    defaultEnabled: typeof value.defaultEnabled === 'boolean' ? value.defaultEnabled : enabled,
    editable: value.editable === true && from === 'user',
    files: strings(value.files),
    ...(strings(value.overrides).length ? { overrides: strings(value.overrides) } : {}),
  }
}

export function skillCatalog(raw: unknown): SkillCatalog {
  const value = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
  const skills = (Array.isArray(value.skills) ? value.skills : []).map(skillView).filter((skill): skill is SkillView => skill !== null)
  return { skills, warnings: strings(value.warnings), catalogDigest: typeof value.catalogDigest === 'string' ? value.catalogDigest : '' }
}

export function skillDetail(raw: unknown): SkillDetail | null {
  const view = skillView(raw)
  if (!view) return null
  const value = raw as Record<string, unknown>
  const resources: SkillFile[] = []
  for (const item of Array.isArray(value.resources) ? value.resources : []) {
    if (!item || typeof item !== 'object') continue
    const file = item as Record<string, unknown>
    if (typeof file.path === 'string' && file.path) resources.push({ path: file.path, size: typeof file.size === 'number' ? file.size : 0 })
  }
  return { ...view, content: typeof value.content === 'string' ? value.content : '', resources }
}

const WORKSPACE_PREFIX = 'workspace:'

// userSkillID is the catalog id of the workspace's Skill object name.
export function userSkillID(name: string): string {
  return WORKSPACE_PREFIX + name
}

// userSkillName is the Skill object a catalog id names, or '' for a skill of
// another source.
export function userSkillName(id: string): string {
  return id.startsWith(WORKSPACE_PREFIX) ? id.slice(WORKSPACE_PREFIX.length) : ''
}

// routeSkillID is the catalog id a route's name addresses: a qualified id as
// it is, a bare name as the workspace's own skill of that name.
export function routeSkillID(name: string | undefined): string {
  if (!name) return ''
  return name.includes(':') ? name : userSkillID(name)
}

// skillRouteName is routeSkillID's inverse: the workspace's own skills keep
// the short addresses they always had.
export function skillRouteName(id: string): string {
  return userSkillName(id) || id
}

export function sourceLabel(skill: Pick<SkillView, 'source' | 'addon'>): string {
  if (skill.source === 'platform') return 'Platform'
  if (skill.source === 'addon') return skill.addon ? `Add-on · ${skill.addon}` : 'Add-on'
  return 'Yours'
}

// catalogTags is every tag the skills carry, with how many carry it, the
// commonest first.
export function catalogTags(skills: readonly SkillView[]): { tag: string; count: number }[] {
  const counts = new Map<string, number>()
  for (const skill of skills) for (const tag of skill.tags) counts.set(tag, (counts.get(tag) ?? 0) + 1)
  return [...counts.entries()].map(([tag, count]) => ({ tag, count })).sort((a, b) => b.count - a.count || a.tag.localeCompare(b.tag))
}

export interface CatalogFilter {
  query?: string
  // tags keeps the skills carrying any of them.
  tags?: readonly string[]
  source?: SkillSource | ''
}

// filterCatalog keeps the skills the filter matches: every word of the query
// somewhere in the name, description, id, add-on or tags; any of the tags;
// the source.
export function filterCatalog<T extends SkillView>(skills: readonly T[], filter: CatalogFilter): T[] {
  const terms = (filter.query ?? '').trim().toLowerCase().split(/\s+/).filter(Boolean)
  const tags = filter.tags ?? []
  return skills.filter(skill => {
    if (filter.source && skill.source !== filter.source) return false
    if (tags.length && !tags.some(tag => skill.tags.includes(tag))) return false
    if (!terms.length) return true
    const searchable = [skill.name, skill.description, skill.id, skill.addon ?? '', ...skill.tags].join(' ').toLowerCase()
    return terms.every(term => searchable.includes(term))
  })
}

// nextOverrides is SkillSettings/default's overrides once skill is switched
// to enabled: its override written, or dropped when that is its source's
// default again. Every override that names the skill goes, the ones written
// under another name the catalog knows it by (skill.overrides) too, so one
// written by hand does not keep deciding. The other overrides are kept as
// they are.
export function nextOverrides(current: readonly SkillOverride[], skill: Pick<SkillView, 'id' | 'defaultEnabled' | 'overrides'>, enabled: boolean): SkillOverride[] {
  const names = new Set([skill.id, ...(skill.overrides ?? [])])
  const others = current.filter(override => !names.has(override.id))
  if (enabled === skill.defaultEnabled) return others
  if (others.length >= MAX_SKILL_OVERRIDES) throw new Error(`A workspace keeps at most ${MAX_SKILL_OVERRIDES} skill overrides. Return some skills to their default first.`)
  return [...others, { id: skill.id, enabled }]
}

// withOverrides is a SkillSettings object as read, with its overrides
// replaced: what an update sends. The rest of it is kept as it is. Its
// labels and annotations are somebody's, and an update that sent only a name
// and a resourceVersion would drop them.
export function withOverrides<T extends { spec?: Record<string, unknown> }>(current: T, overrides: readonly SkillOverride[]): T {
  return { ...current, spec: { ...(current.spec ?? {}), overrides: [...overrides] } }
}

// readOverrides is the overrides of a SkillSettings object as read.
export function readOverrides(raw: unknown): SkillOverride[] {
  if (!Array.isArray(raw)) return []
  const out: SkillOverride[] = []
  for (const item of raw) {
    if (!item || typeof item !== 'object') continue
    const { id, enabled } = item as Record<string, unknown>
    if (typeof id === 'string' && id && typeof enabled === 'boolean' && !out.some(existing => existing.id === id)) out.push({ id, enabled })
  }
  return out
}

export function formatBytes(size: number): string {
  if (size < 1024) return `${size} bytes`
  return `${(size / 1024).toFixed(size < 10 * 1024 ? 1 : 0)} KiB`
}
