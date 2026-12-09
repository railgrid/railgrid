<script setup lang="ts">
// The workbench's Preview tab: v1's development preview (toolbar, source
// provenance, sync, the authorized preview frame and its recovery states),
// with the development runtime's own controls the v2 verbs serve: its
// status, a restart, and its logs (development-status, restart-development,
// development-logs).
//
// Annotating the preview is v1's: the template's dev server injects the
// preview bridge into the app, which answers only the console's origin; the
// person picks an element, writes a note, and the annotation waits in the
// assistant composer (../annotations.ts) with the picture of the element the
// add-on takes (annotation-capture), for their next message.
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { AppWindow, ChevronRight, Loader2, MousePointerClick, RotateCcw, ScrollText, Square, Trash2 } from 'lucide-vue-next'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { api, type DevelopmentPreviewAuthorization } from '../api'
import DevelopmentPreviewToolbar from '../DevelopmentPreviewToolbar.vue'
import { errorText } from '../format'
import { developmentPreviewDisplayPhase, developmentPreviewShouldRefreshOnWake } from '../previewState'
import { appendLogText, developmentStatusSummary, type LogBuffer, emptyLogBuffer } from '../development'
import type { Project, ProjectSourceChange, RailgridContext } from '../types'
import {
  PreviewBridgeController,
  type PreviewBridgeAnnotationPinHover,
  type PreviewBridgeAnnotationPinSelection,
  type PreviewBridgeAnnotationRect,
  type PreviewBridgeAnnotationSelection,
  type PreviewBridgeConnectionState,
} from '../previewBridge'
import {
  addAnnotation, annotationFromSelection, annotationKey, annotationLabel, captured, MAX_ANNOTATION_COMMENT, MAX_ANNOTATIONS,
  projectAnnotations, removeAnnotation, setProjectAnnotations, updateComment,
} from '../annotations'

const props = defineProps<{ ctx: RailgridContext; project: Project; assistantBusy?: boolean; refreshRevision?: number }>()
const emit = defineEmits<{ refreshed: [project: Project] }>()

const AUTH_RETRY_MS = 2_000
const AUTH_RETRY_MAX_MS = 15_000
const FRAME_WAIT_MS = 20_000

const authorizing = ref(false)
const authorization = ref<DevelopmentPreviewAuthorization | null>(null)
const authorizationError = ref<string | null>(null)
const frameKey = ref(0)
const frameLoaded = ref(false)
const frameVisible = ref(false)
const frameWaitExceeded = ref(false)
const syncBusy = ref(false)
const syncStatus = ref<string | null>(null)
const syncError = ref<string | null>(null)
let authSerial = 0
let authRetryTimer: number | undefined
let authRetryDelay = AUTH_RETRY_MS
let frameWaitTimer: number | undefined
let unmounted = false

const previewURL = computed(() => (authorization.value?.ready ? authorization.value.previewURL ?? '' : ''))
const providerLabel = computed(() => {
  const devEnv = props.project.environments?.find(env => env.name === 'development' || env.mode === 'development') ?? props.project.environments?.[0]
  const provider = devEnv?.bindings?.find(binding => binding.provider)?.provider?.trim()
  return provider || props.project.template || 'App Studio'
})
const readinessMessage = computed(() => (authorization.value && !authorization.value.ready ? authorization.value.message || '' : ''))
const phase = computed(() => developmentPreviewDisplayPhase({
  previewURL: previewURL.value,
  authorizationError: authorizationError.value || '',
  documentState: frameVisible.value ? 'connected' : previewURL.value ? 'connecting' : 'disabled',
  frameVisible: frameVisible.value,
  recoveryExhausted: frameWaitExceeded.value,
  starting: authorizing.value || !!readinessMessage.value,
}))
const unavailableTitle = computed(() => (authorizing.value || readinessMessage.value ? 'Preview is getting ready' : 'Preview unavailable'))
const unavailableMessage = computed(() => {
  if (authorizing.value && !authorization.value) return 'Checking the development runtime.'
  if (!props.project.template) return 'Choose a runtime template in Project Settings to start the development instance.'
  return readinessMessage.value || 'Development instance is not ready.'
})

