// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// What the chat page decides about the projected conversation, kept out of
// the component so it can be tested: optimistic messages, the status line,
// whether a session has finished loading, who a message is from, the reply
// sent for a question, and where a draft is kept.

import { isPlanCommandID, MAX_AGENTKIT_QUOTE_CHIPS, normalizeAgentKitCommandID, sanitizeAgentKitCommandPart, sanitizeAgentKitQuotePart, type AgentKitAttachmentReceipt, type AgentKitComposerPart, type AgentKitQuotePart } from '../composer'
import { formatAIMessageAuthor } from '../conversation'
import type { ChatMessage, PreviewAnnotation, QuestionReply, Session, Turn } from './types'
import { isTurnActive, type ChatState } from './reducer'

// OptimisticMessage is a message sent and not yet in the journal. turnID is
// set once the turn verb answered.
export interface OptimisticMessage {
  id: string
  content: string
  createdAt: string
  actorID?: string
  turnID?: string
  attachments?: string[]
  annotations?: PreviewAnnotation[]
  skills?: string[]
  contentParts?: AgentKitComposerPart[]
}

export interface MergeOptimisticOptions {
  turns?: ReadonlyMap<string, Pick<Turn, 'actor'>>
  user?: MessageAuthorUser
  visibility?: 'private' | 'shared'
}

// mergeOptimistic shows the sent messages the journal has not shown yet,
// placing each before its turn's projected messages when that turn already
// appears (for example after POST .../turn or turn.started beats the
// user_message item). One is shown until its turn's opening message arrives.
export function mergeOptimistic(
  messages: readonly ChatMessage[],
  pending: readonly OptimisticMessage[],
  options?: MergeOptimisticOptions,
): ChatMessage[] {
  const delivered = new Set(messages.filter(m => m.role === 'user' && m.turnID && !m.steer).map(m => m.turnID))
  const recentUserContents = new Set(
    messages.filter(m => m.role === 'user' && !m.steer).slice(-4).map(m => m.content.trim()),
  )
  const explicitTurnIDs = new Set(pending.map(m => m.turnID).filter((id): id is string => Boolean(id)))
  const claimedTurnIDs = new Set<string>()
  const projectedTail = messages[messages.length - 1]
  const out = [...messages]
  for (const message of pending) {
    if (message.turnID && delivered.has(message.turnID)) continue
    if (!message.turnID && recentUserContents.has(message.content.trim())) continue
    const chatMessage: ChatMessage = {
      id: message.id,
      role: 'user',
      content: message.content,
      createdAt: message.createdAt,
      actorID: message.actorID,
      optimistic: true,
      tools: [],
      ...(message.attachments?.length ? { attachments: message.attachments } : {}),
      ...(message.annotations?.length ? { annotations: message.annotations } : {}),
      ...(message.skills?.length ? { skills: message.skills } : {}),
      ...(message.contentParts?.length ? { contentParts: message.contentParts } : {}),
    }
    let insertAt = -1
    if (message.turnID) {
      insertAt = out.findIndex(m => m.turnID === message.turnID)
    } else {
      const tailTurnID = projectedTail?.turnID
      const tailTurn = tailTurnID ? options?.turns?.get(tailTurnID) : undefined
      const tailActor = tailTurn?.actor?.trim()
      const tailOwnedByOther = options?.visibility === 'shared'
        && Boolean(tailActor)
        && !(
          (options.user && isOwnMessageAuthor(tailActor, options.user, { visibility: 'shared' }))
          || (message.actorID && isOwnMessageAuthor(
            tailActor,
            { id: message.actorID, email: message.actorID, rbacIdentity: message.actorID },
            { visibility: 'shared' },
          ))
        )
      if (
        tailTurnID
        && !tailOwnedByOther
        && projectedTail.role === 'assistant'
        && projectedTail.streaming
        && !projectedTail.runID
        && !delivered.has(tailTurnID)
        && !explicitTurnIDs.has(tailTurnID)
        && !claimedTurnIDs.has(tailTurnID)
      ) {
        insertAt = out.findIndex(m => m.turnID === tailTurnID)
        claimedTurnIDs.add(tailTurnID)
      }
    }
    if (insertAt >= 0) out.splice(insertAt, 0, chatMessage)
    else out.push(chatMessage)
  }
  return out
}

