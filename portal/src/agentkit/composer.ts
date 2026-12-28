/** Neutral content contracts shared by AI conversation surfaces. */
export interface AgentKitAttachmentReceipt {
  id: string
  filename: string
  contentType: string
  sizeBytes: number
  sha256: string
  createdAt: string
}

export interface AgentKitSkill {
  id: string
  name: string
  description: string
  scope: string
  icon?: string
  enabled?: boolean
  editable?: boolean
  packagePath?: string
  packageName?: string
  version?: string
  digest?: string
  contentDigest?: string
  status?: string
  // tags are the skill's own (its SKILL.md frontmatter), normalised.
  tags?: string[]
  // pinned: the agent names it in spec.skills, so every turn already has it.
  pinned?: boolean
}

export interface AgentKitResourceRef {
  apiVersion: string
  kind: string
  resource: string
  name: string
}

export interface AgentKitContextResource {
  provider: string
  resourceRef: AgentKitResourceRef
  uid?: string
  resourceVersion?: string
}

export interface AgentKitAnnotationPart {
  type: 'annotation'
  /** Provider-owned annotation data is opaque to AgentKit. */
  annotation: unknown
}

export interface AgentKitQuotePart {
  type: 'quote'
  text: string
  label?: string
  source?: string
}

export interface AgentKitQuoteInput {
  text: string
  label?: string
  source?: string
}

export type AgentKitComposerPart =
  | { type: 'text'; text: string }
  | { type: 'skill'; skillID: string }
  | { type: 'command'; commandID: string; label?: string }
  | { type: 'resource'; resourceIndex: number }
  | AgentKitQuotePart
  | AgentKitAnnotationPart
  | { type: 'attachment'; attachment: AgentKitAttachmentReceipt }

export interface AgentKitComposerState {
  content: string
  contentParts: AgentKitComposerPart[]
  skills: AgentKitSkill[]
  contextResources: AgentKitContextResource[]
  attachmentsPending?: boolean
}

export interface AgentKitResourceType {
  provider: string
  providerDisplayName: string
  apiVersion: string
  kind: string
  resource: string
}

export interface AgentKitResourceProvider {
  name: string
  displayName: string
  resourceTypes: AgentKitResourceType[]
}

/** Minimal shape accepted from a provider catalog response. */
export interface AgentKitProviderCatalogEntry {
  name?: unknown
  displayName?: unknown
  ready?: unknown
  export?: unknown
}

/** A provider export resource coordinate before it is checked for safe use. */
export interface AgentKitBoundResourceCoordinate {
  apiVersion?: unknown
  kind?: unknown
  resource?: unknown
}

export interface AgentKitResourceInstance extends AgentKitContextResource {
  providerDisplayName?: string
  uid?: string
  resourceVersion?: string
}

export interface AgentKitResourceGroup<T extends AgentKitResourceInstance = AgentKitResourceInstance> {
  type: AgentKitResourceType
  items: T[]
}

export interface AgentKitResourceDiscoveryResult<T extends AgentKitResourceInstance = AgentKitResourceInstance> {
  groups: AgentKitResourceGroup<T>[]
  warnings: string[]
}

const RESOURCE_DNS_LABEL = /^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$/
const RESOURCE_VERSION = /^[a-z][a-z0-9]*$/
const RESOURCE_NAME = /^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$/
const RESOURCE_KIND = /^[A-Za-z][A-Za-z0-9]*$/

function recordValue(value: unknown): Record<string, unknown> | null {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
    ? value as Record<string, unknown>
    : null
}

/** Validate the API version, Kind, and plural REST name published by an action. */
export function parseAgentKitBoundResource(
  bound: AgentKitBoundResourceCoordinate | null | undefined,
): Omit<AgentKitResourceType, 'provider' | 'providerDisplayName'> | null {
  if (!bound) return null
  const apiVersion = typeof bound.apiVersion === 'string' ? bound.apiVersion.trim() : ''
  const separator = apiVersion.indexOf('/')
  if (separator <= 0 || separator === apiVersion.length - 1 || apiVersion.indexOf('/', separator + 1) >= 0) return null
  const group = apiVersion.slice(0, separator)
  const version = apiVersion.slice(separator + 1)
  const kind = typeof bound.kind === 'string' ? bound.kind.trim() : ''
  const resource = typeof bound.resource === 'string' ? bound.resource.trim() : ''
  const validGroup = group.length <= 253 && group.split('.').every((label) => label.length > 0 && label.length <= 63 && RESOURCE_DNS_LABEL.test(label))
  if (!validGroup || !RESOURCE_VERSION.test(version) || !RESOURCE_NAME.test(resource) || !RESOURCE_KIND.test(kind)) return null
  return { apiVersion: `${group}/${version}`, kind, resource }
}

