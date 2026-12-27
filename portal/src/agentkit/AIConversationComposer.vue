<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { File as FileIcon, FileText, Image, Lightbulb, SearchCheck, Loader2, Paperclip, Plus, RotateCcw, SquareSlash, X } from 'lucide-vue-next'
import AICommandPalette from './AICommandPalette.vue'
import AgentKitAttachmentPreview from './AgentKitAttachmentPreview.vue'
import {
  assistantComposerPlainContent,
  assistantSlashToken,
  agentKitResourceSelectionKey,
  formatAgentKitQuoteLabel,
  isPlanCommandID,
  parseAgentKitActionCommand,
  MAX_AGENTKIT_COMPOSER_PARTS,
  MAX_AGENTKIT_COMPOSER_CHIPS,
  MAX_AGENTKIT_QUOTE_CHARS,
  MAX_AGENTKIT_QUOTE_CHIPS,
  type AgentKitAttachmentReceipt,
  type AgentKitComposerPart,
  type AgentKitComposerState,
  type AgentKitContextResource,
  type AgentKitResourceDiscoveryResult,
  type AgentKitResourceProvider,
  type AgentKitSkill,
  type AgentKitSlashCommand,
} from './composer'
import {
  ASSISTANT_ATTACHMENT_ACCEPT,
  ASSISTANT_LARGE_PASTE_BYTES,
  assistantAttachmentContentTypeKind,
  assistantAttachmentIsImage,
  assistantAttachmentIsText,
  assistantAttachmentKind,
  assistantAttachmentMetaLabel,
  assistantAttachmentValidationError,
  assistantAttachmentPart,
  agentKitAttachmentReceipt,
  readAssistantAttachmentTextPreview,
  type AssistantAttachmentStatus,
  type AssistantAttachmentTextPreview,
} from './composerAttachments'
import { dragCarriesFiles, droppedFiles, fileDragDropEffect, shouldHighlightFileDrop, unavailableAttachmentFeedback } from './attachmentDrag'
import { createSkillIconSVG, resolveSkillVisual } from './skillIcons'
import AIHoverDetailCard from './AIHoverDetailCard.vue'
import AIMobileSheet from './AIMobileSheet.vue'
import { useHoverDetailCard } from './useHoverDetailCard'
import { useDismissibleAddMenu } from './useDismissibleAddMenu'
import { useAnchoredPopover } from '../portalkit/useAnchoredPopover'
import { focusFirstInContainer, restoreFocusTarget, trapTabInContainer } from '../portalkit/focusTrap'
import ImageGalleryViewer from '../portalkit/ImageGalleryViewer.vue'
import type { ImageGalleryItem } from '../portalkit/imageGallery'
import { useAssistantFilePickerFocus } from './useAssistantFilePickerFocus'
import { removeScopedAttachment, shouldCleanupAttachmentOnScopeSwitch } from './attachmentDeletion'
import { ensureAgentUIStyles } from '../agentkit/styles'

ensureAgentUIStyles()

export interface AgentKitAttachmentTransport {
  upload: (file: File, signal: AbortSignal, clientID: string) => Promise<unknown>
  delete: (attachmentID: string) => Promise<void>
  isNotFoundError?: (error: unknown) => boolean
  removeOwnerDraftReceipt?: (scopeKey: string, attachmentID: string) => boolean | Promise<boolean>
}

const MAX_CHIPS = MAX_AGENTKIT_COMPOSER_CHIPS

const props = withDefaults(defineProps<{
  modelValue: string
  responseMode?: string
  contentParts?: AgentKitComposerPart[]
  draftScopeKey?: string
  attachmentOwnerKey?: string
  attachmentTransport?: AgentKitAttachmentTransport | null
  skills: AgentKitSkill[]
  selectedSkills?: AgentKitSkill[]
  selectedResources?: AgentKitContextResource[]
  resourceProviders?: AgentKitResourceProvider[]
  discoverResources?: (provider: AgentKitResourceProvider) => Promise<AgentKitResourceDiscoveryResult>
  commands?: AgentKitSlashCommand[]
  disabled?: boolean
  submitting?: boolean
  activeRun?: boolean
  queueingEnabled?: boolean
  placeholder?: string
  /** False disables file attachments in the composer (the host may supply a reason shown in the Add menu and on drop/paste). */
  attachmentsAvailable?: boolean
  attachmentsUnavailableReason?: string
  attachmentsUnavailableLabel?: string
  manageSkillsLabel?: string
  canOpenSkill?: boolean
}>(), {
  responseMode: 'default',
  contentParts: () => [],
  draftScopeKey: '',
  attachmentOwnerKey: '',
  attachmentTransport: null,
  selectedSkills: () => [],
  selectedResources: () => [],
  resourceProviders: () => [],
  discoverResources: async () => ({ groups: [], warnings: [] }),
  commands: () => [
    { id: 'skill', label: 'Skill', description: 'Attach an enabled skill to this turn' },
    { id: 'resource', label: 'Resource', description: 'Reference a provider resource' },
  ],
  disabled: false,
  submitting: false,
  activeRun: false,
  queueingEnabled: true,
  attachmentsAvailable: true,
  attachmentsUnavailableReason: '',
  attachmentsUnavailableLabel: 'Files',
  canOpenSkill: false,
  placeholder: 'Message',
})

const emit = defineEmits<{
  'update:modelValue': [value: string]
  'update:contentParts': [value: AgentKitComposerPart[]]
  'update:selectedSkills': [value: AgentKitSkill[]]
  'update:selectedResources': [value: AgentKitContextResource[]]
  'update:attachmentsPending': [value: boolean]
  attachmentUnavailable: [reason: string]
  state: [value: AgentKitComposerState]
  submit: [value: AgentKitComposerState, intent: 'queue' | 'steer']
  selectMode: [mode: string]
  invokeCommand: [detail: { id: string; argument: string }]
  manageSkills: []
  openSkill: [skillID: string]
}>()

const attachmentErrorID = crypto.randomUUID()
const rootRef = ref<HTMLDivElement | null>(null)
const addMenuRootRef = ref<HTMLDivElement | null>(null)
const editorRef = ref<HTMLDivElement | null>(null)
const commandPaletteOpen = ref(false)
const commandPaletteFromSlash = ref(false)
const commandPaletteQuery = ref('')
const { open: attachmentMenuOpen, triggerRef: attachmentMenuTriggerRef, panelRef: attachmentMenuRef, panelStyle: attachmentMenuPopoverStyle } = useAnchoredPopover({ width: 156, gap: 6 })
const attachmentMenuStyle = computed(() => (isMobileSheetViewport.value ? {} : attachmentMenuPopoverStyle.value))
const attachmentInputRef = ref<HTMLInputElement | null>(null)
let scopeGeneration = 0
let pickerGeneration: number | null = null
const composing = ref(false)
const suppressNextInput = ref(false)
const lastRenderedSignature = ref('')
const savedSelection = ref<Range | null>(null)
const slashTokenRef = ref<ReturnType<typeof assistantSlashToken>>(null)
const localParts = ref<AgentKitComposerPart[]>([])
const localSkills = ref<AgentKitSkill[]>([])
const localResources = ref<AgentKitContextResource[]>([])
let composerMounted = false

interface AssistantAttachmentChip {
  clientID: string
  file?: File
  receipt?: AgentKitAttachmentReceipt
  /** Provider adapter captured the transport that created the draft. */
  transport?: AgentKitAttachmentTransport | null
  /** Agent/session owner for this candidate; cleanup must survive route changes. */
  ownerKey?: string
  /** Thread/user/project-UID scope that owns this uncommitted receipt. */
  draftScopeKey: string
  /** The accepted turn now owns this receipt; the composer must not delete it. */
  committed?: boolean
  /** An upload was sent and may have created a draft even if its reply was lost. */
  remoteDraft?: boolean
  status: AssistantAttachmentStatus
  error?: string
  retryAction?: 'upload' | 'delete'
  controller?: AbortController
}

const attachmentChips = ref<AssistantAttachmentChip[]>([])
const visibleAttachmentChips = computed(() => attachmentChips.value.filter((chip) => chip.draftScopeKey === props.draftScopeKey))
const visibleAttachmentErrors = computed(() => visibleAttachmentChips.value.filter((chip) => chip.status === 'error' && Boolean(chip.error)))
const composerGalleryOpen = ref(false)
const composerGalleryIndex = ref(0)
const readyComposerGalleryImages = computed<ImageGalleryItem[]>(() =>
  visibleAttachmentChips.value
    .filter((chip): chip is AssistantAttachmentChip & { file: File } =>
      chip.status === 'ready' && chip.file !== undefined && assistantAttachmentIsImage(chip.file),
    )
    .map((chip) => ({
      id: chip.clientID,
      file: chip.file,
      filename: attachmentLabel(chip),
      alt: attachmentLabel(chip),
      meta: assistantAttachmentMetaLabel(
        attachmentLabel(chip),
        chip.receipt?.contentType || chip.file.type,
        chip.receipt?.sizeBytes ?? chip.file.size,
      ),
      downloadFilename: attachmentLabel(chip),
    })),
)
function openComposerGallery(chip: AssistantAttachmentChip): void {
  if (chip.status !== 'ready' || composerGalleryOpen.value) return
  const index = readyComposerGalleryImages.value.findIndex((item) => item.id === chip.clientID)
  if (index < 0) return
  composerGalleryIndex.value = index
  composerGalleryOpen.value = true
}
watch(() => props.draftScopeKey, () => {
  composerGalleryOpen.value = false
})
watch(() => props.submitting, (isSubmitting) => {
  if (isSubmitting) composerGalleryOpen.value = false
})
const attachmentTextPreviews = ref<Record<string, AssistantAttachmentTextPreview | 'loading' | 'failed'>>({})
const attachmentTextPreviewFiles = new Map<string, File>()

const { waitForPicker, restorePickerFocus, cancelPickerFocus } = useAssistantFilePickerFocus(() => {
  const editor = editorRef.value
  if (editor && editor.contentEditable !== 'false') return editor
  return attachmentMenuTriggerRef.value
})

const localAnnotations = computed(() => localParts.value
  .filter((part): part is Extract<AgentKitComposerPart, { type: 'annotation' }> => part.type === 'annotation')
  .map((part) => part.annotation))

const attachmentChipsPending = computed(() => visibleAttachmentChips.value.some((chip) => chip.status !== 'ready'))

function attachmentLabel(chip: AssistantAttachmentChip): string {
  return chip.receipt?.filename || chip.file?.name || 'attachment'
}

/** Non-image, non-text files are "file" attachments: the model sees only their metadata. */
function attachmentKind(chip: Pick<AssistantAttachmentChip, 'file' | 'receipt'>) {
  if (chip.file) return assistantAttachmentKind(chip.file)
  return assistantAttachmentContentTypeKind(chip.receipt?.contentType ?? '', chip.receipt?.sizeBytes)
}

function attachmentCleanupIDs(chip: Pick<AssistantAttachmentChip, 'clientID' | 'receipt'>): string[] {
  return [...new Set([chip.receipt?.id, chip.clientID].filter((id): id is string => Boolean(id?.trim())))]
}

/** Best-effort cleanup for cancelled or ambiguously failed draft uploads. */
async function bestEffortDeleteAttachment(
  chip: Pick<AssistantAttachmentChip, 'clientID' | 'receipt' | 'transport'>,
): Promise<void> {
  if (!chip.transport) return
  for (const attachmentID of attachmentCleanupIDs(chip)) {
    try {
      await chip.transport.delete(attachmentID)
    } catch {
      // A 409 is expected when the receipt was bound by an accepted turn:
      // bound attachment bytes are immutable. A 404 is expected when a draft
      // already expired or was removed. Network failures are also swallowed;
      // lifecycle cleanup must never replace a useful retry with an ambiguous
      // error state.
    }
  }
}

/**
 * Release browser-owned candidates without treating immutable receipts as a
 * lifecycle failure. Each chip retains the adapter that created its receipt.
 */
function cleanupAttachmentChips(chips: readonly AssistantAttachmentChip[]) {
  for (const chip of chips) {
    chip.controller?.abort()
    // App commits receipts at the POST acceptance boundary before clearing its
    // contentParts prop. They are no longer browser-owned, even if the server
    // has not finished binding them when a route/unmount cleanup runs.
    if (chip.committed) continue
    if (chip.status === 'deleting') continue
    if (!chip.receipt && !chip.remoteDraft) continue
    void bestEffortDeleteAttachment(chip)
  }
}

