<script setup lang="ts">
// One run (v1's RunDetail): the Run object for its phase, timings and usage,
// and its turn's trace (runs/{name}/trace) projected by chat/reducer.ts for
// the request, the answer, the tool calls and what waits on a person. A live
// run is followed with runs/{name}/wait, which answers as soon as it ends or
// parks; the retry, deadline, structured-result and callback conditions are
// shown beside it.
import ResourceTimestamp from '@portal/portalkit/ResourceTimestamp.vue'
import { computed, nextTick, onBeforeUnmount, onMounted, onUpdated, ref, watch } from 'vue'
import { ChevronDown, LoaderCircle, MessageSquare, RefreshCw, Wrench, X } from 'lucide-vue-next'
import { ApiError, R, type ApiClient } from '../api'
import RunLineage from '../components/RunLineage.vue'
import RunRepositoryResult from '../components/RunRepositoryResult.vue'
import { pathFor, type Route } from '../routes'
import type { AppStore } from '../store'
import type { ResourceRefreshMode } from '@portal/portalkit/refresh'
import { createWatchedRefreshTimer } from '@portal/portalkit/watchRefresh'
import AIActivityFeed from '@portal/agentkit/AIActivityFeed.vue'
import AIResourceReferences from '@portal/agentkit/AIResourceReferences.vue'
import AITurnProgress from '@portal/agentkit/AITurnProgress.vue'
import { citedObjectsFromItems, indexCitedObjects, type CitedResource, type RenderResourceCitationsOptions } from '@portal/agentkit/resourceCitations'
import { useResourceRouteCatalog } from '@portal/agentkit/useResourceRouteCatalog'
import { followAddonTarget } from '@portal/addons/addonLinks'
import AgentToolDetails from '../components/AgentToolDetails.vue'
import { toolCommand, toolCommandActivity, toolOutcome, toolOutcomeLabel } from '../toolExecution'
import type { AITurnProgressStatus } from '@portal/agentkit/conversation'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import CopyValue from '@portal/portalkit/CopyValue.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import { fmtDuration, fmtTokens, fmtUSD, prettyJSON, type QuestionReply, type Run, type RunPhase, type ToolCall } from '../types'
import type { AIActionStatus } from '@portal/agentkit/ai'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { toast } from '@portal/portalkit/toast'
import { useAgentsRuntime, useAuthorityGuard } from '../vue/runtime'
import AgentApprovalCard from '../components/AgentApprovalCard.vue'
import AgentQuestionCard from '../components/AgentQuestionCard.vue'
import { skippedQuestionResponse } from '../question-presentation'
import RunFailureNotice from '../components/RunFailureNotice.vue'
import type { FailureRecoveryTarget, RunFailurePhase } from '../failure-presentation'
import { inboxResolutionFailureMessage, redactTechnicalSecrets, sanitizeTechnicalDiagnostic, stripRetryAfter } from '../failure-presentation'
import { attachCodeCopy, attachMarkdownImages, createAttachmentImageHydrator, createRichMarkdownHydrator, renderAssistantReply, sanitizedMarkdown } from '../vue/chat'
import type { ChatState } from '../chat/reducer'
import { LIVE_PHASES, phaseMeta, replyAnswer, runChecks, runDisplayTitle, runSummary, shortSha, traceState, traceView, type RunStep, type RunSummary, type RunTraceView } from '../runs'

const props = withDefaults(defineProps<{
  store: AppStore
  api: ApiClient
  runId: string
  /** When set, this detail is rendered inside an agent's Runs workbench. */
  embeddedAgent?: string
}>(), { embeddedAgent: '' })

const emit = defineEmits<{ navigate: [route: Route, mode?: 'push' | 'replace'] }>()
const runtime = useAgentsRuntime()
const { captureAuthority, authorityIsCurrent } = useAuthorityGuard(() => props.store, () => props.api)
const root = ref<HTMLElement | null>(null)

// The run as one view: the object's summary and its trace.
type RunDetail = RunSummary & { object: Run; trace: RunTraceView; input?: string; output?: string; harnessSettings?: Run['spec']['harnessSettings']; delivered?: boolean }
const run = ref<RunDetail | null>(null)
let trace: ChatState | null = null
const traceVersion = ref(0)
let traceCursor = 0

watch(() => run.value?.phase === 'PendingApproval' ? run.value.trace.pending?.inboxID : undefined, async (current, previous) => {
  if (!previous || previous === current) return
  const focused = document.activeElement
  if (!(focused instanceof HTMLElement) || !root.value?.querySelector('.agents-run-state-message')?.contains(focused)) return
  const authority = captureAuthority()
  const runID = props.runId
  await nextTick()
  if (runID === props.runId && authorityIsCurrent(authority) && (document.activeElement === focused || document.activeElement === document.body)) {
    root.value?.querySelector<HTMLElement>('#agents-run-steps-heading')?.focus({ preventScroll: true })
  }
})
const error = ref<string | null>(null)
const traceError = ref<string | null>(null)
const loading = ref(false)
const refreshMode = ref<ResourceRefreshMode>('foreground')
const expanded = ref(new Set<string>())
const stepsExpanded = ref(true)
const stepsTouched = ref(false)
const touchedRows = new Set<string>()
const requestOpen = ref(false)
const redactedRequest = computed(() => redactTechnicalSecrets(run.value?.input ?? ''))
const requestPreviewText = computed(() => redactedRequest.value.replace(/\s+/g, ' ').trim())
const runTitle = computed(() => runDisplayTitle(run.value))
const wallDuration = computed(() => {
  const current = run.value
  const ms = current?.durationMS
  if (!current || ms == null || !Number.isFinite(ms) || ms < 0) return undefined
  if (ms === 0 && LIVE_PHASES.has(current.phase)) return undefined
  return fmtDuration(ms)
})
const workedDuration = computed(() => (run.value ? turnProgressDuration(run.value) : undefined))
const inspectorOpen = ref(true)
const technicalIdsOpen = ref(false)
const resolvingInboxID = ref('')
const resolvingDecision = ref<'approve' | 'deny' | 'answer' | ''>('')
const pending = computed(() => run.value?.phase === 'PendingApproval' ? run.value.trace.pending : undefined)
const pendingQuestion = computed(() => pending.value?.kind === 'question')
const cancellingRuns = ref(new Set<string>())
const now = ref(Date.now())
// A run waiting on a person does not change until somebody answers, which
// the wait verb answers at once: that one follows the Run by watch, and
// reads it again on a slow clock only while the watch is failing.
const livePoll = createWatchedRefreshTimer(() => { void load('background') }, () => 10_000, () => ({
  fetch: props.api.ctx.fetch,
  targets: [{ cluster: props.api.ctx.cluster, ref: R.runs, fieldSelector: `metadata.name=${props.runId}` }],
}))
// The wait while the run works: it returns when the run ends or parks, or
// after WAIT_SECONDS, and the page reads the run and its trace again.
const WAIT_SECONDS = 15
let waiter: AbortController | null = null
let tickHandle = 0
let requestGeneration = 0
let activeRead: { queued?: ResourceRefreshMode; promise?: Promise<void> } | null = null
// The trace is read in pages of the session's journal; a long one stops here
// and goes on at the next poll.
const TRACE_PAGES = 20
const TRACE_PAGE = 500