/** Project Ready provider entries to their usable, non-deprecated action resource types. */
export function agentKitResourceProviders(providers: readonly AgentKitProviderCatalogEntry[]): AgentKitResourceProvider[] {
  return providers
    .filter((provider) => recordValue(provider)?.ready === true && typeof recordValue(provider)?.name === 'string' && (recordValue(provider)?.name as string).trim().length > 0)
    .map((provider) => {
      const entry = recordValue(provider)!
      const name = (entry.name as string).trim()
      const displayName = typeof entry.displayName === 'string' && entry.displayName.trim() ? entry.displayName.trim() : name
      const exportSpec = recordValue(entry.export)
      const resources = Array.isArray(exportSpec?.resources) ? exportSpec.resources : []
      const seen = new Set<string>()
      const resourceTypes: AgentKitResourceType[] = []
      for (const value of resources) {
        const resource = recordValue(value)
        if (!resource || !Array.isArray(resource.actions)) continue
        const hasUsableAction = resource.actions.some((actionValue) => {
          const action = recordValue(actionValue)
          const deprecation = recordValue(action?.deprecation)
          return !deprecation?.deprecated
        })
        if (!hasUsableAction) continue
        const parsed = parseAgentKitBoundResource({
          apiVersion: resource.apiVersion,
          kind: resource.kind,
          resource: resource.name,
        })
        if (!parsed) continue
        const type = { provider: name, providerDisplayName: displayName, ...parsed }
        const key = [type.provider, type.apiVersion, type.kind, type.resource].join('\u0000')
        if (seen.has(key)) continue
        seen.add(key)
        resourceTypes.push(type)
      }
      resourceTypes.sort((a, b) => a.kind.localeCompare(b.kind) || a.apiVersion.localeCompare(b.apiVersion) || a.resource.localeCompare(b.resource))
      return { name, displayName, resourceTypes }
    })
    .filter((provider) => provider.resourceTypes.length > 0)
    .sort((a, b) => a.displayName.localeCompare(b.displayName) || a.name.localeCompare(b.name))
}

/** Project Kubernetes list rows to bounded resource identity metadata only. */
export function agentKitResourceInstances(type: AgentKitResourceType, rows: readonly unknown[]): AgentKitResourceInstance[] {
  const seen = new Set<string>()
  const items: AgentKitResourceInstance[] = []
  for (const value of rows) {
    const metadata = recordValue(recordValue(value)?.metadata)
    if (!metadata) continue
    const name = typeof metadata.name === 'string' ? metadata.name.trim() : ''
    if (!name || seen.has(name)) continue
    seen.add(name)
    const item: AgentKitResourceInstance = {
      provider: type.provider,
      providerDisplayName: type.providerDisplayName,
      resourceRef: { apiVersion: type.apiVersion, kind: type.kind, resource: type.resource, name },
    }
    if (typeof metadata.uid === 'string') item.uid = metadata.uid
    if (typeof metadata.resourceVersion === 'string') item.resourceVersion = metadata.resourceVersion
    items.push(item)
  }
  return items.sort((a, b) => a.resourceRef.name.localeCompare(b.resourceRef.name))
}

/** List each bound type independently, retaining successes and sanitizing failures. */
export async function discoverAgentKitResources<T extends AgentKitResourceInstance>(
  types: readonly AgentKitResourceType[],
  listResourceType: (type: AgentKitResourceType) => Promise<AgentKitResourceGroup<T>>,
): Promise<AgentKitResourceDiscoveryResult<T>> {
  const settled = await Promise.allSettled(types.map((type) => listResourceType(type)))
  const groups: AgentKitResourceGroup<T>[] = []
  const warnings: string[] = []
  settled.forEach((result, index) => {
    const type = types[index]
    if (result.status === 'fulfilled') groups.push(result.value)
    else warnings.push(`${type.kind} resources are temporarily unavailable.`)
  })
  groups.sort((a, b) => a.type.kind.localeCompare(b.type.kind) || a.type.apiVersion.localeCompare(b.type.apiVersion) || a.type.resource.localeCompare(b.type.resource))
  return { groups, warnings }
}