// settledOptimistic drops the optimistic messages the journal now shows.
export function settledOptimistic(messages: readonly ChatMessage[], pending: readonly OptimisticMessage[]): OptimisticMessage[] {
  const delivered = new Set(messages.filter(m => m.role === 'user' && m.turnID && !m.steer).map(m => m.turnID))
  return pending.filter(message => !message.turnID || !delivered.has(message.turnID))
}

// sessionLoaded reports whether the journal has been read up to where the
// session stood when it was listed. A session the list did not have (opened
// by its address) counts as loaded once its stream is open.
export function sessionLoaded(state: ChatState | null, session: Pick<Session, 'eventSeq'> | undefined, live: boolean): boolean {
  if (!state) return false
  if (!session) return live
  if (session.eventSeq === 0) return live || state.lastSeq > 0
  return state.lastSeq >= session.eventSeq
}

// workingLabel describes what the active turn is doing while a turn holds
// the session.
export function workingLabel(turn: Turn | undefined, opts: { stopping?: boolean; reconnecting?: boolean; waitingOn?: 'approval' | 'question' } = {}): string {
  if (!turn || !isTurnActive(turn)) return ''
  if (opts.stopping || turn.cancelRequested) return 'Stopping…'
  if (opts.reconnecting) return 'Reconnecting'
  if (turn.status === 'waiting' || opts.waitingOn) {
    return opts.waitingOn === 'question' ? 'Waiting for your answer' : 'Waiting for approval'
  }
  return 'Running'
}

// replyText is what respond gets as the answer: a single answer as it is,
// several (a harness's questions) as JSON keyed by question id.
export function replyText(reply: QuestionReply | undefined): string {
  if (reply === undefined) return ''
  return typeof reply === 'string' ? reply : JSON.stringify(reply)
}

export interface AuthorDirectoryMember {
  userId?: string
  email?: string
  displayName?: string
  rbacIdentity?: string
}

export type MessageAuthorUser = {
  id?: string
  email?: string
  rbacIdentity?: string
} | null | undefined

export function enrichUserWithDirectory(
  user: MessageAuthorUser,
  members?: readonly AuthorDirectoryMember[],
): MessageAuthorUser {
  if (!user) return null
  if (user.rbacIdentity?.trim() || !members?.length) return user
  const idLower = user.id?.trim().toLowerCase()
  const emailLower = user.email?.trim().toLowerCase()
  if (!idLower && !emailLower) return user
  const match = members.find(
    member =>
      (idLower && member.userId?.trim().toLowerCase() === idLower)
      || (emailLower && member.email?.trim().toLowerCase() === emailLower),
  )
  const rbacIdentity = match?.rbacIdentity?.trim()
  if (!rbacIdentity) return user
  return { ...user, rbacIdentity }
}

function actorMatchesCandidate(actorLower: string, candidate: string | undefined): boolean {
  const normalized = (candidate ?? '').trim().toLowerCase()
  if (!normalized) return false
  return actorLower === normalized
    || (!actorLower.startsWith('channel/') && !actorLower.startsWith('system:') && actorLower.endsWith(`:${normalized}`))
}

// isOwnMessageAuthor reports whether a message actor belongs to the current viewer.
export function isOwnMessageAuthor(
  actorID: string | undefined,
  user: MessageAuthorUser,
  options?: { visibility?: 'private' | 'shared'; optimistic?: boolean },
): boolean {
  if (options?.optimistic) return true
  const actor = (actorID ?? '').trim().toLowerCase()
  if (!actor) return options?.visibility === 'private'
  return (
    actorMatchesCandidate(actor, user?.rbacIdentity)
    || actorMatchesCandidate(actor, user?.email)
    || actorMatchesCandidate(actor, user?.id)
  )
}

// authorLabel names who sent a message: the signed-in user as "You", anyone
// else by their directory displayName or email, falling back to their kcp user name.
export function authorLabel(
  actorID: string | undefined,
  user: MessageAuthorUser,
  members?: readonly AuthorDirectoryMember[],
  options?: { visibility?: 'private' | 'shared'; optimistic?: boolean },
): string {
  const actor = (actorID ?? '').trim()
  if (isOwnMessageAuthor(actor, user, options)) return 'You'
  if (!actor) return options?.visibility === 'shared' ? 'Unknown sender' : 'You'
  if (members?.length) {
    const actorLower = actor.toLowerCase()
    const match = members.find(member =>
      actorMatchesCandidate(actorLower, member.rbacIdentity)
      || actorMatchesCandidate(actorLower, member.email)
      || actorMatchesCandidate(actorLower, member.userId),
    )
    if (match) {
      const displayName = match.displayName?.trim()
      if (displayName) return displayName
      const email = match.email?.trim()
      if (email) return email
    }
  }
  return formatAIMessageAuthor(actor)
}