const isEmbedded = computed(() => Boolean(props.embeddedAgent))
const runAgentMismatch = computed(() => Boolean(run.value && isEmbedded.value && run.value.agent !== props.embeddedAgent))
const backRoute = computed<Route>(() => isEmbedded.value
  ? { kind: 'agent', name: props.embeddedAgent, tab: 'runs' }
  : { kind: 'menu', menu: 'activity', activityTab: 'runs' })
function hrefFor(route: Route): string {
  const base = (runtime?.ctx.value?.basePath ?? '').replace(/\/+$/, '')
  return `${base}/${pathFor(route)}`
}
const backHref = computed(() => hrefFor(backRoute.value))
const backLabel = computed(() => isEmbedded.value ? 'Runs' : 'Activity')
const globalRunHref = computed(() => hrefFor({ kind: 'run', id: run.value?.id || props.runId }))
const runFailurePhase = computed<RunFailurePhase | undefined>(() => {
  if (run.value?.phase === 'Failed') return 'failed'
  if (run.value?.phase === 'Aborted') return 'aborted'
  return undefined
})
const ranOnHarness = computed(() => !!run.value?.harness)
const checks = computed(() => run.value ? runChecks(run.value.object) : [])
const retryScheduled = computed(() => checks.value.find(check => check.status === 'Retry scheduled'))
const failureDiagnostic = computed(() => run.value?.message || run.value?.trace.error)

function stopLive(): void {
  livePoll.cancel()
  waiter?.abort()
  waiter = null
  if (tickHandle) window.clearInterval(tickHandle)
  tickHandle = 0
}

function syncLive(current: RunDetail | null): void {
  if (!current || !LIVE_PHASES.has(current.phase)) {
    stopLive()
    return
  }
  if (!tickHandle) tickHandle = window.setInterval(() => { now.value = Date.now() }, 1000)
  if (current.phase === 'PendingApproval') {
    waiter?.abort()
    waiter = null
    livePoll.schedule()
    return
  }
  livePoll.cancel()
  if (!waiter) void waitForRun()
}

async function waitForRun(): Promise<void> {
  const controller = new AbortController()
  waiter = controller
  const authority = captureAuthority()
  const id = props.runId
  try {
    await authority.api.waitRun(id, WAIT_SECONDS, controller.signal)
  } catch {
    // A failed wait is retried by the read below, after a pause.
    await new Promise(resolve => window.setTimeout(resolve, 3_000))
  }
  if (waiter !== controller || controller.signal.aborted || id !== props.runId || !authorityIsCurrent(authority)) return
  waiter = null
  void load('background')
}

async function readTrace(api: ApiClient, runID: string): Promise<ChatState | null> {
  let state = trace
  for (let page = 0; page < TRACE_PAGES; page++) {
    const next = await api.runTrace(runID, { after: traceCursor, limit: TRACE_PAGE })
    if (!next.sessionID) return state
    state = traceState(next, state ?? undefined)
    const advanced = (next.next ?? 0) > traceCursor
    traceCursor = Math.max(traceCursor, next.next ?? 0)
    // The journal is read to its end: a page that did not move the cursor
    // was the last.
    if (!advanced) break
  }
  return state
}

async function readRun(): Promise<void> {
  const requestedRunID = props.runId
  const generation = ++requestGeneration
  const authority = captureAuthority()
  try {
    const object = await authority.api.getRun(requestedRunID)
    let state = trace
    let failedTrace: string | null = null
    try {
      state = await readTrace(authority.api, requestedRunID)
    } catch (cause) {
      failedTrace = (cause as Error).message
    }
    if (generation !== requestGeneration || requestedRunID !== props.runId || !authorityIsCurrent(authority)) return
    trace = state
    traceVersion.value += 1
    traceError.value = failedTrace
    const summary = runSummary(object)
    const view = state ? traceView(state, object.status?.turn?.turnID) : { sessionID: '', steps: [] } as RunTraceView
    const next: RunDetail = {
      ...summary,
      object,
      trace: view,
      input: view.input || object.spec.inputPreview,
      output: object.status?.output || view.output,
      harnessSettings: object.spec.harnessSettings,
      delivered: object.status?.delivered,
    }
    if (!stepsTouched.value) stepsExpanded.value = next.phase !== 'Succeeded'
    const nextExpanded = new Set(expanded.value)
    for (const step of view.steps) {
      if (!touchedRows.has(step.id)) {
        if ((next.phase === 'Failed' || next.phase === 'Aborted') && stepClass(step, next.phase) === 'err') nextExpanded.add(step.id)
        else nextExpanded.delete(step.id)
      }
    }
    expanded.value = nextExpanded
    run.value = next
    error.value = null
  } catch (cause) {
    if (generation !== requestGeneration || requestedRunID !== props.runId || !authorityIsCurrent(authority)) return
    error.value = (cause as Error).message
  }
  if (generation === requestGeneration && requestedRunID === props.runId && authorityIsCurrent(authority)) {
    syncLive(run.value)
  }
}

