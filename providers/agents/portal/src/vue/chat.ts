// Framework-neutral chat projection and markdown helpers. Keeping these outside
// the Vue components makes persisted transcript behavior independently testable
// and keeps untrusted model output behind one sanitizer.

import DOMPurify from 'dompurify'
import { Marked } from 'marked'
import type { AITurnProgressStatus } from '../agentkit/conversation'
import type { ChatMessage, ChatProgress, ChatTraceBlock, ToolCall, TranscriptMessage } from '../types'
import { parseAgentArtifactSources, parseSavedCaptureCitation } from '../agentArtifacts'
import {
  citedObjectsFromAttachments,
  citedObjectsFromSources,
  renderResourceCitations,
  stripForgedResourceCitationAttributes,
  type CitedObject,
  type RenderedResourceCitations,
  type RenderResourceCitationsOptions,
} from '../agentkit/resourceCitations'

const markdown = new Marked({ gfm: true, breaks: true })

DOMPurify.addHook('afterSanitizeAttributes', node => {
  node.removeAttribute('data-agent-tool-citation')
  node.removeAttribute('data-agent-saved-capture-citation')
  node.classList.remove('agents-tool-citation', 'agents-tool-citation-unavailable')
  stripForgedResourceCitationAttributes(node)
  if (node instanceof HTMLAnchorElement && node.hasAttribute('href')) {
    node.setAttribute('target', '_blank')
    node.setAttribute('rel', 'noopener noreferrer')
  }
})

export function sanitizedMarkdown(source: string): string {
  const raw = markdown.parse(source || '', { async: false })
  return DOMPurify.sanitize(raw, { USE_PROFILES: { html: true } })
}

export interface InlineToolCitation {
  toolCallID: string
  label: string
  kind?: 'source' | 'saved-capture'
  hidden?: boolean
}

export function compactToolCitationReference(toolCallID: string): string {
  return toolCallID.length > 16 && /^[A-Za-z0-9_-]+$/.test(toolCallID) ? `r_${toolCallID.slice(-12)}` : toolCallID
}

/** Turn source markers into controls only when an exact successful receipt exists. */
export function sanitizedMarkdownWithToolCitations(source: string, citations: readonly InlineToolCitation[]): string {
  const sanitized = sanitizedMarkdown(source)
  if (typeof document === 'undefined') return sanitized
  const allowed = new Map<string, InlineToolCitation | null>()
  for (const citation of citations) {
    for (const reference of new Set([citation.toolCallID, compactToolCitationReference(citation.toolCallID)])) {
      if (!allowed.has(reference)) allowed.set(reference, citation)
      else if (allowed.get(reference)?.toolCallID !== citation.toolCallID) allowed.set(reference, null)
    }
  }
  const template = document.createElement('template')
  template.innerHTML = sanitized
  const walker = document.createTreeWalker(template.content, 4 /* NodeFilter.SHOW_TEXT */)
  const nodes: Text[] = []
  while (walker.nextNode()) nodes.push(walker.currentNode as Text)
  const token = /\[\[tool:([^\]\r\n]{1,128})\]\]/g
  for (const node of nodes) {
    let parent = node.parentElement
    let excluded = false
    while (parent) {
      if (parent.matches('code, pre, a, button, script, style')) { excluded = true; break }
      parent = parent.parentElement
    }
    if (excluded) continue
    token.lastIndex = 0
    const fragment = document.createDocumentFragment()
    let cursor = 0
    let changed = false
    for (const match of node.data.matchAll(token)) {
      const citation = allowed.get(match[1])
      const start = match.index || 0
      fragment.append(document.createTextNode(node.data.slice(cursor, start)))
      if (citation === undefined) {
        const unavailable = document.createElement('span')
        unavailable.className = 'agents-tool-citation-unavailable muted'
        unavailable.setAttribute('role', 'note')
        unavailable.setAttribute('aria-label', 'Source unavailable. No matching source receipt is available for this reply.')
        unavailable.textContent = 'Source unavailable'
        fragment.append(unavailable)
      } else if (citation && !citation.hidden) {
        const button = document.createElement('button')
        button.type = 'button'
        button.className = 'agents-tool-citation'
        if (citation.kind === 'saved-capture') {
          button.dataset.agentSavedCaptureCitation = citation.toolCallID
          button.textContent = 'Saved capture'
          button.setAttribute('aria-label', 'Open saved capture')
        } else {
          button.dataset.agentToolCitation = citation.toolCallID
          button.textContent = `Source · ${citation.label}`
          button.setAttribute('aria-label', `Open source evidence from ${citation.label}`)
        }
        fragment.append(button)
      }
      cursor = start + match[0].length
      changed = true
    }
    if (!changed) continue
    fragment.append(document.createTextNode(node.data.slice(cursor)))
    node.replaceWith(fragment)
  }
  return template.innerHTML
}