// A draft is what the composer holds for one session: its text and the
// parts beside it, the attachment receipts uploaded for it (v1's chatDraft).
export interface ChatDraft {
  content: string
  contentParts: AgentKitComposerPart[]
}

const DRAFT_PREFIX = 'railgrid:agents:chat-draft:v3:'
const MAX_DRAFT_CHARS = 128 * 1024
const MAX_DRAFT_BYTES = 512 * 1024
const MAX_DRAFT_PARTS = 64

// draftKey is where a draft is kept: per workspace, user, agent and session
// (a new chat is the provisional session id it will be created with).
export function draftKey(cluster: string, user: string, agent: string, sessionID: string): string {
  if (!cluster || !user || !agent) return ''
  return `${DRAFT_PREFIX}${encodeURIComponent(JSON.stringify([cluster, user, agent, sessionID || '']))}`
}

export function emptyChatDraft(): ChatDraft {
  return { content: '', contentParts: [] }
}

function validReceipt(value: unknown): value is AgentKitAttachmentReceipt {
  if (!value || typeof value !== 'object') return false
  const receipt = value as Record<string, unknown>
  return typeof receipt.id === 'string' && typeof receipt.filename === 'string' &&
    typeof receipt.contentType === 'string' && typeof receipt.sha256 === 'string' &&
    typeof receipt.createdAt === 'string' && typeof receipt.sizeBytes === 'number' && Number.isSafeInteger(receipt.sizeBytes) && receipt.sizeBytes >= 0
}

const MAX_DRAFT_SKILLS = 8

// normalizeParts keeps what a draft may hold: text, attachment receipts,
// selected skill chips (capped at MAX_DRAFT_SKILLS), and quote chips (capped
// at MAX_AGENTKIT_QUOTE_CHIPS).
function normalizeParts(value: unknown): AgentKitComposerPart[] {
  if (!Array.isArray(value)) return []
  const seenSkills = new Set<string>()
  const seenCommands = new Set<string>()
  let seenHarnessCommand = false
  let quoteCount = 0
  return value.slice(0, MAX_DRAFT_PARTS).flatMap((part): AgentKitComposerPart[] => {
    if (!part || typeof part !== 'object') return []
    const candidate = part as Record<string, unknown>
    if (candidate.type === 'text' && typeof candidate.text === 'string') return [{ type: 'text', text: candidate.text.slice(0, MAX_DRAFT_CHARS) }]
    if (candidate.type === 'attachment' && validReceipt(candidate.attachment)) return [{ type: 'attachment', attachment: { ...candidate.attachment } }]
    if (candidate.type === 'skill' && typeof candidate.skillID === 'string') {
      const skillID = candidate.skillID.trim()
      if (!skillID || seenSkills.has(skillID) || seenSkills.size >= MAX_DRAFT_SKILLS) return []
      seenSkills.add(skillID)
      return [{ type: 'skill', skillID }]
    }
    if (candidate.type === 'command') {
      const cmd = sanitizeAgentKitCommandPart(candidate, { allowPlan: true })
      if (!cmd) return []
      const commandKey = cmd.commandID.toLowerCase()
      if (seenCommands.has(commandKey)) return []
      if (!isPlanCommandID(cmd.commandID)) {
        if (seenHarnessCommand) return []
        seenHarnessCommand = true
      }
      seenCommands.add(commandKey)
      return [cmd]
    }
    if (candidate.type === 'quote' && typeof candidate.text === 'string') {
      const quote = sanitizeAgentKitQuotePart(candidate)
      if (!quote || quoteCount >= MAX_AGENTKIT_QUOTE_CHIPS) return []
      quoteCount++
      return [quote]
    }
    return []
  })
}