function isAttachmentAbortError(error: unknown): boolean {
  return error instanceof DOMException
    ? error.name === 'AbortError'
    : error instanceof Error && error.name === 'AbortError'
}

function attachmentStatusLabel(chip: Pick<AssistantAttachmentChip, 'status' | 'retryAction'>): string {
  if (chip.status === 'uploading') return 'Uploading…'
  if (chip.status === 'deleting') return 'Removing…'
  if (chip.status === 'error') return chip.retryAction === 'delete' ? 'Removal failed' : chip.retryAction === 'upload' ? 'Upload failed' : 'Cannot attach'
  return ''
}

function attachmentSubtitle(chip: Pick<AssistantAttachmentChip, 'file' | 'receipt' | 'status' | 'retryAction'>): string {
  const status = attachmentStatusLabel(chip)
  if (status) return status
  const label = chip.receipt?.filename || chip.file?.name || 'attachment'
  return assistantAttachmentMetaLabel(label, chip.file?.type || chip.receipt?.contentType, chip.file?.size ?? chip.receipt?.sizeBytes)
}

function attachmentTooltip(chip: AssistantAttachmentChip): string {
  if (chip.error) return chip.error
  const status = attachmentStatusLabel(chip)
  if (status) return `${attachmentLabel(chip)} · ${status}`
  return `${attachmentLabel(chip)} · ${attachmentSubtitle(chip)}`
}

function clearAttachmentTextPreview(clientID: string) {
  attachmentTextPreviewFiles.delete(clientID)
  if (clientID in attachmentTextPreviews.value) {
    const next = { ...attachmentTextPreviews.value }
    delete next[clientID]
    attachmentTextPreviews.value = next
  }
}

async function ensureAttachmentTextPreview(chip: AssistantAttachmentChip) {
  if (!chip.file || !assistantAttachmentIsText(chip.file)) return
  const existingFile = attachmentTextPreviewFiles.get(chip.clientID)
  if (existingFile === chip.file && chip.clientID in attachmentTextPreviews.value) return
  const file = chip.file
  const clientID = chip.clientID
  attachmentTextPreviewFiles.set(clientID, file)
  attachmentTextPreviews.value = { ...attachmentTextPreviews.value, [clientID]: 'loading' }
  try {
    const preview = await readAssistantAttachmentTextPreview(file)
    if (attachmentTextPreviewFiles.get(clientID) !== file) return
    attachmentTextPreviews.value = { ...attachmentTextPreviews.value, [clientID]: preview }
  } catch {
    if (attachmentTextPreviewFiles.get(clientID) !== file) return
    attachmentTextPreviews.value = { ...attachmentTextPreviews.value, [clientID]: 'failed' }
  }
}

useDismissibleAddMenu({
  open: attachmentMenuOpen,
  root: addMenuRootRef,
  panel: attachmentMenuRef,
  trigger: attachmentMenuTriggerRef,
  onClose: closeAttachmentMenu,
})

function emitAttachmentPending() {
  emit('update:attachmentsPending', attachmentChipsPending.value)
}

function reconcileAttachmentChips(parts: readonly AgentKitComposerPart[]) {
  const scopeKey = props.draftScopeKey
  const receipts = parts
    .filter((part): part is Extract<AgentKitComposerPart, { type: 'attachment' }> => part.type === 'attachment')
    .map((part) => part.attachment)
  const receiptIDs = new Set(receipts.map((receipt) => receipt.id))
  // `contentParts` can be cleared before the project watcher runs (for
  // example, when accepted-submit state is reset). A receipt handed to an
  // accepted turn is no longer browser-owned and must not be deleted while the
  // server finishes binding it. Unsubmitted ready drafts still get a
  // best-effort cleanup here before they leave the local chip set.
  for (const chip of attachmentChips.value) {
    if (chip.draftScopeKey === scopeKey && chip.status === 'ready' && !chip.committed && chip.receipt && !receiptIDs.has(chip.receipt.id)) {
      void bestEffortDeleteAttachment(chip)
    }
  }
  const retained = attachmentChips.value.filter((chip) => {
    if (chip.draftScopeKey !== scopeKey) {
      return (chip.status === 'ready' && Boolean(chip.receipt)) || chip.status === 'deleting' || (chip.status === 'error' && chip.retryAction === 'delete')
    }
    return chip.status !== 'ready' || Boolean(chip.receipt && receiptIDs.has(chip.receipt.id))
  })
  const knownIDs = new Set(retained
    .filter((chip) => chip.draftScopeKey === scopeKey)
    .flatMap((chip) => chip.receipt ? [chip.receipt.id] : []))
  for (const receipt of receipts) {
    if (knownIDs.has(receipt.id)) continue
    retained.push({ clientID: `receipt:${receipt.id}`, receipt, ownerKey: props.attachmentOwnerKey, transport: props.attachmentTransport, draftScopeKey: scopeKey, status: 'ready' })
    knownIDs.add(receipt.id)
  }
  const retainedIDs = new Set(retained.map((chip) => chip.clientID))
  for (const cachedID of Array.from(attachmentTextPreviewFiles.keys())) {
    if (!retainedIDs.has(cachedID)) clearAttachmentTextPreview(cachedID)
  }
  for (const cachedID of Object.keys(attachmentTextPreviews.value)) {
    if (!retainedIDs.has(cachedID)) clearAttachmentTextPreview(cachedID)
  }
  attachmentChips.value = retained
  emitAttachmentPending()
}

const selectedSkillIDs = computed(() => localSkills.value.map((skill) => skill.id))
const actionCommands = computed(() => props.commands.filter((command) => command.action === true))
const effectiveCommands = computed(() => (props.activeRun ? actionCommands.value : props.commands))
const singleSkillCommand = computed(() =>
  props.commands.some((command) => command.id === 'skill')
  && props.commands.every((command) => command.id === 'skill' || command.action === true),
)
const hasUnavailableContextNote = computed(() =>
  !props.attachmentsAvailable && Boolean(props.attachmentsUnavailableReason?.trim()),
)
const directFilePickerOnly = computed(() =>
  props.attachmentsAvailable && !props.commands.length && !hasUnavailableContextNote.value,
)
const addMenuTriggerTitle = computed(() => {
  if (!props.attachmentsAvailable) return 'Add context'
  return props.commands.length
    ? (singleSkillCommand.value ? 'Add files or skill' : 'Add files, skill, resource, or command')
    : 'Attach files'
})
const addMenuTriggerLabel = computed(() => {
  if (!props.attachmentsAvailable) return 'Add context'
  return props.commands.length
    ? (singleSkillCommand.value ? 'Add files or skill' : 'Add files or open slash commands')
    : 'Attach files'
})

function partSignature(parts: readonly AgentKitComposerPart[]): string {
  return JSON.stringify(parts)
}

function stateSignature(content: string, parts: readonly AgentKitComposerPart[], skills: readonly AgentKitSkill[], resources: readonly AgentKitContextResource[]): string {
  return JSON.stringify({ content, parts, skills: skills.map((skill) => `${skill.id}:${skill.name}`), resources: resources.map(agentKitResourceSelectionKey) })
}

function chipLabel(part: AgentKitComposerPart): string {
  if (part.type === 'skill') {
    return localSkills.value.find((skill) => skill.id === part.skillID)?.name
      || props.skills.find((skill) => skill.id === part.skillID)?.name
      || part.skillID
  }
  if (part.type === 'command') {
    const label = part.label?.trim()
      || props.commands.find((command) => command.id === part.commandID)?.label?.trim()
      || part.commandID
    return label.startsWith('/') ? label : `/${label}`
  }
  if (part.type === 'resource') return localResources.value[part.resourceIndex]?.resourceRef.name || `resource ${part.resourceIndex + 1}`
  if (part.type === 'quote') return formatAgentKitQuoteLabel(part.text, 72)
  return ''
}

function chipKind(part: AgentKitComposerPart): 'skill' | 'command' | 'resource' | 'quote' {
  if (part.type === 'command') return 'command'
  if (part.type === 'resource') return 'resource'
  if (part.type === 'quote') return 'quote'
  return 'skill'
}

function createCommandIconSVG(commandID: string): SVGSVGElement {
  const svg = document.createElementNS(QUOTE_SVG_NS, 'svg')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('width', '14')
  svg.setAttribute('height', '14')
  svg.setAttribute('fill', 'none')
  svg.setAttribute('stroke', 'currentColor')
  svg.setAttribute('stroke-width', '1.85')
  svg.setAttribute('stroke-linecap', 'round')
  svg.setAttribute('stroke-linejoin', 'round')
  svg.setAttribute('aria-hidden', 'true')
  if (commandID.trim().toLowerCase() === 'plan') {
    const rect = document.createElementNS(QUOTE_SVG_NS, 'rect')
    rect.setAttribute('x', '8')
    rect.setAttribute('y', '2')
    rect.setAttribute('width', '8')
    rect.setAttribute('height', '4')
    rect.setAttribute('rx', '1')
    rect.setAttribute('ry', '1')
    const body = document.createElementNS(QUOTE_SVG_NS, 'path')
    body.setAttribute('d', 'M16 4h2a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2h2')
    const l1 = document.createElementNS(QUOTE_SVG_NS, 'path')
    l1.setAttribute('d', 'M12 11h4M12 16h4M8 11h.01M8 16h.01')
    svg.append(rect, body, l1)
  } else {
    const path = document.createElementNS(QUOTE_SVG_NS, 'path')
    path.setAttribute('d', 'm4 17 6-6-6-6M12 19h8')
    svg.append(path)
  }
  return svg
}

const QUOTE_SVG_NS = 'http://www.w3.org/2000/svg'

function createQuoteIconSVG(): SVGSVGElement {
  const svg = document.createElementNS(QUOTE_SVG_NS, 'svg')
  svg.setAttribute('viewBox', '0 0 16 16')
  svg.setAttribute('width', '12')
  svg.setAttribute('height', '12')
  svg.setAttribute('fill', 'currentColor')
  svg.setAttribute('aria-hidden', 'true')
  const path = document.createElementNS(QUOTE_SVG_NS, 'path')
  path.setAttribute(
    'd',
    'M6.6 3.5C4.5 4.4 3.2 6.2 3.2 8.7c0 2 1.2 3.3 2.8 3.3 1.4 0 2.4-1 2.4-2.3 0-1.3-.9-2.2-2.2-2.2-.3 0-.6.1-.9.2.2-1.3 1-2.4 2.1-3l-.8-1.2zm6.4 0c-2.1.9-3.4 2.7-3.4 5.2 0 2 1.2 3.3 2.8 3.3 1.4 0 2.4-1 2.4-2.3 0-1.3-.9-2.2-2.2-2.2-.3 0-.6.1-.9.2.2-1.3 1-2.4 2.1-3L13 3.5z',
  )
  svg.append(path)
  return svg
}

function normalizedParts(): AgentKitComposerPart[] {
  const incoming = props.contentParts.filter((part) => part && typeof part === 'object')
  if (incoming.length) return incoming.slice(0, MAX_AGENTKIT_COMPOSER_PARTS)
  return props.modelValue ? [{ type: 'text', text: props.modelValue }] : []
}