function clearAuthRetry() {
  window.clearTimeout(authRetryTimer)
  authRetryTimer = undefined
}

async function authorize(options: { force?: boolean } = {}) {
  clearAuthRetry()
  const serial = ++authSerial
  const name = props.project.name
  authorizing.value = true
  authorizationError.value = null
  try {
    const result = await api.authorizeDevelopmentPreview(props.ctx, name)
    if (serial !== authSerial || unmounted || name !== props.project.name) return
    const previous = previewURL.value
    authorization.value = result
    if (result.ready && result.previewURL) {
      authRetryDelay = AUTH_RETRY_MS
      if (result.previewURL !== previous || options.force) reloadFrame()
    } else {
      scheduleAuthRetry()
    }
  } catch (e) {
    if (serial !== authSerial || unmounted) return
    authorizationError.value = errorText(e, 'Could not authorize the development preview.')
    scheduleAuthRetry()
  } finally {
    if (serial === authSerial) authorizing.value = false
  }
}

function scheduleAuthRetry() {
  if (unmounted) return
  clearAuthRetry()
  authRetryTimer = window.setTimeout(() => { void authorize() }, authRetryDelay)
  authRetryDelay = Math.min(authRetryDelay * 2, AUTH_RETRY_MAX_MS)
}

function reloadFrame() {
  frameLoaded.value = false
  frameVisible.value = false
  frameWaitExceeded.value = false
  frameKey.value += 1
  window.clearTimeout(frameWaitTimer)
  frameWaitTimer = window.setTimeout(() => {
    if (!frameVisible.value) frameWaitExceeded.value = true
  }, FRAME_WAIT_MS)
}

function handleFrameLoad() {
  frameLoaded.value = true
  frameVisible.value = true
  frameWaitExceeded.value = false
  window.clearTimeout(frameWaitTimer)
  // Every document the frame loads is a new bridge to connect to.
  annotationDraft.value = null
  hoveredPin.value = null
  void bridge.connect(props.project.name)
}

// ---- annotating the preview -------------------------------------------------------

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
const annotationError = ref<string | null>(null)
const annotationInput = ref<HTMLTextAreaElement | null>(null)
const annotationScope = computed(() => annotationKey(props.ctx.cluster, props.project.name))
const pendingAnnotations = computed(() => projectAnnotations(annotationScope.value).drafts)
const annotationAvailable = computed(() => bridgeState.value === 'connected' && !!previewURL.value)

function anchoredPositionStyle(rect: PreviewBridgeAnnotationRect | undefined, width = 360, height = 210): Record<string, string> {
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

const annotationDraftStyle = computed(() => anchoredPositionStyle(annotationDraft.value?.anchorRect ?? annotationDraft.value?.selection.target.rect))

function handlePinHover(hover: PreviewBridgeAnnotationPinHover) {
  if (!hover.active || annotationDraft.value) {
    if (!hover.active && hoveredPin.value?.id === hover.id) hoveredPin.value = null
    return
  }
  const match = pendingAnnotations.value.find(draft => draft.annotation.id === hover.id)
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

function handlePinSelect(selection: PreviewBridgeAnnotationPinSelection) {
  hoveredPin.value = null
  annotationError.value = null
  const match = pendingAnnotations.value.find(draft => draft.annotation.id === selection.id)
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
    annotationError.value = null
    annotationDraft.value = { selection, comment: '', anchorRect: selection.target.rect }
    void nextTick(() => annotationInput.value?.focus())
  },
  onAnnotationPinHover: handlePinHover,
  onAnnotationPinSelect: handlePinSelect,
})

function toggleAnnotation() {
  annotationError.value = null
  if (annotating.value) {
    bridge.stopAnnotationMode()
    return
  }
  if (pendingAnnotations.value.length >= MAX_ANNOTATIONS) {
    annotationError.value = `A message carries at most ${MAX_ANNOTATIONS} annotations. Send or remove some first.`
    return
  }
  annotationDraft.value = null
  if (!bridge.startAnnotationMode()) annotationError.value = 'The preview is not ready for annotation. Reload it and try again.'
}

function cancelAnnotation() {
  annotationDraft.value = null
}