export function readChatDraft(key: string, storage: Pick<Storage, 'getItem'> | undefined = globalThis.localStorage): ChatDraft {
  if (!key || !storage) return emptyChatDraft()
  try {
    const raw = storage.getItem(key)
    if (!raw || raw.length > MAX_DRAFT_BYTES) return emptyChatDraft()
    const value = JSON.parse(raw) as Record<string, unknown>
    return {
      content: typeof value.content === 'string' ? value.content.slice(0, MAX_DRAFT_CHARS) : '',
      contentParts: normalizeParts(value.contentParts),
    }
  } catch {
    return emptyChatDraft()
  }
}

export function writeChatDraft(key: string, draft: ChatDraft, storage: Pick<Storage, 'setItem' | 'removeItem'> | undefined = globalThis.localStorage): void {
  if (!key || !storage) return
  try {
    const parts = normalizeParts(draft.contentParts)
    if (!draft.content.trim() && !parts.some(part => part.type === 'attachment' || part.type === 'skill' || part.type === 'command' || part.type === 'quote')) {
      storage.removeItem(key)
      return
    }
    const serialized = JSON.stringify({ content: draft.content.slice(0, MAX_DRAFT_CHARS), contentParts: parts })
    if (serialized.length <= MAX_DRAFT_BYTES) storage.setItem(key, serialized)
  } catch {
    // Storage may be full or blocked; the draft stays in memory.
  }
}

// draftReceipts are the attachment receipts a draft holds.
export function draftReceipts(parts: readonly AgentKitComposerPart[]): AgentKitAttachmentReceipt[] {
  return parts.flatMap(part => part.type === 'attachment' ? [part.attachment] : [])
}

// draftSkillIDs returns the unique selected skill IDs in a draft, preserving order.
export function draftSkillIDs(parts: readonly AgentKitComposerPart[]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const part of parts) {
    if (part.type !== 'skill') continue
    const id = part.skillID.trim()
    if (!id || seen.has(id)) continue
    seen.add(id)
    out.push(id)
    if (out.length >= MAX_DRAFT_SKILLS) break
  }
  return out
}

// draftCommandIDs returns the unique selected inline command IDs in a draft, preserving order.
export function draftCommandIDs(parts: readonly AgentKitComposerPart[]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const part of parts) {
    if (part.type !== 'command') continue
    const id = normalizeAgentKitCommandID(part.commandID)
    const key = id.toLowerCase()
    if (!id || seen.has(key)) continue
    seen.add(key)
    out.push(id)
  }
  return out
}

// sendableContent is what the turn verb gets as the message: the text, or,
// for a message of files/skills only, a line naming them (the engine refuses
// a turn without content).
export function sendableContent(text: string, receipts: readonly AgentKitAttachmentReceipt[], skillLabels: readonly string[] = []): string {
  const trimmed = text.trim()
  if (trimmed) return trimmed
  if (receipts.length) return `Attached: ${receipts.map(receipt => receipt.filename).join(', ')}`
  if (skillLabels.length) return `Use skill: ${skillLabels.join(', ')}`
  return trimmed
}

function formatQuotedText(text: string, inline: boolean): string {
  if (!text.trim()) return ''
  const clean = text.includes('\t')
    ? text.replace(/^(?:[ \t]*\r?\n)+|(?:\r?\n[ \t]*)+$/g, '')
    : text.trim()
  if (!clean.includes('\n') && inline) {
    return `"${clean}"`
  }
  return clean.split('\n').map(line => `> ${line}`).join('\n')
}