function createChip(part: Exclude<AgentKitComposerPart, { type: 'text' | 'annotation' | 'attachment' }>): HTMLSpanElement {
  const chip = document.createElement('span')
  chip.dataset.assistantChip = chipKind(part)
  if (part.type === 'skill') chip.dataset.skillID = part.skillID
  if (part.type === 'command') {
    chip.dataset.commandID = part.commandID
    if (part.label) chip.dataset.commandLabel = part.label
  }
  if (part.type === 'resource') chip.dataset.resourceIndex = String(part.resourceIndex)
  if (part.type === 'quote') chip.dataset.quoteText = part.text
  chip.contentEditable = 'false'
  chip.setAttribute('role', 'button')
  chip.setAttribute('tabindex', '0')
  if (part.type === 'skill') {
    chip.setAttribute('aria-label', `Remove skill ${chipLabel(part)}`)
  } else if (part.type === 'command') {
    chip.setAttribute('aria-label', `Remove command ${chipLabel(part)}`)
  } else if (part.type === 'quote') {
    chip.setAttribute('aria-label', `Remove quote: ${formatAgentKitQuoteLabel(part.text, 60)}`)
  } else {
    chip.title = `Remove ${chipKind(part)} ${chipLabel(part)}`
    chip.setAttribute('aria-label', chip.title)
  }
  chip.setAttribute('aria-keyshortcuts', 'Enter Space')
  chip.addEventListener('keydown', handleChipKeydown)
  const icon = document.createElement('span')
  icon.className = 'assistant-composer-chip-icon'
  const label = document.createElement('span')
  label.textContent = chipLabel(part)
  if (part.type === 'skill') {
    const skillMeta = localSkills.value.find((skill) => skill.id === part.skillID)
      ?? props.skills.find((skill) => skill.id === part.skillID)
      ?? { id: part.skillID, name: label.textContent || part.skillID }
    const visual = resolveSkillVisual(skillMeta)
    chip.className = 'assistant-composer-chip assistant-composer-chip--skill'
    if (visual.colorful) icon.classList.add('assistant-composer-chip-icon--colorful')
    icon.append(createSkillIconSVG(visual, 14))
    label.className = 'assistant-composer-chip-label'
  } else if (part.type === 'command') {
    chip.className = 'assistant-composer-chip assistant-composer-chip--command'
    icon.append(createCommandIconSVG(part.commandID))
    label.className = 'assistant-composer-chip-label'
  } else if (part.type === 'quote') {
    chip.className = 'assistant-composer-chip assistant-composer-chip--quote'
    icon.append(createQuoteIconSVG())
    label.className = 'assistant-composer-chip-label'
  } else {
    chip.className = 'assistant-composer-chip k-agentkit-touch-target assistant-composer-chip--resource'
    icon.textContent = '#'
    label.className = 'assistant-composer-chip-label assistant-composer-chip-label--mono'
  }
  chip.append(icon, label)
  if (part.type === 'skill' || part.type === 'command') {
    const removeBtn = document.createElement('button')
    removeBtn.type = 'button'
    removeBtn.tabIndex = -1
    removeBtn.className = 'assistant-composer-chip__remove'
    removeBtn.dataset.assistantChipRemove = 'true'
    removeBtn.setAttribute('aria-label', part.type === 'command' ? `Remove command ${chipLabel(part)}` : `Remove skill ${chipLabel(part)}`)
    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
    svg.setAttribute('viewBox', '0 0 12 12')
    svg.setAttribute('width', '12')
    svg.setAttribute('height', '12')
    svg.setAttribute('fill', 'none')
    svg.setAttribute('stroke', 'currentColor')
    svg.setAttribute('stroke-width', '1.75')
    svg.setAttribute('stroke-linecap', 'round')
    svg.setAttribute('aria-hidden', 'true')
    const p = document.createElementNS('http://www.w3.org/2000/svg', 'path')
    p.setAttribute('d', 'M3 3l6 6M9 3l-6 6')
    svg.append(p)
    removeBtn.append(svg)
    chip.append(removeBtn)
  }
  return chip
}

function handleChipKeydown(event: KeyboardEvent): void {
  if (!['Enter', ' ', 'Spacebar'].includes(event.key)) return
  event.preventDefault()
  event.stopPropagation()
  const chip = event.currentTarget
  if (chip instanceof HTMLElement) removeChip(chip, true)
}

function renderParts(
  parts: readonly AgentKitComposerPart[],
  content = props.modelValue,
  skills: readonly AgentKitSkill[] = localSkills.value,
  resources: readonly AgentKitContextResource[] = localResources.value,
) {
  skillHover.close()
  const editor = editorRef.value
  if (!editor) return
  // Replacing children detaches every old Range. Do not let a later focus
  // restore a selection that points into the discarded DOM tree.
  savedSelection.value = null
  editor.replaceChildren()
  for (const part of parts) {
    if (part.type === 'text') editor.append(document.createTextNode(part.text))
    // Attachment receipts render in the adjacent receipt row; only editable
    // skill/resource parts become contenteditable chips. The old equivalent
    // was: if (part.type !== 'annotation') editor.append(createChip(part))
    else if (part.type !== 'annotation') {
      if (part.type !== 'attachment') editor.append(createChip(part))
    }
  }
  if (!editor.childNodes.length) editor.append(document.createTextNode(''))
  lastRenderedSignature.value = stateSignature(content, parts, skills, resources)
}

interface Segment {
  node: Node
  start: number
  end: number
  kind: 'text' | 'chip' | 'break'
}

function segmentText(node: Node): string {
  if (node.nodeType === Node.TEXT_NODE) return node.textContent || ''
  if (node instanceof HTMLElement && node.dataset.assistantChip) return node.textContent || ''
  if (node.nodeName === 'BR') return '\n'
  return node.textContent || ''
}

function collectSegments(): Segment[] {
  const root = editorRef.value
  if (!root) return []
  const segments: Segment[] = []
  let offset = 0
  const visit = (node: Node) => {
    if (node.nodeType === Node.TEXT_NODE) {
      const text = node.textContent || ''
      if (text) segments.push({ node, start: offset, end: offset + text.length, kind: 'text' })
      offset += text.length
      return
    }
    if (node instanceof HTMLElement && node.dataset.assistantChip) {
      const text = segmentText(node)
      segments.push({ node, start: offset, end: offset + text.length, kind: 'chip' })
      offset += text.length
      return
    }
    if (node.nodeName === 'BR') {
      segments.push({ node, start: offset, end: offset + 1, kind: 'break' })
      offset += 1
      return
    }
    for (const child of Array.from(node.childNodes)) visit(child)
  }
  for (const child of Array.from(root.childNodes)) visit(child)
  return segments
}

/** Text used for caret offsets. Chips contribute their rendered label here so
 * a DOM offset remains stable while the model-visible content omits chips. */
function visibleTextFromDOM(): string {
  return collectSegments().map((segment) => segmentText(segment.node)).join('')
}

function partsFromDOM(): AgentKitComposerPart[] {
  const parts: AgentKitComposerPart[] = []
  const append = (part: AgentKitComposerPart) => {
    const previous = parts[parts.length - 1]
    if (part.type === 'text' && previous?.type === 'text') previous.text += part.text
    else if (parts.length < MAX_AGENTKIT_COMPOSER_PARTS && (part.type !== 'text' || part.text)) parts.push(part)
  }
  for (const segment of collectSegments()) {
    if (segment.kind === 'text') append({ type: 'text', text: segmentText(segment.node) })
    else if (segment.kind === 'break') append({ type: 'text', text: '\n' })
    else if (segment.node instanceof HTMLElement) {
      const kind = segment.node.dataset.assistantChip
      if (kind === 'skill' && segment.node.dataset.skillID) append({ type: 'skill', skillID: segment.node.dataset.skillID })
      if (kind === 'command' && segment.node.dataset.commandID) {
        const label = segment.node.dataset.commandLabel
        append({ type: 'command', commandID: segment.node.dataset.commandID, ...(label ? { label } : {}) })
      }
      if (kind === 'resource' && segment.node.dataset.resourceIndex) {
        const resourceIndex = Number(segment.node.dataset.resourceIndex)
        if (Number.isSafeInteger(resourceIndex) && resourceIndex >= 0) append({ type: 'resource', resourceIndex })
      }
      if (kind === 'quote' && segment.node.dataset.quoteText) {
        append({ type: 'quote', text: segment.node.dataset.quoteText })
      }
    }
  }
  // Preview annotations and uploaded receipts are attachments, not editable
  // prose. Keep them out of the contenteditable DOM so caret movement and
  // chip deletion remain predictable, then append stable descriptors to the
  // submitted turn.
  for (const part of localParts.value) {
    if (part.type === 'annotation') append(part)
    else if (part.type === 'attachment') append(part)
  }
  return parts
}

function removeAllAnnotations() {
  if (!localAnnotations.value.length) return
  localParts.value = localParts.value.filter((part) => part.type !== 'annotation')
  emitState()
  focusEditor(false)
}

function emitState(): AgentKitComposerState {
  let parts = partsFromDOM()
  const usedSkillIDs = new Set(parts.filter((part): part is Extract<AgentKitComposerPart, { type: 'skill' }> => part.type === 'skill').map((part) => part.skillID))
  localSkills.value = localSkills.value.filter((skill) => usedSkillIDs.has(skill.id))
  const usedResourceIndices = [...new Set(parts.filter((part): part is Extract<AgentKitComposerPart, { type: 'resource' }> => part.type === 'resource').map((part) => part.resourceIndex))].sort((left, right) => left - right)
  const resourceIndexMap = new Map<number, number>()
  const retainedResources: AgentKitContextResource[] = []
  usedResourceIndices.forEach((index) => {
    const resource = localResources.value[index]
    if (!resource) return
    resourceIndexMap.set(index, retainedResources.length)
    retainedResources.push(resource)
  })
  localResources.value = retainedResources
  parts = parts.flatMap((part): AgentKitComposerPart[] => {
    if (part.type !== 'resource') return [part]
    const nextIndex = resourceIndexMap.get(part.resourceIndex)
    return nextIndex === undefined ? [] : [{ type: 'resource', resourceIndex: nextIndex }]
  })
  if (resourceIndexMap.size) {
    for (const chip of Array.from(editorRef.value?.querySelectorAll<HTMLElement>('[data-assistant-chip="resource"]') || [])) {
      const current = Number(chip.dataset.resourceIndex)
      const next = resourceIndexMap.get(current)
      if (next === undefined) chip.remove()
      else chip.dataset.resourceIndex = String(next)
    }
  }
  const content = assistantComposerPlainContent(parts as AgentKitComposerPart[])
  localParts.value = parts
  // Input events mutate the contenteditable DOM before this callback runs.
  // Mark that DOM as rendered before notifying the parent: Vue queues the
  // resulting prop watcher, and a stale signature there would rebuild the
  // editor (detaching the native selection and making typing reverse).
  lastRenderedSignature.value = stateSignature(content, parts, localSkills.value, localResources.value)
  emit('update:modelValue', content)
  emit('update:contentParts', parts)
  emit('update:selectedSkills', [...localSkills.value])
  emit('update:selectedResources', [...localResources.value])
  const state: AgentKitComposerState = {
    content,
    contentParts: parts as AgentKitComposerPart[],
    skills: [...localSkills.value],
    contextResources: [...localResources.value],
    attachmentsPending: attachmentChipsPending.value,
  }
  emit('state', state)
  return state
}

function nodeOffset(node: Node, offset: number): number {
  const segments = collectSegments()
  const segment = segments.find((candidate) => candidate.node === node)
  if (segment) return segment.start + Math.max(0, Math.min(offset, segment.end - segment.start))
  if (node === editorRef.value) {
    const children = Array.from(node.childNodes)
    let total = 0
    for (let index = 0; index < offset; index++) total += segmentText(children[index] || document.createTextNode('')).length
    return total
  }
  return 0
}

function caretOffset(): number | null {
  const editor = editorRef.value
  const selection = window.getSelection()
  if (!editor || !selection || !selection.rangeCount || !selection.isCollapsed) return null
  const range = selection.getRangeAt(0)
  if (!editor.contains(range.startContainer)) return null
  return nodeOffset(range.startContainer, range.startOffset)
}

function selectionOffsets(): [number, number] | null {
  const editor = editorRef.value
  const selection = window.getSelection()
  if (!editor || !selection || !selection.rangeCount) return null
  const range = selection.getRangeAt(0)
  if (!editor.contains(range.startContainer) || !editor.contains(range.endContainer)) return null
  return [
    nodeOffset(range.startContainer, range.startOffset),
    nodeOffset(range.endContainer, range.endOffset),
  ]
}

