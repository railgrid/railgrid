<script setup lang="ts">
// One message of an agent conversation: v1's ChatMessage.vue on the v2
// projection (chat/reducer.ts). The turn's work (commentary, tool calls,
// approval decisions) is the progress disclosure above the answer; a pending
// approval or question is answered inline unless the composer dock shows it.
// A person's message shows the files it carried (v1's attachment receipts,
// with a download). A reply's resource citations link to the add-on page of
// the object a tool read (@portal/agentkit/resourceCitations), with its
// references listed under the message. v1's page context, inline MCP apps
// and charts are gone: the v2 engine records none of them.
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ChevronRight, CircleHelp, FileText, Info, Lock, MapPin, Terminal } from 'lucide-vue-next'
import AIAttachmentReceipts from '@portal/agentkit/AIAttachmentReceipts.vue'
import AITextAttachmentReader from '@portal/agentkit/AITextAttachmentReader.vue'
import { attachmentDisplayLabel } from '@portal/agentkit/textAttachment'
import ModalDialog from '@portal/portalkit/ModalDialog.vue'
import AIConversationTurn from '@portal/agentkit/AIConversationTurn.vue'
import AIHoverDetailCard from '@portal/agentkit/AIHoverDetailCard.vue'
import AIMobileSheet from '@portal/agentkit/AIMobileSheet.vue'
import { useHoverDetailCard } from '@portal/agentkit/useHoverDetailCard'
import AISkillIcon from '@portal/agentkit/AISkillIcon.vue'
import { resolveSkillVisual } from '@portal/agentkit/skillIcons'
import { formatAgentKitQuoteLabel, isPlanCommandID, normalizeAgentKitCommandID, sanitizeAgentKitQuotePart, type AgentKitAttachmentReceipt } from '@portal/agentkit/composer'
import AITimestamp from '@portal/agentkit/AITimestamp.vue'
import AITranscriptActivity from '@portal/agentkit/AITranscriptActivity.vue'
import AITurnProgress from '@portal/agentkit/AITurnProgress.vue'
import DelegatedCallRow from '../components/DelegatedCallRow.vue'
import GenerativeUIView from '../components/GenerativeUIView.vue'
import McpAppView from '../components/McpAppView.vue'
import RunFailureRetryLine from '../components/RunFailureRetryLine.vue'
import SubagentCallRow from '../components/SubagentCallRow.vue'
import type { VerifiedMcpAppView } from '../mcp-apps/attended'
import type { SubagentCall, ToolApp, ToolUI } from '../types'
import type { AIActivityRow } from '@portal/agentkit/activity'
import {
  aiTurnProgressLabel,
  aiTurnProgressLifecycleOverride,
  formatAIWorkedDuration,
  isAITurnProgressActive,
  isAITurnProgressFocusActive,
  type AITurnProgressStatus,
  type AITurnWaitingOn,
} from '@portal/agentkit/conversation'
import { isValidTimestamp } from '@portal/agentkit/timestamp'
import { useTurnWorkDuration } from '@portal/agentkit/turn-work-duration'
import AgentApprovalCard from '../components/AgentApprovalCard.vue'
import AgentPlanReviewCard from '../components/AgentPlanReviewCard.vue'
import AgentQuestionCard from '../components/AgentQuestionCard.vue'
import AgentToolDetails from '../components/AgentToolDetails.vue'
import ApprovalDisclosure from '../components/ApprovalDisclosure.vue'
import PreviewAnnotationsList from '../components/PreviewAnnotationsList.vue'
import TechnicalDetails from '../components/TechnicalDetails.vue'
import { ANNOTATION_FALLBACK_PROMPT, annotationSelectorLabel } from '../annotations'
import { runFailurePresentation, sanitizeTechnicalDiagnostic, type FailureRecoveryTarget, type RunFailurePhase } from '../failure-presentation'
import { questionPresentation, skippedQuestionResponse } from '../question-presentation'
import { presentToolActivity, toolOutcome, toolOutcomeLabel } from '../toolExecution'
import { isSyntheticSubagentWaitFocus, subagentWaitingFocus } from '../subagentPresentation'
import { fmtDuration, fmtTokens, fmtUSD, pendingIsQuestion, type ChatMessage, type ChatTraceBlock, type QuestionAnswers, type QuestionReply, type ToolCall } from '../types'
import { attachCodeCopy, attachMarkdownImages, renderAssistantReply, stripFileLinks, type FileLinkIndex, type FileLinkTarget } from '../vue/chat'
import { createAttachmentImageHydrator, createRichMarkdownHydrator, type AttachmentImageLoader } from '../vue/chat'
import { sanitizedMarkdown } from '@portal/agentkit/markdown'
import { useShowThinking } from '@portal/agentkit/thinkingPreference'
import AIResourceReferences from '@portal/agentkit/AIResourceReferences.vue'
import { stripResourceCitations, type CitedResource, type RenderResourceCitationsOptions } from '@portal/agentkit/resourceCitations'
import { followAddonTarget, isPlainClick } from '@portal/addons/addonLinks'
import { splitPageContext } from '@portal/addons/pageContext'
import { formatToolLabel } from '../toolLabel'

const props = withDefaults(defineProps<{
  message: ChatMessage
  isSelf?: boolean
  authorLabel?: string
  announce?: boolean
  questionDocked?: boolean
  approvalDocked?: boolean
  approvalBusy?: 'approve' | 'deny' | 'answer' | string
  /** The parent chooses one stable message per run for navigation metadata. */
  showRunLink?: boolean
  /** The receipts of the files this message carried that the viewer uploaded. */
  attachmentReceipts?: AgentKitAttachmentReceipt[]
  /** How many of its files someone else uploaded: only their uploader may read them. */
  foreignAttachments?: number
  /** Maps skill id/name -> display label for skill chips on sent messages. */
  skillLabels?: Record<string, string>
  /** Catalog metadata used for inline skill icons and descriptions. */
  skillCatalog?: ReadonlyArray<{ id: string; name: string; description?: string; scope?: string; icon?: string }>
  loadAttachment?: (receipt: AgentKitAttachmentReceipt, signal: AbortSignal) => Promise<Blob>
  /** Loads an assistant output image attachment by id for inline markdown hydration. */
  loadAttachmentByID?: AttachmentImageLoader
  /** Evidence and routes for resource citations; absent disables them. */
  resourceCitations?: RenderResourceCitationsOptions
  /** Opens a tool call's MCP App result view; absent shows none. */
  loadMcpApp?: (app: ToolApp, signal: AbortSignal) => Promise<VerifiedMcpAppView>
  /** The console's resolved theme, for an app view. */
  appTheme?: 'light' | 'dark'
  /** Enables "Open in Workbench" on inline Generative UI widgets. */
  canOpenUiInWorkbench?: boolean
  /** Enables opening cited Apps projects in the workbench sidepane. */
  canOpenProjectInWorkbench?: boolean
  /** Enables opening text attachments in the workbench sidepane. */
  canOpenAttachmentInWorkbench?: boolean
  /** Enables opening a hovered inline skill in the Skills workbench. */
  canOpenSkill?: boolean
  /** Known subagents in the active session for conversation:// link resolution. */
  subagents?: readonly SubagentCall[]
  /** Optional override for the viewer's thread thinking visibility preference. */
  showThinking?: boolean
  /** Verified file-link resolver for the active sandbox or edge workspace. */
  fileLinks?: FileLinkIndex
  /** Enables opening verified inline file links in the workbench code view. */
  canOpenFile?: boolean
  /** Shows active Proceed/Exit actions on this message's inline plan review card. */
  planReviewActive?: boolean
  planReviewBusy?: boolean
  planReviewDisabled?: boolean
  planReviewShortcutEnabled?: boolean
  /** Live turn-level stop requested before server cancelRequested arrives. */
  stopping?: boolean
  /** Live turn-level SSE reconnect state. */
  reconnecting?: boolean
  /** What a waiting turn is paused on (approval vs user question). */
  waitingOn?: 'approval' | 'question'
}>(), { isSelf: false, appTheme: 'light', announce: false, approvalBusy: undefined, showRunLink: true, attachmentReceipts: () => [], foreignAttachments: 0, loadAttachment: undefined, loadAttachmentByID: undefined, canOpenUiInWorkbench: false, canOpenProjectInWorkbench: false, canOpenAttachmentInWorkbench: false, canOpenSkill: false, subagents: () => [], showThinking: undefined, fileLinks: undefined, canOpenFile: false, planReviewActive: false, planReviewBusy: false, planReviewDisabled: false, planReviewShortcutEnabled: false, stopping: false, reconnecting: false, waitingOn: undefined })
const emit = defineEmits<{
  approval: [detail: { inboxID: string; decision: 'approve' | 'deny' | 'answer'; response?: QuestionReply; optionID?: string }]
  'view-run': [runID: string]
  recovery: [target: FailureRecoveryTarget]
  'open-ui': [ui: ToolUI]
  'open-project': [projectName: string]
  'open-attachment': [receipt: AgentKitAttachmentReceipt]
  'open-skill': [skillID: string]
  'open-subagent': [subagentID: string]
  'open-file': [target: FileLinkTarget]
  'plan-proceed': []
  'plan-exit': []
}>()