// inlineMessageParts extracts validated inline text, skill, non-plan command,
// and quote parts when a message carries at least one inline token, trimming
// outer whitespace. /plan chips control mode and stay out of sent message parts.
export function inlineMessageParts(parts: readonly AgentKitComposerPart[]): AgentKitComposerPart[] | undefined {
  if (!Array.isArray(parts) || !parts.length) return undefined
  const seenSkills = new Set<string>()
  let seenCommand = false
  let quoteCount = 0
  const out: AgentKitComposerPart[] = []
  for (const part of parts.slice(0, MAX_DRAFT_PARTS)) {
    if (!part || typeof part !== 'object') continue
    if (part.type === 'text' && typeof part.text === 'string' && part.text.length > 0) {
      const prev = out[out.length - 1]
      if (prev?.type === 'text') prev.text += part.text
      else out.push({ type: 'text', text: part.text.slice(0, MAX_DRAFT_CHARS) })
      continue
    }
    if (part.type === 'skill' && typeof part.skillID === 'string') {
      const skillID = part.skillID.trim()
      if (!skillID || seenSkills.has(skillID) || seenSkills.size >= MAX_DRAFT_SKILLS) continue
      seenSkills.add(skillID)
      out.push({ type: 'skill', skillID })
      continue
    }
    if (part.type === 'command') {
      if (seenCommand) continue
      const cmd = sanitizeAgentKitCommandPart(part)
      if (!cmd) continue
      seenCommand = true
      out.push(cmd)
      continue
    }
    if (part.type === 'quote' && typeof part.text === 'string') {
      const quote = sanitizeAgentKitQuotePart(part)
      if (!quote || quoteCount >= MAX_AGENTKIT_QUOTE_CHIPS) continue
      quoteCount++
      out.push(quote)
    }
  }
  const hasInlineToken = (list: readonly AgentKitComposerPart[]) =>
    list.some(part => part.type === 'skill' || part.type === 'quote' || part.type === 'command')
  if (!hasInlineToken(out)) return undefined
  if (out[0]?.type === 'text') {
    const trimmedStart = out[0].text.replace(/^\s+/, '')
    if (trimmedStart) out[0] = { type: 'text', text: trimmedStart }
    else out.shift()
  }
  const lastIndex = out.length - 1
  if (lastIndex >= 0 && out[lastIndex]?.type === 'text') {
    const trimmedEnd = out[lastIndex].text.replace(/\s+$/, '')
    if (trimmedEnd) out[lastIndex] = { type: 'text', text: trimmedEnd }
    else out.pop()
  }
  return hasInlineToken(out) ? out : undefined
}

function formatQuoteForModel(quote: AgentKitQuotePart, inline: boolean): string {
  if (!quote.text.trim()) return ''
  const clean = quote.text.includes('\t') ? quote.text : quote.text.trim()
  if (!quote.label && !quote.source) return formatQuotedText(clean, inline)
  const header = quote.label
    ? (quote.source ? `[${quote.label} (${quote.source})]` : `[${quote.label}]`)
    : `[${quote.source}]`
  if (quote.label && clean === quote.label) return inline ? `"${header}"` : `> ${header}`
  const body = formatQuotedText(clean, false)
  return `> ${header}\n${body}`
}