// Copy controls are intentionally attached after sanitization rather than
// included in the model-controlled HTML. The data flag keeps repeated Vue
// updates idempotent while a response streams.
export function attachCodeCopy(root: ParentNode): void {
  root.querySelectorAll<HTMLPreElement>('.agents-body pre').forEach(pre => {
    if (pre.dataset.copyWired) return
    pre.dataset.copyWired = '1'

    const button = document.createElement('button')
    button.type = 'button'
    button.className = 'agents-code-copy'
    button.textContent = 'Copy'
    button.setAttribute('aria-label', 'Copy code block')
    const text = pre.querySelector('code')?.textContent ?? pre.textContent ?? ''
    // Keep the action outside the scrolling <pre> so it remains reachable
    // while long code lines move horizontally underneath it.
    const frame = document.createElement('div')
    frame.className = 'agents-code-frame'
    pre.replaceWith(frame)
    frame.appendChild(pre)
    const feedback = document.createElement('span')
    feedback.className = 'agents-code-copy-feedback'
    feedback.setAttribute('role', 'status')
    feedback.setAttribute('aria-live', 'polite')
    let timer: ReturnType<typeof setTimeout> | undefined
    let attempt = 0
    button.addEventListener('click', async () => {
      const current = ++attempt
      clearTimeout(timer)
      button.textContent = 'Copy'
      feedback.textContent = ''
      try {
        if (!navigator.clipboard?.writeText) throw new Error('Clipboard unavailable')
        await navigator.clipboard.writeText(text)
        if (current !== attempt) return
        button.textContent = 'Copied'
        feedback.textContent = 'Copied'
        timer = setTimeout(() => { button.textContent = 'Copy'; feedback.textContent = '' }, 2000)
      } catch {
        if (current !== attempt) return
        feedback.textContent = 'Could not copy. Select the code to copy it.'
      }
    })
    pre.appendChild(feedback)
    frame.appendChild(button)
  })
}

const progressStatuses = new Set<AITurnProgressStatus>([
  'pending', 'running', 'waiting', 'stopping', 'completed', 'failed', 'interrupted', 'aborted',
])

function progressStatus(value: unknown): AITurnProgressStatus | undefined {
  if (typeof value !== 'string') return undefined
  const candidate = value.trim().toLowerCase()
  if (candidate === 'pendingapproval' || candidate === 'pending_approval') return 'waiting'
  if (candidate === 'succeeded' || candidate === 'success') return 'completed'
  if (candidate === 'interrupted') return 'interrupted'
  if (candidate === 'in_progress') return 'running'
  return progressStatuses.has(candidate as AITurnProgressStatus)
    ? candidate as AITurnProgressStatus
    : undefined
}

function durationMS(value: unknown): number | undefined {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 0) return undefined
  return value
}