const messageAuthor = computed(() => props.authorLabel || 'You')

const modalAttachment = ref<AgentKitAttachmentReceipt | null>(null)
function openTextAttachment(receipt: AgentKitAttachmentReceipt): void {
  if (props.canOpenAttachmentInWorkbench) {
    emit('open-attachment', receipt)
    return
  }
  modalAttachment.value = receipt
}
const annotationAttachmentIDs = computed(() =>
  new Set(
    (props.message.annotations ?? [])
      .map(ann => ann.attachmentID)
      .filter((id): id is string => Boolean(id)),
  ),
)
const visibleAttachmentReceipts = computed(() =>
  props.attachmentReceipts.filter(receipt => !annotationAttachmentIDs.value.has(receipt.id)),
)

// A reply to several questions at once is sent as JSON keyed by question id.
function parsedAnswers(content: string): QuestionAnswers | null {
  if (!content.startsWith('{')) return null
  try {
    const value = JSON.parse(content) as unknown
    if (!value || typeof value !== 'object' || Array.isArray(value)) return null
    return Object.values(value).every(v => v === null || typeof v === 'string') ? value as QuestionAnswers : null
  } catch {
    return null
  }
}

const questionReplies = computed(() => {
  const { questionPrompt, questions, content } = props.message
  const answers = parsedAnswers(content)
  if (answers) {
    if (questions?.length) {
      return questions.map(({ id, prompt }) => {
        const raw = answers[id]
        return {
          id,
          prompt,
          answer: raw === undefined || raw === null || raw === skippedQuestionResponse ? null : raw,
        }
      })
    }
    const entries = Object.entries(answers)
    const singlePrompt = entries.length === 1 && questionPrompt ? questionPresentation(questionPrompt).prompt : ''
    return entries.map(([id, answer]) => ({
      id,
      prompt: singlePrompt || id,
      answer: answer === null || answer === skippedQuestionResponse ? null : answer,
    }))
  }
  return [{
    id: props.message.id,
    prompt: questionPresentation(questionPrompt).prompt,
    answer: content === skippedQuestionResponse ? null : content,
  }]
})
// A message sent from the console's Agents overlay ends with the page it was
// sent from (@portal/addons/pageContext): shown as a chip, not as text.
const userParts = computed(() => props.message.role === 'user' ? splitPageContext(props.message.content) : { text: '' })
const userText = computed(() => userParts.value.text)
const userPageContext = computed(() => userParts.value.context)

function resolveSkillLabel(skillID: string): string {
  return props.skillLabels?.[skillID] || (skillID.includes(':') ? skillID.slice(skillID.indexOf(':') + 1) : skillID)
}

function resolveCommandLabel(part: { commandID: string; label?: string }): string {
  const raw = (part.label?.trim() || normalizeAgentKitCommandID(part.commandID)).trim()
  return raw.startsWith('/') ? raw : `/${raw}`
}

type UserInlinePart =
  | { type: 'text'; text: string }
  | { type: 'skill'; skillID: string }
  | { type: 'command'; commandID: string; label?: string }
  | { type: 'quote'; text: string; label?: string; source?: string }

const userInlineParts = computed<UserInlinePart[]>(() => {
  if (props.message.role !== 'user' || props.message.questionPrompt !== undefined) return []
  const stored = props.message.contentParts
  if (stored?.some(part => part.type === 'skill' || part.type === 'quote' || (part.type === 'command' && Boolean(normalizeAgentKitCommandID(part.commandID)) && !isPlanCommandID(part.commandID)))) {
    const out: UserInlinePart[] = []
    for (const part of stored) {
      if (part.type === 'skill') {
        out.push({ type: 'skill', skillID: part.skillID })
      } else if (part.type === 'command') {
        const commandID = normalizeAgentKitCommandID(part.commandID)
        if (!commandID || isPlanCommandID(commandID)) continue
        const label = part.label?.trim() || undefined
        out.push({ type: 'command', commandID, ...(label ? { label } : {}) })
      } else if (part.type === 'quote') {
        const quote = sanitizeAgentKitQuotePart(part)
        if (quote) out.push(quote)
      } else if (part.type === 'text') {
        const clean = splitPageContext(part.text).text
        if (clean) out.push({ type: 'text', text: clean })
      }
    }
    return out
  }
  const legacySkills = props.message.skills
  if (!legacySkills?.length) return []
  const out: UserInlinePart[] = []
  legacySkills.forEach((skillID, index) => {
    if (index > 0) out.push({ type: 'text', text: ' ' })
    out.push({ type: 'skill', skillID })
  })
  const trimmedText = userText.value.trim()
  const syntheticSkillPrompt = `Use skill: ${legacySkills.map(resolveSkillLabel).join(', ')}`
  if (trimmedText && trimmedText !== syntheticSkillPrompt) {
    out.push({ type: 'text', text: ` ${trimmedText}` })
  }
  return out
})

const userHasBubbleContent = computed(() => {
  if (props.message.annotations?.length && !userInlineParts.value.length && userText.value.trim() === ANNOTATION_FALLBACK_PROMPT) {
    return false
  }
  return Boolean(userText.value.trim() || userInlineParts.value.length)
})

const mounted_skillCatalogByID = computed(() => {
  const map = new Map<string, { id: string; name: string; description?: string; scope?: string; icon?: string }>()
  for (const entry of props.skillCatalog ?? []) {
    if (entry.id) map.set(entry.id, entry)
    if (entry.name && !map.has(entry.name)) map.set(entry.name, entry)
  }
  return map
})

function resolveSkillMeta(skillID: string): { id: string; name: string; description?: string; scope?: string; icon?: string } {
  return mounted_skillCatalogByID.value.get(skillID) ?? { id: skillID, name: resolveSkillLabel(skillID) }
}

const root = ref<HTMLElement | null>(null)

type InlineHoverPayload =
  | { kind: 'skill'; skillID: string }
  | { kind: 'quote'; text: string; label?: string; source?: string }

const inlineHover = useHoverDetailCard<InlineHoverPayload>()

function triggerOpenSkill(): void {
  const payload = inlineHover.state.value?.payload
  inlineHover.close()
  if (payload?.kind === 'skill') emit('open-skill', payload.skillID)
}

const mobileSkillSheet = ref<{ skillID: string; title: string; description: string } | null>(null)

function isCoarseTouchPointer(): boolean {
  return typeof window !== 'undefined' && typeof window.matchMedia === 'function'
    && window.matchMedia('(pointer: coarse)').matches
}

function openMobileSkillSheet(): void {
  const s = mobileSkillSheet.value
  mobileSkillSheet.value = null
  if (s && props.canOpenSkill) emit('open-skill', s.skillID)
}

function triggerInlineSkillClick(skillID: string): void {
  inlineHover.close()
  if (isCoarseTouchPointer()) {
    const label = props.skillLabels?.[skillID] || skillID
    const meta = props.skillCatalog?.find(s => s.id === skillID || s.name === skillID)
    mobileSkillSheet.value = {
      skillID,
      title: meta?.name || label,
      description: meta?.description || 'Skill referenced in this message.',
    }
    return
  }
  if (!props.canOpenSkill) return
  emit('open-skill', skillID)
}

function handleInlineSkillKeydown(skillID: string, event: KeyboardEvent): void {
  if (event.key === 'Escape') {
    inlineHover.close()
    return
  }
  if (!props.canOpenSkill) return
  if (event.key === 'Enter' || event.key === ' ' || event.key === 'Spacebar') {
    event.preventDefault()
    inlineHover.close()
    emit('open-skill', skillID)
  }
}

const hoveredInlineCard = computed(() => {
  const current = inlineHover.state.value
  if (!current) return null
  if (current.payload.kind === 'quote') {
    return {
      rect: current.rect,
      title: current.payload.label || 'Quoted text',
      subtitle: current.payload.source,
      description: current.payload.text,
      tabular: true,
      actionLabel: undefined as string | undefined,
    }
  }
  const meta = resolveSkillMeta(current.payload.skillID)
  return {
    rect: current.rect,
    title: resolveSkillLabel(current.payload.skillID),
    subtitle: resolveSkillVisual(meta).sourceLabel,
    description: meta.description?.trim() || 'No description provided for this skill.',
    actionLabel: props.canOpenSkill ? 'Open skill details' : undefined,
  }
})