export interface AgentKitSlashCommand {
  id: string
  label: string
  description: string
  action?: boolean
  inline?: boolean
  active?: boolean
  badge?: string
  icon?: 'side-question' | 'plan' | 'harness'
  source?: 'railgrid' | 'harness'
  group?: string
  inputHint?: string
}

export const MAX_AGENTKIT_COMMAND_ID_CHARS = 64

/**
 * Validate and normalize an inline slash command identifier: trim, strip
 * leading slashes, reject whitespace/control characters or overlong IDs, and
 * return '' when invalid.
 */
export function normalizeAgentKitCommandID(raw: unknown): string {
  if (typeof raw !== 'string') return ''
  const cleaned = raw.trim().replace(/^\/+/, '')
  if (!cleaned || cleaned.length > MAX_AGENTKIT_COMMAND_ID_CHARS) return ''
  if (/[\s\u0000-\u001F\u007F]/u.test(cleaned)) return ''
  return cleaned
}

export type AgentKitCommandPart = Extract<AgentKitComposerPart, { type: 'command' }>

export function isPlanCommandID(commandID: unknown): boolean {
  return normalizeAgentKitCommandID(commandID).toLowerCase() === 'plan'
}

/**
 * Validate and normalize an inline command part (`{ type: 'command', commandID, label? }`).
 * Returns null when invalid or when `/plan` is excluded (default).
 */
export function sanitizeAgentKitCommandPart(
  raw: unknown,
  options?: { allowPlan?: boolean },
): AgentKitCommandPart | null {
  if (!raw || typeof raw !== 'object') return null
  const candidate = raw as Record<string, unknown>
  if (candidate.type !== 'command' || typeof candidate.commandID !== 'string') return null
  const commandID = normalizeAgentKitCommandID(candidate.commandID)
  if (!commandID) return null
  if (options?.allowPlan !== true && isPlanCommandID(commandID)) return null
  const label = typeof candidate.label === 'string' && candidate.label.trim()
    ? candidate.label.trim().slice(0, MAX_AGENTKIT_COMMAND_ID_CHARS)
    : undefined
  return { type: 'command', commandID, ...(label ? { label } : {}) }
}

export function isHarnessSlashCommand(command: Pick<AgentKitSlashCommand, 'source' | 'icon'>): boolean {
  return command.source === 'harness' || command.icon === 'harness'
}

export type AgentKitDirectPaletteEntry =
  | { kind: 'command'; section: 'railgrid' | 'harness'; command: AgentKitSlashCommand }
  | { kind: 'skill'; section: 'railgrid'; skill: AgentKitSkill }

export interface AgentKitDirectPaletteSections {
  hasHarnessCommands: boolean
  harnessLabel: string
  railgridCommands: AgentKitSlashCommand[]
  skills: AgentKitSkill[]
  harnessCommands: AgentKitSlashCommand[]
  showRailgridHeader: boolean
  showHarnessHeader: boolean
  skillStartIndex: number
  harnessStartIndex: number
  entries: AgentKitDirectPaletteEntry[]
}

/**
 * Partition direct-skills palette items into priority-ordered Railgrid and
 * Harness sections: Railgrid UI commands + enabled Railgrid skills come first,
 * followed by local harness commands. Section headers only appear when the
 * agent exposes harness commands.
 */
export function buildAgentKitDirectPaletteSections(
  allActionCommands: readonly AgentKitSlashCommand[],
  filteredActionCommands: readonly AgentKitSlashCommand[],
  filteredSkills: readonly AgentKitSkill[],
): AgentKitDirectPaletteSections {
  const allHarnessCommands = allActionCommands.filter(isHarnessSlashCommand)
  const hasHarnessCommands = allHarnessCommands.length > 0
  const harnessLabel = allHarnessCommands.find((cmd) => cmd.group?.trim())?.group?.trim()
    || allHarnessCommands.find((cmd) => cmd.badge?.trim())?.badge?.trim()
    || 'Harness'
  const railgridCommands = filteredActionCommands.filter((cmd) => !isHarnessSlashCommand(cmd))
  const harnessCommands = filteredActionCommands.filter(isHarnessSlashCommand)
  const skills = [...filteredSkills]
  const skillStartIndex = railgridCommands.length
  const harnessStartIndex = skillStartIndex + skills.length
  const showRailgridHeader = hasHarnessCommands && (railgridCommands.length > 0 || skills.length > 0)
  const showHarnessHeader = hasHarnessCommands && harnessCommands.length > 0
  const entries: AgentKitDirectPaletteEntry[] = [
    ...railgridCommands.map((command): AgentKitDirectPaletteEntry => ({ kind: 'command', section: 'railgrid', command })),
    ...skills.map((skill): AgentKitDirectPaletteEntry => ({ kind: 'skill', section: 'railgrid', skill })),
    ...harnessCommands.map((command): AgentKitDirectPaletteEntry => ({ kind: 'command', section: 'harness', command })),
  ]
  return {
    hasHarnessCommands,
    harnessLabel,
    railgridCommands,
    skills,
    harnessCommands,
    showRailgridHeader,
    showHarnessHeader,
    skillStartIndex,
    harnessStartIndex,
    entries,
  }
}