function boundaryAt(offset: number, preferAfter = false): { node: Node; offset: number } | null {
  const editor = editorRef.value
  if (!editor) return null
  const segments = collectSegments()
  const bounded = Math.max(0, Math.min(offset, segments.length ? segments[segments.length - 1].end : 0))
  for (const segment of segments) {
    const parent = segment.node.parentNode || editor
    const siblings = Array.from(parent.childNodes) as Node[]
    const index = siblings.indexOf(segment.node)
    if (segment.kind === 'chip') {
      if (bounded === segment.start && !preferAfter) return { node: parent, offset: index }
      if (bounded === segment.end || (bounded === segment.start && preferAfter)) return { node: parent, offset: index + 1 }
      if (bounded > segment.start && bounded < segment.end) return preferAfter
        ? { node: parent, offset: index + 1 }
        : { node: parent, offset: index }
    }
    if (segment.kind === 'text') {
      if (bounded >= segment.start && bounded <= segment.end) return { node: segment.node, offset: bounded - segment.start }
    }
    if (segment.kind === 'break' && bounded === segment.start) return { node: parent, offset: index }
  }
  const last = editor.lastChild
  if (last?.nodeType === Node.TEXT_NODE) return { node: last, offset: last.textContent?.length || 0 }
  return { node: editor, offset: editor.childNodes.length }
}

function setCaretOffset(offset: number, preferAfter = false) {
  const target = boundaryAt(offset, preferAfter)
  const editor = editorRef.value
  if (!target || !editor) return
  const selection = window.getSelection()
  if (!selection) return
  const range = document.createRange()
  range.setStart(target.node, Math.max(0, target.offset))
  range.collapse(true)
  selection.removeAllRanges()
  selection.addRange(range)
}

function saveSelection() {
  const editor = editorRef.value
  const selection = window.getSelection()
  if (!editor || !selection || !selection.rangeCount) return
  const range = selection.getRangeAt(0)
  if (editor.contains(range.startContainer)) savedSelection.value = range.cloneRange()
}

function restoreSelection() {
  const editor = editorRef.value
  const selection = window.getSelection()
  const range = savedSelection.value
  if (!editor || !selection || !range || !editor.contains(range.startContainer) || !editor.contains(range.endContainer)) {
    setCaretOffset(visibleTextFromDOM().length, true)
    return
  }
  selection.removeAllRanges()
  selection.addRange(range)
}

function focusEditor(restore = true) {
  nextTick(() => {
    editorRef.value?.focus()
    if (restore) restoreSelection()
  })
}

function rangeForOffsets(start: number, end: number): Range | null {
  const from = boundaryAt(start)
  const to = boundaryAt(end, true)
  if (!from || !to) return null
  const range = document.createRange()
  try {
    range.setStart(from.node, from.offset)
    range.setEnd(to.node, to.offset)
  } catch {
    return null
  }
  return range
}

function replaceOffsets(start: number, end: number, node?: Node): boolean {
  const range = rangeForOffsets(start, end)
  if (!range) return false
  range.deleteContents()
  if (node) range.insertNode(node)
  const offset = node ? start + segmentText(node).length : start
  setCaretOffset(offset, true)
  saveSelection()
  return true
}

function closePalette(restoreFocus = true) {
  commandPaletteOpen.value = false
  commandPaletteFromSlash.value = false
  commandPaletteQuery.value = ''
  slashTokenRef.value = null
  if (restoreFocus) focusEditor()
}

function closeAttachmentMenu(restoreFocus = false) {
  attachmentMenuOpen.value = false
  if (restoreFocus) restoreFocusTarget(attachmentMenuTriggerRef.value)
}

function onAddMenuKeydown(event: KeyboardEvent) {
  if (!attachmentMenuOpen.value || !isMobileSheetViewport.value) return
  if (event.key === 'Tab') {
    trapTabInContainer(event, attachmentMenuRef.value)
  }
}

watch(attachmentMenuOpen, async (open) => {
  if (typeof window === 'undefined') return
  if (open && isMobileSheetViewport.value) {
    window.addEventListener('keydown', onAddMenuKeydown, true)
    await nextTick()
    if (attachmentMenuOpen.value && isMobileSheetViewport.value) {
      focusFirstInContainer(attachmentMenuRef.value)
    }
  } else {
    window.removeEventListener('keydown', onAddMenuKeydown, true)
  }
})

function openPalette() {
  if (attachmentsBlocked()) return
  closeAttachmentMenu()
  saveSelection()
  slashTokenRef.value = null
  commandPaletteFromSlash.value = false
  commandPaletteQuery.value = ''
  commandPaletteOpen.value = true
}

function toggleAttachmentMenu() {
  if (attachmentsBlocked()) return
  closePalette(false)
  if (directFilePickerOnly.value) {
    openAttachmentPicker()
    return
  }
  attachmentMenuOpen.value = !attachmentMenuOpen.value
}

function openAttachmentPicker() {
  if (attachmentsBlocked()) return
  closeAttachmentMenu()
  const input = attachmentInputRef.value
  if (!input) return
  input.value = ''
  pickerGeneration = scopeGeneration
  waitForPicker()
  input.click()
}

function attachmentError(file: File, message: string): AssistantAttachmentChip {
  return {
    clientID: `attachment:${Date.now()}:${Math.random().toString(36).slice(2)}`,
    file,
    ownerKey: props.attachmentOwnerKey,
    transport: props.attachmentTransport,
    draftScopeKey: props.draftScopeKey,
    status: 'error',
    error: message,
  }
}

function appendAttachmentError(file: File, message: string) {
  if (visibleAttachmentChips.value.length >= MAX_AGENTKIT_COMPOSER_PARTS) return
  attachmentChips.value = [...attachmentChips.value, attachmentError(file, message)]
  emitAttachmentPending()
}

function reportAttachmentPreflightError(file: File, chip: AssistantAttachmentChip | undefined, message: string) {
  if (!chip) {
    appendAttachmentError(file, message)
    return
  }
  chip.status = 'error'
  chip.error = message
  chip.retryAction = 'upload'
  emitAttachmentPending()
}

async function uploadAttachment(file: File, existingClientID?: string, allowWhileInactive = false) {
  // Capture the adapter before any await. A route switch may change the active
  // provider/agent while this upload is in flight.
  const ownerKey = props.attachmentOwnerKey
  const draftScopeKey = props.draftScopeKey
  const transport = props.attachmentTransport
  const existingChip = existingClientID
    ? visibleAttachmentChips.value.find((candidate) => candidate.clientID === existingClientID)
    : undefined
  if (attachmentsBlocked() && !allowWhileInactive) return
  if (!ownerKey.trim() || !transport) {
    reportAttachmentPreflightError(file, existingChip, 'Attachments are unavailable for this conversation.')
    return
  }
  const clientID = existingClientID || `attachment:${Date.now()}:${Math.random().toString(36).slice(2)}`
  const validationCandidates = existingChip
    ? visibleAttachmentChips.value.filter((candidate) => candidate.clientID !== existingClientID)
    : visibleAttachmentChips.value
  const sharedValidationError = assistantAttachmentValidationError(file, validationCandidates)
  if (sharedValidationError) {
    reportAttachmentPreflightError(file, existingChip, sharedValidationError)
    return
  }
  const unresolvedCount = visibleAttachmentChips.value.filter((candidate) => candidate.clientID !== clientID && candidate.status !== 'ready').length
  if (localParts.value.length + unresolvedCount >= MAX_AGENTKIT_COMPOSER_PARTS) {
    reportAttachmentPreflightError(file, existingChip, `A turn can contain at most ${MAX_AGENTKIT_COMPOSER_PARTS} content parts.`)
    return
  }
  const controller = new AbortController()
  const chip: AssistantAttachmentChip = existingChip || { clientID, file, ownerKey, transport, draftScopeKey, status: 'uploading', retryAction: 'upload', controller }
  chip.file = file
  chip.ownerKey = ownerKey
  chip.transport = transport
  chip.draftScopeKey = draftScopeKey
  chip.committed = false
  chip.remoteDraft = true
  chip.status = 'uploading'
  chip.error = undefined
  chip.retryAction = 'upload'
  chip.controller = controller
  if (!existingChip) attachmentChips.value = [...attachmentChips.value, chip]
  emitAttachmentPending()
  try {
    const receipt = agentKitAttachmentReceipt(await transport.upload(file, controller.signal, clientID))
    if (!receipt) throw new Error('The attachment upload returned an invalid receipt.')
    if (!composerMounted || props.attachmentOwnerKey !== ownerKey || props.draftScopeKey !== draftScopeKey) {
      void bestEffortDeleteAttachment({ ...chip, receipt, transport })
      return
    }
    const current = visibleAttachmentChips.value.find((candidate) => candidate.clientID === clientID)
    if (!current) {
      void bestEffortDeleteAttachment({ ...chip, receipt, transport })
      return
    }
    current.receipt = receipt
    current.status = 'ready'
    current.controller = undefined
    current.error = undefined
    current.retryAction = undefined
    localParts.value = [...localParts.value, assistantAttachmentPart(receipt)]
    emitState()
  } catch (error) {
    const current = visibleAttachmentChips.value.find((candidate) => candidate.clientID === clientID)
    if (isAttachmentAbortError(error)) {
      void bestEffortDeleteAttachment(chip)
      if (!composerMounted) return
      if (current && props.attachmentOwnerKey === ownerKey && props.draftScopeKey === draftScopeKey) {
        current.status = 'staged'
        current.controller = undefined
        current.error = undefined
        current.retryAction = undefined
        emitAttachmentPending()
      }
      return
    }
    // Preserve the File candidate after an ambiguous response. The server may
    // have created a draft even when the browser received an error. Leave that
    // draft in place so a retry with the same clientID can recover it; a
    // best-effort DELETE here could race the idempotent retry and delete the
    // receipt after the UI has marked it ready. Explicit removal and scope
    // cleanup still release unresolved drafts.
    if (!composerMounted || !current || props.attachmentOwnerKey !== ownerKey || props.draftScopeKey !== draftScopeKey) {
      // Scope/unmount cleanup may have run before an abort-ignoring transport
      // finished persisting its draft. Retry cleanup once the late failure
      // confirms the upload has settled.
      void bestEffortDeleteAttachment(chip)
      return
    }
    current.status = 'error'
    current.controller = undefined
    current.error = error instanceof Error ? error.message : 'Attachment upload failed.'
    current.retryAction = 'upload'
    emitAttachmentPending()
  }
}

interface UnavailableAttachmentRecovery {
  recovered: number
  removed: number
  unresolved: number
}

/**
 * Replace precise server-rejected receipts with fresh uploads from the
 * browser-owned File candidates. Receipt-only chips cannot be reconstructed,
 * so they are removed and the parent leaves the authored prompt ready for an
 * explicit reattach. This method intentionally does not submit a turn.
 */
async function recoverUnavailableAttachments(receiptIDs: readonly string[]): Promise<UnavailableAttachmentRecovery> {
  const requestedIDs = new Set(receiptIDs.map((id) => id.trim()).filter(Boolean))
  if (!requestedIDs.size) return { recovered: 0, removed: 0, unresolved: 0 }
  const ownerKey = props.attachmentOwnerKey
  let recovered = 0
  let removed = 0
  let unresolved = 0

  for (const chip of [...visibleAttachmentChips.value]) {
    const receiptID = chip.receipt?.id.trim() || ''
    if (!receiptID || !requestedIDs.has(receiptID)) continue
    const previousReceiptID = receiptID
    const replacementFile = chip.file
    localParts.value = localParts.value.filter((part) => part.type !== 'attachment' || part.attachment.id !== previousReceiptID)
    if (!replacementFile) {
      attachmentChips.value = attachmentChips.value.filter((candidate) => candidate.clientID !== chip.clientID)
      removed += 1
      emitState()
      continue
    }

    chip.receipt = undefined
    chip.controller = undefined
    const upload = uploadAttachment(replacementFile, chip.clientID, true)
    emitState()
    await upload
    if (props.attachmentOwnerKey !== ownerKey || props.draftScopeKey !== chip.draftScopeKey) return { recovered, removed, unresolved: unresolved + 1 }
    const replacement = visibleAttachmentChips.value.find((candidate) => candidate.clientID === chip.clientID)
    if (replacement?.status === 'ready' && replacement.receipt) recovered += 1
    else unresolved += 1
  }
  return { recovered, removed, unresolved }
}

/**
 * Transfer selected receipts to the accepted turn before the host clears its
 * contentParts prop. This is intentionally an exposed imperative seam: the
 * host's POST acceptance continuation is the only layer that knows when a
 * submission crossed the durable boundary.
 */