function progressFromMetadata(metadata: TranscriptMessage['metadata']): ChatProgress | undefined {
  const status = progressStatus(metadata?.turnStatus)
  if (!status) return undefined
  const startedAt = typeof metadata?.startedAt === 'string' && metadata.startedAt.trim() ? metadata.startedAt : undefined
  const duration = durationMS(metadata?.durationMS)
  return {
    status,
    ...(typeof metadata?.stoppedByViewer === 'boolean' ? { stoppedByViewer: metadata.stoppedByViewer } : {}),
    ...(durationMS(metadata?.stoppedAfterMS) !== undefined ? { stoppedAfterMS: durationMS(metadata?.stoppedAfterMS) } : {}),
    ...(startedAt ? { startedAt } : {}),
    ...(duration !== undefined ? { durationMS: duration } : {}),
    trace: [],
  }
}

function applyProgressMetadata(message: ChatMessage, metadata: TranscriptMessage['metadata']): void {
  const projected = progressFromMetadata(metadata)
  if (!projected && !message.progress) return
  const current = message.progress
  if (!projected) return
  message.progress = {
    ...projected,
    trace: current?.trace || projected.trace,
  }
  if (metadata?.turnError && (projected.status === 'failed' || projected.status === 'aborted' || projected.status === 'interrupted')) {
    message.error = metadata.turnError
  }
}

function appendTrace(message: ChatMessage, block: ChatTraceBlock, metadata?: TranscriptMessage['metadata']): void {
  const projected = progressFromMetadata(metadata)
  const current = message.progress
  if (!current && !projected) return
  const trace = current?.trace ? [...current.trace] : []
  const index = trace.findIndex(candidate => candidate.id === block.id)
  if (index === -1) trace.push(block)
  else trace[index] = block
  message.progress = {
    ...(current || projected!),
    trace,
  }
}

function appendTool(message: ChatMessage, tool: ToolCall, createdAt?: string): void {
  if (tool.pending && !message.progress) message.progress = { status: 'running', trace: [] }
  const index = message.tools.findIndex(candidate => candidate.id === tool.id)
  if (index === -1) message.tools.push(tool)
  else message.tools[index] = { ...message.tools[index], ...tool }
  appendTrace(message, {
    id: `tool-${tool.id}`,
    kind: 'tool',
    tool: { ...tool },
    ...(createdAt ? { createdAt } : {}),
  })
}