export function filterAgentKitSlashCommands(query: string, commands: readonly AgentKitSlashCommand[]): AgentKitSlashCommand[] {
  const normalized = query.trim().toLowerCase()
  if (!normalized) return [...commands]
  return commands.filter((command) => command.id.toLowerCase().includes(normalized) || command.description.toLowerCase().includes(normalized))
}

export function parseAgentKitActionCommand(
  text: string,
  commands: readonly AgentKitSlashCommand[],
  options?: { includeInline?: boolean },
): { id: string; argument: string } | null {
  const match = /^\/([A-Za-z0-9_:-]+)(?:\s+([\s\S]*))?$/u.exec(text.trim())
  if (!match) return null
  const name = match[1].toLowerCase()
  const includeInline = options?.includeInline === true
  const command = commands.find((candidate) =>
    candidate.action === true
    && (includeInline || candidate.inline !== true)
    && candidate.id.toLowerCase() === name,
  )
  if (!command) return null
  return { id: command.id, argument: (match[2] ?? '').trim() }
}

export interface LeadingHarnessCommandInsertPlan {
  replaceStart: number
  replaceEnd: number
  needsLeadingSpace: boolean
  needsTrailingSpace: boolean
  nextCaret: number
}

/**
 * Compute safe, non-inverted DOM replacement offsets and caret position for
 * inserting a leading harness command chip (optionally right after a leading
 * /plan chip), consuming duplicate separating spaces cleanly.
 */
export function planLeadingHarnessCommandInsert(params: {
  visibleText: string
  planEndOffset: number
  removedTokenStart: number | null
  chipLength: number
}): LeadingHarnessCommandInsertPlan {
  const { visibleText, removedTokenStart, chipLength } = params
  const planEnd = Math.max(0, Math.min(params.planEndOffset, visibleText.length))
  const leadingSepMatch = /^[ \t]+/.exec(visibleText.slice(planEnd))
  const leadingSepLen = leadingSepMatch ? leadingSepMatch[0].length : 0
  const wsEnd = planEnd + leadingSepLen
  const needsLeadingSpace = planEnd > 0 && leadingSepLen === 0
  const replaceStart = planEnd > 0 ? planEnd + Math.min(1, leadingSepLen) : 0
  const replaceEnd = Math.max(replaceStart, wsEnd)
  const afterChar = visibleText.slice(replaceEnd, replaceEnd + 1)
  const needsTrailingSpace = !afterChar || !/\s/.test(afterChar)
  const insertedLen = (needsLeadingSpace ? 1 : 0) + chipLength + (needsTrailingSpace ? 1 : 0)
  const replacedLen = replaceEnd - replaceStart
  const nextCaret = removedTokenStart !== null && removedTokenStart > wsEnd
    ? removedTokenStart + (insertedLen - replacedLen)
    : replaceStart + insertedLen
  return { replaceStart, replaceEnd, needsLeadingSpace, needsTrailingSpace, nextCaret }
}

export const MAX_AGENTKIT_COMPOSER_PARTS = 64
export const MAX_AGENTKIT_COMPOSER_CHIPS = 8
export const MAX_AGENTKIT_QUOTE_CHARS = 4000
export const MAX_AGENTKIT_QUOTE_CHIPS = 12
export const MAX_AGENTKIT_QUOTE_LABEL_CHARS = 120
export const MAX_AGENTKIT_QUOTE_SOURCE_CHARS = 160

function sanitizeQuoteMeta(raw: unknown, maxChars: number): string | undefined {
  if (typeof raw !== 'string') return undefined
  const cleaned = raw.replace(/[\x00-\x1f\x7f]+/g, ' ').replace(/\s+/g, ' ').trim()
  if (!cleaned) return undefined
  return Array.from(cleaned).slice(0, maxChars).join('').trim() || undefined
}