function commitAttachments(receiptIDs: readonly string[], ownerScopeKey: string, ownerKey: string) {
  const committedIDs = new Set(receiptIDs.map((id) => id.trim()).filter(Boolean))
  attachmentChips.value = attachmentChips.value.map((chip) =>
    chip.draftScopeKey === ownerScopeKey && chip.ownerKey === ownerKey && chip.status === 'ready' && chip.receipt && committedIDs.has(chip.receipt.id)
      ? { ...chip, committed: true }
      : chip,
  )
}

function adoptAttachmentDraftScope(
  previousScopeKey: string,
  nextScopeKey: string,
  ownerKey: string,
  receiptIDs: readonly string[],
) {
  const selectedIDs = new Set(receiptIDs.map((id) => id.trim()).filter(Boolean))
  attachmentChips.value = attachmentChips.value.map((chip) =>
    chip.draftScopeKey === previousScopeKey && chip.ownerKey === ownerKey && chip.status === 'ready' && !chip.committed && chip.receipt && selectedIDs.has(chip.receipt.id)
      ? { ...chip, draftScopeKey: nextScopeKey }
      : chip,
  )
}

async function uploadAttachments(files: readonly File[]) {
  const generation = scopeGeneration
  for (const file of files) {
    if (!composerMounted || generation !== scopeGeneration) break
    await uploadAttachment(file)
  }
}

function handleAttachmentInput(event: Event) {
  const input = event.target instanceof HTMLInputElement ? event.target : null
  const files = (pickerGeneration === null || pickerGeneration === scopeGeneration) && input?.files ? Array.from(input.files) : []
  pickerGeneration = null
  void uploadAttachments(files)
  if (input) input.value = ''
  restorePickerFocus()
}

// Drag-and-drop is a pointer shortcut for the Files picker; the keyboard path
// stays the Add menu. dragDepth absorbs enter/leave pairs from child nodes.
const dropActive = ref(false)
let dragDepth = 0

function attachmentsBlocked(): boolean {
  return props.disabled || props.activeRun
}

function attachmentDropPolicy() {
  return {
    blocked: attachmentsBlocked(),
    attachmentsAvailable: props.attachmentsAvailable,
    unavailableReason: props.attachmentsUnavailableReason,
  }
}

function handleDragEnter(event: DragEvent) {
  if (!dragCarriesFiles(event)) return
  event.preventDefault()
  dragDepth += 1
  dropActive.value = shouldHighlightFileDrop(attachmentDropPolicy())
}

function handleDragOver(event: DragEvent) {
  if (!dragCarriesFiles(event)) return
  // Always claim the drop so the browser never navigates to the file.
  event.preventDefault()
  if (event.dataTransfer) event.dataTransfer.dropEffect = fileDragDropEffect(attachmentDropPolicy())
}

function handleDragLeave(event: DragEvent) {
  if (!dragCarriesFiles(event)) return
  dragDepth = Math.max(0, dragDepth - 1)
  if (dragDepth === 0) dropActive.value = false
}

function handleDrop(event: DragEvent) {
  if (!dragCarriesFiles(event)) return
  event.preventDefault()
  dragDepth = 0
  dropActive.value = false
  const policy = attachmentDropPolicy()
  if (policy.blocked) return
  if (!policy.attachmentsAvailable) {
    const feedback = unavailableAttachmentFeedback(policy)
    if (feedback) emit('attachmentUnavailable', feedback)
    return
  }
  const { files } = droppedFiles(event.dataTransfer)
  if (!files.length) return
  closePalette(false)
  closeAttachmentMenu()
  void uploadAttachments(files)
}

// Capture the action's focus owner before its button is removed. Check scope
// and focus in the same callback that restores it, without another queued tick.
function attachmentFocusRecovery(chip: AssistantAttachmentChip): () => void {
  const ownerKey = chip.ownerKey
  const draftScopeKey = chip.draftScopeKey
  const focused = document.activeElement instanceof HTMLElement ? document.activeElement : null
  const ownedFocus = focused && rootRef.value?.contains(focused) &&
    focused.closest('[data-agentkit-attachment]')?.getAttribute('data-agentkit-attachment') === chip.clientID
  return () => {
    if (!ownedFocus) return
    void nextTick(() => {
      if (composerMounted && props.draftScopeKey === draftScopeKey && props.attachmentOwnerKey === ownerKey &&
        (document.activeElement === document.body || document.activeElement === focused)) editorRef.value?.focus({ preventScroll: true })
    })
  }
}

function retryAttachment(chip: AssistantAttachmentChip) {
  skillHover.close()
  if (chip.status === 'uploading' || chip.status === 'deleting') return
  if (!chip.retryAction) return
  if (chip.retryAction === 'delete') {
    void removeAttachment(chip)
    return
  }
  if (!chip.file) return
  const restoreFocus = attachmentFocusRecovery(chip)
  // Keep the stable client identity across retries so a lost upload response
  // cannot turn one browser candidate into multiple server drafts. Upload
  // preflight owns the transition to uploading; a blocked or invalid retry
  // leaves this chip available for correction or removal.
  void uploadAttachment(chip.file, chip.clientID)
  restoreFocus()
}

async function removeAttachment(chip: AssistantAttachmentChip) {
  skillHover.close()
  clearAttachmentTextPreview(chip.clientID)
  const draftScopeKey = chip.draftScopeKey
  const restoreFocus = attachmentFocusRecovery(chip)
  if (chip.status === 'uploading') {
    chip.controller?.abort()
    void bestEffortDeleteAttachment(chip)
    attachmentChips.value = attachmentChips.value.filter((candidate) => candidate.clientID !== chip.clientID)
    emitAttachmentPending()
    restoreFocus()
    return
  }
  if (chip.status === 'deleting') return
  if (chip.receipt) {
    const receiptID = chip.receipt.id
    const transport = chip.transport
    chip.status = 'deleting'
    chip.error = undefined
    chip.retryAction = undefined
    emitAttachmentPending()
    restoreFocus()
    await removeScopedAttachment({
      deleteAttachment: async () => {
        if (!transport) throw new Error('Attachment removal is unavailable for this conversation.')
        await transport.delete(receiptID)
      },
      isNotFoundError: (error) => transport?.isNotFoundError?.(error) ?? false,
      isOwnerScopeCurrent: () => composerMounted && props.attachmentOwnerKey === chip.ownerKey && props.draftScopeKey === draftScopeKey,
      shouldUpdateComposer: () => composerMounted,
      removeCurrentReceipt: () => {
        localParts.value = localParts.value.filter((part) => part.type !== 'attachment' || part.attachment.id !== receiptID)
      },
      removeOwnerDraftReceipt: () => draftScopeKey
        ? transport?.removeOwnerDraftReceipt?.(draftScopeKey, receiptID) ?? true
        : true,
      onFailure: (error) => {
        chip.status = 'error'
        chip.error = error instanceof Error ? error.message : 'Attachment removal failed.'
        chip.retryAction = 'delete'
        emitAttachmentPending()
      },
      onSuccess: (ownerScopeIsCurrent) => {
        attachmentChips.value = attachmentChips.value.filter((candidate) => candidate.clientID !== chip.clientID)
        if (ownerScopeIsCurrent) emitState()
        else emitAttachmentPending()
      },
    })
    return
  }
  // A rejected client-side candidate never reached the server. Only an
  // upload whose outcome may be ambiguous needs a best-effort delete by its
  // client ID.
  if (chip.remoteDraft) {
    void bestEffortDeleteAttachment(chip)
  }
  attachmentChips.value = attachmentChips.value.filter((candidate) => candidate.clientID !== chip.clientID)
  emitState()
  restoreFocus()
}

function detectSlash() {
  // A host that offers no commands has no palette for "/" to open.
  if (!effectiveCommands.value.length) return
  if (props.disabled || composing.value) {
    if (commandPaletteOpen.value) closePalette(false)
    return
  }
  const caret = caretOffset()
  if (caret === null) return
  const token = assistantSlashToken(visibleTextFromDOM(), caret)
  if (!token) {
    if (commandPaletteFromSlash.value) closePalette(false)
    return
  }
  slashTokenRef.value = token
  commandPaletteFromSlash.value = true
  commandPaletteQuery.value = token.query
  commandPaletteOpen.value = true
  saveSelection()
}

function replaceSlashWithPart(part: Exclude<AgentKitComposerPart, { type: 'text' | 'annotation' | 'attachment' }>) {
  const token = slashTokenRef.value
  let start = token?.start
  let end = token?.end
  if (!token) {
    restoreSelection()
    const selection = selectionOffsets()
    if (selection) {
      start = selection[0]
      end = selection[1]
    } else {
      const len = visibleTextFromDOM().length
      start = len
      end = len
    }
  }
  const chip = createChip(part)
  if (start === undefined || end === undefined || !replaceOffsets(start, end, chip)) return
  if (part.type === 'skill' || part.type === 'command') {
    const afterOffset = start + segmentText(chip).length
    const nextChar = visibleTextFromDOM().slice(afterOffset, afterOffset + 1)
    if (!nextChar || !/\s/.test(nextChar)) {
      chip.after(document.createTextNode(' '))
      setCaretOffset(afterOffset + 1, true)
      saveSelection()
    }
  }
  emitState()
  closePalette()
}

function leadingHarnessInsertOffset(): number {
  const segments = collectSegments()
  const first = segments[0]
  if (
    first?.kind === 'chip'
    && first.node instanceof HTMLElement
    && first.node.dataset.assistantChip === 'command'
    && isPlanCommandID(first.node.dataset.commandID || '')
  ) {
    const second = segments[1]
    if (second?.kind === 'text') {
      const ws = /^[ \t]+/.exec(segmentText(second.node))
      if (ws) return first.end + ws[0].length
    }
    return first.end
  }
  return 0
}

function insertLeadingHarnessCommandChip(command: AgentKitSlashCommand) {
  const editor = editorRef.value
  if (!editor) return
  const token = slashTokenRef.value
  const hadToken = Boolean(token)
  let removedTokenStart: number | null = null
  if (token) {
    removedTokenStart = token.start
    replaceOffsets(token.start, token.end)
  }

  const existingCommandChips = Array.from(editor.querySelectorAll<HTMLElement>('[data-assistant-chip="command"]'))
    .filter((chip) => !isPlanCommandID(chip.dataset.commandID || ''))
  const existing = existingCommandChips[0]

  if (existing) {
    const existingID = (existing.dataset.commandID || '').trim().toLowerCase()
    for (let i = 1; i < existingCommandChips.length; i++) existingCommandChips[i].remove()
    if (existingID === command.id.trim().toLowerCase()) {
      emitState()
      closePalette()
      return
    }
    const existingSegment = collectSegments().find((candidate) => candidate.node === existing)
    const oldLen = existingSegment ? existingSegment.end - existingSegment.start : segmentText(existing).length
    const oldStart = existingSegment?.start ?? 0
    const prevCaret = removedTokenStart ?? caretOffset()
    const replacement = createChip({ type: 'command', commandID: command.id, label: command.label })
    const newLen = segmentText(replacement).length
    existing.replaceWith(replacement)
    let addedSpace = 0
    const afterOffset = oldStart + newLen
    const nextChar = visibleTextFromDOM().slice(afterOffset, afterOffset + 1)
    if (!nextChar || !/\s/.test(nextChar)) {
      replacement.after(document.createTextNode(' '))
      addedSpace = 1
    }
    const nextCaret = prevCaret !== null && prevCaret >= oldStart + oldLen
      ? prevCaret + (newLen - oldLen) + addedSpace
      : afterOffset + (addedSpace || (nextChar && /\s/.test(nextChar) ? 1 : 0))
    setCaretOffset(nextCaret, true)
    saveSelection()
    emitState()
    closePalette()
    return
  }

  const insertAt = leadingHarnessInsertOffset()
  const visibleBeforeInsert = visibleTextFromDOM()
  if (hadToken && removedTokenStart !== null) {
    const between = visibleBeforeInsert.slice(insertAt, removedTokenStart)
    if (!between.trim() && (insertAt === 0 || /\s$/.test(visibleBeforeInsert.slice(0, insertAt)))) {
      const chip = createChip({ type: 'command', commandID: command.id, label: command.label })
      if (replaceOffsets(insertAt, removedTokenStart, chip)) {
        const afterOffset = insertAt + segmentText(chip).length
        const nextChar = visibleTextFromDOM().slice(afterOffset, afterOffset + 1)
        if (!nextChar || !/\s/.test(nextChar)) {
          chip.after(document.createTextNode(' '))
          setCaretOffset(afterOffset + 1, true)
        } else {
          setCaretOffset(afterOffset + 1, true)
        }
        saveSelection()
        emitState()
        closePalette()
        return
      }
    }
  }

  const chip = createChip({ type: 'command', commandID: command.id, label: command.label })
  const chipLen = segmentText(chip).length
  const needsLeadingSpace = insertAt > 0 && !/\s$/.test(visibleBeforeInsert.slice(0, insertAt))
  const afterChar = visibleBeforeInsert.slice(insertAt, insertAt + 1)
  const needsTrailingSpace = !afterChar || !/\s/.test(afterChar)
  const range = rangeForOffsets(insertAt, insertAt)
  if (!range) return
  const fragment = document.createDocumentFragment()
  if (needsLeadingSpace) fragment.append(document.createTextNode(' '))
  fragment.append(chip)
  if (needsTrailingSpace) fragment.append(document.createTextNode(' '))
  range.insertNode(fragment)
  const insertedDelta = (needsLeadingSpace ? 1 : 0) + chipLen + (needsTrailingSpace ? 1 : 0)
  const nextCaret = hadToken && removedTokenStart !== null && removedTokenStart > insertAt
    ? removedTokenStart + insertedDelta
    : insertAt + insertedDelta
  setCaretOffset(nextCaret, true)
  saveSelection()
  emitState()
  closePalette()
}

