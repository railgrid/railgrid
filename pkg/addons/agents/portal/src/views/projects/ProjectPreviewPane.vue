<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { ExternalLink, Layers, Loader2, Monitor, MousePointerClick, RefreshCw, Smartphone, Sparkles, Trash2 } from 'lucide-vue-next'
import { addonTargetHref, followAddonTarget } from '@portal/addons/addonLinks'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import type { ApiClient } from '../../api'
import {
  addAnnotation,
  annotationFromSelection,
  annotationKey,
  annotationLabel,
  beginAnnotationCapture,
  captured,
  endAnnotationCapture,
  hasThreadAnnotation,
  MAX_ANNOTATION_COMMENT,
  MAX_ANNOTATIONS,
  removeDraftAnnotationAndCleanup,
  setThreadAnnotations,
  threadAnnotations,
  updateComment,
} from '../../annotations'
import {
  PreviewBridgeController,
  type PreviewBridgeAnnotationPinHover,
  type PreviewBridgeAnnotationPinSelection,
  type PreviewBridgeAnnotationRect,
  type PreviewBridgeAnnotationSelection,
  type PreviewBridgeConnectionState,
} from '../../previewBridge'
import {
  authorizeDevelopmentPreview,
  getDevelopmentProcesses,
  getProjectView,
  listDevelopmentTemplates,
  requestDevelopmentAddon,
  setProjectTemplate,
  type DevelopmentProcess,
  type DevelopmentTemplate,
  type ProjectView,
} from '../../projectsApi'
import { developmentAddonTarget, isAddonBound, pickServerProcess, shouldPollDevelopmentAddon } from './addonPreview'
import ProjectAddonCard from './ProjectAddonCard.vue'

const props = defineProps<{
  api: ApiClient
  projectName: string
  active?: boolean
  refreshTick?: number
  hideToolbar?: boolean
  agentName?: string
  threadScope?: string
  canAnnotate?: boolean
  assistantBusy?: boolean
}>()
const emit = defineEmits<{
  'open-tab': [tab: string]
  'template-changed': [templateName: string]
  status: [info: { previewURL: string; loading: boolean; ready: boolean; latestSHA: string }]
}>()

const AUTH_RETRY_MS = 2_000
const AUTH_RETRY_MAX_MS = 15_000
const MAX_AUTH_RETRY_ATTEMPTS = 6

const loading = ref(false)
const authorizing = ref(false)
const requesting = ref(false)
const error = ref('')
const requestError = ref('')
const previewURL = ref('')
const readinessMessage = ref('')
const projectView = ref<ProjectView | null>(null)
const viewport = ref<'desktop' | 'mobile'>('desktop')
const frameKey = ref(0)
const templates = ref<DevelopmentTemplate[]>([])
const templatesLoading = ref(false)
const templatesLoadError = ref('')
const templateActionError = ref('')
const selectedTemplate = ref('')
const applyingTemplate = ref(false)
const detectingTemplate = ref(false)
const templateMissingFromError = ref(false)

let authSerial = 0
let requestSeq = 0
let templateSeq = 0
let templateActionSeq = 0
let authRetryDelay = AUTH_RETRY_MS
let authRetryAttempts = 0
let authRetryTimer: ReturnType<typeof setTimeout> | undefined
let unmounted = false

const latestSHA = computed(() => projectView.value?.repository?.commits?.[0]?.commitSHA?.slice(0, 7) || '')
const developmentAddon = computed(() => projectView.value?.developmentAddon ?? null)
const isAddonProject = computed(() => Boolean(developmentAddon.value))
const addonBound = computed(() => isAddonBound(developmentAddon.value))
const addonTarget = computed(() => developmentAddonTarget(developmentAddon.value))
const addonHref = computed(() => addonTargetHref(props.api.ctx, addonTarget.value))
const needsTemplate = computed(() =>
  !isAddonProject.value && (
    templateMissingFromError.value
    || Boolean(projectView.value && !projectView.value.template?.trim())
  ),
)
function templateSortRank(tmpl: DevelopmentTemplate): number {
  if (tmpl.name === 'simple-webapp') return 0
  if (!tmpl.name.startsWith('addon') && tmpl.browserPreview) return 1
  if (!tmpl.name.startsWith('addon')) return 2
  return 3
}
const orderedTemplates = computed(() =>
  [...templates.value].sort((a, b) => {
    const rankDiff = templateSortRank(a) - templateSortRank(b)
    return rankDiff !== 0 ? rankDiff : a.name.localeCompare(b.name)
  }),
)
const setupBlocker = computed(() => {
  const line = projectView.value?.setup?.line?.trim() || ''
  if (!line) return ''
  return /(?:without a runtime cluster|\b50[23]\b|failed|forbidden|error|unavailable)/i.test(line) ? line : ''
})

function isNoTemplateMessage(msg: string): boolean {
  return /no development template/i.test(msg)
}

