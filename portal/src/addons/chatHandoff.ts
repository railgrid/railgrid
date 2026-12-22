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

export type ChatHandoffInlinePart =
  | { type: 'text'; text: string }
  | { type: 'skill'; skillID: string }

export interface ChatHandoffModelPreferences {
  model?: string
  reasoningEffortByModel?: Record<string, string>
  project?: string
  edgeWorkspace?: EdgeWorkspaceSetting
}

export interface ChatHandoffPayload {
  text: string
  skills?: string[]
  contentParts?: ChatHandoffInlinePart[]
  model?: string
  reasoningEffortByModel?: Record<string, string>
  project?: string
  edgeWorkspace?: EdgeWorkspaceSetting
}

const TTL_MS = 30_000
const MAX_HANDOFF_SKILLS = 8
const MAX_HANDOFF_PARTS = 64
const EFFORT_PATTERN = /^[a-z][a-z0-9_-]{0,31}$/

let pending: {
  key: string
  draft: string
  skills?: string[]
  contentParts?: ChatHandoffInlinePart[]
  model?: string
  reasoningEffortByModel?: Record<string, string>
  project?: string
  edgeWorkspace?: EdgeWorkspaceSetting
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
    }
  }
  return out.some(part => part.type === 'skill') ? out : undefined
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
  pending = draft.trim() || normalizedSkills?.length || normalizedParts?.length
    ? {
        key,
        draft,
        ...(normalizedSkills ? { skills: normalizedSkills } : {}),
        ...(normalizedParts ? { contentParts: normalizedParts } : {}),
        ...(model ? { model } : {}),
        ...(reasoningEffortByModel ? { reasoningEffortByModel } : {}),
        ...(project ? { project } : {}),
        ...(edgeWorkspace ? { edgeWorkspace } : {}),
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
  }
}

export function takeChatHandoff(key: string, now = Date.now()): string | undefined {
  return takeChatHandoffPayload(key, now)?.text
}

export function clearChatHandoff(): void {
  pending = null
}