function handleInvokeCommand(command: AgentKitSlashCommand) {
  if (command.inline) {
    if (isPlanCommandID(command.id)) {
      if (localParts.value.some((p) => p.type === 'command' && isPlanCommandID(p.commandID))) {
        const token = slashTokenRef.value
        if (token) {
          replaceOffsets(token.start, token.end)
          emitState()
        }
        closePalette()
        return
      }
      replaceSlashWithPart({ type: 'command', commandID: command.id, label: command.label })
      return
    }
    insertLeadingHarnessCommandChip(command)
    return
  }
  const token = slashTokenRef.value
  if (token) {
    replaceOffsets(token.start, token.end)
    emitState()
  }
  closePalette(false)
  emit('invokeCommand', { id: command.id, argument: '' })
}

function selectMode(mode: string) {
  const token = slashTokenRef.value
  if (token) {
    replaceOffsets(token.start, token.end)
    emitState()
  }
  emit('selectMode', mode)
  closePalette()
}

function chooseSkill(skill: AgentKitSkill) {
  if (localSkills.value.some((candidate) => candidate.id === skill.id) || localSkills.value.length >= MAX_CHIPS) return
  localSkills.value = [...localSkills.value, skill]
  replaceSlashWithPart({ type: 'skill', skillID: skill.id })
}

function chooseResource(resource: AgentKitContextResource) {
  if (localResources.value.some((candidate) => agentKitResourceSelectionKey(candidate) === agentKitResourceSelectionKey(resource)) || localResources.value.length >= MAX_CHIPS) return
  const resourceIndex = localResources.value.length
  localResources.value = [...localResources.value, resource]
  replaceSlashWithPart({ type: 'resource', resourceIndex })
}

function removeChip(chip: HTMLElement, placeAfter = false) {
  skillHover.close()
  const segments = collectSegments()
  const segment = segments.find((candidate) => candidate.node === chip)
  const offset = segment ? (placeAfter ? segment.end : segment.start) : 0
  const kind = chip.dataset.assistantChip
  if (kind === 'skill' && chip.dataset.skillID) {
    localSkills.value = localSkills.value.filter((skill) => skill.id !== chip.dataset.skillID)
  } else if (kind === 'resource' && chip.dataset.resourceIndex) {
    const removedIndex = Number(chip.dataset.resourceIndex)
    if (Number.isSafeInteger(removedIndex) && removedIndex >= 0) {
      localResources.value = localResources.value.filter((_, index) => index !== removedIndex)
      for (const candidate of Array.from(editorRef.value?.querySelectorAll<HTMLElement>('[data-assistant-chip="resource"]') || [])) {
        const index = Number(candidate.dataset.resourceIndex)
        if (Number.isSafeInteger(index) && index > removedIndex) candidate.dataset.resourceIndex = String(index - 1)
      }
    }
  }
  chip.remove()
  emitState()
  setCaretOffset(offset, placeAfter)
}

function adjacentChip(offset: number, direction: 'before' | 'after'): HTMLElement | null {
  const segment = collectSegments().find((candidate) => candidate.kind === 'chip' && (direction === 'before' ? candidate.end === offset : candidate.start === offset))
  return segment?.node instanceof HTMLElement ? segment.node : null
}

function handleKeydown(event: KeyboardEvent) {
  if (props.disabled || event.defaultPrevented || composing.value || event.isComposing || event.key === 'Process') return
  if (commandPaletteOpen.value && event.key === 'Enter') {
    event.preventDefault()
    return
  }
  if (event.key === 'Enter' && !event.shiftKey) {
    event.preventDefault()
    if (!commandPaletteOpen.value) {
      const hasEmbeddedItems = localSkills.value.length > 0
        || localResources.value.length > 0
        || visibleAttachmentChips.value.length > 0
        || localAnnotations.value.length > 0
        || localParts.value.some((part) => part.type === 'quote' || part.type === 'command')
      const actionCmd = !hasEmbeddedItems ? parseAgentKitActionCommand(visibleTextFromDOM(), props.commands) : null
      if (actionCmd) {
        skillHover.close()
        localParts.value = []
        renderParts([], '', [], [])
        emitState()
        emit('invokeCommand', actionCmd)
        return
      }
      skillHover.close()
      const steer = props.activeRun && ((event.metaKey || event.ctrlKey) || !props.queueingEnabled)
      emit('submit', emitState(), steer ? 'steer' : 'queue')
    }
    return
  }
  if (!event.ctrlKey && !event.metaKey && !event.altKey) {
    const offset = caretOffset()
    if (offset !== null && event.key === 'Backspace') {
      const chip = adjacentChip(offset, 'before')
      if (chip) {
        event.preventDefault()
        removeChip(chip)
        return
      }
    }
    if (offset !== null && event.key === 'Delete') {
      const chip = adjacentChip(offset, 'after')
      if (chip) {
        event.preventDefault()
        removeChip(chip, true)
        return
      }
    }
    if (offset !== null && event.key === 'ArrowLeft') {
      const chip = adjacentChip(offset, 'before')
      if (chip) {
        event.preventDefault()
        const segment = collectSegments().find((candidate) => candidate.node === chip)
        if (segment) setCaretOffset(segment.start)
      }
    } else if (offset !== null && event.key === 'ArrowRight') {
      const chip = adjacentChip(offset, 'after')
      if (chip) {
        event.preventDefault()
        const segment = collectSegments().find((candidate) => candidate.node === chip)
        if (segment) setCaretOffset(segment.end, true)
      }
    }
  }
}

function handleInput() {
  skillHover.close()
  if (suppressNextInput.value) {
    suppressNextInput.value = false
    return
  }
  emitState()
  detectSlash()
}

function handlePaste(event: ClipboardEvent) {
  event.preventDefault()
  const image = Array.from(event.clipboardData?.items || [])
    .find((item) => item.kind === 'file' && item.type.trim().toLowerCase().startsWith('image/'))
    ?.getAsFile()
  const text = event.clipboardData?.getData('text/plain') || ''
  if (image) {
    if (props.attachmentsAvailable) {
      void uploadAttachment(image.name ? image : new File([image], 'clipboard.png', { type: image.type || 'image/png' }))
      closePalette(false)
      return
    }
    const feedback = unavailableAttachmentFeedback({ blocked: false, attachmentsAvailable: props.attachmentsAvailable, unavailableReason: props.attachmentsUnavailableReason }, { hasPlainText: Boolean(text) })
    if (feedback) {
      emit('attachmentUnavailable', feedback)
      return
    }
    if (!text) return
  }
  if (!text) return
  if (props.attachmentsAvailable && new TextEncoder().encode(text).byteLength > ASSISTANT_LARGE_PASTE_BYTES) {
    void uploadAttachment(new File([text], 'pasted-text.txt', { type: 'text/plain' }))
    closePalette(false)
    return
  }
  const offsets = selectionOffsets()
  if (!offsets) return
  const [start] = offsets
  const range = rangeForOffsets(start, offsets[1])
  if (!range) return
  const selection = window.getSelection()
  if (!selection?.rangeCount) return
  range.deleteContents()
  range.insertNode(document.createTextNode(text))
  setCaretOffset(start + text.length, true)
  saveSelection()
  suppressNextInput.value = true
  emitState()
  closePalette(false)
}

function handleCompositionStart() {
  composing.value = true
  if (commandPaletteOpen.value) closePalette(false)
}

function handleCompositionEnd() {
  composing.value = false
  nextTick(() => {
    emitState()
    detectSlash()
  })
}

const mobileSkillPreview = ref<{ id: string; name: string; description: string; node: HTMLElement } | null>(null)
const isMobileSheetViewport = ref(typeof window !== 'undefined' && typeof window.matchMedia === 'function' ? window.matchMedia('(max-width: 767px)').matches : false)
let addMenuViewportQuery: MediaQueryList | null = null
function onAddMenuViewportChange(ev: MediaQueryListEvent | MediaQueryList) {
  isMobileSheetViewport.value = ev.matches
}
onMounted(() => {
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    addMenuViewportQuery = window.matchMedia('(max-width: 767px)')
    isMobileSheetViewport.value = addMenuViewportQuery.matches
    addMenuViewportQuery.addEventListener?.('change', onAddMenuViewportChange)
  }
})
onBeforeUnmount(() => {
  addMenuViewportQuery?.removeEventListener?.('change', onAddMenuViewportChange)
})

function isCoarseTouchPointer(): boolean {
  return typeof window !== 'undefined' && typeof window.matchMedia === 'function'
    && window.matchMedia('(pointer: coarse)').matches
}

function removePreviewedSkill() {
  const preview = mobileSkillPreview.value
  mobileSkillPreview.value = null
  if (preview && editorRef.value?.contains(preview.node)) {
    removeChip(preview.node, true)
  }
}

function openPreviewedSkill() {
  const preview = mobileSkillPreview.value
  mobileSkillPreview.value = null
  if (preview && props.canOpenSkill) emit('openSkill', preview.id)
}

function handleClick(event: MouseEvent) {
  const target = event.target instanceof HTMLElement ? event.target.closest<HTMLElement>('[data-assistant-chip]') : null
  if (!target || !editorRef.value?.contains(target)) return
  event.preventDefault()
  skillHover.close()
  const removeHit = event.target instanceof HTMLElement ? event.target.closest('[data-assistant-chip-remove]') : null
  if (!removeHit && target.dataset.assistantChip === 'skill' && isCoarseTouchPointer()) {
    const skillID = target.dataset.skillID || ''
    const meta = localSkills.value.find((skill) => skill.id === skillID)
      ?? props.skills.find((skill) => skill.id === skillID)
    mobileSkillPreview.value = {
      id: skillID,
      name: meta?.name || target.querySelector('.assistant-composer-chip-label')?.textContent || skillID,
      description: meta?.description || 'Attached skill instructions for this prompt.',
      node: target,
    }
    return
  }
  removeChip(target, true)
}

