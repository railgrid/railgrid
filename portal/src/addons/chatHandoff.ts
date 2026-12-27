// One short-lived, in-memory handoff of a message from a console surface to
// the agents add-on's chat (v1's chatHandoff.ts), taken through
// AddonContext.takeChatHandoff. It is never written to browser storage,
// lives 30 seconds, is taken once, and only by the chat of the workspace and
// signed-in person it was offered for:
//
//   - the workspace home's Agents composer leaves one for one agent's chat
//     page (chatHandoffKey), which sends it in a new chat;
//   - an add-on page's askAssistant leaves one for the Agents overlay
//     (assistantDraftKey), whichever agent it shows: the overlay drafts it,
//     and the person reads it and sends it. A page's code wrote it, not the
//     person, so it is never sent for them.

import { normalizeEdgeWorkspaceSetting, type EdgeWorkspaceSetting } from '../agentkit/edgeWorkspace'
import { isPlanCommandID, MAX_AGENTKIT_COMMAND_ID_CHARS, normalizeAgentKitCommandID, type AgentKitAttachmentReceipt } from '../agentkit/composer'

export type ChatHandoffInlinePart =
  | { type: 'text'; text: string }
  | { type: 'skill'; skillID: string }
  | { type: 'command'; commandID: string; label?: string }

export interface ChatHandoffModelPreferences {
  model?: string
  reasoningEffortByModel?: Record<string, string>
  project?: string
  edgeWorkspace?: EdgeWorkspaceSetting
  sessionID?: string
  attachments?: AgentKitAttachmentReceipt[]
}

export interface ChatHandoffPayload {
  text: string
  skills?: string[]
  contentParts?: ChatHandoffInlinePart[]
  model?: string
  reasoningEffortByModel?: Record<string, string>
  project?: string
  edgeWorkspace?: EdgeWorkspaceSetting
  sessionID?: string
  attachments?: AgentKitAttachmentReceipt[]
}

const TTL_MS = 30_000
const MAX_HANDOFF_SKILLS = 8
const MAX_HANDOFF_PARTS = 64
const MAX_HANDOFF_ATTACHMENTS = 8
const MAX_HANDOFF_ATTACHMENT_BYTES = 25 << 20
const EFFORT_PATTERN = /^[a-z][a-z0-9_-]{0,31}$/
const SESSION_ID_PATTERN = /^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$/
const MIME_TYPE_PATTERN = /^[a-z0-9][a-z0-9!#$&^_.+-]*\/[a-z0-9][a-z0-9!#$&^_.+-]*$/u
const SHA256_PATTERN = /^[a-f0-9]{64}$/i

let pending: {
  key: string
  draft: string
  skills?: string[]
  contentParts?: ChatHandoffInlinePart[]
  model?: string
  reasoningEffortByModel?: Record<string, string>
  project?: string
  edgeWorkspace?: EdgeWorkspaceSetting
  sessionID?: string
  attachments?: AgentKitAttachmentReceipt[]
  expires: number
} | null = null

export function chatHandoffKey(cluster: string, user: string, agent: string): string {
  return JSON.stringify([cluster, user, agent])
}

// assistantDraftKey is the Agents overlay's: no agent is named.
export function assistantDraftKey(cluster: string, user: string): string {
  return JSON.stringify([cluster, user, null])
}

function normalizeHandoffSkills(skills?: readonly string[]): string[] | undefined {
  if (!Array.isArray(skills) || !skills.length) return undefined
  const seen = new Set<string>()
  const out: string[] = []
  for (const raw of skills) {
    if (typeof raw !== 'string') continue
    const id = raw.trim()
    if (!id || seen.has(id)) continue
    seen.add(id)
    out.push(id)
    if (out.length >= MAX_HANDOFF_SKILLS) break
  }
  return out.length ? out : undefined
}

function normalizeHandoffParts(parts?: readonly unknown[]): ChatHandoffInlinePart[] | undefined {
  if (!Array.isArray(parts) || !parts.length) return undefined
  const seenSkills = new Set<string>()
  let seenCommand = false
  const out: ChatHandoffInlinePart[] = []
  for (const raw of parts.slice(0, MAX_HANDOFF_PARTS)) {
    if (!raw || typeof raw !== 'object') continue
    const candidate = raw as Record<string, unknown>
    if (candidate.type === 'text' && typeof candidate.text === 'string' && candidate.text.length > 0) {
      const prev = out[out.length - 1]
      if (prev?.type === 'text') prev.text += candidate.text
      else out.push({ type: 'text', text: candidate.text })
      continue
    }
    if (candidate.type === 'skill' && typeof candidate.skillID === 'string') {
      const skillID = candidate.skillID.trim()
      if (!skillID || seenSkills.has(skillID) || seenSkills.size >= MAX_HANDOFF_SKILLS) continue
      seenSkills.add(skillID)
      out.push({ type: 'skill', skillID })
      continue
    }
    if (candidate.type === 'command' && typeof candidate.commandID === 'string') {
      const commandID = normalizeAgentKitCommandID(candidate.commandID)
      if (!commandID || isPlanCommandID(commandID) || seenCommand) continue
      seenCommand = true
      const label = typeof candidate.label === 'string' && candidate.label.trim() ? candidate.label.trim().slice(0, MAX_AGENTKIT_COMMAND_ID_CHARS) : undefined
      out.push({ type: 'command', commandID, ...(label ? { label } : {}) })
    }
  }
  return out.some(part => part.type === 'skill' || part.type === 'command') ? out : undefined
}

function normalizeHandoffEfforts(raw: unknown): Record<string, string> | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined
  const out: Record<string, string> = {}
  for (const [key, val] of Object.entries(raw as Record<string, unknown>)) {
    const model = key.trim()
    if (!model || typeof val !== 'string') continue
    const effort = val.trim()
    if (!effort || !EFFORT_PATTERN.test(effort)) continue
    out[model] = effort
  }
  return Object.keys(out).length ? out : undefined
}