function useMessagePopover(width: number, align: 'left' | 'right', flipThreshold = 120) {
  const btnRef = ref<HTMLElement | null>(null)
  const popoverRef = ref<HTMLElement | null>(null)
  const open = ref(false)
  const style = ref<Record<string, string> | null>(null)

  function position(): void {
    const btn = btnRef.value
    if (!btn || typeof window === 'undefined') return
    const rect = btn.getBoundingClientRect()
    const MARGIN = 10
    const GAP = 6
    const desiredLeft = align === 'right' ? rect.right - width : rect.left
    const left = Math.max(MARGIN, Math.min(desiredLeft, window.innerWidth - width - MARGIN))
    if (rect.top > flipThreshold) {
      style.value = {
        left: `${Math.round(left)}px`,
        bottom: `${Math.round(window.innerHeight - rect.top + GAP)}px`,
        width: `${width}px`,
      }
    } else {
      style.value = {
        left: `${Math.round(left)}px`,
        top: `${Math.round(rect.bottom + GAP)}px`,
        width: `${width}px`,
      }
    }
  }

  function close(): void {
    open.value = false
  }

  function toggle(): void {
    if (open.value) {
      close()
      return
    }
    position()
    open.value = true
  }

  function onDocPointerDown(event: PointerEvent): void {
    if (!open.value) return
    const target = event.target as Node | null
    if (!target) return
    if (btnRef.value?.contains(target) || popoverRef.value?.contains(target)) return
    close()
  }

  function onDocKeydown(event: KeyboardEvent): void {
    if (!open.value || event.key !== 'Escape') return
    event.preventDefault()
    event.stopPropagation()
    close()
  }

  function syncListeners(active: boolean): void {
    if (typeof document === 'undefined') return
    if (active) {
      position()
      document.addEventListener('pointerdown', onDocPointerDown, true)
      document.addEventListener('keydown', onDocKeydown, true)
    } else {
      document.removeEventListener('pointerdown', onDocPointerDown, true)
      document.removeEventListener('keydown', onDocKeydown, true)
    }
  }

  onBeforeUnmount(() => syncListeners(false))

  return { btnRef, popoverRef, open, style, toggle, close, syncListeners }
}

const {
  btnRef: contextBtnRef,
  popoverRef: contextPopoverRef,
  open: contextPopoverOpen,
  style: contextPopoverStyle,
  toggle: toggleContextPopover,
  close: closeContextPopover,
  syncListeners: syncContextListeners,
} = useMessagePopover(256, 'right', 120)

const {
  btnRef: usageBtnRef,
  popoverRef: usagePopoverRef,
  open: usagePopoverOpen,
  style: usagePopoverStyle,
  toggle: toggleUsagePopover,
  close: closeUsagePopover,
  syncListeners: syncUsageListeners,
} = useMessagePopover(220, 'left', 130)

const contextHeading = computed(() =>
  userPageContext.value?.resource?.resource === 'projects' ? 'Project context' : 'Sent from',
)

const contextPrimaryLabel = computed(() => {
  const ctx = userPageContext.value
  if (!ctx) return ''
  if (ctx.resource?.resource === 'projects') return ctx.resource.name
  return `${ctx.addon ? `${ctx.addon} · ` : ''}${ctx.label}`
})

watch(contextPopoverOpen, open => {
  syncContextListeners(open && Boolean(userPageContext.value))
})

watch(usagePopoverOpen, open => {
  syncUsageListeners(open && Boolean(props.message.usage))
})

watch([() => props.message.id, userPageContext], ([, nextCtx]) => {
  if (!nextCtx || contextPopoverOpen.value) closeContextPopover()
})

watch([() => props.message.id, () => props.message.usage], ([, nextUsage]) => {
  if (!nextUsage || usagePopoverOpen.value) closeUsagePopover()
})
const { showThinking: showThinkingPref } = useShowThinking()
const showThinking = computed(() => props.showThinking ?? showThinkingPref.value)
const expandedReasoning = ref(new Set<string>())
watch(showThinking, shown => {
  if (!shown && expandedReasoning.value.size) expandedReasoning.value = new Set()
})
watch(() => props.message.id, () => {
  inlineHover.close()
  expandedReasoning.value = new Set()
  expanded.value = new Set()
  progressChoice.value = undefined
})
const expanded = ref(new Set<string>())
const progressChoice = ref<boolean>()
const progressExpanded = computed(() => progressChoice.value ?? (stoppedTurn.value || Boolean(failurePhase.value)))
const subagentTargets = computed(() => {
  const map = new Map<string, string>()
  for (const sub of props.subagents) {
    if (!sub?.id) continue
    map.set(sub.id, sub.id)
    if (sub.conversationID) map.set(sub.conversationID, sub.id)
  }
  return map
})

const renderedAssistant = computed(() => props.message.role === 'assistant'
  ? renderAssistantReply(props.message.content, props.resourceCitations, subagentTargets.value, props.fileLinks)
  : { html: '', references: [] as CitedResource[] })
const renderedMarkdownPlans = computed(() => {
  if (props.message.role !== 'assistant') return []
  const plans = props.message.progress?.markdownPlans
  if (!plans?.length) return []
  return plans.map(plan => {
    const rendered = renderAssistantReply(plan.content, props.resourceCitations, subagentTargets.value, props.fileLinks)
    const rawPath = plan.path?.trim() || ''
    const resolvedTarget = rawPath && props.fileLinks ? props.fileLinks.resolve(rawPath) : undefined
    return {
      id: plan.id,
      title: plan.title?.trim() || 'Plan',
      path: rawPath,
      resolvedTarget,
      html: rendered.html,
    }
  })
})
const assistantHTML = computed(() => renderedAssistant.value.html)
const citedResources = computed(() => renderedAssistant.value.references)
const commentaryRendered = computed(() => {
  const byID = new Map<string, string>()
  const refs: CitedResource[] = []
  for (const block of traceBlocks.value) {
    if (block.kind !== 'commentary') continue
    const rendered = renderAssistantReply(block.content, props.resourceCitations, subagentTargets.value, props.fileLinks)
    byID.set(block.id, rendered.html)
    refs.push(...rendered.references)
  }
  return { byID, refs }
})
const reasoningRendered = computed(() => {
  const byID = new Map<string, string>()
  if (!showThinking.value) return byID
  for (const block of traceBlocks.value) {
    if (block.kind !== 'reasoning' || !expandedReasoning.value.has(block.id)) continue
    byID.set(block.id, sanitizedMarkdown(block.content))
  }
  return byID
})

// A citation opens the add-on page that shows the object, through the
// console's router; plain clicks on project citations open the workbench
// preview when available, while modified clicks still open in a new tab.
function isProjectCitation(reference: CitedResource): boolean {
  return reference.object.group === 'apps.ai.railgrid.ai'
    && reference.object.resource === 'projects'
    && Boolean(reference.object.name?.trim())
}

function openCitation(reference: CitedResource, event: MouseEvent): void {
  if (props.canOpenProjectInWorkbench && isProjectCitation(reference) && isPlainClick(event)) {
    event.preventDefault()
    emit('open-project', reference.object.name.trim())
    return
  }
  followAddonTarget(props.resourceCitations?.ctx, reference.target, event)
}
function onBodyClick(event: MouseEvent): void {
  if (!(event.target instanceof Element)) return
  const fileLink = event.target.closest<HTMLAnchorElement>('a[data-railgrid-file]')
  if (fileLink?.dataset.railgridFile) {
    event.preventDefault()
    if (!props.canOpenFile) return
    const startRaw = fileLink.dataset.railgridFileLine
    const endRaw = fileLink.dataset.railgridFileEndLine
    const startLine = startRaw ? Number.parseInt(startRaw, 10) : undefined
    const endLine = endRaw ? Number.parseInt(endRaw, 10) : undefined
    emit('open-file', {
      path: fileLink.dataset.railgridFile,
      ...(fileLink.dataset.railgridFileFolder ? { folderId: fileLink.dataset.railgridFileFolder } : {}),
      ...(startLine && Number.isFinite(startLine) && startLine > 0 ? { startLine } : {}),
      ...(endLine && Number.isFinite(endLine) && endLine > 0 ? { endLine } : {}),
    })
    return
  }
  const subLink = event.target.closest<HTMLAnchorElement>('a[data-railgrid-subagent]')
  if (subLink?.dataset.railgridSubagent) {
    event.preventDefault()
    emit('open-subagent', subLink.dataset.railgridSubagent)
    return
  }
  const link = event.target.closest<HTMLAnchorElement>('a[data-railgrid-citation]')
  const refID = link?.dataset.railgridCitation
  const reference = refID
    ? (citedResources.value.find(item => item.ref === refID)
      ?? (link?.closest('.agents-trace-commentary') || progressExpanded.value
        ? commentaryRendered.value.refs.find(item => item.ref === refID)
        : undefined))
    : undefined
  if (reference) openCitation(reference, event)
}