function insertQuote(rawText: string): boolean {
  const text = Array.from(rawText.trim()).slice(0, MAX_AGENTKIT_QUOTE_CHARS).join('').trim()
  if (!text || props.disabled || props.submitting) return false
  const currentParts = partsFromDOM()
  const quoteCount = currentParts.filter((part) => part.type === 'quote').length
  if (quoteCount >= MAX_AGENTKIT_QUOTE_CHIPS || currentParts.length >= MAX_AGENTKIT_COMPOSER_PARTS) return false

  closePalette(false)
  closeAttachmentMenu()
  const preservedRange = savedSelection.value?.cloneRange() ?? null
  editorRef.value?.focus()
  if (preservedRange) savedSelection.value = preservedRange
  restoreSelection()

  const offsets = selectionOffsets() ?? [visibleTextFromDOM().length, visibleTextFromDOM().length]
  const [start, end] = offsets
  const visible = visibleTextFromDOM()
  const beforeChar = start > 0 ? visible[start - 1] : ''
  const afterChar = visible[end] ?? ''
  const needsLeadingSpace = Boolean(beforeChar && !/\s/.test(beforeChar))
  const needsTrailingSpace = !afterChar || !/\s/.test(afterChar)

  const range = rangeForOffsets(start, end)
  if (!range) return false
  range.deleteContents()

  const chip = createChip({ type: 'quote', text })
  const chipLen = segmentText(chip).length
  const fragment = document.createDocumentFragment()
  if (needsLeadingSpace) fragment.append(document.createTextNode(' '))
  fragment.append(chip)
  if (needsTrailingSpace) fragment.append(document.createTextNode(' '))
  range.insertNode(fragment)

  const newOffset = start + (needsLeadingSpace ? 1 : 0) + chipLen + (needsTrailingSpace ? 1 : 0)
  setCaretOffset(newOffset, true)
  saveSelection()
  emitState()
  return true
}

type HoveredChipPayload =
  | { kind: 'skill'; skillID: string }
  | { kind: 'quote'; text: string }
  | { kind: 'attachment'; clientID: string }

const skillHover = useHoverDetailCard<HoveredChipPayload>({
  isEnabled: () => !commandPaletteOpen.value && !props.disabled,
})

function findComposerHoverChip(target: EventTarget | null): { chip: HTMLElement; payload: HoveredChipPayload } | null {
  const chip = target instanceof Element
    ? target.closest<HTMLElement>('[data-assistant-chip="skill"], [data-assistant-chip="quote"]')
    : null
  if (!chip || !editorRef.value?.contains(chip)) return null
  if (chip.dataset.assistantChip === 'skill' && chip.dataset.skillID) {
    return { chip, payload: { kind: 'skill', skillID: chip.dataset.skillID } }
  }
  if (chip.dataset.assistantChip === 'quote' && chip.dataset.quoteText) {
    return { chip, payload: { kind: 'quote', text: chip.dataset.quoteText } }
  }
  return null
}

function handleEditorMouseOver(event: MouseEvent) {
  const found = findComposerHoverChip(event.target)
  if (!found) return
  if (event.relatedTarget instanceof Node && found.chip.contains(event.relatedTarget)) return
  skillHover.scheduleOpen(found.payload, found.chip)
}

function handleEditorMouseOut(event: MouseEvent) {
  const found = findComposerHoverChip(event.target)
  if (!found) return
  if (event.relatedTarget instanceof Node && found.chip.contains(event.relatedTarget)) return
  skillHover.scheduleClose()
}

function handleEditorFocusIn(event: FocusEvent) {
  const found = findComposerHoverChip(event.target)
  if (!found) return
  skillHover.openNow(found.payload, found.chip)
}

function handleEditorFocusOut(event: FocusEvent) {
  const found = findComposerHoverChip(event.target)
  if (!found) return
  if (event.relatedTarget instanceof Node && found.chip.contains(event.relatedTarget)) return
  skillHover.scheduleClose()
}

function isInteractiveAttachmentChild(target: EventTarget | null, container: EventTarget | null): boolean {
  if (!(target instanceof Element) || !(container instanceof Element)) return false
  const button = target.closest('button')
  return Boolean(button && container.contains(button))
}

function handleAttachmentMouseOver(chip: AssistantAttachmentChip, event: MouseEvent) {
  if (!(event.currentTarget instanceof HTMLElement)) return
  if (isInteractiveAttachmentChild(event.target, event.currentTarget)) {
    skillHover.close()
    return
  }
  if (chip.file && assistantAttachmentIsText(chip.file)) void ensureAttachmentTextPreview(chip)
  skillHover.scheduleOpen({ kind: 'attachment', clientID: chip.clientID }, event.currentTarget)
}

function handleAttachmentMouseLeave(event: MouseEvent) {
  if (event.currentTarget instanceof Node && event.relatedTarget instanceof Node && event.currentTarget.contains(event.relatedTarget)) return
  skillHover.scheduleClose()
}

function handleAttachmentFocusIn(chip: AssistantAttachmentChip, event: FocusEvent) {
  if (!(event.currentTarget instanceof HTMLElement)) return
  if (isInteractiveAttachmentChild(event.target, event.currentTarget)) return
  if (chip.file && assistantAttachmentIsText(chip.file)) void ensureAttachmentTextPreview(chip)
  skillHover.openNow({ kind: 'attachment', clientID: chip.clientID }, event.currentTarget)
}

function handleAttachmentFocusOut(event: FocusEvent) {
  if (event.currentTarget instanceof Node && event.relatedTarget instanceof Node && event.currentTarget.contains(event.relatedTarget)) return
  skillHover.scheduleClose()
}

function triggerOpenHoveredSkill() {
  const payload = skillHover.state.value?.payload
  skillHover.close()
  if (payload?.kind === 'skill') emit('openSkill', payload.skillID)
}

const hoveredChipCard = computed(() => {
  const current = skillHover.state.value
  if (!current || commandPaletteOpen.value) return null
  if (current.payload.kind === 'attachment') {
    const clientID = current.payload.clientID
    const chip = visibleAttachmentChips.value.find((candidate) => candidate.clientID === clientID)
    if (!chip) return null
    let description = ''
    if (chip.status === 'error' && chip.error) {
      description = chip.error
    } else if (chip.file && assistantAttachmentIsText(chip.file)) {
      const entry = attachmentTextPreviews.value[chip.clientID]
      if (entry === 'loading' || entry === undefined) description = 'Reading preview…'
      else if (entry === 'failed') description = 'Preview unavailable'
      else description = `${entry.text}${entry.truncated ? '…' : ''}`
    } else if (attachmentKind(chip) === 'file') {
      description = 'Stored file — only filename, type, and size are shared with the model.'
    }
    return {
      rect: current.rect,
      title: attachmentLabel(chip),
      subtitle: attachmentSubtitle(chip),
      description,
      actionLabel: undefined as string | undefined,
    }
  }
  if (current.payload.kind === 'quote') {
    return {
      rect: current.rect,
      title: 'Quoted text',
      subtitle: 'Click chip to remove',
      description: current.payload.text,
      actionLabel: undefined as string | undefined,
    }
  }
  const skillID = current.payload.skillID
  const catalogMatch = props.skills.find((skill) => skill.id === skillID)
  const localMatch = localSkills.value.find((skill) => skill.id === skillID)
  const found = catalogMatch ? { ...localMatch, ...catalogMatch } : localMatch
  const meta: { id: string; name: string; description?: string; scope?: string; icon?: string } = found ?? {
    id: skillID,
    name: skillID.includes(':') ? skillID.slice(skillID.indexOf(':') + 1) : skillID,
  }
  return {
    rect: current.rect,
    title: meta.name || skillID,
    subtitle: resolveSkillVisual(meta).sourceLabel,
    description: meta.description?.trim() || 'No description provided for this skill.',
    actionLabel: props.canOpenSkill ? 'Open skill details' : undefined,
  }
})

function syncFromProps() {
  const nextSkills = props.selectedSkills.slice(0, MAX_CHIPS).map((skill) => {
    const catalogMatch = props.skills.find((entry) => entry.id === skill.id)
    return catalogMatch ? { ...skill, ...catalogMatch, name: catalogMatch.name || skill.name } : skill
  })
  const nextResources = props.selectedResources.slice(0, MAX_CHIPS)
  const parts = normalizedParts()
  const signature = stateSignature(props.modelValue, parts, nextSkills, nextResources)
  localSkills.value = nextSkills
  localResources.value = nextResources
  reconcileAttachmentChips(parts)
  if (signature !== lastRenderedSignature.value) {
    localParts.value = parts
    renderParts(parts, props.modelValue, nextSkills, nextResources)
  }
}

watch(() => [props.modelValue, partSignature(props.contentParts), props.selectedSkills.map((skill) => `${skill.id}:${skill.name}`).join(','), props.skills.map((skill) => `${skill.id}:${skill.name}`).join(','), props.selectedResources.map(agentKitResourceSelectionKey).join(','), props.draftScopeKey], syncFromProps)
watch(commandPaletteOpen, (open) => {
  if (open) skillHover.close()
})
watch(() => [props.attachmentOwnerKey, props.draftScopeKey] as const, ([currentOwner, currentScope], [previousOwner, previousScope]) => {
  if (currentOwner === previousOwner && currentScope === previousScope) return
  scopeGeneration++
  skillHover.close()
  closePalette(false)
  closeAttachmentMenu()
  cancelPickerFocus()
  const pendingFromPreviousScope = attachmentChips.value.filter((chip) =>
    chip.ownerKey === previousOwner && (
      !chip.draftScopeKey || (
        chip.draftScopeKey === previousScope &&
        shouldCleanupAttachmentOnScopeSwitch(chip.status, chip.retryAction, Boolean(previousScope))
      )
    ),
  )
  cleanupAttachmentChips(pendingFromPreviousScope)
  const pendingIDs = new Set(pendingFromPreviousScope.map((chip) => chip.clientID))
  for (const id of pendingIDs) clearAttachmentTextPreview(id)
  attachmentChips.value = attachmentChips.value.filter((chip) => !pendingIDs.has(chip.clientID))
  emitAttachmentPending()
}, { flush: 'sync' })
watch(() => [props.disabled, props.activeRun], ([disabled, active]) => {
  if (disabled) {
    skillHover.close()
    closePalette(false)
    closeAttachmentMenu()
    return
  }
  if (active) {
    closeAttachmentMenu()
    if (!effectiveCommands.value.length || !commandPaletteFromSlash.value) {
      closePalette(false)
    }
  }
})

onMounted(() => {
  composerMounted = true
  syncFromProps()
  document.addEventListener('selectionchange', saveSelection)
})

onBeforeUnmount(() => {
  composerMounted = false
  if (typeof window !== 'undefined') window.removeEventListener('keydown', onAddMenuKeydown, true)
  document.removeEventListener('selectionchange', saveSelection)
  attachmentTextPreviewFiles.clear()
  attachmentTextPreviews.value = {}
  const transientChips = attachmentChips.value.filter((chip) =>
    shouldCleanupAttachmentOnScopeSwitch(chip.status, chip.retryAction, Boolean(chip.draftScopeKey)),
  )
  cleanupAttachmentChips(transientChips)
})

defineExpose({
  focus: (atEnd = false) => {
    if (atEnd) {
      savedSelection.value = null
      nextTick(() => {
        editorRef.value?.focus()
        setCaretOffset(visibleTextFromDOM().length, true)
        saveSelection()
      })
      return
    }
    focusEditor(false)
  },
  openPalette,
  closePalette,
  insertQuote,
  recoverUnavailableAttachments,
  commitAttachments,
  adoptAttachmentDraftScope,
})
</script>

