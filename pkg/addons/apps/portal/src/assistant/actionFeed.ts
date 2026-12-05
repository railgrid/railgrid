// The action feed: App Studio's assistantActionFeed.ts, reading the payloads
// the apps add-on adds to a tool item's Data (actionfeed package doc):
// `action` (the row), `toolCall` (with `mutation` and `previewInspection`)
// and `capture`. Strict as v1 was: an unknown key or an out-of-bounds field
// drops the row rather than show unvalidated tool data.
//
// Changed from v1: `sequence` is optional in v2 ("when known"); a row
// without one takes the item's transcript sequence. The `configuration`
// diagnostic category is v2's addition.

import type {
  ActionDiagnostic, ActionFeedItem, ActionKind, ActionRow, ActionSeverity, ActionStatus, Capture, DiagnosticCategory,
  Item, Mutation, PreviewInspection, ToolCallPayload,
} from './types'
import { parseAssistantExecDisclosure } from './execDisclosure'

export interface ActionLogItem extends ActionRow {
  sourceIDs: string[]
}

const kinds = new Set<ActionKind>(['inspect', 'clarify', 'edit', 'run', 'commit', 'plan', 'other'])
const statuses = new Set<ActionStatus>(['running', 'waiting', 'succeeded', 'skipped', 'failed', 'rejected', 'canceled', 'retrying', 'recovered'])
const severities = new Set<ActionSeverity>(['normal', 'attention', 'error'])
const diagnosticCategories = new Set<DiagnosticCategory>(['configuration', 'timeout', 'permission', 'validation', 'runtime', 'provider', 'unknown'])
const itemKeys = new Set(['id', 'kind', 'mediaKind', 'status', 'title', 'target', 'outcome', 'count', 'severity', 'groupKey', 'groupTitle', 'sequence', 'recoveryOf', 'diagnostic', 'exec'])
const diagnosticKeys = new Set(['category', 'message', 'referenceID', 'code', 'operation', 'path', 'guidance'])
const textEncoder = new TextEncoder()

export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function boundedString(value: unknown, maxBytes: number, required = false): value is string {
  return typeof value === 'string'
    && textEncoder.encode(value).byteLength <= maxBytes
    && (!required || value.trim().length > 0)
}

function hasOnlyKeys(value: Record<string, unknown>, allowed: Set<string>): boolean {
  return Object.keys(value).every((key) => allowed.has(key))
}

export function parseDiagnostic(value: unknown): ActionDiagnostic | undefined {
  if (!isRecord(value) || !hasOnlyKeys(value, diagnosticKeys)) return undefined
  if (!diagnosticCategories.has(value.category as DiagnosticCategory)
    || !boundedString(value.message, 240, true)
    || !boundedString(value.referenceID, 120, true)
    || !boundedString(value.code ?? '', 64)
    || !boundedString(value.operation ?? '', 64)
    || !boundedString(value.path ?? '', 240)
    || !boundedString(value.guidance ?? '', 320)) return undefined
  return {
    category: value.category as DiagnosticCategory,
    message: value.message,
    referenceID: value.referenceID,
    ...(value.code ? { code: value.code as string } : {}),
    ...(value.operation ? { operation: value.operation as string } : {}),
    ...(value.path ? { path: value.path as string } : {}),
    ...(value.guidance ? { guidance: value.guidance as string } : {}),
  }
}