function load(mode: ResourceRefreshMode = 'foreground'): Promise<void> {
  if (activeRead) {
    activeRead.queued = activeRead.queued === 'foreground' || mode === 'foreground' ? 'foreground' : 'background'
    if (mode === 'foreground') refreshMode.value = 'foreground'
    return activeRead.promise!
  }
  const cycle: { queued?: ResourceRefreshMode; promise?: Promise<void> } = {}
  activeRead = cycle
  loading.value = true
  refreshMode.value = mode
  cycle.promise = (async () => {
    try {
      do {
        cycle.queued = undefined
        await readRun()
        if (activeRead !== cycle) return
        if (cycle.queued) refreshMode.value = cycle.queued
      } while (cycle.queued)
    } finally {
      if (activeRead === cycle) {
        activeRead = null
        loading.value = false
      }
    }
  })()
  return cycle.promise
}

function refreshFromHeader(): void {
  if (loading.value && refreshMode.value === 'foreground') return
  void load('foreground')
}

function toggle(id: string): void {
  touchedRows.add(id)
  const next = new Set(expanded.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  expanded.value = next
}

async function cancel(): Promise<void> {
  const authority = captureAuthority()
  const id = props.runId
  if (cancellingRuns.value.has(id)) return
  cancellingRuns.value = new Set(cancellingRuns.value).add(id)
  try {
    await authority.api.cancelRun(id)
    if (!authorityIsCurrent(authority) || id !== props.runId) return
    toast('ok', 'Cancelling the run…')
    void load()
  } catch (cause) {
    if (authorityIsCurrent(authority) && id === props.runId) toast('error', `Cancel failed: ${(cause as Error).message}`)
  } finally {
    const next = new Set(cancellingRuns.value)
    next.delete(id)
    cancellingRuns.value = next
  }
}

// resolve answers what the run's turn waits on through the engine's respond
// verb, in the turn's session.
async function resolve(inboxID: string, decision: 'approve' | 'deny' | 'answer', response?: QuestionReply): Promise<void> {
  if (resolvingInboxID.value || !run.value) return
  const answer = decision === 'answer' ? replyAnswer(response) : ''
  if (decision === 'answer' && !answer) return
  const authority = captureAuthority()
  const id = props.runId
  const agent = run.value.agent
  const sessionID = run.value.trace.sessionID || run.value.sessionID || ''
  resolvingInboxID.value = inboxID
  resolvingDecision.value = decision
  try {
    await authority.api.respond(agent, decision === 'answer'
      ? { sessionID, requestID: inboxID, answer }
      : { sessionID, requestID: inboxID, approved: decision === 'approve' })
    if (!authorityIsCurrent(authority) || id !== props.runId) return
    toast('ok', decision === 'approve' ? 'Approved — the run is resuming.' : decision === 'answer' ? response === skippedQuestionResponse ? 'Question skipped — the run is resuming.' : 'Answered — the run is resuming.' : 'Denied.')
    await Promise.allSettled([authority.store.refresh('inbox'), load()])
  } catch (cause) {
    if (authorityIsCurrent(authority) && id === props.runId) {
      toast('error', inboxResolutionFailureMessage(decision, cause instanceof ApiError ? cause.status : undefined))
      await Promise.allSettled([authority.store.refresh('inbox'), load('background')])
    }
  } finally {
    if (authorityIsCurrent(authority) && id === props.runId && resolvingInboxID.value === inboxID) {
      resolvingInboxID.value = ''
      resolvingDecision.value = ''
    }
  }
}

const liveCtx = computed(() => runtime?.ctx.value ?? props.api.ctx)
const routeCatalog = useResourceRouteCatalog(() => liveCtx.value)
const runCitations = computed<RenderResourceCitationsOptions>(() => {
  traceVersion.value
  return {
    index: indexCitedObjects(trace ? citedObjectsFromItems(trace.items.values()) : []),
    catalog: routeCatalog.value,
    ctx: liveCtx.value,
  }
})
const renderedOutput = computed(() => {
  if (run.value?.output) return renderAssistantReply(run.value.output, runCitations.value)
  if (run.value?.message && !runFailurePhase.value) {
    return { html: sanitizedMarkdown(sanitizeTechnicalDiagnostic(run.value.message)), references: [] as CitedResource[] }
  }
  return { html: '', references: [] as CitedResource[] }
})

function openCitation(reference: CitedResource, event: MouseEvent): void {
  followAddonTarget(runCitations.value.ctx, reference.target, event)
}

function onOutputClick(event: MouseEvent): void {
  if (!(event.target instanceof Element)) return
  const link = event.target.closest<HTMLAnchorElement>('a[data-railgrid-citation]')
  const reference = link && renderedOutput.value.references.find(item => item.ref === link.dataset.railgridCitation)
  if (reference) openCitation(reference, event)
}

function stepClass(step: RunStep, phase: RunPhase | undefined = run.value?.phase): 'ok' | 'err' | 'wait' | 'unknown' | 'audit' {
  const receipt = toolOutcome(step)
  if (receipt?.kind === 'exit') return 'ok'
  if (receipt?.kind === 'unknown') return 'unknown'
  if (step.outcome === 'ok' || step.outcome === 'approved') return 'ok'
  if (step.outcome === 'error') return 'err'
  if (step.outcome === 'denied') return 'audit'
  if (step.outcome === 'pending') return phase && LIVE_PHASES.has(phase) ? 'wait' : 'unknown'
  return 'unknown'
}

function stepStatus(step: RunStep): AIActionStatus {
  if (step.outcome === 'ok' || step.outcome === 'approved') return 'succeeded'
  if (step.outcome === 'error') return 'failed'
  if (step.outcome === 'denied') return 'rejected'
  if (step.outcome === 'pending') return run.value && LIVE_PHASES.has(run.value.phase) ? 'running' : 'unknown'
  return 'unknown'
}

function stepStatusLabel(step: RunStep): string {
  switch (step.outcome) {
    case 'ok': return 'Completed'
    case 'error': return 'Failed'
    case 'approved': return 'Approved'
    case 'denied': return 'Denied'
    case 'pending': return run.value && LIVE_PHASES.has(run.value.phase) ? 'Running' : 'Did not finish'
  }
  return 'Unknown outcome'
}

function stepOutcome(step: RunStep, label: string): string {
  const parts = [label || step.outcome]
  if (step.durationMS) parts.push(fmtDuration(step.durationMS))
  return parts.join(' · ')
}

function stepDetailsID(step: RunStep): string {
  return `agents-run-step-details-${step.id}`
}

function stepsSummary(): string {
  const steps = run.value?.trace.steps ?? []
  if (!steps.length) return 'No tool calls'
  const nonzero = steps.filter(step => toolOutcome(step)?.exitCode).length
  const failed = steps.filter(step => step.outcome === 'error' && toolOutcome(step)?.kind !== 'exit').length
  const running = steps.filter(step => step.outcome === 'pending').length
  const denied = steps.filter(step => step.outcome === 'denied').length
  const status = running ? `${running} running`
    : failed ? `${failed} to review`
    : denied ? `${denied} denied` : ''
  const exits = nonzero ? `${nonzero} nonzero ${nonzero === 1 ? 'exit' : 'exits'}` : ''
  return [status, exits].filter(Boolean).join(' · ') || 'Completed'
}

function activityNeedsAttention(current: RunDetail): boolean {
  return current.phase === 'PendingApproval' || current.trace.steps.some(step => stepClass(step) === 'unknown')
}

function activityIsBusy(current: RunDetail): boolean {
  return (current.phase === 'Pending' || current.phase === 'Running') && !activityNeedsAttention(current)
}

function stepCommand(step: RunStep) {
  if (step.outcome !== 'ok' && step.outcome !== 'error') return undefined
  const tool: ToolCall = step.call ?? {
    id: step.id, name: step.tool, args: step.args, result: step.result,
    error: step.error, durationMS: step.durationMS, exitCode: step.exitCode, outcomeUnknown: step.outcomeUnknown, pending: false,
  }
  const command = toolCommand(tool)
  const outcome = toolOutcome(tool)
  if (!command && !outcome) return undefined
  const errorIsOutput = step.error && step.result?.startsWith(step.error.replace(/…\[truncated\]$/, ''))
  const diagnostic = tool.result && !errorIsOutput && step.error !== step.result ? sanitizeTechnicalDiagnostic(step.error) : ''
  const title = command && outcome?.kind !== 'unknown'
    ? toolCommandActivity(command, outcome ? 'succeeded' : stepStatus(step), stepStatusLabel(step)).title
    : command || step.tool
  return { title, tool, diagnostic, outcome }
}

const steps = computed(() => run.value?.trace.steps ?? [])
const stepsByID = computed(() => new Map(steps.value.map(step => [step.id, { step, command: stepCommand(step) }])))
const stepGroups = computed(() => [{
  key: 'steps', label: '',
  rows: steps.value.map((step, index) => {
    const command = stepsByID.value.get(step.id)?.command
    const outcome = command?.outcome
    const label = toolOutcomeLabel(outcome)
    return {
      id: step.id, title: command?.title ?? step.tool, target: `Step ${index + 1}`,
      status: outcome ? (outcome.kind === 'unknown' ? 'unknown' : 'succeeded') : stepStatus(step),
      statusLabel: label || stepStatusLabel(step), outcome: stepOutcome(step, label),
      attention: stepClass(step) === 'wait' || stepClass(step) === 'unknown',
      error: !outcome && stepClass(step) === 'err',
      busy: step.outcome === 'pending' && !!run.value && LIVE_PHASES.has(run.value.phase),
      expandable: Boolean(outcome || step.args || step.result || step.error), detailsId: stepDetailsID(step),
    }
  }),
}])

function toggleSteps(): void {
  stepsTouched.value = true
  stepsExpanded.value = !stepsExpanded.value
}

async function inspectFailedSteps(): Promise<void> {
  stepsTouched.value = true
  stepsExpanded.value = true
  const failed = steps.value.filter(step => step.outcome === 'error').map(step => step.id)
  failed.forEach(id => touchedRows.add(id))
  expanded.value = new Set([...expanded.value, ...failed])
  await nextTick()
  root.value?.querySelector<HTMLElement>('#agents-run-steps-heading')?.focus()
}

function toggleInspector(): void {
  inspectorOpen.value = !inspectorOpen.value
}

function turnProgressStatus(current: RunDetail): AITurnProgressStatus {
  if (cancellingRuns.value.has(current.id)) return 'stopping'
  const states: Record<RunPhase, AITurnProgressStatus> = {
    Pending: 'pending', Running: 'running', PendingApproval: 'waiting',
    Succeeded: 'completed', Failed: 'failed', Aborted: 'aborted',
  }
  return states[current.phase] || 'pending'
}

function turnProgressDuration(current: RunDetail): string | undefined {
  // Worked duration is measured model and tool time, never a wall clock.
  if (current.workedDurationMS != null && Number.isFinite(current.workedDurationMS) && current.workedDurationMS >= 0) {
    return fmtDuration(current.workedDurationMS)
  }
  return undefined
}

function elapsed(current: RunDetail): string {
  return fmtDuration(Math.max(0, now.value - new Date(current.startedAt || current.createdAt).getTime()))
}

function navigateForFailure(_target: FailureRecoveryTarget): void {
  // Models are the ai add-on's; the agent's configuration says which one it
  // runs on and links there.
  const agentName = run.value?.agent || props.embeddedAgent
  if (agentName) emit('navigate', { kind: 'agent', name: agentName, tab: 'config' })
}

function openSession(current: RunDetail): void {
  const sessionID = current.trace.sessionID || current.sessionID
  if (sessionID) emit('navigate', { kind: 'agent', name: current.agent, tab: 'chat', threadID: sessionID })
}

const runScope = computed(() => [props.store, props.api, props.runId, props.embeddedAgent] as const)

function goBack(): void {
  emit('navigate', backRoute.value)
}

const runAttachmentAgent = computed(() => run.value?.agent || '')
const runAttachmentSessionID = computed(() => run.value?.trace.sessionID || run.value?.sessionID || '')
const loadRunAttachmentByID = computed(() => {
  const api = props.api
  const agentName = runAttachmentAgent.value
  const sid = runAttachmentSessionID.value
  if (!api || !agentName || !sid) return undefined
  return (id: string, signal: AbortSignal): Promise<Blob> => api.attachmentBytes(agentName, sid, id, signal)
})
let runMounted = false
const attachmentHydrator = createAttachmentImageHydrator({
  onImageReady: (target) => {
    if (runMounted) attachMarkdownImages(target)
  },
})
const richMarkdownHydrator = createRichMarkdownHydrator()

function syncRunOutputEnhancements(): void {
  void nextTick(() => {
    if (runMounted && root.value) {
      attachCodeCopy(root.value)
      attachmentHydrator.sync(root.value, loadRunAttachmentByID.value)
      attachMarkdownImages(root.value)
      richMarkdownHydrator.sync(root.value)
    }
  })
}

watch(loadRunAttachmentByID, syncRunOutputEnhancements)

onMounted(() => {
  runMounted = true
  syncRunOutputEnhancements()
  void load()
})
watch(runScope, () => {
  requestGeneration += 1
  activeRead = null
  trace = null
  traceVersion.value += 1
  traceCursor = 0
  resolvingInboxID.value = ''
  resolvingDecision.value = ''
  cancellingRuns.value = new Set()
  stopLive()
  run.value = null
  error.value = null
  traceError.value = null
  loading.value = false
  refreshMode.value = 'foreground'
  expanded.value = new Set()
  stepsExpanded.value = true
  stepsTouched.value = false
  touchedRows.clear()
  requestOpen.value = false
  inspectorOpen.value = true
  technicalIdsOpen.value = false
  void load()
}, { flush: 'post' })
onUpdated(syncRunOutputEnhancements)
onBeforeUnmount(() => {
  runMounted = false
  attachmentHydrator.dispose()
  richMarkdownHydrator.dispose()
  requestGeneration += 1
  activeRead = null
  stopLive()
  livePoll.stop()
})
</script>

<template>
  <div ref="root" class="agents-detail">
    <ResourceBackLink :href="backHref" @back="goBack">{{ backLabel }}</ResourceBackLink>
    <ResourcePage
      title="Run"
      kind="Run"
      :subtitle="runId"
      :loaded="!!run"
      :loading="loading"
      :refresh-mode="refreshMode"
      :error="error"
      :stale="!!run && !!error"
      retryable
      @retry="load('foreground')"
    >
      <template #header>
        <div class="k-resource-page__heading">
          <template v-if="isEmbedded">
            <h2 class="k-resource-page__title" tabindex="-1">{{ run && !runAgentMismatch ? runTitle : 'Run' }}</h2>
            <div class="k-resource-page__meta agents-run-heading-meta">
              <template v-if="run && !runAgentMismatch">
                <span class="k-resource-page__status">
                  <StatusBadge class="agents-phase" :class="`agents-phase-${phaseMeta(run.phase).cls}`" :status="pendingQuestion ? 'Needs input' : phaseMeta(run.phase).label" :tone="phaseMeta(run.phase).tone" />
                </span>
                <template v-if="run.startedAt || run.createdAt">
                  <span class="k-resource-page__separator" aria-hidden="true">·</span>
                  <ResourceTimestamp :value="run.startedAt || run.createdAt" label="Run started" />
                </template>
                <template v-if="wallDuration">
                  <span class="k-resource-page__separator" aria-hidden="true">·</span>
                  <span>{{ wallDuration }}</span>
                </template>
                <template v-else-if="LIVE_PHASES.has(run.phase)">
                  <span class="k-resource-page__separator" aria-hidden="true">·</span>
                  <span class="agents-elapsed"><LoaderCircle class="k-spin" :size="12" :stroke-width="1.75" aria-hidden="true" />{{ elapsed(run) }}</span>
                </template>
                <template v-if="run.usdMicros > 0">
                  <span class="k-resource-page__separator" aria-hidden="true">·</span>
                  <span>{{ fmtUSD(run.usdMicros) }}</span>
                </template>
              </template>
              <template v-else>
                <code class="agents-run-heading-id mono">{{ runId }}</code>
                <span class="k-resource-page__separator" aria-hidden="true">·</span>
                <span>Agent <code>{{ run?.agent || embeddedAgent }}</code></span>
              </template>
            </div>
          </template>
          <template v-else>
            <h1 class="k-resource-page__title" tabindex="-1">{{ runTitle }}</h1>
            <div class="k-resource-page__meta">
              <span class="k-resource-page__kind">Run</span>
              <template v-if="run">
                <span class="k-resource-page__separator" aria-hidden="true">·</span>
                <span class="k-resource-page__status">
                  <StatusBadge class="agents-phase" :class="`agents-phase-${phaseMeta(run.phase).cls}`" :status="pendingQuestion ? 'Needs input' : phaseMeta(run.phase).label" :tone="phaseMeta(run.phase).tone" />
                </span>
                <template v-if="run.agent">
                  <span class="k-resource-page__separator" aria-hidden="true">·</span>
                  <button class="k-dashboard-action agents-run-header-agent" type="button" @click="emit('navigate', { kind: 'agent', name: run.agent, tab: 'chat' })">{{ run.agent }}</button>
                </template>
                <template v-if="run.startedAt || run.createdAt">
                  <span class="k-resource-page__separator" aria-hidden="true">·</span>
                  <ResourceTimestamp :value="run.startedAt || run.createdAt" label="Run started" />
                </template>
                <template v-if="wallDuration">
                  <span class="k-resource-page__separator" aria-hidden="true">·</span>
                  <span>{{ wallDuration }}</span>
                </template>
                <template v-else-if="LIVE_PHASES.has(run.phase)">
                  <span class="k-resource-page__separator" aria-hidden="true">·</span>
                  <span class="agents-elapsed"><LoaderCircle class="k-spin" :size="12" :stroke-width="1.75" aria-hidden="true" />{{ elapsed(run) }}</span>
                </template>
                <template v-if="run.usdMicros > 0">
                  <span class="k-resource-page__separator" aria-hidden="true">·</span>
                  <span>{{ fmtUSD(run.usdMicros) }}</span>
                </template>
              </template>
            </div>
            <p v-if="!run" class="k-resource-page__subtitle">{{ runId }}</p>
          </template>
        </div>
        <div v-if="run && (!isEmbedded || !runAgentMismatch)" class="k-resource-page__header-side">
          <div class="k-resource-page__actions agents-detail-actions" role="group" aria-label="Run actions">
            <button v-if="run.trace.sessionID || run.sessionID" class="k-btn k-btn--ghost secondary" type="button" @click="openSession(run)"><MessageSquare :stroke-width="1.75" aria-hidden="true" /> Open conversation</button>
            <button v-if="LIVE_PHASES.has(run.phase)" class="k-btn k-btn--ghost secondary" type="button" :disabled="cancellingRuns.has(runId)" :aria-busy="cancellingRuns.has(runId) || undefined" @click="cancel"><X :stroke-width="1.75" aria-hidden="true" /> {{ cancellingRuns.has(runId) ? 'Cancelling…' : 'Cancel run' }}</button>
            <button class="k-btn k-btn--text" type="button" aria-label="Refresh run" :aria-disabled="loading && refreshMode === 'foreground' || undefined" :aria-busy="loading && refreshMode === 'foreground' || undefined" @click="refreshFromHeader"><RefreshCw :class="{ 'k-spin': loading && refreshMode === 'foreground' }" :stroke-width="1.75" aria-hidden="true" /> {{ loading && refreshMode === 'foreground' ? 'Refreshing…' : 'Refresh' }}</button>
          </div>
        </div>
      </template>
      <template v-if="run" #body>
        <div v-if="runAgentMismatch" class="k-card agents-state agents-run-mismatch" role="alert">
          <div>
            <h3>This run belongs to a different agent</h3>
            <p>Run <code>{{ run.id }}</code> belongs to agent <code>{{ run.agent }}</code>, but this Runs view is scoped to <code>{{ embeddedAgent }}</code>.</p>
            <a class="k-dashboard-action" :href="globalRunHref" @click.prevent="emit('navigate', { kind: 'run', id: run.id })">Open this run in Activity</a>
          </div>
        </div>
        <div v-else class="agents-run-layout" :class="{ 'is-inspector-collapsed': !inspectorOpen }">
          <div class="agents-run-main">
            <section
              v-if="runFailurePhase || pending"
              class="agents-run-state-message"
              aria-label="Run status"
            >
              <RunFailureNotice
                v-if="runFailurePhase"
                :phase="runFailurePhase"
                :diagnostic="failureDiagnostic"
                @recovery="navigateForFailure"
              />
              <!-- A question names no tool: it gets the question and a reply box. -->
              <AgentQuestionCard
                v-else-if="pendingQuestion && pending"
                :question-id="pending.inboxID"
                :prompt="pending.question"
                :questions="pending.questions"
                :busy="resolvingInboxID === pending.inboxID && resolvingDecision === 'answer'"
                :disabled="!!resolvingInboxID"
                @answer="response => resolve(pending!.inboxID, 'answer', response)"
              />
              <AgentApprovalCard
                v-else-if="pending"
                :tool="pending.tool"
                :args="pending.args"
                :busy="resolvingInboxID === pending.inboxID && (resolvingDecision === 'approve' || resolvingDecision === 'deny') ? resolvingDecision : undefined"
                :disabled="!!resolvingInboxID"
                approve-label="Approve & resume"
                approve-busy-label="Approving & resuming…"
                @decide="resolve(pending!.inboxID, $event)"
              />
            </section>
            <p v-if="traceError" class="agents-state agents-state-error" role="status">The run's trace could not be read: {{ traceError }}</p>
            <p v-if="retryScheduled" class="agents-composer-warning" role="status">
              <RefreshCw :size="14" :stroke-width="1.75" aria-hidden="true" />
              <span>The last attempt failed before anything ran; the run tries again. {{ stripRetryAfter(retryScheduled.message ?? '') }}</span>
            </p>
            <details v-if="run.input?.trim()" class="agents-run-request k-resource-technical" :open="requestOpen" @toggle="requestOpen = ($event.target as HTMLDetailsElement).open">
              <summary class="k-resource-technical__summary">
                <span class="k-resource-technical__summary-label agents-run-request-label">
                  <span>Original request</span>
                  <span v-if="!requestOpen" class="agents-run-request-preview">{{ requestPreviewText }}</span>
                </span>
                <ChevronDown class="k-resource-technical__chevron" :size="14" :stroke-width="1.75" aria-hidden="true" />
              </summary>
              <div class="k-resource-technical__body"><div class="agents-run-request-body" role="region" tabindex="0" aria-label="Original request">{{ redactedRequest }}</div></div>
            </details>
            <button v-if="runFailurePhase && steps.some(step => step.outcome === 'error')" class="k-dashboard-action agents-run-failure-link" type="button" @click="inspectFailedSteps">Review step diagnostics</button>
            <section v-if="!runFailurePhase" class="agents-run-output-message agents-run-section agents-run-card" aria-labelledby="agents-run-output-heading">
              <h2 id="agents-run-output-heading">{{ run.phase === 'Succeeded' ? 'Result' : 'Output' }}</h2>
              <template v-if="run.output || run.message">
                <div class="agents-body k-ai-prose" @click="onOutputClick" v-html="renderedOutput.html"></div>
                <AIResourceReferences v-if="renderedOutput.references.length" class="mt-2" :references="renderedOutput.references" @navigate="openCitation" />
              </template>
              <p v-else class="agents-hint">{{ run.phase === 'Succeeded' ? 'This run completed without recorded output.' : 'No output recorded yet.' }}</p>
            </section>
            <RunRepositoryResult v-if="run.object.spec.repository" :api="api" :run="run.object" />
            <section class="agents-run-activity" aria-labelledby="agents-run-steps-heading">
              <div class="agents-run-execution-heading">
                <h2 id="agents-run-steps-heading" tabindex="-1">Execution</h2>
                <AITurnProgress
                  v-if="steps.length || LIVE_PHASES.has(run.phase)"
                  :turn-id="run.id"
                  :status="turnProgressStatus(run)"
                  :duration="turnProgressDuration(run)"
                  :interrupted="run.phase === 'Aborted'"
                />
              </div>
              <AIActivityFeed
                v-if="steps.length"
                panel-id="agents-run-steps-panel"
                :groups="stepGroups"
                :count="steps.length"
                :summary="stepsSummary()"
                :expanded="stepsExpanded"
                :expanded-row-keys="[...expanded]"
                :busy="activityIsBusy(run)"
                :attention="activityNeedsAttention(run)"
                :error="steps.some(step => stepClass(step) === 'err')"
                label="step"
                @toggle="toggleSteps"
                @toggle-row="toggle"
              >
                <template #row-after-outcome="{ row }">
                  <ResourceTimestamp v-if="stepsByID.get(row.id)?.step.at" class="agents-step-timestamp" :value="stepsByID.get(row.id)?.step.at" label="Step recorded" />
                </template>
                <template #details="{ row }">
                  <template v-for="entry in [stepsByID.get(row.id)]" :key="row.id">
                    <template v-if="entry?.command">
                      <div v-if="entry.command.diagnostic" class="agents-kv"><span>Error</span><pre class="err">{{ entry.command.diagnostic }}</pre></div>
                      <AgentToolDetails :tool="entry.command.tool" :failed="entry.step.outcome === 'error'" />
                    </template>
                    <template v-else-if="entry">
                      <div v-if="entry.step.error && entry.step.error !== entry.step.result" class="agents-kv"><span>Error</span><pre class="err">{{ sanitizeTechnicalDiagnostic(entry.step.error) }}</pre></div>
                      <details v-if="entry.step.args || entry.step.result" class="k-resource-technical">
                        <summary class="k-resource-technical__summary">
                          <span class="k-resource-technical__summary-copy">
                            <span class="k-resource-technical__summary-label">{{ entry.step.args && entry.step.result ? 'Arguments and result' : entry.step.args ? 'Arguments' : 'Result' }}</span>
                            <span class="k-resource-technical__summary-context">{{ entry.step.args && entry.step.result ? 'Tool inputs and response' : entry.step.args ? 'Tool inputs' : 'Tool response' }}</span>
                          </span>
                          <ChevronDown class="k-resource-technical__chevron" :size="16" :stroke-width="1.75" aria-hidden="true" />
                        </summary>
                        <div class="k-resource-technical__body">
                          <div v-if="entry.step.args" class="agents-kv"><span>Arguments</span><pre>{{ prettyJSON(entry.step.args) }}</pre></div>
                          <div v-if="entry.step.result" class="agents-kv"><span>Result</span><pre>{{ prettyJSON(entry.step.result) }}</pre></div>
                        </div>
                      </details>
                    </template>
                  </template>
                </template>
              </AIActivityFeed>
              <p v-else class="agents-hint"><Wrench :stroke-width="1.75" aria-hidden="true" /> This run made no tool calls.</p>
            </section>

            <section v-if="runFailurePhase" class="agents-run-output-message agents-run-section agents-run-card" aria-labelledby="agents-run-output-heading">
              <h2 id="agents-run-output-heading">Partial output</h2>
              <template v-if="run.output">
                <div class="agents-body k-ai-prose" @click="onOutputClick" v-html="renderedOutput.html"></div>
                <AIResourceReferences v-if="renderedOutput.references.length" class="mt-2" :references="renderedOutput.references" @navigate="openCitation" />
              </template>
              <p v-else class="agents-hint">No partial output was recorded.</p>
            </section>
          </div>

          <aside class="agents-run-inspector" :class="{ 'is-collapsed': !inspectorOpen }" aria-label="Run details">
            <button
              class="agents-run-inspector-toggle"
              type="button"
              :aria-expanded="inspectorOpen"
              aria-controls="agents-run-inspector-panel"
              @click="toggleInspector"
            >
              <span>Run details</span><span class="muted">{{ inspectorOpen ? 'Hide' : 'Show' }}</span>
            </button>
            <div v-show="inspectorOpen" id="agents-run-inspector-panel" class="agents-run-inspector-panel">
              <section class="agents-run-inspector-section" aria-labelledby="agents-run-timing-heading">
                <h2 id="agents-run-timing-heading" class="agents-run-inspector-heading">Timing &amp; usage</h2>
                <div class="agents-runmeta">
                  <div class="agents-runmeta-cell">
                    <span class="agents-runmeta-k">Duration</span>
                    <span class="agents-runmeta-v">
                      <template v-if="wallDuration">
                        {{ wallDuration }}
                        <span
                          v-if="workedDuration && workedDuration !== wallDuration"
                          class="muted agents-runmeta-sub"
                          title="Time spent in model inference and tool execution"
                        >({{ workedDuration }} active)</span>
                      </template>
                      <template v-else-if="LIVE_PHASES.has(run.phase)">
                        <span class="agents-elapsed"><LoaderCircle class="k-spin" :size="13" :stroke-width="1.75" aria-hidden="true" />{{ elapsed(run) }}</span>
                        <span
                          v-if="workedDuration"
                          class="muted agents-runmeta-sub"
                          title="Time spent in model inference and tool execution"
                        >({{ workedDuration }} active)</span>
                      </template>
                      <span v-else-if="workedDuration" title="Time spent in model inference and tool execution">{{ workedDuration }} active</span>
                      <template v-else>—</template>
                    </span>
                  </div>
                  <div class="agents-runmeta-cell">
                    <span class="agents-runmeta-k">Usage</span>
                    <span class="agents-runmeta-v">{{ fmtTokens(run.inputTokens) }} in · {{ fmtTokens(run.outputTokens) }} out · {{ fmtUSD(run.usdMicros) }}</span>
                  </div>
                  <div class="agents-runmeta-cell">
                    <span class="agents-runmeta-k">Started</span>
                    <span class="agents-runmeta-v"><ResourceTimestamp :value="run.startedAt || run.createdAt" label="Run started" /></span>
                  </div>
                  <div v-if="run.finishedAt" class="agents-runmeta-cell">
                    <span class="agents-runmeta-k">Finished</span>
                    <span class="agents-runmeta-v"><ResourceTimestamp :value="run.finishedAt" label="Run finished" /></span>
                  </div>
                </div>
              </section>

              <section class="agents-run-inspector-section" aria-labelledby="agents-run-execution-meta-heading">
                <h2 id="agents-run-execution-meta-heading" class="agents-run-inspector-heading">Context</h2>
                <div class="agents-runmeta">
                  <div class="agents-runmeta-cell">
                    <span class="agents-runmeta-k">Trigger</span>
                    <span class="agents-runmeta-v">{{ run.trigger }} <span class="muted">({{ run.class }})</span></span>
                  </div>
                  <div v-if="run.harnessSettings" class="agents-runmeta-cell">
                    <span class="agents-runmeta-k">Model</span>
                    <span class="agents-runmeta-v">
                      <span :class="{ mono: !!run.harnessSettings.model?.trim() }">{{ run.harnessSettings.model?.trim() || 'Default' }}</span>
                      <span v-if="ranOnHarness" class="muted"> (harness)</span>
                    </span>
                  </div>
                  <div v-if="run.harnessSettings?.reasoningEffort?.trim()" class="agents-runmeta-cell">
                    <span class="agents-runmeta-k">Reasoning effort</span>
                    <span class="agents-runmeta-v">{{ run.harnessSettings.reasoningEffort.trim() }}</span>
                  </div>
                  <div v-if="run.object.spec.delivery?.kind" class="agents-runmeta-cell">
                    <span class="agents-runmeta-k">Delivery</span>
                    <span class="agents-runmeta-v">
                      {{ run.object.spec.delivery.kind }}<template v-if="run.object.spec.delivery.sourceName"> · {{ run.object.spec.delivery.sourceName }}</template>
                      <span v-if="run.delivered" class="muted"> (delivered)</span>
                    </span>
                  </div>
                  <div v-if="!run.object.spec.repository && run.object.status?.result?.commit" class="agents-runmeta-cell">
                    <span class="agents-runmeta-k">Commit</span>
                    <span class="agents-runmeta-v">
                      <CopyValue :value="run.object.status.result.commit" :display-value="shortSha(run.object.status.result.commit)" :scope="runScope" label="Copy commit SHA" tooltip="Copy full commit SHA" />
                    </span>
                  </div>
                </div>
              </section>

              <RunLineage :api="api" :run="run.object" @navigate="emit('navigate', $event)" />

              <section v-if="checks.length" class="agents-run-inspector-section" aria-labelledby="agents-run-checks-heading">
                <h2 id="agents-run-checks-heading" class="agents-run-inspector-heading">Checks</h2>
                <div class="agents-runmeta">
                  <div v-for="check in checks" :key="check.type" class="agents-runmeta-cell agents-run-check">
                    <span class="agents-runmeta-k">{{ check.title }}</span>
                    <span class="agents-runmeta-v">
                      <StatusBadge :status="check.status" :tone="check.tone" />
                      <span v-if="check.message" class="agents-run-check-message">{{ sanitizeTechnicalDiagnostic(check.message) }}</span>
                    </span>
                  </div>
                </div>
              </section>

              <details
                class="agents-run-inspector-details"
                :open="technicalIdsOpen"
                @toggle="technicalIdsOpen = ($event.target as HTMLDetailsElement).open"
              >
                <summary class="agents-run-inspector-details-summary">
                  <span>Technical IDs</span>
                  <ChevronDown class="agents-run-inspector-chevron" :size="14" :stroke-width="1.75" aria-hidden="true" />
                </summary>
                <div class="agents-run-inspector-details-body">
                  <div class="agents-runmeta">
                    <div class="agents-runmeta-cell">
                      <span class="agents-runmeta-k">Run ID</span>
                      <CopyValue class="agents-run-id" :value="run.id" :scope="runScope" label="Copy run ID" />
                    </div>
                    <div v-if="run.trace.sessionID || run.sessionID" class="agents-runmeta-cell">
                      <span class="agents-runmeta-k">Session</span>
                      <CopyValue :value="run.trace.sessionID || run.sessionID || ''" :scope="runScope" label="Copy session ID" />
                    </div>
                  </div>
                </div>
              </details>
            </div>
          </aside>
        </div>
      </template>
    </ResourcePage>
  </div>
</template>