// saveAnnotation puts the annotation in the composer and has the add-on take
// the element's picture; the annotation goes without one if it cannot.
async function saveAnnotation() {
  const draft = annotationDraft.value
  const comment = draft?.comment.trim() ?? ''
  if (!draft || !comment) return
  const scope = annotationScope.value
  if (draft.editingID) {
    setProjectAnnotations(scope, updateComment(projectAnnotations(scope), draft.editingID, comment))
    annotationDraft.value = null
    return
  }
  const name = props.project.name
  const annotation = annotationFromSelection(draft.selection, comment)
  setProjectAnnotations(scope, addAnnotation(projectAnnotations(scope), annotation))
  annotationDraft.value = null
  bridge.stopAnnotationMode()
  try {
    const receipt = await api.captureAnnotation(props.ctx, name, {
      pagePath: annotation.pagePath, viewport: annotation.viewport, target: { ...annotation.target },
    })
    setProjectAnnotations(scope, captured(projectAnnotations(scope), annotation.id, { attachmentID: receipt.id }))
  } catch (e) {
    setProjectAnnotations(scope, captured(projectAnnotations(scope), annotation.id, { error: errorText(e, 'The picture could not be taken.') }))
  }
}

function deleteDraftAnnotation() {
  const editingID = annotationDraft.value?.editingID
  if (!editingID) return
  setProjectAnnotations(annotationScope.value, removeAnnotation(projectAnnotations(annotationScope.value), editingID))
  annotationDraft.value = null
}

// The bridge numbers the pending annotations on the page.
watch([pendingAnnotations, bridgeState], () => {
  if (bridgeState.value !== 'connected') return
  bridge.setAnnotationPins(pendingAnnotations.value.map((draft, index) => ({
    id: draft.annotation.id,
    number: index + 1,
    documentID: draft.annotation.documentID,
    pagePath: draft.annotation.pagePath,
    boundingRect: draft.annotation.target.rect ?? { x: 0, y: 0, width: 0, height: 0 },
    target: draft.annotation.target,
    ...(draft.annotation.anchor ? { anchor: draft.annotation.anchor } : {}),
  })))
}, { deep: true })

function retryPreview() {
  authRetryDelay = AUTH_RETRY_MS
  void authorize({ force: true })
}

function showUnverifiedPreview() {
  frameVisible.value = true
  frameWaitExceeded.value = false
}

async function syncPreview() {
  const name = props.project.name
  if (syncBusy.value) return
  syncBusy.value = true
  syncStatus.value = null
  syncError.value = null
  try {
    await api.syncDevelopment(props.ctx, name)
    const project = await api.getProject(props.ctx, name)
    if (unmounted || name !== props.project.name) return
    emit('refreshed', project)
    await authorize({ force: true })
    syncStatus.value = previewURL.value ? 'Synced and refreshed preview' : 'Synced. The preview will appear when the development instance is ready.'
  } catch (e) {
    syncError.value = errorText(e, 'Sync failed.')
  } finally {
    syncBusy.value = false
  }
}

async function openInBrowser() {
  await authorize({ force: true })
  if (previewURL.value) window.open(previewURL.value, '_blank', 'noopener')
}

function sourceChangeProducer(change: ProjectSourceChange): string {
  const threadID = change.threadID?.trim() || ''
  if (threadID) return `Thread ${threadID.slice(0, 8)}`
  const runID = change.runID?.trim() || ''
  return runID ? `Run ${runID.slice(0, 8)}` : 'Recorded source update'
}

// ---- the development runtime -----------------------------------------------------

const runtimeOpen = ref(false)
const runtimeStatus = ref<Record<string, unknown> | null>(null)
const runtimeStatusError = ref<string | null>(null)
const runtimeLoading = ref(false)
const restartBusy = ref(false)
const restartStatus = ref<string | null>(null)
const restartError = ref<string | null>(null)
const runtimeSummary = computed(() => developmentStatusSummary(runtimeStatus.value))
const logComponents = computed(() => {
  const fromTarget = Object.keys(authorization.value?.target?.Components ?? {})
  return [...new Set([...fromTarget, ...runtimeSummary.value.components])].sort()
})
const logsOpen = ref(false)
const logs = ref<LogBuffer>(emptyLogBuffer())
const logsError = ref<string | null>(null)
const logsStreaming = ref(false)
const logComponent = ref('')
const logsRef = ref<HTMLElement | null>(null)
let logsAbort: AbortController | null = null