function isTerminalAuthError(err: unknown): boolean {
  const status = (err as { status?: number } | null)?.status
  if (status === 400 || status === 403 || status === 404) return true
  const msg = err instanceof Error ? err.message : ''
  return /\b(?:400|403|404)\b/.test(msg)
}

function pickSuggestedTemplate(list: readonly DevelopmentTemplate[]): string {
  return list.find(t => t.name === 'simple-webapp')?.name
    ?? list.find(t => !t.name.startsWith('addon') && t.browserPreview)?.name
    ?? list[0]?.name
    ?? ''
}

function templateCapabilitySummary(tmpl: DevelopmentTemplate): string[] {
  const chips: string[] = []
  const compute = new Set(tmpl.provides?.compute ?? [])
  const persistence = new Set(tmpl.provides?.persistence ?? [])
  if (tmpl.browserPreview) chips.push('Preview')
  if (compute.has('BackendTier')) chips.push('API')
  if (persistence.has('RelationalDatabase')) chips.push('Postgres')
  if (compute.has('AddonServer')) chips.push('Add-on')
  return chips
}

async function ensureTemplatesLoaded(force = false): Promise<void> {
  if (!force && (templates.value.length > 0 || templatesLoading.value)) return
  const seq = ++templateSeq
  const name = props.projectName
  const cluster = props.api.cluster
  templatesLoading.value = true
  templatesLoadError.value = ''
  try {
    const list = await listDevelopmentTemplates(props.api.ctx)
    if (seq !== templateSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    templates.value = list
    if (!selectedTemplate.value || !list.some(t => t.name === selectedTemplate.value)) {
      selectedTemplate.value = pickSuggestedTemplate(list)
    }
  } catch (err) {
    if (seq !== templateSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    templatesLoadError.value = err instanceof Error ? err.message : 'Could not load development templates.'
  } finally {
    if (seq === templateSeq) templatesLoading.value = false
  }
}

async function applyTemplate(): Promise<void> {
  const name = props.projectName
  const cluster = props.api.cluster
  const chosen = selectedTemplate.value.trim()
  if (!name || !chosen || applyingTemplate.value || detectingTemplate.value) return
  const seq = ++templateActionSeq
  applyingTemplate.value = true
  templateActionError.value = ''
  try {
    const res = await setProjectTemplate(props.api.ctx, name, { template: chosen })
    if (seq !== templateActionSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    const applied = res.template || chosen
    templateMissingFromError.value = false
    projectView.value = projectView.value
      ? { ...projectView.value, template: applied }
      : { name, displayName: name, createdAt: '', template: applied }
    const prevTick = props.refreshTick
    emit('template-changed', applied)
    await nextTick()
    if (seq === templateActionSeq && !unmounted && props.projectName === name && props.api.cluster === cluster && props.refreshTick === prevTick) {
      await refresh({ resetBackoff: true })
    }
  } catch (err) {
    if (seq !== templateActionSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    templateActionError.value = err instanceof Error ? err.message : 'Could not apply template.'
  } finally {
    if (seq === templateActionSeq) applyingTemplate.value = false
  }
}

async function autoDetectTemplate(): Promise<void> {
  const name = props.projectName
  const cluster = props.api.cluster
  if (!name || applyingTemplate.value || detectingTemplate.value) return
  const seq = ++templateActionSeq
  detectingTemplate.value = true
  templateActionError.value = ''
  try {
    const res = await setProjectTemplate(props.api.ctx, name, { auto: true })
    if (seq !== templateActionSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    const applied = res.template
    if (applied) {
      templateMissingFromError.value = false
      selectedTemplate.value = applied
      projectView.value = projectView.value
        ? { ...projectView.value, template: applied }
        : { name, displayName: name, createdAt: '', template: applied }
      const prevTick = props.refreshTick
      emit('template-changed', applied)
      await nextTick()
      if (seq === templateActionSeq && !unmounted && props.projectName === name && props.api.cluster === cluster && props.refreshTick === prevTick) {
        await refresh({ resetBackoff: true })
      }
    }
  } catch (err) {
    if (seq !== templateActionSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    templateActionError.value = err instanceof Error ? err.message : 'Could not auto-detect template.'
  } finally {
    if (seq === templateActionSeq) detectingTemplate.value = false
  }
}

function clearAuthRetry(): void {
  if (authRetryTimer !== undefined) {
    clearTimeout(authRetryTimer)
    authRetryTimer = undefined
  }
}

// An add-on project waits for its server for minutes, not the minute the
// preview's capped retries cover: keep checking while the pane is active,
// at most every ADDON_POLL_MAX_MS, for up to ADDON_POLL_GIVE_UP_MS.
const ADDON_POLL_MAX_MS = 5_000
const ADDON_POLL_GIVE_UP_MS = 15 * 60_000
let addonPollStarted = 0
const server = ref<DevelopmentProcess | null>(null)
let serverSerial = 0

function scheduleAddonPoll(name: string): void {
  if (unmounted || !props.active) return
  if (!addonPollStarted) addonPollStarted = Date.now()
  void refreshServer(name)
  if (Date.now() - addonPollStarted >= ADDON_POLL_GIVE_UP_MS) return
  clearAuthRetry()
  authRetryTimer = setTimeout(() => { void refresh() }, authRetryDelay)
  authRetryDelay = Math.min(authRetryDelay * 2, ADDON_POLL_MAX_MS)
}

function addonSettled(): void {
  authRetryDelay = AUTH_RETRY_MS
  authRetryAttempts = 0
  addonPollStarted = 0
  server.value = null
}

async function refreshServer(name: string): Promise<void> {
  const seq = ++serverSerial
  const cluster = props.api.cluster
  try {
    const processes = await getDevelopmentProcesses(props.api.ctx, name)
    if (seq !== serverSerial || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    server.value = pickServerProcess(processes)
  } catch {
    // Keep the last answer: it is a hint.
  }
}

function scheduleAuthRetry(): void {
  if (unmounted || !props.active) return
  if (authRetryAttempts >= MAX_AUTH_RETRY_ATTEMPTS) return
  authRetryAttempts += 1
  clearAuthRetry()
  authRetryTimer = setTimeout(() => { void refresh() }, authRetryDelay)
  authRetryDelay = Math.min(authRetryDelay * 2, AUTH_RETRY_MAX_MS)
}

async function refresh(options: { resetBackoff?: boolean } = {}): Promise<void> {
  const name = props.projectName
  const cluster = props.api.cluster
  if (!name || !props.active) return
  clearAuthRetry()
  if (options.resetBackoff) {
    authRetryDelay = AUTH_RETRY_MS
    authRetryAttempts = 0
    error.value = ''
  }
  const serial = ++authSerial
  loading.value = true
  if (!previewURL.value && !readinessMessage.value && !error.value) {
    authorizing.value = true
  }
  try {
    const knownAddon = projectView.value?.name === name && Boolean(projectView.value?.developmentAddon)
    const knownTemplateMissing = projectView.value?.name === name && !projectView.value.developmentAddon && !projectView.value.template?.trim()
    if (knownAddon || knownTemplateMissing) {
      const view = await getProjectView(props.api.ctx, name)
      if (serial !== authSerial || unmounted || !props.active || props.projectName !== name || props.api.cluster !== cluster) return
      projectView.value = view
      if (view?.developmentAddon) {
        templateMissingFromError.value = false
        error.value = ''
        previewURL.value = ''
        readinessMessage.value = ''
        if (shouldPollDevelopmentAddon(view.developmentAddon)) {
          scheduleAddonPoll(name)
        } else {
          addonSettled()
        }
        return
      }
      if (!view?.template?.trim()) {
        templateMissingFromError.value = false
        error.value = ''
        previewURL.value = ''
        readinessMessage.value = ''
        void ensureTemplatesLoaded()
        return
      }
      templateMissingFromError.value = false
      const auth = await authorizeDevelopmentPreview(props.api.ctx, name)
      if (serial !== authSerial || unmounted || !props.active || props.projectName !== name || props.api.cluster !== cluster) return
      error.value = ''
      if (auth.ready && auth.previewURL) {
        previewURL.value = auth.previewURL
        readinessMessage.value = ''
        authRetryDelay = AUTH_RETRY_MS
        authRetryAttempts = 0
        frameKey.value++
      } else {
        previewURL.value = ''
        readinessMessage.value = auth.message || 'Development preview is starting…'
        if (auth.reason !== 'addon_no_browser_preview') {
          scheduleAuthRetry()
        }
      }
      return
    }

    const [viewRes, authRes] = await Promise.allSettled([
      getProjectView(props.api.ctx, name),
      authorizeDevelopmentPreview(props.api.ctx, name),
    ])
    if (serial !== authSerial || unmounted || !props.active || props.projectName !== name || props.api.cluster !== cluster) return
    if (viewRes.status === 'fulfilled') {
      projectView.value = viewRes.value
      if (viewRes.value?.developmentAddon) {
        templateMissingFromError.value = false
        error.value = ''
        previewURL.value = ''
        readinessMessage.value = ''
        if (shouldPollDevelopmentAddon(viewRes.value.developmentAddon)) {
          scheduleAddonPoll(name)
        } else {
          addonSettled()
        }
        return
      }
      if (!viewRes.value?.template?.trim()) {
        templateMissingFromError.value = false
        error.value = ''
        previewURL.value = ''
        readinessMessage.value = ''
        void ensureTemplatesLoaded()
        return
      }
      templateMissingFromError.value = false
    }
    if (authRes.status === 'fulfilled') {
      error.value = ''
      if (authRes.value.ready && authRes.value.previewURL) {
        previewURL.value = authRes.value.previewURL
        readinessMessage.value = ''
        authRetryDelay = AUTH_RETRY_MS
        authRetryAttempts = 0
        frameKey.value++
      } else {
        previewURL.value = ''
        readinessMessage.value = authRes.value.message || 'Development preview is starting…'
        if (authRes.value.reason !== 'addon_no_browser_preview') {
          scheduleAuthRetry()
        }
      }
    } else {
      const msg = authRes.reason instanceof Error ? authRes.reason.message : 'Preview runtime unavailable.'
      if (isNoTemplateMessage(msg)) {
        templateMissingFromError.value = true
        error.value = ''
        previewURL.value = ''
        readinessMessage.value = ''
        void ensureTemplatesLoaded()
        return
      }
      error.value = msg
      if (!isTerminalAuthError(authRes.reason)) {
        scheduleAuthRetry()
      }
    }
  } catch (err) {
    if (serial !== authSerial || unmounted || !props.active || props.projectName !== name || props.api.cluster !== cluster) return
    error.value = err instanceof Error ? err.message : 'Preview runtime unavailable.'
    if (!isTerminalAuthError(err)) {
      scheduleAuthRetry()
    }
  } finally {
    if (serial === authSerial) {
      loading.value = false
      authorizing.value = false
    }
  }
}

async function handleRequestAddon(): Promise<void> {
  const name = props.projectName
  const cluster = props.api.cluster
  if (!name || requesting.value) return
  const seq = ++requestSeq
  clearAuthRetry()
  requesting.value = true
  requestError.value = ''
  try {
    const next = await requestDevelopmentAddon(props.api.ctx, name)
    if (seq !== requestSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    if (projectView.value) {
      projectView.value = { ...projectView.value, developmentAddon: next }
    }
    await refresh({ resetBackoff: true })
  } catch (err) {
    if (seq !== requestSeq || unmounted || props.projectName !== name || props.api.cluster !== cluster) return
    requestError.value = err instanceof Error ? err.message : 'Could not request the development add-on.'
  } finally {
    if (seq === requestSeq) requesting.value = false
  }
}

// ---- preview annotations ----------------------------------------------------------

const frameContainerRef = ref<HTMLElement | null>(null)
const frameRef = ref<HTMLIFrameElement | null>(null)
const bridgeState = ref<PreviewBridgeConnectionState>('disabled')
const annotating = ref(false)
const annotationDraft = ref<{
  selection: PreviewBridgeAnnotationSelection
  comment: string
  editingID?: string
  anchorRect?: PreviewBridgeAnnotationRect
} | null>(null)
const hoveredPin = ref<{ id: string; comment: string; label: string; x: number; y: number } | null>(null)
const annotationError = ref('')
const annotationInput = ref<HTMLTextAreaElement | null>(null)

function resetAnnotationUI(): void {
  annotationDraft.value = null
  hoveredPin.value = null
  annotationError.value = ''
  annotating.value = false
}

const annotationScope = computed(() => annotationKey(props.api.cluster, props.agentName, props.threadScope))
const allPendingAnnotations = computed(() => threadAnnotations(annotationScope.value).drafts)
const projectPendingCount = computed(() =>
  allPendingAnnotations.value.filter(draft => draft.annotation.projectName === props.projectName).length,
)
const annotationAvailable = computed(() =>
  Boolean(props.canAnnotate && props.agentName && props.threadScope && bridgeState.value === 'connected' && previewURL.value),
)
const annotateButtonTitle = computed(() => {
  if (props.assistantBusy) return 'Wait for the agent to finish before commenting'
  if (bridgeState.value !== 'connected' || !previewURL.value) return 'Commenting becomes available when the preview connects'
  return annotating.value ? 'Stop commenting' : 'Leave a comment on an element'
})

function anchoredPositionStyle(rect: PreviewBridgeAnnotationRect | undefined, width = 340, height = 130): Record<string, string> {
  if (!rect) return {}
  const box = frameContainerRef.value?.getBoundingClientRect()
  const maxWidth = box?.width || 640
  const maxHeight = box?.height || 480
  if (maxWidth < 400) return {}
  const margin = 12
  const left = Math.max(margin, Math.min(rect.x, maxWidth - width - margin))
  const below = rect.y + rect.height + 8
  const top = below + height <= maxHeight - margin ? below : Math.max(margin, rect.y - height - 8)
  return { left: `${Math.round(left)}px`, top: `${Math.round(top)}px`, right: 'auto', bottom: 'auto' }
}

const annotationDraftStyle = computed(() =>
  anchoredPositionStyle(annotationDraft.value?.anchorRect ?? annotationDraft.value?.selection.target.rect),
)

function handlePinHover(hover: PreviewBridgeAnnotationPinHover): void {
  if (!hover.active || annotationDraft.value) {
    if (!hover.active && hoveredPin.value?.id === hover.id) hoveredPin.value = null
    return
  }
  const match = allPendingAnnotations.value.find(draft => draft.annotation.id === hover.id)
  if (!match) {
    hoveredPin.value = null
    return
  }
  const box = frameContainerRef.value?.getBoundingClientRect()
  const maxWidth = box?.width || 640
  const maxHeight = box?.height || 480
  const x = Math.max(12, Math.min(hover.rect.x, maxWidth - 260))
  const y = Math.max(12, Math.min(hover.rect.y + hover.rect.height + 6, maxHeight - 84))
  hoveredPin.value = {
    id: match.annotation.id,
    comment: match.annotation.comment,
    label: annotationLabel(match.annotation),
    x: Math.round(x),
    y: Math.round(y),
  }
}

function handlePinSelect(selection: PreviewBridgeAnnotationPinSelection): void {
  hoveredPin.value = null
  annotationError.value = ''
  const match = allPendingAnnotations.value.find(draft => draft.annotation.id === selection.id)
  if (!match) return
  annotationDraft.value = {
    selection: {
      documentID: match.annotation.documentID,
      pagePath: selection.pagePath,
      viewport: selection.viewport,
      target: match.annotation.target,
      ...(match.annotation.anchor ? { anchor: match.annotation.anchor } : {}),
    },
    comment: match.annotation.comment,
    editingID: match.annotation.id,
    anchorRect: selection.rect,
  }
  void nextTick(() => annotationInput.value?.focus())
}

const bridge = new PreviewBridgeController({
  getFrame: () => frameRef.value,
  onState: (state) => {
    bridgeState.value = state
    if (state !== 'connected') {
      annotating.value = false
      hoveredPin.value = null
    }
  },
  onAnnotationMode: (active) => { annotating.value = active },
  onAnnotation: (selection) => {
    hoveredPin.value = null
    annotationError.value = ''
    annotationDraft.value = { selection, comment: '', anchorRect: selection.target.rect }
    void nextTick(() => annotationInput.value?.focus())
  },
  onAnnotationPinHover: handlePinHover,
  onAnnotationPinSelect: handlePinSelect,
})

watch([() => props.projectName, () => props.api.cluster], () => {
  requestSeq += 1
  requesting.value = false
  requestError.value = ''
  authSerial += 1
  clearAuthRetry()
  authRetryDelay = AUTH_RETRY_MS
  authRetryAttempts = 0
  loading.value = false
  authorizing.value = false
  error.value = ''
  previewURL.value = ''
  readinessMessage.value = ''
  projectView.value = null
  templateSeq += 1
  templateActionSeq += 1
  templates.value = []
  templatesLoading.value = false
  templatesLoadError.value = ''
  templateActionError.value = ''
  selectedTemplate.value = ''
  applyingTemplate.value = false
  detectingTemplate.value = false
  templateMissingFromError.value = false
  resetAnnotationUI()
  bridge.disconnect()
})

watch(frameKey, () => {
  resetAnnotationUI()
  bridge.disconnect()
})

watch([() => props.agentName, () => props.threadScope], () => {
  if (annotating.value) bridge.stopAnnotationMode()
  resetAnnotationUI()
})

function handleFrameLoad(): void {
  hoveredPin.value = null
  if (!props.canAnnotate || !previewURL.value) return
  void bridge.connect(props.projectName)
}

function toggleAnnotation(): void {
  annotationError.value = ''
  if (annotating.value) {
    bridge.stopAnnotationMode()
    return
  }
  if (allPendingAnnotations.value.length >= MAX_ANNOTATIONS) {
    annotationError.value = `A message carries at most ${MAX_ANNOTATIONS} comments. Send or remove some first.`
    return
  }
  annotationDraft.value = null
  if (!bridge.startAnnotationMode()) {
    annotationError.value = 'The preview is not ready for annotation. Reload it and try again.'
  }
}

function cancelAnnotation(): void {
  annotationDraft.value = null
}

async function saveAnnotation(): Promise<void> {
  const draft = annotationDraft.value
  const comment = draft?.comment.trim() ?? ''
  const scope = annotationScope.value
  const agent = props.agentName?.trim() || ''
  if (!draft || !comment || !scope || !agent) return
  if (draft.editingID) {
    setThreadAnnotations(scope, updateComment(threadAnnotations(scope), draft.editingID, comment))
    annotationDraft.value = null
    return
  }
  const project = props.projectName
  const sessionID = props.threadScope?.trim() || undefined
  const annotation = annotationFromSelection(draft.selection, comment, project)
  setThreadAnnotations(scope, addAnnotation(threadAnnotations(scope), annotation))
  annotationDraft.value = null
  bridge.stopAnnotationMode()
  const controller = beginAnnotationCapture(scope, annotation.id)
  try {
    const receipt = await props.api.captureAnnotation(agent, {
      projectName: project,
      annotationID: annotation.id,
      ...(sessionID ? { sessionID } : {}),
      pagePath: annotation.pagePath,
      viewport: annotation.viewport,
      target: { ...annotation.target },
    }, controller.signal)
    if (!hasThreadAnnotation(scope, annotation.id)) {
      if (sessionID) {
        void props.api.deleteAttachment(agent, sessionID, receipt.id).catch(() => {})
      }
      return
    }
    setThreadAnnotations(scope, captured(threadAnnotations(scope), annotation.id, { attachmentID: receipt.id, receipt }))
  } catch (err) {
    if (controller.signal.aborted || !hasThreadAnnotation(scope, annotation.id)) return
    const message = err instanceof Error ? err.message : 'The picture could not be taken.'
    setThreadAnnotations(scope, captured(threadAnnotations(scope), annotation.id, { error: message }))
  } finally {
    endAnnotationCapture(scope, annotation.id, controller)
  }
}

function deleteDraftAnnotation(): void {
  const editingID = annotationDraft.value?.editingID
  const scope = annotationScope.value
  const agent = props.agentName
  const session = props.threadScope
  if (!editingID || !scope) return
  annotationDraft.value = null
  removeDraftAnnotationAndCleanup(scope, editingID, (attachmentID) => {
    if (!agent || !session) return
    void props.api.deleteAttachment(agent, session, attachmentID).catch(() => {})
  })
}

// Keep numbered pins synced inside the iframe (filtering to this project while preserving global 1..N numbering).
watch([allPendingAnnotations, bridgeState, () => props.projectName], () => {
  if (bridgeState.value !== 'connected') return
  const pins = allPendingAnnotations.value
    .map((draft, index) => ({ draft, number: index + 1 }))
    .filter(({ draft }) => draft.annotation.projectName === props.projectName)
    .map(({ draft, number }) => ({
      id: draft.annotation.id,
      number,
      documentID: draft.annotation.documentID,
      pagePath: draft.annotation.pagePath,
      boundingRect: draft.annotation.target.rect ?? { x: 0, y: 0, width: 0, height: 0 },
      target: draft.annotation.target,
      ...(draft.annotation.anchor ? { anchor: draft.annotation.anchor } : {}),
    }))
  bridge.setAnnotationPins(pins)
}, { deep: true })

watch(previewURL, (next, prev) => {
  if (next !== prev) {
    resetAnnotationUI()
    if (!next) bridge.disconnect()
  }
})

watch([() => props.projectName, () => props.api.cluster, () => props.active, () => props.refreshTick], ([name, , active]) => {
  if (name && active) {
    void refresh({ resetBackoff: true })
  } else {
    authSerial += 1
    clearAuthRetry()
    loading.value = false
    authorizing.value = false
  }
}, { immediate: true })

watch(
  [previewURL, addonBound, loading, latestSHA],
  ([url, bound, isLoading, sha]) => {
    emit('status', { previewURL: url, loading: isLoading, ready: Boolean(url || bound), latestSHA: sha })
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  bridge.destroy()
  unmounted = true
  clearAuthRetry()
})
</script>

<template>
  <div class="agents-project-pane" :class="{ 'agents-project-pane--fullscreen': hideToolbar }">
    <div v-if="!hideToolbar" class="agents-project-toolbar agents-preview-toolbar">
      <div class="agents-preview-address">
        <code :title="isAddonProject ? developmentAddon?.displayName : (needsTemplate ? 'No runtime template' : (previewURL || `https://${projectName}-dev.railgrid.local`))">
          {{ isAddonProject ? developmentAddon?.displayName : (needsTemplate ? 'No runtime template' : (previewURL || `https://${projectName}-dev.railgrid.local`)) }}
        </code>
        <button
          v-if="latestSHA"
          type="button"
          class="agents-chip agents-chip--link"
          title="View commit checkpoints"
          @click="emit('open-tab', 'history')"
        >
          @{{ latestSHA }}
        </button>
      </div>
      <div class="agents-project-toolbar__controls">
        <button
          v-if="canAnnotate && !isAddonProject && !needsTemplate"
          type="button"
          class="agents-preview-annotate-btn k-icon-action"
          :class="{ 'is-annotating': annotating }"
          :disabled="!annotationAvailable || Boolean(assistantBusy)"
          :aria-pressed="annotating"
          :aria-label="annotating ? 'Stop commenting' : 'Leave a comment on preview'"
          :title="annotateButtonTitle"
          @click="toggleAnnotation"
        >
          <MousePointerClick :size="14" :stroke-width="1.75" aria-hidden="true" />
          <span v-if="projectPendingCount > 0" class="agents-preview-annotate-btn__count" aria-hidden="true">{{ projectPendingCount }}</span>
        </button>
        <div v-if="!isAddonProject" class="agents-preview-viewport" role="group" aria-label="Preview viewport">
          <button
            type="button"
            class="agents-preview-viewport__btn"
            :class="{ 'is-active': viewport === 'desktop' }"
            :aria-pressed="viewport === 'desktop'"
            title="Desktop preview"
            aria-label="Desktop preview"
            @click="viewport = 'desktop'"
          >
            <Monitor :size="14" :stroke-width="1.75" aria-hidden="true" />
          </button>
          <button
            type="button"
            class="agents-preview-viewport__btn"
            :class="{ 'is-active': viewport === 'mobile' }"
            :aria-pressed="viewport === 'mobile'"
            title="Mobile preview"
            aria-label="Mobile preview"
            @click="viewport = 'mobile'"
          >
            <Smartphone :size="14" :stroke-width="1.75" aria-hidden="true" />
          </button>
        </div>
        <button
          type="button"
          class="k-icon-action"
          :disabled="loading"
          title="Refresh preview"
          aria-label="Refresh preview"
          @click="refresh({ resetBackoff: true })"
        >
          <RefreshCw :size="14" :class="{ 'k-spin': loading }" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <a
          v-if="isAddonProject && addonBound && addonHref"
          :href="addonHref"
          class="k-icon-action"
          :title="`Open ${developmentAddon?.displayName}`"
          :aria-label="`Open ${developmentAddon?.displayName}`"
          @click="followAddonTarget(api.ctx, addonTarget, $event)"
        >
          <ExternalLink :size="14" :stroke-width="1.75" aria-hidden="true" />
        </a>
        <a
          v-else-if="previewURL"
          :href="previewURL"
          target="_blank"
          rel="noopener noreferrer"
          class="k-icon-action"
          title="Open preview in new tab"
          aria-label="Open preview in new tab"
        >
          <ExternalLink :size="14" :stroke-width="1.75" aria-hidden="true" />
        </a>
      </div>
    </div>

    <div
      class="agents-project-preview-stage"
      :class="!isAddonProject && viewport === 'mobile' ? 'is-mobile' : 'is-desktop'"
    >
      <div v-if="isAddonProject && developmentAddon" class="agents-addon-preview">
        <InlineNotification
          v-if="error"
          tone="warning"
          title="Could not refresh add-on status"
          :message="error"
          action-label="Retry"
          @action="refresh({ resetBackoff: true })"
        />
        <ProjectAddonCard
          :ctx="api.ctx"
          :addon="developmentAddon"
          :server="server"
          :template-name="projectView?.template"
          :loading="loading"
          :requesting="requesting"
          :request-error="requestError"
          @refresh="refresh({ resetBackoff: true })"
          @request-addon="handleRequestAddon"
        />
      </div>
      <div v-else-if="needsTemplate" class="agents-project-template-setup-wrap">
        <section class="agents-project-template-setup" aria-labelledby="agents-project-template-heading">
          <div class="agents-project-template-setup__head">
            <span class="agents-project-template-setup__icon" aria-hidden="true">
              <Layers :size="18" :stroke-width="1.75" />
            </span>
            <div>
              <h3 id="agents-project-template-heading">Choose a development template</h3>
              <p>Select a runtime template to start this project's live preview and development sandbox. Your existing files stay untouched.</p>
            </div>
          </div>

          <InlineNotification
            v-if="templatesLoadError"
            tone="error"
            :message="templatesLoadError"
            action-label="Retry"
            @action="ensureTemplatesLoaded(true)"
          />
          <InlineNotification
            v-if="templateActionError"
            tone="error"
            :message="templateActionError"
          />

          <div v-if="templatesLoading && !templates.length" class="agents-project-state">
            <Loader2 class="k-spin" :size="18" aria-hidden="true" />
            <span>Loading development templates…</span>
          </div>

          <div v-else-if="templates.length" class="agents-project-template-list" role="radiogroup" aria-label="Development templates">
            <label
              v-for="tmpl in orderedTemplates"
              :key="tmpl.name"
              class="agents-project-template-option"
              :class="{ 'is-selected': selectedTemplate === tmpl.name }"
            >
              <input
                v-model="selectedTemplate"
                type="radio"
                :name="`template-${projectName}`"
                :value="tmpl.name"
                :disabled="applyingTemplate || detectingTemplate"
              />
              <span class="agents-project-template-option__body">
                <span class="agents-project-template-option__title-row">
                  <span class="agents-project-template-option__name">{{ tmpl.displayName || tmpl.name }}</span>
                  <code class="agents-project-template-option__slug">{{ tmpl.name }}</code>
                </span>
                <span v-if="tmpl.description" class="agents-project-template-option__desc">{{ tmpl.description }}</span>
                <span v-if="templateCapabilitySummary(tmpl).length" class="agents-project-template-option__chips">
                  <span v-for="chip in templateCapabilitySummary(tmpl)" :key="chip" class="agents-chip">{{ chip }}</span>
                </span>
              </span>
            </label>
          </div>

          <div v-else-if="!templatesLoadError" class="muted agents-empty-inline">
            No development templates are available in this workspace.
          </div>

          <div class="agents-project-template-setup__actions">
            <button
              type="button"
              class="k-btn k-btn--primary"
              :disabled="!selectedTemplate || applyingTemplate || detectingTemplate"
              @click="applyTemplate"
            >
              <Loader2 v-if="applyingTemplate" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
              <Layers v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span>{{ applyingTemplate ? 'Applying…' : 'Apply template' }}</span>
            </button>
            <button
              type="button"
              class="k-btn k-btn--ghost"
              :disabled="applyingTemplate || detectingTemplate"
              @click="autoDetectTemplate"
            >
              <Loader2 v-if="detectingTemplate" class="k-spin" :size="14" :stroke-width="1.75" aria-hidden="true" />
              <Sparkles v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span>{{ detectingTemplate ? 'Detecting…' : 'Auto-detect from files' }}</span>
            </button>
            <button
              v-if="!hideToolbar"
              type="button"
              class="k-btn k-btn--ghost"
              :disabled="applyingTemplate || detectingTemplate"
              @click="emit('open-tab', 'code')"
            >
              Inspect code
            </button>
          </div>
        </section>
      </div>
      <div v-else-if="authorizing && !previewURL && !readinessMessage && !error" class="agents-project-state">
        <Loader2 class="k-spin" :size="20" aria-hidden="true" />
        <span>Authorizing development preview…</span>
      </div>
      <InlineNotification
        v-else-if="error"
        tone="warning"
        title="Preview runtime requires Infrastructure"
        :message="error"
        action-label="Retry preview"
        @action="refresh({ resetBackoff: true })"
      />
      <InlineNotification
        v-else-if="setupBlocker && !previewURL"
        tone="warning"
        title="Development sandbox needs attention"
        :message="setupBlocker"
        action-label="Check again"
        @action="refresh({ resetBackoff: true })"
      />
      <InlineNotification
        v-else-if="readinessMessage && !previewURL"
        tone="info"
        title="Preview is getting ready"
        :message="readinessMessage"
        action-label="Check again"
        @action="refresh({ resetBackoff: true })"
      />
      <div
        v-else-if="previewURL"
        ref="frameContainerRef"
        class="agents-preview-frame-wrap"
        :class="{ 'is-mobile': viewport === 'mobile' }"
      >
        <InlineNotification
          v-if="annotationError"
          class="agents-annotation-banner"
          tone="warning"
          :message="annotationError"
        />
        <iframe
          ref="frameRef"
          :key="`${projectName}:${frameKey}`"
          :src="previewURL"
          :title="`Preview for ${projectName}`"
          sandbox="allow-downloads allow-forms allow-modals allow-pointer-lock allow-popups allow-scripts allow-same-origin"
          referrerpolicy="no-referrer"
          class="agents-project-iframe"
          :class="{ 'is-mobile': viewport === 'mobile' }"
          @load="handleFrameLoad"
        />
        <div
          v-if="hoveredPin && !annotationDraft"
          class="agents-annotation-tooltip"
          :style="{ left: `${hoveredPin.x}px`, top: `${hoveredPin.y}px` }"
          role="tooltip"
        >
          <div class="agents-annotation-tooltip__label">{{ hoveredPin.label }}</div>
          <div class="agents-annotation-tooltip__comment">{{ hoveredPin.comment }}</div>
        </div>
        <form
          v-if="annotationDraft"
          class="agents-annotation-popover"
          :style="annotationDraftStyle"
          :aria-label="annotationDraft.editingID ? 'Edit comment' : 'Leave a comment'"
          @submit.prevent="saveAnnotation"
          @keydown.esc.prevent="cancelAnnotation"
        >
          <label for="agents-preview-annotation-note" class="sr-only">Leave a comment</label>
          <textarea
            id="agents-preview-annotation-note"
            ref="annotationInput"
            v-model="annotationDraft.comment"
            rows="2"
            :maxlength="MAX_ANNOTATION_COMMENT"
            class="k-input agents-annotation-popover__input"
            placeholder="Leave a comment"
            @keydown.enter.exact.prevent="saveAnnotation"
          />
          <div class="agents-annotation-popover__actions">
            <div class="agents-annotation-popover__actions-left">
              <button type="button" class="k-btn k-btn--ghost k-btn--sm" @click="cancelAnnotation">Cancel</button>
              <button
                v-if="annotationDraft.editingID"
                type="button"
                class="k-icon-action k-icon-action--quiet agents-annotation-popover__delete"
                aria-label="Delete comment"
                title="Delete comment"
                @click="deleteDraftAnnotation"
              >
                <Trash2 :size="13" :stroke-width="1.75" aria-hidden="true" />
              </button>
            </div>
            <button type="submit" class="k-btn k-btn--primary k-btn--sm" :disabled="!annotationDraft.comment.trim()">
              {{ annotationDraft.editingID ? 'Save' : 'Add Comment' }}
            </button>
          </div>
        </form>
      </div>
    </div>
  </div>
</template>