function trimQuoteText(raw: string): string {
  if (!raw.trim()) return ''
  // Preserve leading/trailing tabs on TSV rows (e.g. empty top-left corner cell).
  if (raw.includes('\t')) {
    return raw.replace(/^(?:[ \t]*\r?\n)+|(?:\r?\n[ \t]*)+$/g, '')
  }
  return raw.trim()
}

/** Validate and bound a quote part (accepting a plain string or quote object). */
export function sanitizeAgentKitQuotePart(raw: unknown): AgentKitQuotePart | null {
  if (typeof raw === 'string') {
    const text = trimQuoteText(Array.from(trimQuoteText(raw)).slice(0, MAX_AGENTKIT_QUOTE_CHARS).join(''))
    return text ? { type: 'quote', text } : null
  }
  if (!raw || typeof raw !== 'object') return null
  const candidate = raw as { text?: unknown; label?: unknown; source?: unknown }
  if (typeof candidate.text !== 'string') return null
  const text = trimQuoteText(Array.from(trimQuoteText(candidate.text)).slice(0, MAX_AGENTKIT_QUOTE_CHARS).join(''))
  if (!text) return null
  const label = sanitizeQuoteMeta(candidate.label, MAX_AGENTKIT_QUOTE_LABEL_CHARS)
  const source = sanitizeQuoteMeta(candidate.source, MAX_AGENTKIT_QUOTE_SOURCE_CHARS)
  return {
    type: 'quote',
    text,
    ...(label ? { label } : {}),
    ...(source ? { source } : {}),
  }
}

/** Return true when two quotes carry the same normalized content, label, and source. */
export function isSameAgentKitQuote(a: AgentKitQuoteInput, b: AgentKitQuoteInput): boolean {
  const qa = sanitizeAgentKitQuotePart(a)
  const qb = sanitizeAgentKitQuotePart(b)
  if (!qa || !qb) return false
  return qa.text === qb.text && (qa.label ?? '') === (qb.label ?? '') && (qa.source ?? '') === (qb.source ?? '')
}

/** Collapse whitespace runs and bound a quote chip label cleanly by code points. */
export function formatAgentKitQuoteLabel(text: string, maxChars = 72): string {
  const collapsed = text.replace(/\s+/g, ' ').trim()
  if (!collapsed) return ''
  const limit = Math.max(1, maxChars)
  const chars = Array.from(collapsed)
  if (chars.length <= limit) return collapsed
  return `${chars.slice(0, Math.max(1, limit - 1)).join('').trimEnd()}…`
}

export function assistantComposerPlainContent(parts: readonly AgentKitComposerPart[]): string {
  return parts.filter((part) => part.type === 'text').map((part) => part.text).join('')
}

export function agentKitResourceSelectionKey(resource: AgentKitContextResource): string {
  const ref = resource.resourceRef
  return [resource.provider, ref.apiVersion, ref.kind, ref.resource, ref.name].join('\u0000')
}

export interface AgentKitSlashToken {
  start: number
  end: number
  query: string
}

export function assistantSlashToken(value: string, caret = value.length): AgentKitSlashToken | null {
  const boundedCaret = Math.max(0, Math.min(caret, value.length))
  const prefix = value.slice(0, boundedCaret)
  const slash = prefix.search(/(?:^|\s)\/([A-Za-z0-9_:-]*)$/u)
  if (slash < 0) return null
  const start = prefix.lastIndexOf('/')
  if (start < 0) return null
  const query = prefix.slice(start + 1)
  if (!/^[A-Za-z0-9_:-]*$/u.test(query)) return null
  return { start, end: boundedCaret, query: query.toLowerCase() }
}

export function consumeAssistantSlashToken(value: string, token = assistantSlashToken(value)): string {
  if (!token) {
    const match = /(?:^|\s)\/([A-Za-z0-9_:-]+)(?=\s|$)/u.exec(value)
    if (match) {
      const start = match.index + (match[0].startsWith('/') ? 0 : match[0].length - match[1].length - 1)
      token = { start, end: start + match[1].length + 1, query: match[1].toLowerCase() }
    }
  }
  if (!token) return value
  const before = value.slice(0, token.start)
  const after = value.slice(token.end).replace(/^[ \t]+/u, '')
  return `${before}${after}`
}