// An interrupted turn is a neutral outcome: someone stopped it.
const stoppedTurn = computed(() => props.message.role === 'assistant' && props.message.progress?.status === 'interrupted' && !props.message.error)
const stoppedLabel = computed(() => props.message.progress?.stoppedByViewer ? 'You stopped this turn' : 'Turn stopped')
watch(stoppedTurn, (stopped) => {
  if (stopped && progressChoice.value === undefined) progressChoice.value = true
})
const messageCreatedAt = computed(() => {
  if (stoppedTurn.value) return null
  const { role, progress, streaming, createdAt } = props.message
  if (role === 'assistant' && (progress ? isAITurnProgressActive(progress.status) : streaming)) return null
  return createdAt || null
})
const messageCopyText = computed(() => {
  const { role, content, streaming, progress, annotations } = props.message
  if (role === 'user') {
    const trimmed = userText.value.trim()
    if (!annotations?.length) return userText.value
    const lines = annotations.map(ann => `- [${annotationSelectorLabel(ann)}] ${ann.comment}`)
    const includeText = Boolean(trimmed) && (Boolean(userInlineParts.value.length) || trimmed !== ANNOTATION_FALLBACK_PROMPT)
    return includeText ? `${userText.value}\n\n${lines.join('\n')}` : lines.join('\n')
  }
  // Streamed text can still become commentary when the model calls a tool.
  if (streaming || (progress && progress.status !== 'completed')) return ''
  return stripFileLinks(stripResourceCitations(content))
})
const progressVisible = computed(() => {
  const progress = props.message.progress
  if (props.message.role !== 'assistant') return false
  if (stoppedTurn.value || failurePhase.value) return true
  if (!progress) return fallbackTools.value.length > 0
  return isAITurnProgressActive(progress.status) || traceBlocks.value.length > 0
})
const hasProgressDetails = computed(() =>
  Boolean(
    failurePresentation.value
    || traceBlocks.value.length
    || fallbackTools.value.length,
  ),
)
const progressStatus = computed<AITurnProgressStatus>(() => {
  const base = props.message.progress?.status || failurePhase.value || (fallbackTools.value.some(tool => tool.pending) ? 'running' : 'completed')
  if (props.stopping && isAITurnProgressActive(base)) return 'stopping'
  return base
})
const failurePhase = computed<RunFailurePhase | undefined>(() => {
  if (props.message.role !== 'assistant') return undefined
  const status = props.message.progress?.status
  if (status === 'interrupted') return stoppedTurn.value ? undefined : 'interrupted'
  if (status === 'aborted') return 'aborted'
  if (status === 'failed') return 'failed'
  if (status === 'completed') return undefined
  if (props.message.error && status !== 'stopping') return 'failed'
  return undefined
})
const failureDiagnostic = computed(() => sanitizeTechnicalDiagnostic(props.message.error))
const failurePresentation = computed(() =>
  failurePhase.value ? runFailurePresentation(failurePhase.value, failureDiagnostic.value) : undefined,
)
const progressTrace = computed(() => props.message.progress?.trace || [])
const fallbackTools = computed(() => {
  if (props.message.role !== 'assistant' || props.message.progress) return []
  return props.message.tools
})
const workDuration = useTurnWorkDuration(() => {
  const message = props.message
  if (message.role !== 'assistant') return undefined
  return {
    id: message.id,
    status: progressStatus.value,
    measuredMs: message.progress?.durationMS,
    runningSince: message.progress?.runningSince,
    startedAt: message.progress?.startedAt,
  }
})
const progressDuration = computed(() => workDuration.value === undefined ? undefined : formatAIWorkedDuration(workDuration.value))
const activeThinkingHidden = computed(() =>
  !showThinking.value
  && progressStatus.value === 'running'
  && !props.message.content.trim()
  && !progressTrace.value.some(block => block.kind === 'tool' && block.tool.pending)
  && progressTrace.value.some(block => block.kind === 'reasoning' && block.pending),
)
const effectiveWaitingOn = computed<AITurnWaitingOn>(() =>
  props.waitingOn === 'question' || pendingIsQuestion(props.message.approval) ? 'question' : 'approval',
)
const progressLifecycle = computed(() =>
  aiTurnProgressLifecycleOverride(progressStatus.value, {
    reconnecting: props.reconnecting,
    waitingOn: effectiveWaitingOn.value,
  }),
)
const allSubagents = computed(() =>
  progressTrace.value
    .filter((block): block is Extract<ChatTraceBlock, { kind: 'subagent' }> => block.kind === 'subagent')
    .map(block => block.subagent),
)
const runningSubagents = computed(() =>
  allSubagents.value.filter(sub => sub.status === 'running'),
)
const progressFocus = computed(() => {
  if (!isAITurnProgressActive(progressStatus.value)) return ''
  if (progressLifecycle.value.focus !== undefined) return progressLifecycle.value.focus
  const explicit = props.message.progress?.focus?.trim()
  const isStaleWhileSubagentsRunning = Boolean(
    runningSubagents.value.length > 0
    && explicit
    && (props.message.progress?.focusBeforeSubagents || /^Waiting on\b/i.test(explicit)),
  )
  const isStaleAfterSubagentsFinished = Boolean(
    runningSubagents.value.length === 0
    && allSubagents.value.length > 0
    && isSyntheticSubagentWaitFocus(explicit, allSubagents.value),
  )
  const freshExplicit = (isStaleWhileSubagentsRunning || isStaleAfterSubagentsFinished) ? '' : explicit
  if (freshExplicit) return freshExplicit
  for (let i = progressTrace.value.length - 1; i >= 0; i--) {
    const block = progressTrace.value[i]
    if (block.kind === 'tool' && block.tool.pending) {
      const presented = presentToolActivity(block.tool, 'running', 'Running')
      if (presented.title) return presented.title
    }
  }
  if (runningSubagents.value.length > 0) {
    if (showThinking.value) {
      for (let i = progressTrace.value.length - 1; i >= 0; i--) {
        const block = progressTrace.value[i]
        if (block.kind === 'reasoning' && block.pending && block.content.trim()) {
          const preview = reasoningPreview(block.content)
          if (preview) return preview
        }
      }
    }
    const subagentWaiting = subagentWaitingFocus(runningSubagents.value)
    if (subagentWaiting) return subagentWaiting
  }
  for (let i = progressTrace.value.length - 1; i >= 0; i--) {
    const block = progressTrace.value[i]
    if (block.kind === 'commentary' && block.content.trim()) {
      const preview = reasoningPreview(block.content)
      if (preview) return preview
    }
    if (block.kind === 'reasoning' && block.pending && showThinking.value && block.content.trim()) {
      const preview = reasoningPreview(block.content)
      if (preview) return preview
    }
    if (block.kind === 'tool') {
      const presented = presentToolActivity(block.tool, 'completed', 'Done')
      if (presented.title) return presented.title
    }
  }
  if (explicit && !isStaleAfterSubagentsFinished) return explicit
  if (activeThinkingHidden.value) return 'Thinking…'
  if (!props.message.content.trim()) return 'Thinking…'
  return ''
})
const editedDiffSummary = computed(() => {
  const byPath = new Map<string, { additions: number; deletions: number }>()
  for (const tool of toolsByID.value.values()) {
    for (const diff of tool.diffs ?? []) {
      const path = diff.path?.trim()
      if (!path) continue
      const prev = byPath.get(path)
      const additions = diff.additions ?? 0
      const deletions = diff.deletions ?? 0
      if (!prev) byPath.set(path, { additions, deletions })
      else byPath.set(path, { additions: prev.additions + additions, deletions: prev.deletions + deletions })
    }
  }
  if (byPath.size === 0) return null
  let additions = 0
  let deletions = 0
  for (const entry of byPath.values()) {
    additions += entry.additions
    deletions += entry.deletions
  }
  return { files: byPath.size, additions, deletions }
})
const progressLabel = computed(() => {
  const failure = failurePresentation.value
  if (!failure) {
    if (stoppedTurn.value) return stoppedLabel.value
    return progressLifecycle.value.label
  }
  if (traceBlocks.value.length && progressDuration.value && !isAITurnProgressActive(progressStatus.value)) {
    return `${failure.title} · ${aiTurnProgressLabel(progressStatus.value, progressDuration.value)}`
  }
  return failure.title
})
const progressStatusAnnouncement = computed(() => progressLifecycle.value.announcement)
const hasVisibleBodyBelowProgress = computed(() =>
  props.message.role === 'assistant'
  && Boolean(
    props.message.content.trim()
    || progressTrace.value.some(block => block.kind === 'subagent')
    || (props.message.progress?.markdownPlans?.length ?? 0) > 0,
  ),
)
const showTrailingFocus = computed(() =>
  progressVisible.value
  && isAITurnProgressFocusActive(progressStatus.value)
  && hasVisibleBodyBelowProgress.value
  && Boolean(progressFocus.value),
)
const trailingTimerLabel = computed(() =>
  progressLabel.value || aiTurnProgressLabel(progressStatus.value, progressDuration.value),
)

let mounted = false

