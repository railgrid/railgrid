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

const TTL_MS = 30_000

let pending: { key: string; draft: string; expires: number } | null = null

export function chatHandoffKey(cluster: string, user: string, agent: string): string {
  return JSON.stringify([cluster, user, agent])
}

// assistantDraftKey is the Agents overlay's: no agent is named.
export function assistantDraftKey(cluster: string, user: string): string {
  return JSON.stringify([cluster, user, null])
}

export function offerChatHandoff(key: string, draft: string, now = Date.now()): void {
  pending = draft.trim() ? { key, draft, expires: now + TTL_MS } : null
}

export function takeChatHandoff(key: string, now = Date.now()): string | undefined {
  if (!pending) return undefined
  const value = pending
  if (value.key !== key) return undefined
  pending = null
  return value.expires > now ? value.draft : undefined
}

export function clearChatHandoff(): void {
  pending = null
}