// Persisted tool messages precede the assistant message they belong to. Fold
// them back into the same card shape used by the live stream. New assistant
// rows carry explicit phase/status metadata, so commentary and repeated
// approval markers stay attached to one turn without guessing from prose.
export function rebuildTranscript(chronological: TranscriptMessage[]): ChatMessage[] {
  const out: ChatMessage[] = []
  let pending: Array<{ tool: ToolCall; createdAt?: string; runID?: string }> = []
  let activeAssistant: ChatMessage | undefined

  const flush = (into?: ChatMessage): void => {
    if (!pending.length) return
    if (into) {
      for (const item of pending) {
        const sameRun = !!item.runID && !!into.runID && item.runID === into.runID
        if (sameRun) {
          appendTool(into, item.tool, item.createdAt)
        } else {
          const unattested = { ...item.tool }
          delete unattested.sources
          delete unattested.hasMcpApp
          delete unattested.savedCapture
          appendTool(into, unattested, item.createdAt)
        }
      }
    } else {
      out.push({
        id: `orphan-${pending[0].tool.id}`,
        role: 'assistant',
        content: '',
        tools: pending.map(item => item.tool),
        ...(pending.every(item => item.runID === pending[0].runID) ? { runID: pending[0].runID } : {}),
        ...(pending.some(item => item.tool.pending) ? { progress: {
          status: 'running' as const,
          trace: pending.map(item => ({ id: `tool-${item.tool.id}`, kind: 'tool' as const, tool: item.tool })),
        } } : {}),
      })
    }
    pending = []
  }

  const makeMessage = (item: TranscriptMessage, content = item.content): ChatMessage => ({
    id: `m${item.id}`,
    role: item.role === 'user' ? 'user' : 'assistant',
    content,
    tools: [],
    runID: item.runID,
    ...(item.role === 'user' && typeof item.metadata?.actorID === 'string' ? { actorID: item.metadata.actorID } : {}),
    ...(item.role === 'user' && typeof item.metadata?.questionPrompt === 'string' ? { questionPrompt: item.metadata.questionPrompt, questions: item.metadata.questions, answers: item.metadata.answers } : {}),
    ...(item.role === 'user' && Array.isArray(item.metadata?.contentParts) ? { contentParts: item.metadata.contentParts } : {}),
    ...(item.role === 'user' && Array.isArray(item.metadata?.contextResources) ? { contextResources: item.metadata.contextResources } : {}),
    ...(item.role === 'user' && Array.isArray(item.metadata?.skillRefs) ? { skillRefs: item.metadata.skillRefs } : {}),
    ...(item.createdAt ? { createdAt: item.createdAt } : {}),
    ...(progressFromMetadata(item.metadata) ? { progress: progressFromMetadata(item.metadata) } : {}),
  })

  const ensureAssistant = (item: TranscriptMessage, mergeExisting: boolean): ChatMessage => {
    if (mergeExisting && activeAssistant && (!item.runID || activeAssistant.runID === item.runID)) return activeAssistant
    const message = makeMessage(item, '')
    out.push(message)
    activeAssistant = message
    return message
  }

  for (const item of chronological) {
    // Empty assistant tool-call groups must remain durable for model replay,
    // but they are transcript structure rather than a blank user-facing turn.
    if (item.role === 'assistant' && item.metadata?.modelOnly) continue

    if (item.role === 'tool') {
      const metadata = item.metadata || {}
      const rawError = metadata.error
      const hasError = typeof rawError === 'string' ? rawError.length > 0 : Boolean(rawError)
      const sources = hasError ? null : parseAgentArtifactSources(metadata.sources)
      const toolName = typeof metadata.tool === 'string' ? metadata.tool : 'tool'
      const savedCapture = !hasError && toolName === 'open_analysis_artifact' ? parseSavedCaptureCitation(metadata.savedCapture) : null
      pending.push({
        tool: {
          id: `m${item.id}`,
          ...(typeof metadata.toolCallID === 'string' && metadata.toolCallID ? { toolCallID: metadata.toolCallID } : {}),
          name: toolName,
          args: metadata.args,
          result: item.content,
          error: rawError,
          ...(sources?.length ? { sources } : {}),
          ...(metadata.hasMcpApp === true && sources?.length ? { hasMcpApp: true } : {}),
          ...(savedCapture ? { savedCapture } : {}),
          exitCode: metadata.exitCode,
          outcomeUnknown: metadata.outcomeUnknown,
          durationMS: durationMS(metadata.durationMS),
          pending: metadata.pending === true,
        },
        createdAt: item.createdAt,
        runID: item.runID,
      })
      if (activeAssistant && (!item.runID || !activeAssistant.runID || item.runID === activeAssistant.runID)) {
        flush(activeAssistant)
      }
      continue
    }
    if (item.role !== 'user' && item.role !== 'assistant') continue
    if (item.role === 'user') {
      flush()
      const message = makeMessage(item)
      out.push(message)
      activeAssistant = undefined
      continue
    }

    const phase = typeof item.metadata?.turnPhase === 'string' ? item.metadata.turnPhase.trim().toLowerCase() : ''
    const decision = item.metadata?.permissionDecision
    if (phase === 'terminal' && (decision === 'approved' || decision === 'denied')) {
      const message = ensureAssistant(item, true)
      message.progress ??= { status: 'running', trace: [] }
      flush(message)
      if (message.content) {
        appendTrace(message, { id: `prior-${item.id}`, kind: 'commentary', content: message.content })
        message.content = ''
      }
      appendTrace(message, {
        id: item.id,
        kind: 'permission',
        decision,
        tool: item.metadata?.tool ?? '',
        args: item.metadata?.args ?? '',
      })
      continue
    }
    if (phase === 'commentary') {
      const message = ensureAssistant(item, true)
      flush(message)
      if (item.content) {
        const status = progressStatus(item.metadata?.turnStatus)
        if (status || message.progress) {
          appendTrace(message, {
            id: `m${item.id}`,
            kind: 'commentary',
            content: item.content,
            ...(item.createdAt ? { createdAt: item.createdAt } : {}),
          }, item.metadata)
        } else {
          // A malformed metadata record must remain visible rather than being
          // silently dropped, while it still receives no inferred success.
          message.content += item.content
        }
      }
      if (item.createdAt && !message.createdAt) message.createdAt = item.createdAt
      applyProgressMetadata(message, item.metadata)
      continue
    }
    if (phase === 'streaming') {
      const message = ensureAssistant(item, true)
      flush(message)
      // A harness permission resume can continue without a user transcript
      // row. Retain its earlier partial segment in the ordered activity trace.
      if (message.content && message.content !== item.content) {
        appendTrace(message, { id: `prior-${message.id}`, kind: 'commentary', content: message.content }, item.metadata)
      }
      message.content = item.content
      applyProgressMetadata(message, item.metadata)
      continue
    }
    if (phase === 'terminal') {
      const message = ensureAssistant(item, true)
      flush(message)
      if (item.content && !message.content) message.content = item.content
      if (item.createdAt) message.createdAt = item.createdAt
      applyProgressMetadata(message, item.metadata)
      continue
    }
    if (phase === 'final') {
      const message = ensureAssistant(item, Boolean(activeAssistant?.progress && activeAssistant.runID === item.runID))
      flush(message)
      message.content = item.content
      if (item.createdAt) message.createdAt = item.createdAt
      applyProgressMetadata(message, item.metadata)
      continue
    }

    // Legacy assistant rows remain separate segments, preserving the old run
    // link and message ordering for transcripts written before typed phases.
    const message = makeMessage(item)
    flush(message)
    out.push(message)
    activeAssistant = message
  }
  flush()
  return out
}