async function loadRuntimeStatus() {
  runtimeLoading.value = true
  runtimeStatusError.value = null
  try {
    runtimeStatus.value = await api.getDevelopmentStatus(props.ctx, props.project.name)
  } catch (e) {
    runtimeStatusError.value = errorText(e, 'Could not read the development instance.')
  } finally {
    runtimeLoading.value = false
  }
}

async function restartRuntime() {
  if (restartBusy.value) return
  const confirmed = await confirmDialog({
    title: 'Restart the development instance?',
    message: 'Every development component restarts. Your workspace files and Git history are unchanged.',
    confirmLabel: 'Restart',
  })
  if (!confirmed) return
  restartBusy.value = true
  restartStatus.value = null
  restartError.value = null
  try {
    const result = await api.restartDevelopment(props.ctx, props.project.name)
    const count = Object.keys(result ?? {}).length
    restartStatus.value = count === 1 ? 'Restarted 1 component.' : `Restarted ${count} components.`
    void loadRuntimeStatus()
    retryPreview()
  } catch (e) {
    restartError.value = errorText(e, 'Restart failed.')
  } finally {
    restartBusy.value = false
  }
}

function stopLogs() {
  logsAbort?.abort()
  logsAbort = null
  logsStreaming.value = false
}

async function startLogs() {
  stopLogs()
  logs.value = emptyLogBuffer()
  logsError.value = null
  const controller = new AbortController()
  logsAbort = controller
  logsStreaming.value = true
  try {
    await api.streamDevelopmentLogs(props.ctx, props.project.name, logComponent.value, (text) => {
      if (controller.signal.aborted) return
      logs.value = appendLogText(logs.value, text)
      void nextTick(() => {
        const el = logsRef.value
        if (el && el.scrollHeight - el.scrollTop - el.clientHeight < 80) el.scrollTop = el.scrollHeight
      })
    }, controller.signal)
  } catch (e) {
    if (!controller.signal.aborted) logsError.value = errorText(e, 'The log stream failed.')
  } finally {
    if (logsAbort === controller) {
      logsStreaming.value = false
      logsAbort = null
    }
  }
}

watch(runtimeOpen, (open) => { if (open && !runtimeStatus.value) void loadRuntimeStatus() })
// The log picker's components are development-status's: read it with the
// logs when the runtime panel has not.
watch(logsOpen, (open) => {
  if (open) {
    if (!runtimeStatus.value && !runtimeLoading.value) void loadRuntimeStatus()
    void startLogs()
  } else stopLogs()
})

const pendingAutoSync = ref(false)
let autoSyncTimer: number | undefined

function clearAutoSync() {
  window.clearTimeout(autoSyncTimer)
  autoSyncTimer = undefined
}

watch(() => props.refreshRevision, (revision, previous) => {
  if (revision && revision !== previous && props.project.template) {
    pendingAutoSync.value = true
  }
})

watch([pendingAutoSync, () => Boolean(props.assistantBusy), () => props.project.template], ([pending, busy, template]) => {
  clearAutoSync()
  if (!pending || busy || !template || unmounted) return
  autoSyncTimer = window.setTimeout(() => {
    autoSyncTimer = undefined
    if (unmounted || props.assistantBusy || !props.project.template || syncBusy.value) return
    pendingAutoSync.value = false
    void syncPreview()
  }, 800)
})

function handleVisibilityChange() {
  if (document.visibilityState !== 'visible' || unmounted) return
  if (developmentPreviewShouldRefreshOnWake({
    previewURL: previewURL.value,
    authorizationError: authorizationError.value || '',
    documentState: bridgeState.value,
    frameVisible: frameVisible.value,
    recoveryExhausted: frameWaitExceeded.value,
    needsAuthorization: Boolean(props.project.template),
    authorizing: authorizing.value,
  })) {
    void authorize({ force: true })
  }
}