export function parseFeedItem(value: unknown, fallbackSequence = 0): ActionFeedItem | undefined {
  if (!isRecord(value) || !hasOnlyKeys(value, itemKeys)) return undefined
  const sequence = value.sequence === undefined ? fallbackSequence : value.sequence
  if (!boundedString(value.id, 120, true)
    || !kinds.has(value.kind as ActionKind)
    || (value.mediaKind !== undefined && value.mediaKind !== 'image')
    || !statuses.has(value.status as ActionStatus)
    || !boundedString(value.title, 160, true)
    || !severities.has(value.severity as ActionSeverity)
    || !boundedString(value.target ?? '', 240)
    || !boundedString(value.outcome ?? '', 240)
    || !boundedString(value.groupKey ?? '', 80)
    || !boundedString(value.groupTitle ?? '', 160)
    || !boundedString(value.recoveryOf ?? '', 120)
    || !Number.isSafeInteger(sequence) || Number(sequence) < 0
    || (value.count !== undefined && (!Number.isSafeInteger(value.count) || Number(value.count) < 1 || Number(value.count) > 10_000))) {
    return undefined
  }
  const diagnostic = value.diagnostic === undefined ? undefined : parseDiagnostic(value.diagnostic)
  if (value.diagnostic !== undefined && !diagnostic) return undefined
  const exec = value.exec === undefined ? undefined : parseAssistantExecDisclosure(value.exec)
  if (value.exec !== undefined && !exec) return undefined
  return {
    id: value.id,
    kind: value.kind as ActionKind,
    ...(value.mediaKind ? { mediaKind: 'image' as const } : {}),
    status: value.status as ActionStatus,
    title: value.title,
    severity: value.severity as ActionSeverity,
    ...(value.target ? { target: value.target as string } : {}),
    // Image progress is already self-explanatory (v1).
    ...(value.outcome && value.mediaKind !== 'image' ? { outcome: value.outcome as string } : {}),
    ...(value.count !== undefined ? { count: value.count as number } : {}),
    ...(value.groupKey ? { groupKey: value.groupKey as string } : {}),
    ...(value.groupTitle ? { groupTitle: value.groupTitle as string } : {}),
    sequence: sequence as number,
    ...(value.recoveryOf ? { recoveryOf: value.recoveryOf as string } : {}),
    ...(diagnostic ? { diagnostic } : {}),
    ...(exec ? { exec } : {}),
  }
}

function num(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) ? value : undefined
}

function str(value: unknown): string | undefined {
  return typeof value === 'string' && value ? value : undefined
}

export function parseMutation(value: unknown): Mutation | undefined {
  if (!isRecord(value)) return undefined
  const paths = Array.isArray(value.paths) ? value.paths.filter((p): p is string => typeof p === 'string') : undefined
  return {
    changed: value.changed === true,
    ...(str(value.operation) ? { operation: str(value.operation) } : {}),
    ...(str(value.path) ? { path: str(value.path) } : {}),
    ...(str(value.previousPath) ? { previousPath: str(value.previousPath) } : {}),
    ...(paths?.length ? { paths } : {}),
    ...(num(value.additions) !== undefined ? { additions: num(value.additions) } : {}),
    ...(num(value.deletions) !== undefined ? { deletions: num(value.deletions) } : {}),
    ...(num(value.replacements) !== undefined ? { replacements: num(value.replacements) } : {}),
    // The server bounds the diff at 16 KiB and says so.
    ...(typeof value.diff === 'string' && value.diff.length <= 64 << 10 ? { diff: value.diff } : {}),
    ...(value.diffTruncated === true ? { diffTruncated: true } : {}),
    ...(str(value.recoveryOf) ? { recoveryOf: str(value.recoveryOf) } : {}),
  }
}

export function parsePreviewInspection(value: unknown): PreviewInspection | undefined {
  if (!isRecord(value)) return undefined
  const out: PreviewInspection = {}
  if (str(value.failureKind)) out.failureKind = str(value.failureKind)
  for (const key of ['assertionCount', 'failedAssertionCount', 'interactionStepCount', 'appliedInteractionStepCount'] as const) {
    const n = num(value[key])
    if (n !== undefined && Number.isSafeInteger(n) && n >= 0) out[key] = n
  }
  if (value.interaction === true) out.interaction = true
  return out
}

export function parseToolCall(value: unknown): ToolCallPayload | undefined {
  if (!isRecord(value) || typeof value.name !== 'string') return undefined
  const mutation = parseMutation(value.mutation)
  const previewInspection = parsePreviewInspection(value.previewInspection)
  const failureDiagnostic = parseDiagnostic(value.failureDiagnostic)
  return {
    name: value.name,
    ...(str(value.id) ? { id: str(value.id) } : {}),
    ...(str(value.status) ? { status: str(value.status) } : {}),
    ...(str(value.summary) ? { summary: str(value.summary) } : {}),
    ...(str(value.error) ? { error: str(value.error) } : {}),
    ...(mutation ? { mutation } : {}),
    ...(previewInspection ? { previewInspection } : {}),
    ...(failureDiagnostic ? { failureDiagnostic } : {}),
  }
}

function parseCapture(value: unknown): Capture | undefined {
  if (!isRecord(value)) return undefined
  return {
    ...(str(value.attachmentID) ? { attachmentID: str(value.attachmentID) } : {}),
    ...(str(value.mimeType) ? { mimeType: str(value.mimeType) } : {}),
    ...(str(value.error) ? { error: str(value.error) } : {}),
    ...(num(value.bytes) !== undefined ? { bytes: num(value.bytes) } : {}),
  }
}