<template>
  <div
    ref="rootRef" class="k-ai-rich-editor"
    :aria-busy="submitting"
    @dragenter="handleDragEnter"
    @dragover="handleDragOver"
    @dragleave="handleDragLeave"
    @drop="handleDrop"
  >
    <div v-if="dropActive" class="k-ai-composer__drop-overlay" aria-hidden="true">
      <div class="k-dropzone is-dragover k-ai-composer__dropzone">
        <Paperclip class="k-ai-composer__dropzone-icon" :stroke-width="1.75" />
        <span>Drop files to attach</span>
      </div>
    </div>
    <AICommandPalette
      :open="commandPaletteOpen"
      :anchor="rootRef"
      :command-query="commandPaletteQuery"
      :preserve-composer-focus="commandPaletteFromSlash"
      :commands="effectiveCommands"
      :resource-providers="resourceProviders"
      :discover-resources="discoverResources"
      :skills="skills"
      :selected-skill-i-ds="selectedSkillIDs"
      :selected-resources="localResources"
      :manage-skills-label="manageSkillsLabel"
      @close="closePalette"
      @select-skill="chooseSkill"
      @select-resource="chooseResource"
      @select-mode="selectMode"
      @invoke-command="handleInvokeCommand"
      @manage-skills="emit('manageSkills')"
    />
    <!-- Retain draft receipts until acceptance: clearing them while sending
         would trigger cleanup of files the pending turn still needs. -->
    <div v-if="visibleAttachmentChips.length" v-show="!submitting" class="k-ai-composer__chips-wrap">
      <div class="k-ai-composer__chips" role="list" aria-label="Attached files">
        <template v-for="chip in visibleAttachmentChips" :key="chip.clientID">
          <div v-if="chip.file && assistantAttachmentIsImage(chip.file)" role="listitem" class="k-ai-composer__chip-item">
            <AgentKitAttachmentPreview
              :data-agentkit-attachment="chip.clientID"
              :file="chip.file"
              :label="attachmentLabel(chip)"
              :status="chip.status"
              :error="chip.error"
              :error-id="`${attachmentErrorID}-${chip.clientID}`"
              :retryable="chip.status === 'error' && !!chip.retryAction"
              :retry-action="chip.retryAction"
              @retry="retryAttachment(chip)"
              @remove="removeAttachment(chip)"
              @open="openComposerGallery(chip)"
            />
          </div>
          <div
            v-else
            :data-agentkit-attachment="chip.clientID"
            role="listitem"
            tabindex="0"
            :aria-label="attachmentStatusLabel(chip) ? `${attachmentLabel(chip)}, ${attachmentStatusLabel(chip)}` : `${attachmentLabel(chip)}, ${attachmentSubtitle(chip)}`"
            :aria-describedby="chip.status === 'error' && chip.error ? `${attachmentErrorID}-${chip.clientID}` : undefined"
            class="k-ai-composer__file-chip"
            :class="{ 'k-ai-composer__file-chip--error': chip.status === 'error' }"
            :title="attachmentTooltip(chip)"
            @mouseover="handleAttachmentMouseOver(chip, $event)"
            @mouseleave="handleAttachmentMouseLeave"
            @focusin="handleAttachmentFocusIn(chip, $event)"
            @focusout="handleAttachmentFocusOut"
          >
            <div class="k-ai-composer__file-chip-badge" aria-hidden="true">
              <Loader2 v-if="chip.status === 'uploading' || chip.status === 'deleting'" class="k-ai-composer__file-chip-icon k-ai-spin" :stroke-width="1.75" />
              <Image v-else-if="(chip.receipt && assistantAttachmentContentTypeKind(chip.receipt.contentType, chip.receipt.sizeBytes) === 'image') || (chip.file && assistantAttachmentIsImage(chip.file))" class="k-ai-composer__file-chip-icon" :stroke-width="1.75" />
              <FileIcon v-else-if="attachmentKind(chip) === 'file'" class="k-ai-composer__file-chip-icon" :stroke-width="1.75" />
              <FileText v-else class="k-ai-composer__file-chip-icon" :stroke-width="1.75" />
            </div>
            <div class="k-ai-composer__file-chip-body">
              <span class="k-ai-composer__file-chip-name">{{ attachmentLabel(chip) }}</span>
              <span class="k-ai-composer__file-chip-meta" :class="{ 'k-ai-composer__file-chip-meta--error': chip.status === 'error' }">{{ attachmentSubtitle(chip) }}</span>
            </div>
            <button
              v-if="chip.status === 'error' && chip.retryAction"
              type="button"
              class="k-ai-composer__file-retry"
              :aria-label="chip.retryAction === 'delete' ? `Retry attachment removal ${attachmentLabel(chip)}` : `Retry attachment upload ${attachmentLabel(chip)}`"
              :title="chip.retryAction === 'delete' ? 'Retry removal' : 'Retry upload'"
              @focus="skillHover.close()"
              @click.stop="retryAttachment(chip)"
            >
              <RotateCcw class="k-ai-composer__file-retry-icon" :stroke-width="1.75" aria-hidden="true" />
            </button>
            <button
              v-if="chip.status !== 'deleting'"
              type="button"
              class="k-ai-attachment-dismiss"
              :aria-label="`Remove attachment ${attachmentLabel(chip)}`"
              title="Remove attachment"
              @focus="skillHover.close()"
              @click.stop="removeAttachment(chip)"
            >
              <X class="k-ai-attachment-dismiss__icon" :stroke-width="2" aria-hidden="true" />
            </button>
          </div>
        </template>
      </div>
      <div v-if="visibleAttachmentErrors.length" class="k-ai-composer__attachment-errors">
        <p
          v-for="chip in visibleAttachmentErrors"
          :key="chip.clientID"
          :id="`${attachmentErrorID}-${chip.clientID}`"
          class="k-agentkit-attachment-error"
          role="status"
        >{{ attachmentLabel(chip) }}: {{ chip.error }}</p>
      </div>
    </div>
    <div v-if="localAnnotations.length && $slots.annotations" v-show="!submitting" class="k-ai-composer__annotations">
      <slot name="annotations" :annotations="localAnnotations" :remove-all="removeAllAnnotations" />
    </div>
    <div v-if="responseMode !== 'default'" class="k-ai-composer__mode-status">
      <span class="k-ai-composer__mode-status-label" role="status">
        <Lightbulb v-if="responseMode === 'plan'" aria-hidden="true" :stroke-width="1.75" />
        <SearchCheck v-else aria-hidden="true" :stroke-width="1.75" />
        {{ responseMode === 'plan' ? 'Plan' : 'Review' }}
      </span>
      <button
        type="button"
        class="k-ai-composer__mode-remove"
        :disabled="disabled || submitting || activeRun"
        :aria-label="`Exit ${responseMode} mode`"
        :title="`Exit ${responseMode} mode`"
        @click="emit('selectMode', 'default'); focusEditor(false)"
      >
        <X aria-hidden="true" :stroke-width="1.75" />
      </button>
    </div>
    <div v-if="submitting" role="status" class="k-ai-composer__submitting">
      Sending…
    </div>
    <div
      v-show="!submitting"
      ref="editorRef"
      role="textbox"
      aria-multiline="true"
      :aria-label="placeholder"
      :data-placeholder="placeholder"
      :contenteditable="disabled ? 'false' : 'true'"
      class="assistant-rich-composer"
      @keydown="handleKeydown"
      @input="handleInput"
      @paste="handlePaste"
      @compositionstart="handleCompositionStart"
      @compositionend="handleCompositionEnd"
      @click="handleClick"
      @focus="saveSelection"
      @mouseover="handleEditorMouseOver"
      @mouseout="handleEditorMouseOut"
      @focusin="handleEditorFocusIn"
      @focusout="handleEditorFocusOut"
    />
    <input
      ref="attachmentInputRef"
      type="file"
      class="k-ai-composer__file-input"
      :accept="ASSISTANT_ATTACHMENT_ACCEPT"
      multiple
      @change="handleAttachmentInput"
      @cancel="restorePickerFocus"
    />
    <div class="k-ai-composer__controls k-ai-composer__controls--flow">
      <div class="k-ai-composer__control-group">
        <div v-if="attachmentsAvailable || hasUnavailableContextNote || commands.length" ref="addMenuRootRef" class="k-ai-composer__add-control">
          <Teleport to="body">
            <div
              v-if="attachmentMenuOpen && isMobileSheetViewport"
              class="k-ai-mobile-sheet-backdrop"
              aria-hidden="true"
              @click="closeAttachmentMenu(true)"
            />
            <div
              v-if="attachmentMenuOpen"
              ref="attachmentMenuRef"
              :class="['k-ai-composer__add-menu', { 'k-ai-composer__add-menu--note': hasUnavailableContextNote, 'k-ai-mobile-sheet': isMobileSheetViewport }]"
              :style="attachmentMenuStyle"
              :role="isMobileSheetViewport ? 'dialog' : 'menu'"
              :aria-modal="isMobileSheetViewport ? 'true' : undefined"
              aria-label="Add Context"
              data-testid="composer-add-menu"
            >
              <header v-if="isMobileSheetViewport" class="k-ai-mobile-sheet__head">
                <h2 class="k-ai-mobile-sheet__title">Add Context</h2>
                <button type="button" class="k-ai-mobile-sheet__btn" aria-label="Close" @click="closeAttachmentMenu(true)">
                  <X :size="18" :stroke-width="1.9" aria-hidden="true" />
                </button>
              </header>
              <div v-else class="k-ai-composer__add-heading">Add Context</div>
              <button
                v-if="attachmentsAvailable"
                type="button"
                class="k-agentkit-touch-target k-ai-composer__add-item"
                role="menuitem"
                data-testid="composer-add-files"
                @click="openAttachmentPicker"
              >
                <Paperclip :size="14" :stroke-width="1.75" class="k-ai-composer__add-icon" aria-hidden="true" />
                <span>Files</span>
              </button>
              <button
                v-if="commands.length"
                type="button"
                class="k-agentkit-touch-target k-ai-composer__add-item"
                role="menuitem"
                data-testid="composer-add-skill"
                @click="openPalette"
              >
                <SquareSlash :size="14" :stroke-width="1.75" class="k-ai-composer__add-icon" aria-hidden="true" />
                <span>{{ singleSkillCommand ? 'Skills' : 'Commands' }}</span>
              </button>
              <div
                v-if="hasUnavailableContextNote"
                class="k-ai-composer__add-unavailable"
                data-testid="composer-add-files-unavailable"
                aria-disabled="true"
              >
                <div v-if="commands.length" class="k-ai-composer__add-divider" role="separator" />
                <div class="k-ai-composer__add-unavailable-row">
                  <Paperclip :size="14" :stroke-width="1.75" class="k-ai-composer__add-icon" aria-hidden="true" />
                  <div class="k-ai-composer__add-unavailable-body">
                    <span class="k-ai-composer__add-unavailable-label">{{ attachmentsUnavailableLabel || 'Files' }}</span>
                    <span class="k-ai-composer__add-unavailable-reason">{{ attachmentsUnavailableReason }}</span>
                  </div>
                </div>
              </div>
            </div>
          </Teleport>
          <button
            ref="attachmentMenuTriggerRef"
            type="button"
            class="k-agentkit-touch-target k-ai-composer__add-trigger"
            :disabled="disabled || activeRun"
            :title="addMenuTriggerTitle"
            :aria-label="addMenuTriggerLabel"
            :aria-haspopup="directFilePickerOnly ? undefined : 'menu'"
            :aria-expanded="directFilePickerOnly ? undefined : attachmentMenuOpen"
            @click="toggleAttachmentMenu"
          >
            <Plus class="k-ai-composer__add-trigger-icon" :stroke-width="1.75" />
          </button>
        </div>
        <slot name="controls" />
      </div>
      <div class="k-ai-composer__actions">
        <slot name="actions" />
      </div>
    </div>
    <AIHoverDetailCard
      :open="Boolean(hoveredChipCard)"
      :anchor-rect="hoveredChipCard?.rect ?? null"
      :title="hoveredChipCard?.title ?? ''"
      :subtitle="hoveredChipCard?.subtitle"
      :description="hoveredChipCard?.description"
      :action-label="hoveredChipCard?.actionLabel"
      test-id="composer-skill-hover-card"
      @mouseenter="skillHover.cancelClose"
      @mouseleave="skillHover.scheduleClose"
      @focusin="skillHover.cancelClose"
      @focusout="skillHover.scheduleClose"
      @action="triggerOpenHoveredSkill"
      @close="skillHover.close"
    />
    <AIMobileSheet
      :open="Boolean(mobileSkillPreview)"
      :title="mobileSkillPreview ? `@${mobileSkillPreview.name}` : 'Skill'"
      test-id="composer-skill-mobile-sheet"
      @close="mobileSkillPreview = null"
    >
      <p class="k-ai-mobile-sheet__desc">{{ mobileSkillPreview?.description }}</p>
      <button
        v-if="canOpenSkill"
        type="button"
        class="k-ai-mobile-sheet__action-row"
        @click="openPreviewedSkill"
      >
        Open skill
      </button>
      <button
        type="button"
        class="k-ai-mobile-sheet__action-row k-ai-mobile-sheet__action-row--danger"
        @click="removePreviewedSkill"
      >
        Remove from draft
      </button>
    </AIMobileSheet>
    <ImageGalleryViewer
      :open="composerGalleryOpen"
      :images="readyComposerGalleryImages"
      :initial-index="composerGalleryIndex"
      @close="composerGalleryOpen = false"
    />
  </div>
</template>