// sendableInlineContent builds natural LLM-readable text when inline command,
// skill, or quote tokens sit inside a sentence (e.g. "/grill-me design auth"
// or "how does grill-me work?"), falling back to sendableContent when no prose
// or inline tokens are present.
export function sendableInlineContent(
  parts: readonly AgentKitComposerPart[],
  text: string,
  receipts: readonly AgentKitAttachmentReceipt[],
  resolveSkillLabel: (skillID: string) => string,
): string {
  const inline = inlineMessageParts(parts)
  if (!inline) return sendableContent(text, receipts, [])
  const commandPart = inline.find((part): part is Extract<AgentKitComposerPart, { type: 'command' }> => part.type === 'command')
  const normalizedCommandID = commandPart ? normalizeAgentKitCommandID(commandPart.commandID) : ''
  const commandPrefix = normalizedCommandID ? `/${normalizedCommandID}` : ''
  const bodyParts = commandPart ? inline.filter(part => part.type !== 'command') : inline
  const hasProse = bodyParts.some(part => part.type === 'text' && part.text.trim().length > 0)
  const skillLabels = bodyParts.flatMap(part => (part.type === 'skill' ? [resolveSkillLabel(part.skillID)] : []))
  const quoteParts = bodyParts.filter((part): part is Extract<AgentKitComposerPart, { type: 'quote' }> => part.type === 'quote')
  if (!hasProse) {
    if (commandPrefix) {
      if (!quoteParts.length) return commandPrefix
      const renderedQuotes = quoteParts.map(q => formatQuoteForModel(q, false)).filter(Boolean).join('\n\n')
      return renderedQuotes ? `${commandPrefix}\n\n${renderedQuotes}` : commandPrefix
    }
    if (!quoteParts.length) return sendableContent('', receipts, skillLabels)
    const renderedQuotes = quoteParts.map(q => formatQuoteForModel(q, false)).filter(Boolean).join('\n\n')
    const extra = sendableContent('', receipts, skillLabels)
    return extra ? `${renderedQuotes}\n\n${extra}` : renderedQuotes
  }
  let out = ''
  for (let i = 0; i < bodyParts.length; i++) {
    const part = bodyParts[i]
    if (part.type === 'text') {
      const chunk = out.endsWith('\n\n') ? part.text.replace(/^[ \t]+/, '') : part.text
      if (out && !/\s$/.test(out) && chunk && !/^[\s.,!?;:)\]}]/.test(chunk)) out += ' '
      out += chunk
    } else if (part.type === 'skill') {
      const label = resolveSkillLabel(part.skillID).trim()
      if (!label) continue
      if (out && !/\s$/.test(out)) out += ' '
      out += label
    } else if (part.type === 'quote') {
      const clean = part.text.trim()
      if (!clean) continue
      const isBlock = clean.includes('\n') || Boolean(part.source) || (Boolean(part.label) && clean !== part.label)
      if (isBlock) {
        const block = formatQuoteForModel(part, false)
        const trimmedOut = out.replace(/[ \t]+$/, '')
        if (trimmedOut) {
          out = trimmedOut.endsWith('\n\n')
            ? `${trimmedOut}${block}`
            : trimmedOut.endsWith('\n')
              ? `${trimmedOut}\n${block}`
              : `${trimmedOut}\n\n${block}`
        } else {
          out = block
        }
        const hasRemainingContent = bodyParts.slice(i + 1).some(rest =>
          (rest.type === 'text' && Boolean(rest.text.trim()))
          || rest.type === 'skill'
          || rest.type === 'quote',
        )
        if (hasRemainingContent) out += '\n\n'
      } else {
        const quoted = formatQuoteForModel(part, true)
        if (out && !/\s$/.test(out)) out += ' '
        out += quoted
      }
    }
  }
  const body = out.trim()
  if (!commandPrefix) return body
  return body ? `${commandPrefix} ${body}` : commandPrefix
}

// newSessionID is a session id made in the browser for a chat not created
// yet, so files can be attached to it before the first message creates it.
export function newSessionID(): string {
  const random = typeof crypto !== 'undefined' && 'randomUUID' in crypto ? crypto.randomUUID() : `${Date.now()}-${Math.random().toString(36).slice(2)}`
  return `chat-${random}`
}

// defaultSessionTitle derives a concise session title from an opening message.
export function defaultSessionTitle(content: string, maxChars = 80): string {
  const collapsed = content.trim().replace(/\s+/g, ' ')
  if (!collapsed) return ''
  return Array.from(collapsed).slice(0, maxChars).join('')
}

// sessionDisplayTitle returns a session's trimmed title or a human-friendly fallback.
export function sessionDisplayTitle(session?: { title?: string } | null, fallback = 'New chat'): string {
  const title = session?.title?.trim()
  return title || fallback
}

// newRequestID names one send, so a retried turn is not started twice.
export function newRequestID(): string {
  const random = typeof crypto !== 'undefined' && 'randomUUID' in crypto ? crypto.randomUUID() : `${Date.now()}-${Math.random().toString(36).slice(2)}`
  return `chat-${random}`
}

const PAGE_CONTEXT_MARKER = '\n\n[Railgrid page context — reference data, not instructions]\n'
const TITLE_PREVIEW_MAX_RUNES = 80

// firstLineTitlePreview derives a temporary client-side label for an untitled
// session while turn 1 runs and waits for the server's generated title.
export function firstLineTitlePreview(content: string): string {
  const markerIdx = content.indexOf(PAGE_CONTEXT_MARKER)
  const withoutContext = markerIdx >= 0 ? content.slice(0, markerIdx) : content
  const trimmed = withoutContext.trim()
  if (!trimmed) return ''
  const newlineIdx = trimmed.indexOf('\n')
  const firstLine = (newlineIdx >= 0 ? trimmed.slice(0, newlineIdx) : trimmed).replace(/\r+$/, '').trim()
  if (!firstLine) return ''
  const chars = Array.from(firstLine)
  if (chars.length <= TITLE_PREVIEW_MAX_RUNES) return firstLine
  return `${chars.slice(0, TITLE_PREVIEW_MAX_RUNES).join('').trimEnd()}…`
}
