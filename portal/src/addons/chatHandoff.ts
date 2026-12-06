// One short-lived, in-memory handoff of a message from a console surface (the
// workspace home's Agents composer) to the agents add-on's chat page, which
// takes it through AddonContext.takeChatHandoff and sends it in a new chat
// (v1's chatHandoff.ts). It is never written to browser storage, lives 30
// seconds, is taken once, and only by the chat of the agent, workspace and
// signed-in person it was offered for.

const TTL_MS = 30_000

let pending: { key: string; draft: string; expires: number } | null = null

export function chatHandoffKey(cluster: string, user: string, agent: string): string {
  return JSON.stringify([cluster, user, agent])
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