/** Reconcile a replaceable progress snapshot with persisted transcript rows.
 * Completed rows share IDs with their provisional versions. A snapshot never
 * enters stored history or model replay, and repeated reads are idempotent.
 */
export function transcriptWithProgress(history: TranscriptMessage[], progress: TranscriptMessage[]): TranscriptMessage[] {
  const rows = new Map(history.map(row => [row.id, row]))
  for (const row of progress) {
    // A completed transcript row wins over an older in-flight snapshot.
    if (rows.has(row.id)) continue
    rows.set(row.id, row)
  }
  return [...rows.values()].sort((a, b) => {
    if (!a.createdAt || !b.createdAt) return 0
    const delta = Date.parse(a.createdAt) - Date.parse(b.createdAt)
    return Number.isFinite(delta) ? delta : 0
  })
}

/**
 * Render an assistant reply: Markdown, tool citations, then resource
 * citations resolved against the conversation's recorded evidence.
 */
export function renderAssistantMarkdown(
  source: string,
  citations: readonly InlineToolCitation[],
  resources?: RenderResourceCitationsOptions,
): RenderedResourceCitations {
  const html = sanitizedMarkdownWithToolCitations(source, citations)
  return resources ? renderResourceCitations(html, resources) : { html, references: [] }
}

/**
 * The objects a transcript holds evidence for: resources users attached and
 * the sources tool receipts recorded, each with the UID that was read.
 */
/**
 * Whether a chat message id names a stored transcript message (`m<id>`, as
 * the transcript loader builds them) rather than a live, client-local one
 * (`u3`, `a4`) that no reloaded transcript will contain.
 */
export function isStoredMessageID(id: string): boolean {
  return /^m[^\s]+$/.test(id)
}

export function transcriptCitationEvidence(messages: readonly ChatMessage[]): CitedObject[] {
  const out: CitedObject[] = []
  for (const message of messages) {
    out.push(...citedObjectsFromAttachments(message.contextResources))
    for (const tool of message.tools) out.push(...citedObjectsFromSources(tool.sources))
    for (const block of message.progress?.trace ?? []) {
      if (block.kind === 'tool') out.push(...citedObjectsFromSources(block.tool.sources))
    }
  }
  return out
}