watch([() => props.project.name, () => props.project.uid, () => props.project.template] as const, () => {
  authorization.value = null
  runtimeStatus.value = null
  hoveredPin.value = null
  annotationDraft.value = null
  pendingAutoSync.value = false
  clearAutoSync()
  stopLogs()
  logsOpen.value = false
  void authorize({ force: true })
}, { immediate: true })

onMounted(() => {
  document.addEventListener('visibilitychange', handleVisibilityChange)
})

onBeforeUnmount(() => {
  bridge.destroy()
  unmounted = true
  clearAuthRetry()
  clearAutoSync()
  document.removeEventListener('visibilitychange', handleVisibilityChange)
  window.clearTimeout(frameWaitTimer)
  stopLogs()
})
</script>

<template>
  <div class="flex h-full min-h-[420px] flex-col">
    <DevelopmentPreviewToolbar
      :provider="providerLabel"
      :phase="phase"
      :annotation-mode="annotating"
      :annotation-available="annotationAvailable"
      :annotation-disabled="!annotationAvailable || !!props.assistantBusy"
      :sync-busy="syncBusy"
      :sync-disabled="syncBusy || !project.template || !!props.assistantBusy"
      :open-disabled="!previewURL"
      open-label="Open in browser"
      @annotate="toggleAnnotation"
      @sync="syncPreview"
      @open-browser="openInBrowser"
    />
    <details class="shrink-0 border-b border-border-subtle" :open="runtimeOpen" @toggle="runtimeOpen = ($event.target as HTMLDetailsElement).open">
      <summary class="flex cursor-pointer list-none items-center gap-2 px-3 py-1.5 text-[12px] text-text-secondary hover:text-text-primary">
        <ChevronRight class="h-3.5 w-3.5 shrink-0 transition-transform" :class="{ 'rotate-90': runtimeOpen }" :stroke-width="1.75" aria-hidden="true" />
        <span class="font-medium">Development runtime</span>
        <span class="truncate text-text-muted">{{ runtimeSummary.label }}</span>
      </summary>
      <div class="grid gap-2 px-3 pb-3">
        <div class="flex flex-wrap items-center gap-2">
          <StatusBadge :status="runtimeSummary.phase" :tone="runtimeSummary.tone" />
          <span v-if="runtimeLoading" class="inline-flex items-center gap-1 text-[11px] text-text-muted" role="status"><Loader2 class="h-3 w-3 animate-spin" :stroke-width="1.75" />Reading status…</span>
          <span v-for="message in runtimeSummary.messages" :key="message" class="text-[11px] text-text-secondary">{{ message }}</span>
          <div class="ml-auto flex flex-wrap gap-1">
            <button type="button" class="k-btn k-btn--ghost k-btn--sm" :disabled="runtimeLoading" @click="loadRuntimeStatus">Refresh</button>
            <button type="button" class="k-btn k-btn--ghost k-btn--sm" :disabled="restartBusy || !project.template" @click="restartRuntime">
              <Loader2 v-if="restartBusy" class="h-3.5 w-3.5 animate-spin" :stroke-width="1.75" aria-hidden="true" />
              <RotateCcw v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
              Restart
            </button>
            <button type="button" class="k-btn k-btn--ghost k-btn--sm" :aria-pressed="logsOpen" :disabled="!project.template" @click="logsOpen = !logsOpen">
              <ScrollText class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
              {{ logsOpen ? 'Hide logs' : 'Logs' }}
            </button>
          </div>
        </div>
        <p v-if="runtimeStatusError" class="text-[12px] text-danger" role="alert">{{ runtimeStatusError }}</p>
        <p v-if="restartError" class="text-[12px] text-danger" role="alert">{{ restartError }}</p>
        <p v-else-if="restartStatus" class="text-[12px] text-success" role="status">{{ restartStatus }}</p>
        <div v-if="logsOpen" class="grid gap-1.5">
          <div class="flex flex-wrap items-center gap-2 text-[11px] text-text-secondary">
            <label class="flex items-center gap-1.5">
              Component
              <select v-model="logComponent" class="k-input h-7 w-auto min-w-[8rem] py-0 text-[12px]" @change="startLogs">
                <option value="">Default</option>
                <option v-for="component in logComponents" :key="component" :value="component">{{ component }}</option>
              </select>
            </label>
            <span v-if="logsStreaming" class="inline-flex items-center gap-1" role="status"><span class="h-1.5 w-1.5 animate-pulse rounded-full bg-success" aria-hidden="true" />Streaming</span>
            <button v-if="logsStreaming" type="button" class="k-btn k-btn--ghost k-btn--sm" @click="stopLogs"><Square class="h-3 w-3" :stroke-width="1.75" />Stop</button>
            <button v-else type="button" class="k-btn k-btn--ghost k-btn--sm" @click="startLogs"><RotateCcw class="h-3 w-3" :stroke-width="1.75" />Reconnect</button>
          </div>
          <pre
            ref="logsRef"
            class="max-h-64 min-h-24 overflow-auto rounded-md border border-border-subtle bg-surface-overlay p-2 font-mono text-[11px] leading-4 text-text-secondary"
            aria-label="Development logs"
            aria-live="off"
          >{{ logs.text || (logsStreaming ? 'Waiting for log output…' : 'No log output.') }}</pre>
          <p v-if="logs.truncated" class="text-[11px] text-text-muted">Showing the most recent output.</p>
          <p v-if="logsError" class="text-[12px] text-danger" role="alert">{{ logsError }}</p>
        </div>
      </div>
    </details>
    <div
      v-if="project.lastSourceChange || project.lastPreviewCheckpoint"
      class="flex shrink-0 flex-wrap gap-x-4 gap-y-1 border-b border-border-subtle px-3 py-1.5 text-[11px] text-text-secondary"
      aria-label="Development source provenance"
    >
      <p v-if="project.lastSourceChange">
        <span class="font-medium text-text-secondary">Source change</span>
        · {{ sourceChangeProducer(project.lastSourceChange) }}
        · Revision {{ project.lastSourceChange.sourceRevision }}
      </p>
      <p v-if="project.lastPreviewCheckpoint">
        <span class="font-medium text-text-secondary">Preview checkpoint</span>
        · {{ sourceChangeProducer(project.lastPreviewCheckpoint) }}
        · Revision {{ project.lastPreviewCheckpoint.sourceRevision }}
      </p>
    </div>
    <div v-if="syncError || authorizationError" class="shrink-0 border-b border-danger/30 bg-danger-subtle px-3 py-2 text-[12px] text-danger" role="alert" aria-live="assertive" aria-atomic="true">
      {{ syncError || authorizationError }}
    </div>
    <div v-else-if="syncStatus" class="shrink-0 border-b border-success/30 bg-success-subtle px-3 py-2 text-[12px] text-success" role="status" aria-live="polite" aria-atomic="true">
      {{ syncStatus }}
    </div>
    <div v-if="annotationError" class="shrink-0 border-b border-danger/30 bg-danger-subtle px-3 py-2 text-[12px] text-danger" role="alert">
      {{ annotationError }}
    </div>
    <div v-else-if="annotating" class="flex shrink-0 items-center gap-2 border-b border-accent/30 bg-accent/10 px-3 py-1.5 text-[12px] text-text-primary" role="status">
      <MousePointerClick class="h-3.5 w-3.5 text-accent" :stroke-width="1.75" aria-hidden="true" />
      Click an element in the preview to annotate it. Press Escape to stop.
    </div>
    <div v-if="previewURL" ref="frameContainerRef" class="relative min-h-[360px] flex-1 overflow-hidden bg-surface">
      <iframe
        ref="frameRef"
        :key="frameKey"
        :src="previewURL"
        title="Development preview"
        sandbox="allow-downloads allow-forms allow-modals allow-pointer-lock allow-popups allow-scripts allow-same-origin"
        referrerpolicy="no-referrer"
        class="block h-full w-full border-0 bg-surface"
        :class="{ invisible: !frameVisible }"
        :inert="!frameVisible"
        @load="handleFrameLoad"
      />
      <div
        v-if="hoveredPin && !annotationDraft"
        class="pointer-events-none absolute z-10 max-w-[240px] rounded-md border border-border-default bg-surface-raised px-2.5 py-1.5 text-[11px] shadow-md"
        :style="{ left: `${hoveredPin.x}px`, top: `${hoveredPin.y}px` }"
        role="tooltip"
      >
        <div class="truncate font-medium text-text-secondary">{{ hoveredPin.label }}</div>
        <div class="mt-0.5 line-clamp-2 break-words text-text-primary">{{ hoveredPin.comment }}</div>
      </div>
      <form
        v-if="annotationDraft"
        class="absolute inset-x-3 bottom-3 z-10 grid gap-2 rounded-lg border border-border-default bg-surface-raised p-3 shadow-lg sm:left-auto sm:w-[360px]"
        :style="annotationDraftStyle"
        :aria-label="annotationDraft.editingID ? 'Edit annotation' : 'Annotate element'"
        @submit.prevent="saveAnnotation"
        @keydown.esc.prevent="cancelAnnotation"
      >
        <div class="flex min-w-0 items-center gap-1.5 text-[12px] text-text-secondary">
          <MousePointerClick class="h-3.5 w-3.5 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
          <span class="truncate font-medium">{{ annotationLabel({ target: annotationDraft.selection.target, pagePath: annotationDraft.selection.pagePath }) }}</span>
        </div>
        <label for="preview-annotation-note" class="sr-only">What should change here?</label>
        <textarea
          id="preview-annotation-note"
          ref="annotationInput"
          v-model="annotationDraft.comment"
          rows="3"
          :maxlength="MAX_ANNOTATION_COMMENT"
          class="k-input min-h-[72px] resize-y text-[16px] md:text-[13px]"
          placeholder="What should change here?"
          @keydown.enter.exact.prevent="saveAnnotation"
        />
        <div class="flex items-center justify-end gap-2">
          <button
            v-if="annotationDraft.editingID"
            type="button"
            class="k-btn k-btn--ghost k-btn--sm mr-auto text-danger hover:bg-danger-subtle"
            @click="deleteDraftAnnotation"
          >
            <Trash2 class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
            Delete
          </button>
          <button type="button" class="k-btn k-btn--ghost k-btn--sm" @click="cancelAnnotation">Cancel</button>
          <button type="submit" class="k-btn k-btn--primary k-btn--sm" :disabled="!annotationDraft.comment.trim()">{{ annotationDraft.editingID ? 'Save annotation' : 'Add to message' }}</button>
        </div>
      </form>
      <div v-if="!frameVisible && frameWaitExceeded" class="absolute inset-0 flex items-center justify-center bg-surface p-6 text-center">
        <div class="max-w-sm">
          <div role="status" aria-atomic="true">
            <div class="text-[13px] font-semibold text-text-primary">Preview is taking longer than expected</div>
            <div v-if="frameLoaded" class="mt-1 text-[12px] leading-5 text-text-muted">Show the loaded page to continue if sign-in is required.</div>
          </div>
          <div class="mt-3 flex flex-wrap justify-center gap-2">
            <button type="button" class="k-btn k-btn--ghost app-studio-touch-target" @click="retryPreview">Retry preview</button>
            <button type="button" class="k-btn k-btn--primary app-studio-touch-target" @click="showUnverifiedPreview">Show preview</button>
          </div>
        </div>
      </div>
      <div v-else-if="!frameVisible" class="absolute inset-0 flex items-center justify-center bg-surface p-6 text-center" role="status" aria-live="polite">
        <div class="flex items-center gap-2 text-[13px] text-text-secondary">
          <Loader2 class="k-spin h-4 w-4 text-accent" :stroke-width="1.75" aria-hidden="true" />
          Connecting to preview…
        </div>
      </div>
    </div>
    <div v-else class="flex min-h-[360px] flex-1 items-center justify-center bg-surface p-6 text-center">
      <div class="max-w-xs">
        <AppWindow class="mx-auto h-5 w-5 text-text-muted" :stroke-width="1.75" aria-hidden="true" />
        <div class="mt-3 text-[13px] font-semibold text-text-primary">{{ unavailableTitle }}</div>
        <div class="mt-1 text-[12px] leading-5 text-text-muted">{{ unavailableMessage }}</div>
        <button v-if="!authorizing && project.template" type="button" class="k-btn k-btn--ghost mt-3" @click="retryPreview">Check again</button>
      </div>
    </div>
  </div>
</template>