function toggle(id: string): void {
  const next = new Set(expanded.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  expanded.value = next
}

function isReasoningExpanded(id: string): boolean {
  return expandedReasoning.value.has(id)
}

function toggleReasoning(id: string): void {
  const next = new Set(expandedReasoning.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  expandedReasoning.value = next
}

function reasoningPreview(content: string): string {
  const firstLine = content
    .split(/\r?\n/)
    .map(line => line.trim())
    .find(line => line && !/^(?:`{3,}|~{3,})/.test(line) && !/^(?:[-*_]\s*){3,}$/.test(line))
  if (!firstLine) return ''
  let text = firstLine
  let previous = ''
  while (text !== previous) {
    previous = text
    text = text.replace(/^(?:#{1,6}\s+|>\s*|[-*+]\s+|\d+[.)]\s+)/, '')
  }
  const stripped = text
    .replace(/\[([^\]]+)\]\([^)]+\)/g, '$1')
    .replace(/\*\*([^*\n]+?)\*\*/g, '$1')
    .replace(/__([^_\n]+?)__/g, '$1')
    .replace(/(^|[\s([{"'])(\*|_)([^\s*_](?:.*?[^\s*_])?)\2(?=[\s.,;:!?)\]}"']|$)/g, '$1$3')
    .replace(/`/g, '')
    .replace(/\*\*/g, '')
    .replace(/\s+/g, ' ')
    .trim()
  if (!stripped) return ''
  return stripped.length > 140 ? `${stripped.slice(0, 140).trimEnd()}…` : stripped
}

function reasoningLivePreview(content: string): string {
  const lines = content
    .split(/\r?\n/)
    .map(line => line
      .trim()
      .replace(/^(?:#{1,6}\s+|>\s*)/, '')
      .replace(/\*\*([^*\n]+?)\*\*/g, '$1')
      .replace(/`/g, '')
      .trim())
    .filter(Boolean)
  if (!lines.length) return ''
  const joined = lines.slice(-4).join('\n')
  return joined.length > 400 ? `…${joined.slice(-400).trimStart()}` : joined
}

type TracePresentation =
  | { kind: 'commentary'; id: string; content: string }
  | { kind: 'reasoning'; id: string; content: string; preview: string; pending?: boolean; durationMS?: number }
  | { kind: 'tools'; id: string; tools: ToolCall[] }
  | Extract<ChatTraceBlock, { kind: 'permission' }>
  | Extract<ChatTraceBlock, { kind: 'delegation' }>

const subagentBlocks = computed(() =>
  progressTrace.value.filter((block): block is Extract<ChatTraceBlock, { kind: 'subagent' }> => block.kind === 'subagent'),
)

const traceBlocks = computed<TracePresentation[]>(() => {
  const result: TracePresentation[] = []
  for (const block of progressTrace.value) {
    if (block.kind === 'commentary') {
      if (block.content.trim()) result.push({ kind: 'commentary', id: block.id, content: block.content })
      continue
    }
    if (block.kind === 'reasoning') {
      if (!showThinking.value) continue
      if (block.content.trim()) {
        result.push({
          kind: 'reasoning',
          id: block.id,
          content: block.content,
          preview: reasoningPreview(block.content),
          ...(block.pending ? { pending: true } : {}),
          ...(block.durationMS ? { durationMS: block.durationMS } : {}),
        })
      }
      continue
    }
    if (block.kind === 'permission') {
      result.push(block)
      continue
    }
    if (block.kind === 'delegation') {
      result.push(block)
      continue
    }
    if (block.kind === 'subagent') continue
    const previous = result[result.length - 1]
    if (previous?.kind === 'tools') {
      previous.tools.push(block.tool)
    } else {
      result.push({ kind: 'tools', id: `tools-${block.id}`, tools: [block.tool] })
    }
  }
  return result
})

const fallbackActivity = computed<Extract<TracePresentation, { kind: 'tools' }>>(() => ({
  kind: 'tools',
  id: 'unclassified-tools',
  tools: [...fallbackTools.value],
}))

function actionStatus(tool: ToolCall): string {
  if (tool.pending) return props.message.progress?.status === 'waiting' ? 'waiting' : 'running'
  if (tool.error) return 'failed'
  return 'succeeded'
}

function actionStatusLabel(status: string): string {
  switch (status) {
    case 'waiting': return 'Waiting for approval'
    case 'running': return 'Running'
    case 'failed': return 'Failed'
    default: return 'Completed'
  }
}

function actionOutcome(tool: ToolCall): string {
  return tool.durationMS ? `Elapsed ${fmtDuration(tool.durationMS)}` : ''
}

type AgentToolIconKey = 'inspect' | 'edit' | 'run' | 'commit' | 'clarify' | 'other'

function toolIconKey(name: string): AgentToolIconKey {
  const normalized = name.trim().toLowerCase()
  // Memory tools are provider-neutral operations: keep the neutral icon.
  if (!normalized || /^memory(?:[\s_:./-]|$)/.test(normalized)) return 'other'
  if (/(^|[\s_:./-])(inspect|search|query|read|get|list|fetch)(?:$|[\s_:./-])/.test(normalized)) return 'inspect'
  if (/(^|[\s_:./-])(edit|write|update|patch)(?:$|[\s_:./-])/.test(normalized)) return 'edit'
  if (/(^|[\s_:./-])(run|exec|execute|command|shell)(?:$|[\s_:./-])/.test(normalized)) return 'run'
  if (/(^|[\s_:./-])commit(?:$|[\s_:./-])/.test(normalized)) return 'commit'
  if (/(^|[\s_:./-])(clarify|ask|approval)(?:$|[\s_:./-])/.test(normalized)) return 'clarify'
  return 'other'
}

const toolsByID = computed(() => {
  const result = new Map<string, ToolCall>()
  for (const block of progressTrace.value) {
    if (block.kind === 'tool') result.set(block.tool.id, block.tool)
  }
  for (const tool of fallbackTools.value) result.set(tool.id, tool)
  return result
})

// The settled, successful calls whose tool names an MCP App: each shows its
// view under the message, once the add-on hands over a reviewed one.
const appTools = computed(() => props.loadMcpApp
  ? [...toolsByID.value.values()].filter(tool => tool.app && !tool.pending && !tool.error)
  : [])

// Settled render_ui widgets/mocks emitted during this message, deduplicated by ui.id
// so updating a widget in the same turn replaces its earlier emission in place.
const uiTools = computed(() => {
  const latestByID = new Map<string, ToolCall>()
  for (const tool of toolsByID.value.values()) {
    if (!tool.ui || tool.pending || tool.error) continue
    const prev = latestByID.get(tool.ui.id)
    if (!prev || tool.ui.seq >= prev.ui!.seq) {
      if (prev) latestByID.delete(tool.ui.id)
      latestByID.set(tool.ui.id, tool)
    }
  }
  return [...latestByID.values()]
})

// Persisted images (e.g. browser screenshots) produced by settled, successful tools.
const toolImages = computed<AgentKitAttachmentReceipt[]>(() => {
  const seen = new Set<string>()
  const out: AgentKitAttachmentReceipt[] = []
  for (const tool of toolsByID.value.values()) {
    if (!tool.images?.length || tool.pending || tool.error) continue
    for (const img of tool.images) {
      if (seen.has(img.id)) continue
      seen.add(img.id)
      out.push(img)
    }
  }
  return out
})

function displayTool(tool: ToolCall): ToolCall {
  if (tool.pending && !props.message.progress?.turnActive && ['failed', 'interrupted', 'completed', 'aborted'].includes(props.message.progress?.status || '')) {
    return { ...tool, pending: false, outcomeUnknown: true }
  }
  return tool
}

function activityRowsFor(block: Extract<TracePresentation, { kind: 'tools' }>): AIActivityRow[] {
  return block.tools.map(recorded => {
    const tool = displayTool(recorded)
    const outcome = toolOutcome(tool)
    const label = toolOutcomeLabel(outcome)
    const needsReview = outcome?.kind === 'unknown'
    const status = actionStatus(tool)
    const statusLabel = actionStatusLabel(status)
    const presented = presentToolActivity(tool, outcome ? (outcome.kind === 'unknown' ? 'failed' : (outcome.exitCode !== 0 ? 'failed' : 'succeeded')) : status, statusLabel)
    const fallbackOutcome = tool.kind?.toLowerCase() === 'execute' ? '' : actionOutcome(tool)
    return {
      id: tool.id,
      title: tool.ui ? `Rendered UI: ${tool.ui.title}` : presented.title,
      ...(presented.target ? { target: presented.target } : {}),
      category: presented.category,
      iconKey: presented.iconKey || toolIconKey(tool.title || tool.name),
      status: outcome ? (outcome.kind === 'unknown' ? 'unknown' : (outcome.exitCode !== 0 ? 'failed' : 'succeeded')) : status,
      statusLabel: label || statusLabel,
      outcome: tool.ui
        ? (tool.ui.placement === 'workbench' ? 'Workbench' : 'Inline')
        : presented.outcome ?? (outcome?.kind === 'exit' && outcome.exitCode === 0 ? '' : (label || fallbackOutcome)),
      busy: !outcome && status === 'running',
      attention: needsReview,
      needsReview,
      exitCode: outcome?.exitCode,
      error: !outcome && !!tool.error,
      expandable: Boolean(outcome || tool.args || tool.result || tool.error || tool.locations?.length || tool.diffs?.length),
      detailsId: `agents-action-details-${tool.id}`,
    }
  })
}

function activityPanelID(message: ChatMessage, blockID: string): string {
  return `agents-activity-${message.id}-${blockID}`
}

const effectiveAttachmentLoader = computed<AttachmentImageLoader | undefined>(() => {
  if (props.loadAttachmentByID) return props.loadAttachmentByID
  if (!props.loadAttachment) return undefined
  const load = props.loadAttachment
  return (id: string, signal: AbortSignal): Promise<Blob> =>
    load({ id, filename: '', contentType: '', sizeBytes: 0, sha256: '', createdAt: '' }, signal)
})
const attachmentHydrator = createAttachmentImageHydrator({
  onImageReady: (target) => {
    if (mounted) attachMarkdownImages(target)
  },
})
const richMarkdownHydrator = createRichMarkdownHydrator()

function syncRenderedMarkdownDom(): void {
  if (mounted && root.value) {
    attachCodeCopy(root.value)
    attachmentHydrator.sync(root.value, effectiveAttachmentLoader.value)
    attachMarkdownImages(root.value)
    richMarkdownHydrator.sync(root.value)
  }
}

watch(effectiveAttachmentLoader, syncRenderedMarkdownDom, { flush: 'post' })

const topProgressAnchor = ref<HTMLElement | null>(null)
const topProgressOutOfView = ref(false)
let topProgressObserver: IntersectionObserver | null = null

function syncTopProgressObserver(): void {
  topProgressObserver?.disconnect()
  topProgressObserver = null
  if (!mounted || !showTrailingFocus.value || !topProgressAnchor.value || typeof IntersectionObserver === 'undefined') {
    topProgressOutOfView.value = false
    return
  }
  const anchor = topProgressAnchor.value
  const target = anchor.querySelector('.k-ai-turn-progress__header') ?? anchor
  const scrollRoot = anchor.closest('.k-ai-transcript-scroll')
  topProgressObserver = new IntersectionObserver(
    (entries) => {
      const entry = entries[0]
      if (!entry) return
      const rootTop = entry.rootBounds ? entry.rootBounds.top : 0
      topProgressOutOfView.value = !entry.isIntersecting
        && entry.boundingClientRect.height > 0
        && entry.boundingClientRect.bottom <= rootTop + 8
    },
    { root: scrollRoot, threshold: 0 },
  )
  topProgressObserver.observe(target)
}

watch(() => props.message.id, () => {
  topProgressOutOfView.value = false
})
watch([showTrailingFocus, topProgressAnchor], syncTopProgressObserver, { flush: 'post' })

onMounted(() => {
  mounted = true
  syncRenderedMarkdownDom()
  syncTopProgressObserver()
})
watch(
  [
    assistantHTML,
    renderedMarkdownPlans,
    progressExpanded,
    () => (progressExpanded.value ? commentaryRendered.value.byID : null),
    () => (progressExpanded.value ? reasoningRendered.value : null),
  ],
  syncRenderedMarkdownDom,
  { flush: 'post' },
)
const addonEventExpanded = ref(false)

onBeforeUnmount(() => {
  mounted = false
  topProgressObserver?.disconnect()
  topProgressObserver = null
  attachmentHydrator.dispose()
  richMarkdownHydrator.dispose()
})
</script>

<template>
  <div
    ref="root"
    class="agents-msg"
    :data-message-id="message.id"
    :class="[message.role, { 'is-context-pinned': contextPopoverOpen || usagePopoverOpen }]"
    :aria-live="announce && !stoppedTurn ? 'polite' : undefined"
    :aria-atomic="announce ? 'false' : undefined"
  >
    <div
      v-if="message.role === 'user' && message.addonEvent"
      class="agents-addon-event"
      :class="message.addonEvent.tone ? `is-${message.addonEvent.tone}` : 'is-info'"
      data-testid="addon-event-line"
    >
      <button
        v-if="message.content.trim()"
        type="button"
        class="agents-addon-event__toggle"
        :aria-expanded="addonEventExpanded"
        @click="addonEventExpanded = !addonEventExpanded"
      >
        <ChevronRight class="agents-addon-event__chevron" :class="{ 'is-open': addonEventExpanded }" :size="13" :stroke-width="2" aria-hidden="true" />
        <span class="agents-addon-event__dot" aria-hidden="true" />
        <span v-if="message.addonEvent.source" class="agents-addon-event__source">{{ message.addonEvent.source }}</span>
        <span class="agents-addon-event__summary">{{ message.addonEvent.summary }}</span>
      </button>
      <div v-else class="agents-addon-event__toggle">
        <span class="agents-addon-event__dot" aria-hidden="true" />
        <span v-if="message.addonEvent.source" class="agents-addon-event__source">{{ message.addonEvent.source }}</span>
        <span class="agents-addon-event__summary">{{ message.addonEvent.summary }}</span>
      </div>
      <pre v-if="addonEventExpanded && message.content.trim()" class="agents-addon-event__body">{{ message.content }}</pre>
    </div>
    <AIConversationTurn
      v-else
      class="agents-ai-message"
      :id="message.id"
      :role="message.role"
      :self="message.role === 'user' && isSelf"
      :copy-text="messageCopyText"
      :bubble="message.role === 'user' && (userHasBubbleContent || message.questionPrompt !== undefined)"
      :aria-label="message.role === 'user' ? `Message from ${messageAuthor}` : 'Assistant message'"
    >
      <template v-if="message.role === 'user' && (visibleAttachmentReceipts.length || foreignAttachments || message.annotations?.length)" #before>
        <div v-if="visibleAttachmentReceipts.length || foreignAttachments" class="agents-message-attachments">
          <AIAttachmentReceipts
            :attachments="visibleAttachmentReceipts"
            :load-attachment="loadAttachment"
            @open-text="openTextAttachment"
          />
          <div
            v-if="foreignAttachments"
            class="k-ai-attachment-receipt-file k-ai-attachment-receipt-file--private"
            role="note"
          >
            <div class="k-ai-attachment-receipt-file__main">
              <Lock class="k-ai-attachment-receipt-file__icon" :stroke-width="1.75" aria-hidden="true" />
              <span class="k-ai-attachment-receipt-file__name">{{ foreignAttachments === 1 ? 'Private attachment' : `${foreignAttachments} private attachments` }}</span>
              <span class="k-ai-attachment-receipt-file__sep" aria-hidden="true">·</span>
              <span class="k-ai-attachment-receipt-file__size">Only the uploader can open {{ foreignAttachments === 1 ? 'it' : 'them' }}</span>
            </div>
          </div>
        </div>
        <PreviewAnnotationsList
          v-if="message.annotations?.length"
          class="agents-message-comments"
          :annotations="message.annotations"
          :attachment-receipts="attachmentReceipts"
          :load-attachment="loadAttachment"
          :load-attachment-by-id="effectiveAttachmentLoader"
        />
      </template>
      <template v-if="progressVisible" #progress>
        <div ref="topProgressAnchor" class="agents-progress-anchor">
        <span v-if="failurePresentation" class="sr-only" :role="failurePhase === 'failed' ? 'alert' : 'status'">{{ failurePresentation.title }}</span>
        <AITurnProgress
          :turn-id="message.id"
          :status="progressStatus"
          :duration="progressDuration"
          :label="progressLabel"
          :focus="showTrailingFocus ? '' : progressFocus"
          :quiet="showTrailingFocus"
          :status-announcement="announce ? '' : progressStatusAnnouncement"
          :announce="stoppedTurn"
          :expanded="progressExpanded"
          :has-details="hasProgressDetails"
          @toggle="progressChoice = $event"
        >
          <template v-if="(message.runID && showRunLink && isAITurnProgressActive(progressStatus)) || (!isAITurnProgressActive(progressStatus) && editedDiffSummary && traceBlocks.length)" #actions>
            <div class="agents-progress-actions" role="group" aria-label="Turn controls">
              <button
                v-if="!isAITurnProgressActive(progressStatus) && editedDiffSummary && traceBlocks.length"
                type="button"
                class="agents-diff-summary-chip"
                :aria-expanded="progressExpanded"
                @click="progressChoice = !progressExpanded"
              >
                <span>{{ editedDiffSummary.files }} {{ editedDiffSummary.files === 1 ? 'file' : 'files' }} edited</span>
                <span v-if="editedDiffSummary.additions > 0" class="agents-diff-add">+{{ editedDiffSummary.additions }}</span>
                <span v-if="editedDiffSummary.deletions > 0" class="agents-diff-del">-{{ editedDiffSummary.deletions }}</span>
              </button>
              <button v-if="message.runID && showRunLink && isAITurnProgressActive(progressStatus)" class="k-ai-message-metadata__button k-ai-message-hover-action agents-message-run-link" type="button" @click="emit('view-run', message.runID!)">View run</button>
            </div>
          </template>
          <template #details>
            <div v-if="failurePresentation" class="agents-turn-failure">
              <p>{{ failurePresentation.summary }}</p>
              <RunFailureRetryLine v-if="failurePresentation.retry" :retry="failurePresentation.retry" />
              <button
                v-if="failurePresentation.recovery"
                class="k-btn k-btn--ghost agents-run-state__recovery"
                type="button"
                @click="emit('recovery', failurePresentation.recovery.target)"
              >
                {{ failurePresentation.recovery.label }}
              </button>
              <TechnicalDetails :diagnostic="failureDiagnostic" compact copyable />
            </div>
            <template v-for="block in traceBlocks" :key="block.id">
              <div
                v-if="block.kind === 'commentary'"
                class="agents-body agents-trace-commentary k-ai-prose"
                @click="onBodyClick"
                v-html="commentaryRendered.byID.get(block.id) ?? ''"
              ></div>
              <div
                v-else-if="block.kind === 'reasoning'"
                class="agents-trace-reasoning-disclosure"
                data-testid="trace-reasoning-disclosure"
              >
                <button
                  type="button"
                  class="agents-trace-reasoning__toggle"
                  :aria-expanded="isReasoningExpanded(block.id)"
                  :aria-controls="`agents-reasoning-${message.id}-${block.id}`"
                  data-testid="trace-reasoning-toggle"
                  @click="toggleReasoning(block.id)"
                >
                  <span class="agents-trace-reasoning__heading">{{ block.pending ? 'Thinking' : (block.durationMS ? `Thought for ${formatAIWorkedDuration(block.durationMS)}` : 'Thought') }}</span>
                  <span v-if="block.preview && !block.pending" class="agents-trace-reasoning__sep" aria-hidden="true">·</span>
                  <span v-if="block.preview && !block.pending" class="agents-trace-reasoning__preview">{{ block.preview }}</span>
                  <ChevronRight
                    class="agents-trace-reasoning__chevron"
                    :class="{ 'is-expanded': isReasoningExpanded(block.id) }"
                    :size="13"
                    :stroke-width="1.75"
                    aria-hidden="true"
                  />
                </button>
                <div
                  v-if="block.pending && !isReasoningExpanded(block.id)"
                  class="agents-trace-reasoning__live-preview"
                  aria-live="polite"
                >{{ reasoningLivePreview(block.content) }}</div>
                <div
                  v-if="isReasoningExpanded(block.id)"
                  :id="`agents-reasoning-${message.id}-${block.id}`"
                  class="agents-body agents-trace-commentary agents-trace-reasoning k-ai-prose"
                  :class="{ 'is-streaming': block.pending }"
                  data-testid="trace-reasoning"
                  v-html="reasoningRendered.get(block.id) ?? ''"
                ></div>
              </div>
              <DelegatedCallRow v-else-if="block.kind === 'delegation'" :call="block.delegation" @view-run="emit('view-run', $event)" />
              <details v-else-if="block.kind === 'permission'" class="agents-approval-done">
                <summary>{{ block.decision === 'approved' ? 'Permission approved' : 'Permission denied' }}</summary>
                <ApprovalDisclosure :tool="block.tool" :args="block.args" details-only />
              </details>
              <AITranscriptActivity
                v-else
                flat
                :panel-id="activityPanelID(message, block.id)"
                :rows="activityRowsFor(block)"
                :expanded-row-keys="[...expanded]"
                @toggle-row="toggle"
              >
                <template #details="{ row }">
                  <template v-for="tool in [toolsByID.get(row.id)]" :key="row.id">
                    <AgentToolDetails v-if="tool" :tool="displayTool(tool)" :file-links="fileLinks" :can-open-file="canOpenFile" @open-file="emit('open-file', $event)" />
                  </template>
                </template>
              </AITranscriptActivity>
            </template>

            <AITranscriptActivity
              v-if="fallbackTools.length"
              flat
              :panel-id="activityPanelID(message, fallbackActivity.id)"
              :rows="activityRowsFor(fallbackActivity)"
              :expanded-row-keys="[...expanded]"
              @toggle-row="toggle"
            >
              <template #details="{ row }">
                <template v-for="tool in [toolsByID.get(row.id)]" :key="row.id">
                  <AgentToolDetails v-if="tool" :tool="displayTool(tool)" :file-links="fileLinks" :can-open-file="canOpenFile" @open-file="emit('open-file', $event)" />
                </template>
              </template>
            </AITranscriptActivity>
          </template>
        </AITurnProgress>
        </div>
      </template>

      <div v-if="message.role === 'assistant' && subagentBlocks.length" class="agents-subagent-list">
        <SubagentCallRow
          v-for="block in subagentBlocks"
          :key="block.id"
          :subagent="block.subagent"
          @open-subagent="emit('open-subagent', $event)"
        />
      </div>

      <div v-if="message.role === 'assistant' && renderedMarkdownPlans.length" class="agents-md-plans">
        <section
          v-for="plan in renderedMarkdownPlans"
          :key="plan.id"
          class="agents-md-plan"
          role="region"
          :aria-label="plan.title"
          data-testid="acp-markdown-plan"
        >
          <header class="agents-md-plan__header">
            <FileText :size="14" :stroke-width="1.75" class="agents-md-plan__icon" aria-hidden="true" />
            <span class="agents-md-plan__title">{{ plan.title }}</span>
            <button
              v-if="plan.path && plan.resolvedTarget && canOpenFile"
              type="button"
              class="agents-md-plan__path is-link"
              :title="`Open ${plan.path}`"
              @click="emit('open-file', plan.resolvedTarget)"
            >{{ plan.path }}</button>
            <code v-else-if="plan.path" class="agents-md-plan__path">{{ plan.path }}</code>
          </header>
          <div
            class="agents-body agents-md-plan__body k-ai-prose"
            @click="onBodyClick"
            v-html="plan.html"
          ></div>
        </section>
      </div>

      <div
        v-if="message.role === 'assistant' && assistantHTML"
        class="agents-body k-ai-prose"
        data-quote-source="assistant"
        @click="onBodyClick"
        v-html="assistantHTML"
      ></div>
      <div v-else-if="message.role === 'user' && message.questionPrompt !== undefined" class="agents-user-content">
        <div class="agents-question-history">
          <dl class="agents-question-replies">
            <div v-for="reply in questionReplies" :key="reply.id">
              <dt class="agents-answer-context">{{ reply.prompt }}</dt>
              <dd class="agents-body" :class="{ 'is-skipped': reply.answer === null }">{{ reply.answer ?? 'Skipped this question' }}</dd>
            </div>
          </dl>
        </div>
      </div>
      <div v-else-if="message.role === 'user' && userHasBubbleContent" class="agents-user-content">
        <div v-if="userInlineParts.length" class="agents-body"><template v-for="(part, index) in userInlineParts" :key="index"><span v-if="part.type === 'skill'" class="agents-inline-skill" :class="{ 'is-clickable': canOpenSkill }" :role="canOpenSkill ? 'button' : undefined" :aria-label="canOpenSkill ? `Skill ${resolveSkillLabel(part.skillID)} — open details` : `Skill ${resolveSkillLabel(part.skillID)}`" tabindex="0" data-testid="message-inline-skill" :data-skill-id="part.skillID" @click="triggerInlineSkillClick(part.skillID)" @keydown="handleInlineSkillKeydown(part.skillID, $event)" @mouseenter="inlineHover.scheduleOpen({ kind: 'skill', skillID: part.skillID }, $event.currentTarget)" @mouseleave="inlineHover.scheduleClose()" @focus="inlineHover.openNow({ kind: 'skill', skillID: part.skillID }, $event.currentTarget)" @blur="inlineHover.scheduleClose()"><AISkillIcon :skill="resolveSkillMeta(part.skillID)" :size="14" class="agents-inline-skill__icon" /><span class="agents-inline-skill__label">{{ resolveSkillLabel(part.skillID) }}</span></span><span v-else-if="part.type === 'command'" class="agents-inline-command" data-testid="message-inline-command" :data-command-id="part.commandID" :aria-label="`Command ${resolveCommandLabel(part)}`"><Terminal :size="13" :stroke-width="1.85" class="agents-inline-command__icon" aria-hidden="true" /><span class="agents-inline-command__label">{{ resolveCommandLabel(part) }}</span></span><span v-else-if="part.type === 'quote'" class="agents-inline-quote" tabindex="0" data-testid="message-inline-quote" :aria-label="`Quoted text: ${formatAgentKitQuoteLabel(part.label || part.text, 60)}`" @mouseenter="inlineHover.scheduleOpen({ kind: 'quote', text: part.text, ...(part.label ? { label: part.label } : {}), ...(part.source ? { source: part.source } : {}) }, $event.currentTarget)" @mouseleave="inlineHover.scheduleClose()" @focus="inlineHover.openNow({ kind: 'quote', text: part.text, ...(part.label ? { label: part.label } : {}), ...(part.source ? { source: part.source } : {}) }, $event.currentTarget)" @blur="inlineHover.scheduleClose()" @keydown.esc="inlineHover.close()"><svg class="agents-inline-quote__icon" viewBox="0 0 16 16" width="12" height="12" fill="currentColor" aria-hidden="true"><path d="M6.6 3.5C4.5 4.4 3.2 6.2 3.2 8.7c0 2 1.2 3.3 2.8 3.3 1.4 0 2.4-1 2.4-2.3 0-1.3-.9-2.2-2.2-2.2-.3 0-.6.1-.9.2.2-1.3 1-2.4 2.1-3l-.8-1.2zm6.4 0c-2.1.9-3.4 2.7-3.4 5.2 0 2 1.2 3.3 2.8 3.3 1.4 0 2.4-1 2.4-2.3 0-1.3-.9-2.2-2.2-2.2-.3 0-.6.1-.9.2.2-1.3 1-2.4 2.1-3L13 3.5z" /></svg><span class="agents-inline-quote__label">{{ formatAgentKitQuoteLabel(part.label || part.text, 72) }}</span></span><template v-else>{{ part.text }}</template></template></div>
        <div v-else class="agents-body">{{ userText }}</div>
      </div>

      <div
        v-if="message.role === 'assistant' && message.supersededQuestions?.length"
        class="agents-superseded-question"
        data-testid="superseded-question"
      >
        <div class="agents-superseded-question__label">
          <CircleHelp :size="13" :stroke-width="1.75" aria-hidden="true" />
          <span>Asked earlier · replied in chat</span>
        </div>
        <ul v-if="message.supersededQuestions.length > 1" class="agents-superseded-question__list">
          <li v-for="(q, idx) in message.supersededQuestions" :key="idx">{{ q }}</li>
        </ul>
        <p v-else class="agents-superseded-question__prompt">{{ message.supersededQuestions[0] }}</p>
      </div>

      <div v-if="message.role === 'assistant' && toolImages.length && loadAttachment" class="agents-assistant-images">
        <AIAttachmentReceipts
          :attachments="toolImages"
          :load-attachment="loadAttachment"
          gallery-source="assistant"
          variant="inline"
        />
      </div>

      <McpAppView
        v-for="tool in appTools"
        :key="`${tool.app!.itemID}:${tool.app!.seq}`"
        :app="tool.app!"
        :title="formatToolLabel(tool.name)"
        :theme="appTheme"
        :load="loadMcpApp!"
      />

      <GenerativeUIView
        v-for="tool in uiTools"
        :key="`ui:${tool.ui!.itemID}:${tool.ui!.seq}`"
        :ui="tool.ui!"
        :theme="appTheme"
        mode="inline"
        :can-open-in-workbench="canOpenUiInWorkbench"
        @open-in-workbench="emit('open-ui', $event)"
      />

      <AgentPlanReviewCard
        v-if="message.role === 'assistant' && message.planReview"
        class="agents-inline-plan-card"
        :title="message.planReview.title"
        :summary="message.planReview.summary"
        :step-count="message.planReview.steps?.length ?? 0"
        :active="planReviewActive"
        :busy="planReviewBusy"
        :disabled="planReviewDisabled"
        :shortcut-enabled="planReviewShortcutEnabled"
        @proceed="emit('plan-proceed')"
        @exit="emit('plan-exit')"
      />

      <div
        v-if="showTrailingFocus"
        class="agents-trailing-focus"
        data-testid="trailing-turn-focus"
      >
        <span v-if="topProgressOutOfView" class="agents-trailing-focus__timer">{{ trailingTimerLabel }}</span>
        <span v-if="topProgressOutOfView" class="agents-trailing-focus__sep" aria-hidden="true">·</span>
        <span class="agents-trailing-focus__text k-ai-shimmer-text">{{ progressFocus }}</span>
      </div>

      <template v-if="message.approval" #interrupt>
        <AgentQuestionCard
          v-if="message.approval && !questionDocked && pendingIsQuestion(message.approval)"
          :data-chat-interrupt="message.approval.inboxID"
          :question-id="message.approval.inboxID"
          :prompt="message.approval.question"
          :questions="message.approval.questions"
          :busy="approvalBusy === 'answer'"
          :disabled="!!approvalBusy"
          :resolved="message.approval.resolved === 'answer' ? 'answered' : message.approval.resolved ? 'dismissed' : undefined"
          @answer="response => emit('approval', { inboxID: message.approval!.inboxID, decision: 'answer', response })"
        />

        <AgentApprovalCard
          v-else-if="message.approval && !approvalDocked && !message.approval.resolved && !pendingIsQuestion(message.approval)"
          :data-chat-interrupt="message.approval.inboxID"
          :tool="message.approval.tool"
          :args="message.approval.args"
          :options="message.approval.options"
          :busy="approvalBusy"
          :disabled="!!approvalBusy"
          @decide="(decision, optionID) => emit('approval', { inboxID: message.approval!.inboxID, decision, ...(optionID ? { optionID } : {}) })"
        />
      </template>

      <template v-if="message.role === 'user' || (message.runID && showRunLink) || message.usage || citedResources.length || isValidTimestamp(messageCreatedAt)" #after>
        <AIResourceReferences v-if="citedResources.length" :references="citedResources" @navigate="openCitation" />
        <div v-if="message.runID && showRunLink && !(progressVisible && isAITurnProgressActive(progressStatus))" class="k-ai-message-metadata agents-message-footer">
          <button :id="`agents-view-run-${message.id}`" class="k-ai-message-metadata__button k-ai-message-hover-action agents-message-run-link" type="button" @click="emit('view-run', message.runID!)">View run</button>
        </div>
        <span v-if="message.role === 'user'" class="k-ai-message-metadata k-ai-message-author">{{ message.steer ? `${messageAuthor} · sent while working` : messageAuthor }}</span>
        <AITimestamp v-if="isValidTimestamp(messageCreatedAt)" :value="messageCreatedAt" />
        <button
          v-if="message.usage"
          ref="usageBtnRef"
          type="button"
          class="k-ai-message-copy k-ai-message-hover-action agents-turn-usage-btn"
          :class="{ 'is-pinned': usagePopoverOpen }"
          :aria-expanded="usagePopoverOpen ? 'true' : 'false'"
          aria-haspopup="dialog"
          aria-label="Response usage details"
          :title="usagePopoverOpen ? 'Hide response usage' : 'Show response usage'"
          data-testid="message-usage-btn"
          @click.stop="toggleUsagePopover"
        >
          <Info :size="13" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <button
          v-if="message.role === 'user' && userPageContext"
          ref="contextBtnRef"
          type="button"
          class="k-ai-message-copy k-ai-message-hover-action agents-page-context-btn"
          :class="{ 'is-pinned': contextPopoverOpen }"
          :aria-expanded="contextPopoverOpen ? 'true' : 'false'"
          aria-haspopup="dialog"
          aria-label="Message location context"
          :title="contextPopoverOpen ? 'Hide message context' : 'Show message context'"
          data-testid="message-context-btn"
          @click.stop="toggleContextPopover"
        >
          <MapPin :size="13" :stroke-width="1.75" aria-hidden="true" />
        </button>
      </template>
    </AIConversationTurn>

    <Teleport to="body">
      <aside
        v-if="contextPopoverOpen && userPageContext && contextPopoverStyle"
        ref="contextPopoverRef"
        class="agents-page-context-popover"
        :style="contextPopoverStyle"
        role="dialog"
        aria-label="Message context details"
        data-testid="message-context-popover"
      >
        <div class="agents-page-context-popover__head">
          <MapPin :size="12" :stroke-width="1.75" aria-hidden="true" />
          <span>{{ contextHeading }}</span>
        </div>
        <div class="agents-page-context-popover__primary">{{ contextPrimaryLabel }}</div>
        <div class="agents-page-context-popover__path">{{ userPageContext.path }}</div>
      </aside>
      <aside
        v-if="usagePopoverOpen && message.usage && usagePopoverStyle"
        ref="usagePopoverRef"
        class="agents-page-context-popover agents-usage-popover"
        :style="usagePopoverStyle"
        role="dialog"
        aria-label="Response usage details"
        data-testid="message-usage-popover"
      >
        <div class="agents-page-context-popover__head">
          <Info :size="12" :stroke-width="1.75" aria-hidden="true" />
          <span>Response usage</span>
        </div>
        <dl class="agents-usage-popover__list">
          <div class="agents-usage-popover__row">
            <dt>Input</dt>
            <dd>{{ fmtTokens(message.usage.inputTokens) }} tokens</dd>
          </div>
          <div class="agents-usage-popover__row">
            <dt>Output</dt>
            <dd>{{ fmtTokens(message.usage.outputTokens) }} tokens</dd>
          </div>
          <div class="agents-usage-popover__row">
            <dt>Cost</dt>
            <dd>{{ fmtUSD(message.usage.usdMicros) }}</dd>
          </div>
        </dl>
      </aside>
    </Teleport>

    <AIHoverDetailCard
      :open="Boolean(hoveredInlineCard)"
      :anchor-rect="hoveredInlineCard?.rect ?? null"
      :title="hoveredInlineCard?.title ?? ''"
      :subtitle="hoveredInlineCard?.subtitle"
      :description="hoveredInlineCard?.description"
      :tabular="Boolean(hoveredInlineCard?.tabular)"
      :action-label="hoveredInlineCard?.actionLabel"
      test-id="skill-hover-card"
      @mouseenter="inlineHover.cancelClose"
      @mouseleave="inlineHover.scheduleClose"
      @focusin="inlineHover.cancelClose"
      @focusout="inlineHover.scheduleClose"
      @action="triggerOpenSkill"
      @close="inlineHover.close"
    />
    <AIMobileSheet
      :open="Boolean(mobileSkillSheet)"
      :title="mobileSkillSheet ? `@${mobileSkillSheet.title}` : 'Skill'"
      test-id="message-skill-mobile-sheet"
      @close="mobileSkillSheet = null"
    >
      <p class="k-ai-mobile-sheet__desc">{{ mobileSkillSheet?.description }}</p>
      <button
        v-if="canOpenSkill"
        type="button"
        class="k-ai-mobile-sheet__action-row"
        @click="openMobileSkillSheet"
      >
        Open skill
      </button>
    </AIMobileSheet>
    <ModalDialog
      v-if="modalAttachment && loadAttachment"
      :open="Boolean(modalAttachment)"
      size="lg"
      panel-class="agents-attachment-modal"
      :aria-label="attachmentDisplayLabel(modalAttachment)"
      @close="modalAttachment = null"
    >
      <AITextAttachmentReader
        :receipt="modalAttachment"
        :load-attachment="loadAttachment"
        variant="modal"
        @close="modalAttachment = null"
      />
    </ModalDialog>
  </div>
</template>
