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

export interface ChatHandoffPayload {
  text: string
  skills?: string[]
}

const TTL_MS = 30_000
const MAX_HANDOFF_SKILLS = 8

let pending: { key: string; draft: string; skills?: string[]; expires: number } | null = null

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

export function offerChatHandoff(key: string, draft: string, now = Date.now(), skills?: readonly string[]): void {
  const normalizedSkills = normalizeHandoffSkills(skills)
  pending = draft.trim() || normalizedSkills?.length
    ? { key, draft, ...(normalizedSkills ? { skills: normalizedSkills } : {}), expires: now + TTL_MS }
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
  }
}

export function takeChatHandoff(key: string, now = Date.now()): string | undefined {
  return takeChatHandoffPayload(key, now)?.text
}

export function clearChatHandoff(): void {
  pending = null
}