function normalizeHandoffSessionID(raw: unknown): string | undefined {
  if (typeof raw !== 'string') return undefined
  const trimmed = raw.trim()
  return SESSION_ID_PATTERN.test(trimmed) ? trimmed : undefined
}

function normalizeHandoffAttachments(raw: unknown): AgentKitAttachmentReceipt[] | undefined {
  if (!Array.isArray(raw) || !raw.length) return undefined
  const seen = new Set<string>()
  const out: AgentKitAttachmentReceipt[] = []
  for (const entry of raw) {
    if (!entry || typeof entry !== 'object') continue
    const item = entry as Record<string, unknown>
    const id = typeof item.id === 'string' ? item.id.trim() : ''
    const filename = typeof item.filename === 'string' ? item.filename.trim() : ''
    const contentType = typeof item.contentType === 'string' ? item.contentType.trim().toLowerCase() : ''
    const sizeBytes = typeof item.sizeBytes === 'number' && Number.isSafeInteger(item.sizeBytes) && item.sizeBytes > 0 && item.sizeBytes <= MAX_HANDOFF_ATTACHMENT_BYTES ? item.sizeBytes : -1
    const sha256 = typeof item.sha256 === 'string' ? item.sha256.trim().toLowerCase() : ''
    const createdAt = typeof item.createdAt === 'string' ? item.createdAt.trim() : ''
    if (!id || seen.has(id) || !filename || !MIME_TYPE_PATTERN.test(contentType) || sizeBytes <= 0 || !SHA256_PATTERN.test(sha256) || !createdAt) continue
    seen.add(id)
    out.push({ id, filename, contentType, sizeBytes, sha256, createdAt })
    if (out.length >= MAX_HANDOFF_ATTACHMENTS) break
  }
  return out.length ? out : undefined
}

export function offerChatHandoff(
  key: string,
  draft: string,
  now = Date.now(),
  skills?: readonly string[],
  contentParts?: readonly unknown[],
  modelPrefs?: ChatHandoffModelPreferences,
): void {
  const normalizedSkills = normalizeHandoffSkills(skills)
  const normalizedParts = normalizeHandoffParts(contentParts)
  const model = typeof modelPrefs?.model === 'string' ? modelPrefs.model.trim() : ''
  const reasoningEffortByModel = normalizeHandoffEfforts(modelPrefs?.reasoningEffortByModel)
  const project = typeof modelPrefs?.project === 'string' ? modelPrefs.project.trim() : ''
  const edgeWorkspace = project ? undefined : normalizeEdgeWorkspaceSetting(modelPrefs?.edgeWorkspace)
  const sessionID = normalizeHandoffSessionID(modelPrefs?.sessionID)
  const attachments = sessionID ? normalizeHandoffAttachments(modelPrefs?.attachments) : undefined
  pending = draft.trim() || normalizedSkills?.length || normalizedParts?.length || attachments?.length
    ? {
        key,
        draft,
        ...(normalizedSkills ? { skills: normalizedSkills } : {}),
        ...(normalizedParts ? { contentParts: normalizedParts } : {}),
        ...(model ? { model } : {}),
        ...(reasoningEffortByModel ? { reasoningEffortByModel } : {}),
        ...(project ? { project } : {}),
        ...(edgeWorkspace ? { edgeWorkspace } : {}),
        ...(sessionID ? { sessionID } : {}),
        ...(attachments ? { attachments } : {}),
        expires: now + TTL_MS,
      }
    : null
}

export function takeChatHandoffPayload(key: string, now = Date.now()): ChatHandoffPayload | undefined {
  if (!pending) return undefined
  const value = pending
  if (value.key !== key) return undefined
  pending = null
  if (value.expires <= now) return undefined
  return {
    text: value.draft,
    ...(value.skills?.length ? { skills: value.skills } : {}),
    ...(value.contentParts?.length ? { contentParts: value.contentParts } : {}),
    ...(value.model ? { model: value.model } : {}),
    ...(value.reasoningEffortByModel ? { reasoningEffortByModel: value.reasoningEffortByModel } : {}),
    ...(value.project ? { project: value.project } : {}),
    ...(value.edgeWorkspace ? { edgeWorkspace: value.edgeWorkspace } : {}),
    ...(value.sessionID ? { sessionID: value.sessionID } : {}),
    ...(value.attachments?.length ? { attachments: value.attachments } : {}),
  }
}

export function takeChatHandoff(key: string, now = Date.now()): string | undefined {
  return takeChatHandoffPayload(key, now)?.text
}

export function clearChatHandoff(): void {
  pending = null
}