// actionOfItem is the action row a decorated tool_call (or approval) item
// carries, or none: an item the feed did not decorate, a row that does not
// validate, a plan row, or an `other` row that settled quietly (v1 showed
// those only when they waited, failed or were refused).
export function actionOfItem(item: Item): ActionRow | undefined {
  if (!isRecord(item.data)) return undefined
  const parsed = parseFeedItem(item.data.action, item.seq)
  if (!parsed || parsed.kind === 'plan') return undefined
  if (parsed.kind === 'other' && !['waiting', 'failed', 'rejected', 'canceled'].includes(parsed.status)) return undefined
  const toolCall = parseToolCall(item.data.toolCall)
  const capture = parseCapture(item.data.capture)
  const tool = toolCall?.name ?? (typeof item.data.name === 'string' ? item.data.name : '')
  return {
    ...parsed,
    // A diagnostic the row lacks may be on the typed result.
    ...(!parsed.diagnostic && toolCall?.failureDiagnostic && (parsed.status === 'failed' || parsed.status === 'rejected') ? { diagnostic: toolCall.failureDiagnostic } : {}),
    itemID: item.id,
    tool,
    ...(toolCall?.mutation ? { mutation: toolCall.mutation } : {}),
    ...(toolCall?.previewInspection ? { previewInspection: toolCall.previewInspection } : {}),
    ...(capture ? { capture } : {}),
  }
}

function canGroup(item: ActionFeedItem): boolean {
  return item.status === 'succeeded'
    && item.severity === 'normal'
    && !item.diagnostic
    && Boolean(item.groupKey && item.groupTitle)
    && item.kind !== 'commit'
    && item.kind !== 'clarify'
    && !item.exec
}

// groupAssistantActions folds contiguous settled reads and edits, v1's.
export function groupAssistantActions(items: ActionRow[]): ActionLogItem[] {
  const grouped: ActionLogItem[] = []
  for (const item of items) {
    const targetGroup = canGroup(item)
      && (item.groupKey === 'inspect:files' || item.groupKey === 'edit:files')
      && Boolean(item.target)
    if (targetGroup) {
      const previous = grouped[grouped.length - 1]
      if (previous && canGroup(previous) && previous.groupKey === item.groupKey && previous.target === item.target) {
        previous.count = (previous.count ?? 1) + (item.count ?? 1)
        previous.sourceIDs.push(item.id)
        const repetitions = previous.sourceIDs.length
        previous.outcome = item.groupKey === 'inspect:files' ? `${repetitions} reads` : `${repetitions} updates`
        continue
      }
      grouped.push({ ...item, count: item.count ?? 1, sourceIDs: [item.id] })
      continue
    }
    const previous = grouped[grouped.length - 1]
    if (previous && canGroup(previous) && canGroup(item) && previous.groupKey === item.groupKey) {
      previous.count = (previous.count ?? 1) + (item.count ?? 1)
      previous.title = item.groupTitle!
      previous.target = undefined
      previous.outcome = item.outcome || previous.outcome
      previous.sourceIDs.push(item.id)
      continue
    }
    grouped.push({ ...item, count: item.count ?? 1, sourceIDs: [item.id] })
  }
  return grouped
}

export function assistantActionStatusLabel(status: ActionStatus, severity?: ActionSeverity): string {
  if (status === 'failed' && severity === 'attention') return 'Needs attention'
  switch (status) {
    case 'running': return 'In progress'
    case 'waiting': return 'Waiting'
    case 'succeeded': return 'Completed'
    case 'skipped': return 'Skipped'
    case 'rejected': return 'Rejected'
    case 'canceled': return 'Canceled'
    case 'retrying': return 'Retrying'
    case 'recovered': return 'Recovered'
    default: return 'Failed'
  }
}

// previewInspectionOutcome is the one-line result of a preview check.
export function previewInspectionOutcome(inspection: PreviewInspection): string {
  const parts: string[] = []
  if (inspection.interaction && inspection.interactionStepCount) {
    parts.push(`${inspection.appliedInteractionStepCount ?? 0}/${inspection.interactionStepCount} actions applied`)
  }
  if (inspection.assertionCount) {
    const matched = inspection.assertionCount - (inspection.failedAssertionCount ?? 0)
    parts.push(`${matched}/${inspection.assertionCount} assertions matched`)
  }
  if (inspection.failureKind) parts.push(inspection.failureKind.replace(/_/g, ' '))
  return parts.join(' · ')
}
