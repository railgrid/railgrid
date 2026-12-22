<script setup lang="ts">
// Activity (v1's): the workspace's run history and the inbox of approvals and
// questions waiting on a person; with `agent`, one agent's runs and its
// requests, in the agent's Runs workbench tab. Runs are the Run objects;
// the inbox is every agent's `inbox` verb (store.inbox), answered with the
// engine's `respond` in the request's session.
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ArrowLeft, ChevronRight, CircleHelp, Inbox, Lock, MessageSquare, RefreshCw, ShieldCheck, X } from 'lucide-vue-next'
import { ApiError, R, RUN_AGENT_LABEL, type ApiClient } from '../api'
import { watchChanges } from '@portal/portalkit/watch'
import type { AppStore } from '../store'
import { fmtDuration, fmtTokens, fmtUSD, type InboxItem, type QuestionReply, type RunPhase } from '../types'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTimestamp from '@portal/portalkit/ResourceTimestamp.vue'
import FormSelect from '@portal/portalkit/FormSelect.vue'
import { useAnchoredPopover, usePopupHosting } from '@portal/portalkit/useAnchoredPopover'
import AIWorkbenchPane from '@portal/agentkit/AIWorkbenchPane.vue'
import type { ResourceRefreshMode } from '@portal/portalkit/page-state'
import type { TableFilterDefinition, TableFilterState } from '@portal/portalkit/table'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import Tabs from '@portal/portalkit/Tabs.vue'
import { toast } from '@portal/portalkit/toast'
import { confirmDialog } from '@portal/portalkit/confirm'
import { useAgentDOMID, useAuthorityGuard, useStoreRevision } from '../vue/runtime'
import type { ActivityTab, Route } from '../routes'
import AgentQuestionCard from '../components/AgentQuestionCard.vue'
import AgentApprovalCard from '../components/AgentApprovalCard.vue'
import AgentsWorkbenchSection from './AgentsWorkbenchSection.vue'
import { skippedQuestionResponse } from '../question-presentation'
import { inboxResolutionFailureMessage } from '../failure-presentation'
import { RUN_PREVIEW_CELL_CHARS, RUN_PREVIEW_DISCLOSURE_CHARS, RUN_PREVIEW_MAX_WIDTH, runPreview } from '../run-preview'
import { PHASES, inboxIsQuestion, phaseMeta, replyAnswer, requestArgs, requestQuestions, requestTool, runSummary, type RunSummary } from '../runs'

const props = withDefaults(defineProps<{
  store: AppStore
  api: ApiClient
  agent?: string
  activityTab?: ActivityTab
  workbench?: boolean
}>(), { agent: '' })
const isWorkbench = computed(() => props.workbench ?? Boolean(props.agent))

const emit = defineEmits<{ navigate: [route: Route, mode?: 'push' | 'replace'] }>()
const revision = useStoreRevision(() => props.store)
const domID = useAgentDOMID()
const { captureAuthority, authorityIsCurrent } = useAuthorityGuard(() => props.store, () => props.api)

type InboxDecision = 'approve' | 'deny' | 'answer'
const PAGE = 50
const RANGES = [
  { id: '24h', label: '24h', hours: 24 },
  { id: '7d', label: '7d', hours: 24 * 7 },
  { id: '30d', label: '30d', hours: 24 * 30 },
  { id: 'all', label: 'All', hours: 0 },
] as const

const section = ref<ActivityTab>(props.activityTab ?? 'runs')
watch(() => props.activityTab, tab => { section.value = tab ?? 'runs' })
const selectedInboxID = ref('')
const mobileQueue = ref(false)
const inboxQueue = ref<HTMLElement | null>(null)
const inboxDetail = ref<HTMLElement | null>(null)
const inboxEmpty = ref<HTMLElement | null>(null)
const runs = ref<RunSummary[]>([])
const loading = ref(false)
const error = ref<string | null>(null)
const loaded = ref(false)
const refreshMode = ref<ResourceRefreshMode>('foreground')
const refreshingInbox = ref(false)
const resolvingInbox = ref(new Map<string, InboxDecision>())
// bulkDismiss is the progress of a "Dismiss all" pass over the pending list;
// null when none is running. While it runs every per-item control is locked.
const bulkDismiss = ref<{ done: number; total: number } | null>(null)
const BULK_DISMISS_CONCURRENCY = 4
const tablePage = ref(1)
const tablePageSize = ref(PAGE)
const tableQuery = ref('')
const tableFilters = ref<TableFilterState>({ agent: '', class: '', phase: '', range: '' })
// The runs are followed by watch (followRuns): a Run created or changing
// phase reads the list again. Only while that watch is failing, or after a
// read failed, does the page poll: often while something is still running.
const LIVE_POLL_MS = 5_000
const IDLE_POLL_MS = 30_000
let pollTimer = 0
let stopRunsWatch: (() => void) | null = null
const runsWatchFailing = ref(false)

function followRuns(): void {
  stopRunsWatch?.()
  runsWatchFailing.value = false
  const api = props.api
  stopRunsWatch = watchChanges(api.ctx.fetch, [{
    cluster: api.ctx.cluster,
    ref: R.runs,
    ...(props.agent ? { labelSelector: `${RUN_AGENT_LABEL}=${props.agent}` } : {}),
  }], () => void reload('background'), {
    onError: failing => {
      runsWatchFailing.value = failing
      if (failing) schedulePoll()
      else void reload('background')
    },
  })
}
let requestGeneration = 0
let backgroundRefreshQueued = false

const pending = computed(() => {
  void revision.value
  return props.store.pendingInbox().filter(item => !props.agent || item.agentName === props.agent)
})
const selectedInboxIndex = computed(() => Math.max(0, pending.value.findIndex(item => item.id === selectedInboxID.value)))
const selectedInboxItem = computed(() => pending.value[selectedInboxIndex.value])
const inboxDetails = computed(() => props.agent ? pending.value : selectedInboxItem.value ? [selectedInboxItem.value] : [])

function selectInboxItem(id: string): void {
  selectedInboxID.value = id
  mobileQueue.value = false
  void nextTick(() => inboxDetail.value?.focus())
}

function showInboxQueue(): void {
  mobileQueue.value = true
  void nextTick(() => inboxQueue.value?.querySelector<HTMLElement>('[aria-current="true"]')?.focus())
}

function itemQuestions(item: InboxItem) {
  return inboxIsQuestion(item) ? requestQuestions(item.payload) : undefined
}

function inboxPreview(item: InboxItem): string {
  return itemQuestions(item)?.[0]?.prompt || item.prompt
}

const activityTabs = computed(() => [
  { id: 'runs', label: 'Run history' },
  { id: 'inbox', label: 'Inbox', icon: Inbox, count: pending.value.length },
])
const viewingInbox = computed(() => !props.agent && section.value === 'inbox')
function focusIsInInboxDetail(active: Element | null): boolean {
  return !!inboxDetail.value?.closest('.agents-inbox-detail')?.contains(active)
}

watch([viewingInbox, pending], ([showing, items], [, previous]) => {
  if (!showing) return
  const selectedID = selectedInboxID.value
  const selectionRemoved = !items.some(item => item.id === selectedID)
  const selectedIndex = previous?.findIndex(item => item.id === selectedID) ?? -1
  if (selectionRemoved) {
    selectedInboxID.value = items[Math.max(0, Math.min(selectedIndex, items.length - 1))]?.id ?? ''
  }

  const active = document.activeElement
  const focusedID = active instanceof HTMLElement && inboxQueue.value?.contains(active) ? active.dataset.inboxId : undefined
  const focusedIndex = focusedID ? previous?.findIndex(item => item.id === focusedID) ?? -1 : -1
  const rowRemoved = focusedIndex >= 0 && !items.some(item => item.id === focusedID)
  const detailRemoved = selectionRemoved && selectedIndex >= 0 && focusIsInInboxDetail(active)
  if (!rowRemoved && !detailRemoved) return

  void nextTick(() => {
    if (!viewingInbox.value || (document.activeElement !== active && document.activeElement !== document.body)) return
    const rows = inboxQueue.value?.querySelectorAll<HTMLButtonElement>('[data-inbox-id]')
    const nextRow = rows?.[Math.min(focusedIndex, rows.length - 1)]
    const target = (rowRemoved ? nextRow : inboxDetail.value) ?? inboxEmpty.value
    target?.focus()
  })
}, { immediate: true })

function selectActivityTab(id: string): void {
  if ((id !== 'inbox' && id !== 'runs') || id === section.value) return
  section.value = id
  emit('navigate', { kind: 'menu', menu: 'activity', activityTab: id })
}
function inboxKindLabel(item: InboxItem): string {
  if (item.kind === 'approval') return 'Approval'
  const count = itemQuestions(item)?.length ?? 0
  return count > 1 ? `${count} questions` : 'Question'
}
const inboxSlice = computed(() => {
  void revision.value
  return props.store.inbox
})
const agents = computed(() => {
  void revision.value
  return props.store.agents.data
})
const agentOptions = computed(() => {
  const names = new Set(agents.value.map(item => item.metadata.name))
  runs.value.forEach(run => { if (run.agent) names.add(run.agent) })
  return [...names]
    .sort((left, right) => left.localeCompare(right, undefined, { numeric: true, sensitivity: 'base' }))
    .map(name => ({ value: name, label: name }))
})
const classOptions = [
  { value: 'interactive', label: 'interactive' },
  { value: 'background', label: 'background' },
]
const phaseOptions = PHASES.map(phase => ({ value: phase, label: phaseMeta(phase).label }))
const triggerOptions = computed(() => [...new Set(runs.value.map(run => run.trigger).filter(Boolean))].sort().map(value => ({ value, label: value })))
const isAgentConsole = computed(() => Boolean(props.agent) && !isWorkbench.value)
const filters = computed<TableFilterDefinition[]>(() => {
  if (isAgentConsole.value) {
    return [
      { key: 'phase', label: 'Phase', allLabel: 'All phases', options: phaseOptions },
      { key: 'trigger', label: 'Trigger', allLabel: 'All triggers', options: triggerOptions.value },
    ]
  }
  return [
    ...(!props.agent ? [{
      key: 'agent',
      label: 'Agent',
      allLabel: 'All agents',
      options: agentOptions.value,
      control: 'combobox' as const,
      searchPlaceholder: 'Find agent…',
    }] : []),
    { key: 'trigger', label: 'Trigger', allLabel: 'All triggers', options: triggerOptions.value },
    { key: 'class', label: 'Class', allLabel: 'All classes', options: classOptions },
    { key: 'phase', label: 'Phase', allLabel: 'All phases', options: phaseOptions },
    {
      key: 'range',
      label: 'Range',
      allLabel: 'All time',
      options: RANGES.filter(candidate => candidate.id !== 'all').map(candidate => ({ value: candidate.id, label: candidate.label })),
    },
  ]
})
const classFilterOptions = computed(() => [{ value: '', label: 'All classes' }, ...classOptions])
const rangeFilterOptions = computed(() => [
  { value: '', label: 'All time' },
  ...RANGES.filter(candidate => candidate.id !== 'all').map(candidate => ({ value: candidate.id, label: candidate.label })),
])
const moreFilterCount = computed(() => (tableFilters.value.class ? 1 : 0) + (tableFilters.value.range ? 1 : 0))
const moreFiltersPopover = useAnchoredPopover({ width: 236, align: 'end', gap: 6 })
const moreFiltersOpen = moreFiltersPopover.open
const moreFiltersTrigger = moreFiltersPopover.triggerRef
const moreFiltersPanel = moreFiltersPopover.panelRef
const moreFiltersStyle = moreFiltersPopover.panelStyle
const { host: moreFiltersHost, reset: resetMoreFiltersHost } = usePopupHosting(moreFiltersTrigger)
const liveStatus = computed(() => {
  if (error.value) return { label: 'Error', dotClass: 'agents-live-pill__dot--error' }
  if (runsWatchFailing.value) return { label: 'Polling', dotClass: 'agents-live-pill__dot--warn' }
  return { label: 'Live', dotClass: '' }
})

function toggleMoreFilters(): void {
  if (moreFiltersOpen.value) {
    moreFiltersPopover.close({ restoreFocus: true })
    return
  }
  resetMoreFiltersHost()
  moreFiltersOpen.value = true
  void nextTick(() => {
    if (!moreFiltersOpen.value) return
    moreFiltersPanel.value?.querySelector<HTMLButtonElement>('button[aria-haspopup="listbox"]')?.focus()
  })
}

function setMoreFilter(key: 'class' | 'range', value: string): void {
  tableFilters.value = { ...tableFilters.value, [key]: value }
  tablePage.value = 1
}

function clearMoreFilters(): void {
  tableFilters.value = { ...tableFilters.value, class: '', range: '' }
  tablePage.value = 1
  void nextTick(() => {
    if (!moreFiltersOpen.value) return
    const firstControl = moreFiltersPanel.value?.querySelector<HTMLButtonElement>('button[aria-haspopup="listbox"]')
    ;(firstControl ?? moreFiltersTrigger.value)?.focus()
  })
}

function isInsideSelectPopup(target: EventTarget | null): boolean {
  return target instanceof Element && Boolean(target.closest('.k-form-select__portal'))
}

function onMoreFiltersDocumentPointerDown(event: PointerEvent): void {
  if (!moreFiltersOpen.value) return
  const target = event.target
  if (target instanceof Node && (moreFiltersTrigger.value?.contains(target) || moreFiltersPanel.value?.contains(target))) return
  if (isInsideSelectPopup(target)) return
  moreFiltersPopover.close()
}

function onMoreFiltersDocumentFocusIn(event: FocusEvent): void {
  if (!moreFiltersOpen.value) return
  const target = event.target
  if (target instanceof Node && (moreFiltersTrigger.value?.contains(target) || moreFiltersPanel.value?.contains(target))) return
  if (isInsideSelectPopup(target)) return
  moreFiltersPopover.close()
}

function onMoreFiltersKeydown(event: KeyboardEvent): void {
  if (!moreFiltersOpen.value || event.key !== 'Escape') return
  if (typeof document !== 'undefined' && document.querySelector('.k-form-select__portal')) return
  event.preventDefault()
  event.stopPropagation()
  moreFiltersPopover.close({ restoreFocus: true })
}

watch(isAgentConsole, active => {
  if (!active) moreFiltersPopover.close()
})

onMounted(() => {
  document.addEventListener('pointerdown', onMoreFiltersDocumentPointerDown, true)
  document.addEventListener('focusin', onMoreFiltersDocumentFocusIn, true)
  document.addEventListener('keydown', onMoreFiltersKeydown, true)
})
onBeforeUnmount(() => {
  document.removeEventListener('pointerdown', onMoreFiltersDocumentPointerDown, true)
  document.removeEventListener('focusin', onMoreFiltersDocumentFocusIn, true)
  document.removeEventListener('keydown', onMoreFiltersKeydown, true)
})
const columns = computed(() => {
  const primary = {
    key: 'input', label: props.agent ? 'Run' : 'Run / Agent', primary: true, maxWidth: RUN_PREVIEW_MAX_WIDTH,
    fullValue: (row: Record<string, unknown>) => props.agent ? String(row.fullInput) : `${row.fullInput} · ${row.agent}`,
  }
  const phase = { key: 'phase', label: 'Phase' }
  if (isWorkbench.value) return [{
    ...primary,
    isValueTruncated: (row: Record<string, unknown>) => row.input !== row.fullInput,
  }, phase]
  return [
    primary,
    phase,
    { key: 'trigger', label: 'Trigger / Class' },
    { key: 'duration', label: 'Duration', align: 'end' as const },
    { key: 'usage', label: 'Usage', align: 'end' as const },
    { key: 'when', label: 'Created', align: 'end' as const },
  ]
})
const searchKeys = ['id', 'agent', 'inputPreview', 'trigger', 'phase', 'class']
// A run's input can be a whole prompt. The row shows a bounded preview and
// discloses a longer cut on hover or focus; the run page has it in full.
const now = ref(Date.now())
let rangeClock = 0
const tableRows = computed(() => runs.value.map(run => ({
  ...run,
  input: runPreview(run.inputPreview, RUN_PREVIEW_CELL_CHARS) || '—',
  fullInput: runPreview(run.inputPreview, RUN_PREVIEW_DISCLOSURE_CHARS) || '—',
  when: run.createdAt,
  range: RANGES
    .filter(candidate => candidate.hours > 0 && isWithinRange(run.createdAt, candidate.hours))
    .map(candidate => candidate.id),
  run,
})))
const refreshingRuns = computed(() => loading.value && refreshMode.value === 'foreground')

async function refreshHeader(): Promise<void> {
  if (!viewingInbox.value) {
    if (!refreshingRuns.value) await reload('foreground')
    return
  }
  if (refreshingInbox.value) return
  const authority = captureAuthority()
  refreshingInbox.value = true
  try {
    await authority.store.refresh('inbox')
  } finally {
    if (authorityIsCurrent(authority)) refreshingInbox.value = false
  }
}

function isWithinRange(createdAt: string, hours: number): boolean {
  const created = Date.parse(createdAt)
  return Number.isFinite(created) && created >= now.value - hours * 3_600_000
}

// ranOnHarness marks only the rows that say so (a harness run records its
// harness settings); the badge makes the harness-backed rows findable.
function ranOnHarness(row: Record<string, unknown>): boolean {
  return (row.run as RunSummary).harness
}

function schedulePoll(): void {
  if (pollTimer) window.clearTimeout(pollTimer)
  pollTimer = 0
  if (stopRunsWatch && !runsWatchFailing && !error.value) return
  const live = runs.value.some(run => run.phase === 'Pending' || run.phase === 'Running' || run.phase === 'PendingApproval')
  pollTimer = window.setTimeout(() => {
    pollTimer = 0
    if (document.visibilityState === 'visible') void reload('background')
    else schedulePoll()
  }, live ? LIVE_POLL_MS : IDLE_POLL_MS)
}

async function reload(mode: 'foreground' | 'background' = 'foreground'): Promise<void> {
  now.value = Date.now()
  if (mode === 'background' && loading.value) {
    backgroundRefreshQueued = true
    return
  }
  refreshMode.value = mode
  loading.value = true
  const generation = ++requestGeneration
  const authority = captureAuthority()
  try {
    const result = await authority.api.listRuns(props.agent ? { agent: props.agent } : {})
    if (generation !== requestGeneration || !authorityIsCurrent(authority)) return
    runs.value = result.map(runSummary)
    error.value = null
    loaded.value = true
  } catch (cause) {
    if (generation === requestGeneration && authorityIsCurrent(authority)) error.value = (cause as Error).message
  } finally {
    if (generation === requestGeneration && authorityIsCurrent(authority)) {
      loading.value = false
      schedulePoll()
      if (backgroundRefreshQueued) {
        backgroundRefreshQueued = false
        void reload('background')
      }
    }
  }
}

// respondTo answers one request through the engine, in its session.
function respondTo(api: ApiClient, item: InboxItem, decision: InboxDecision, answer?: string) {
  return api.respond(item.agentName, decision === 'answer'
    ? { sessionID: item.sessionID, requestID: item.id, answer }
    : { sessionID: item.sessionID, requestID: item.id, approved: decision === 'approve' })
}

// resolve records the person's decision on a pending item. An approval takes
// a verdict; a question takes an answer, which resumes the run, or a
// dismissal (`deny`), which v2 sends as a refusal the turn sees.
async function resolve(item: InboxItem, decision: InboxDecision, response?: QuestionReply): Promise<void> {
  if (locked(item.id)) return
  const answer = decision === 'answer' ? replyAnswer(response) : ''
  if (decision === 'answer' && !answer) return
  const authority = captureAuthority()
  resolvingInbox.value = new Map(resolvingInbox.value).set(item.id, decision)
  try {
    await respondTo(authority.api, item, decision, answer)
    if (!authorityIsCurrent(authority)) return
    toast('ok', decision === 'answer' && response === skippedQuestionResponse ? 'Question skipped.' : resolutionToast(item, decision))
    await Promise.allSettled([authority.store.refresh('inbox'), reload('foreground')])
  } catch (cause) {
    if (authorityIsCurrent(authority)) {
      // The request can time out after the server has already accepted it.
      // Read both again before leaving the pending card as truth.
      toast('error', inboxResolutionFailureMessage(decision, cause instanceof ApiError ? cause.status : undefined))
      await Promise.allSettled([authority.store.refresh('inbox'), reload('background')])
    }
  } finally {
    if (authorityIsCurrent(authority)) {
      const next = new Map(resolvingInbox.value)
      next.delete(item.id)
      resolvingInbox.value = next
    }
  }
}

// locked reports whether an item's controls are unavailable: its own
// resolution is in flight, or a bulk pass owns the whole list.
function locked(id: string): boolean {
  return bulkDismiss.value !== null || resolvingInbox.value.has(id)
}

// dismissAll refuses every pending item, a few at a time: an approval is
// denied and the agent told no; a question is answered with nothing, which
// the turn sees as a refusal.
async function dismissAll(): Promise<void> {
  if (bulkDismiss.value) return
  const items = pending.value.filter(item => !resolvingInbox.value.has(item.id))
  if (!items.length) return
  const approvals = items.filter(item => item.kind === 'approval').length
  const questions = items.length - approvals
  const ok = await confirmDialog({
    title: `Dismiss all ${items.length} pending items?`,
    message: [
      approvals ? `${approvals} approval${approvals === 1 ? '' : 's'} will be denied and the agent told no.` : '',
      questions ? `${questions} question${questions === 1 ? '' : 's'} will be dismissed; the agent is told you did not answer.` : '',
    ].filter(Boolean).join('\n'),
    confirmLabel: 'Dismiss all',
    danger: true,
  })
  if (!ok) return
  const authority = captureAuthority()
  bulkDismiss.value = { done: 0, total: items.length }
  let failed = 0
  const queue = [...items]
  const worker = async (): Promise<void> => {
    for (let item = queue.shift(); item; item = queue.shift()) {
      try {
        if (item.kind === 'approval') await respondTo(authority.api, item, 'deny')
        else await respondTo(authority.api, item, 'answer', skippedQuestionResponse)
      } catch {
        failed += 1
      }
      if (!authorityIsCurrent(authority)) return
      bulkDismiss.value = { done: bulkDismiss.value!.done + 1, total: items.length }
    }
  }
  await Promise.all(Array.from({ length: Math.min(BULK_DISMISS_CONCURRENCY, items.length) }, worker))
  if (!authorityIsCurrent(authority)) return
  bulkDismiss.value = null
  const resolved = items.length - failed
  if (failed) toast('error', `Dismissed ${resolved} of ${items.length}; ${failed} could not be resolved. Refresh and try again.`)
  else toast('ok', `Dismissed ${resolved} item${resolved === 1 ? '' : 's'}.`)
  await Promise.allSettled([authority.store.refresh('inbox'), reload('foreground')])
}

function resolutionToast(item: InboxItem, decision: InboxDecision): string {
  if (decision === 'approve') return 'Approved — the run is resuming.'
  if (decision === 'answer') return 'Answered — the agent is resuming.'
  return item.kind === 'approval' ? 'Denied.' : 'Dismissed.'
}

// openRequest goes to the run a request holds up, else to the conversation
// it was asked in.
function openRequest(item: InboxItem): void {
  if (item.runID) emit('navigate', { kind: 'run', id: item.runID })
  else emit('navigate', { kind: 'agent', name: item.agentName, tab: 'chat', threadID: item.sessionID })
}

function openRun(row: Record<string, unknown>): void {
  if (props.agent) emit('navigate', { kind: 'agent', name: props.agent, tab: 'runs', runID: String(row.id) })
  else emit('navigate', { kind: 'run', id: String(row.id) })
}

function openSession(row: Record<string, unknown>): void {
  const run = row.run as RunSummary
  if (run.sessionID) emit('navigate', { kind: 'agent', name: run.agent, tab: 'chat', threadID: run.sessionID })
}

onMounted(() => {
  rangeClock = window.setInterval(() => { now.value = Date.now() }, 30_000)
  void props.store.ensure(['agents', 'inbox'])
  followRuns()
  void reload('foreground')
})
watch(() => [props.store, props.api, props.agent] as const, () => {
  moreFiltersPopover.close()
  requestGeneration += 1
  backgroundRefreshQueued = false
  if (pollTimer) window.clearTimeout(pollTimer)
  pollTimer = 0
  section.value = props.activityTab ?? 'runs'
  selectedInboxID.value = viewingInbox.value ? pending.value[0]?.id ?? '' : ''
  mobileQueue.value = false
  runs.value = []
  tablePage.value = 1
  tableQuery.value = ''
  tableFilters.value = { ...tableFilters.value, agent: '' }
  loaded.value = false
  loading.value = false
  error.value = null
  refreshMode.value = 'foreground'
  refreshingInbox.value = false
  resolvingInbox.value = new Map()
  bulkDismiss.value = null
  followRuns()
  void reload('foreground')
}, { flush: 'post' })
onBeforeUnmount(() => {
  window.clearInterval(rangeClock)
  if (pollTimer) window.clearTimeout(pollTimer)
  stopRunsWatch?.()
  stopRunsWatch = null
  requestGeneration += 1
})
</script>

<template>
  <component
    :is="isWorkbench ? AIWorkbenchPane : agent ? 'div' : ResourcePage"
    :class="isWorkbench ? 'agents-runs-pane' : agent ? 'agents-manage-stack' : 'agents-panel agents-activity-panel'"
    :title="isWorkbench ? 'Runs' : agent ? undefined : 'Activity'"
    :variant="isWorkbench || agent ? undefined : 'collection'"
    :subtitle="isWorkbench || agent ? undefined : 'Run history and requests for review.'"
    :description="isWorkbench ? 'Run history and actions waiting for your review.' : undefined"
  >
    <template v-if="!agent" #actions>
      <button
        class="k-btn k-btn--text agents-runs-refresh"
        type="button"
        :aria-label="viewingInbox ? 'Refresh inbox' : 'Refresh runs'"
        :aria-disabled="(viewingInbox ? refreshingInbox : refreshingRuns) || undefined"
        :aria-busy="(viewingInbox ? refreshingInbox : refreshingRuns) || undefined"
        @click="refreshHeader"
      >
        <RefreshCw :class="{ 'k-spin': viewingInbox ? refreshingInbox : refreshingRuns }" :stroke-width="1.75" aria-hidden="true" />
        {{ (viewingInbox ? refreshingInbox : refreshingRuns) ? 'Refreshing…' : 'Refresh' }}
      </button>
    </template>
    <Tabs v-if="!agent" class="agents-activity-tabs" variant="secondary" :tabs="activityTabs" :active="section" aria-label="Activity sections" @select="selectActivityTab" />
    <template v-if="agent || viewingInbox">
      <component
        :is="agent && !isWorkbench ? ResourceSectionCard : 'div'"
        v-if="viewingInbox || inboxSlice.error || pending.length"
        :eyebrow="agent && !isWorkbench ? 'Attention' : undefined"
        :title="agent && !isWorkbench ? (pending.length ? `Needs your attention (${pending.length})` : 'Pending requests') : undefined"
        :description="agent && !isWorkbench ? 'Actions from this agent waiting for your review.' : undefined"
      >
        <template v-if="agent && !isWorkbench && (pending.length > 1 || bulkDismiss)" #actions>
          <button
            class="k-btn k-btn--ghost secondary"
            type="button"
            :disabled="bulkDismiss !== null"
            :aria-busy="bulkDismiss !== null || undefined"
            @click="dismissAll"
          ><X :stroke-width="1.75" aria-hidden="true" /> {{ bulkDismiss ? `Dismissing ${bulkDismiss.done} of ${bulkDismiss.total}…` : 'Dismiss all' }}</button>
        </template>
      <div v-if="inboxSlice.error && !inboxSlice.hasSnapshot" class="agents-state agents-state-error" role="alert">
        <span>{{ inboxSlice.error }}</span>
        <button class="k-btn k-btn--ghost secondary" type="button" @click="store.refresh('inbox')">Retry</button>
      </div>
      <template v-else>
        <div v-if="inboxSlice.error" class="agents-state agents-state-error" role="status">
          <span>Showing the last loaded data. {{ inboxSlice.error }}</span>
          <button class="k-btn k-btn--ghost secondary" type="button" @click="store.refresh('inbox')">Retry</button>
        </div>
        <LoadingSkeleton v-if="viewingInbox && !inboxSlice.hasSnapshot && inboxSlice.loading" label="Loading inbox…" compact />
        <p v-else-if="viewingInbox && !pending.length" ref="inboxEmpty" class="agents-inbox-empty" tabindex="-1">You’re all caught up.</p>
        <section
          v-if="pending.length"
          class="agents-approvals"
          :class="{ 'agents-inbox-review': viewingInbox, 'agents-inbox-review--queue': viewingInbox && mobileQueue }"
          :aria-label="agent ? undefined : 'Pending requests'"
          :aria-labelledby="agent && isWorkbench ? domID('agent-run-attention-heading') : undefined"
        >
          <div v-if="viewingInbox" ref="inboxQueue" class="agents-inbox-queue">
            <ul class="agents-inbox-list">
              <li v-for="item in pending" :key="item.id">
                <button
                  class="agents-inbox-row"
                  type="button"
                  :data-inbox-id="item.id"
                  :aria-current="selectedInboxItem?.id === item.id ? 'true' : undefined"
                  @click="selectInboxItem(item.id)"
                >
                  <component :is="inboxIsQuestion(item) ? CircleHelp : ShieldCheck" :size="17" :stroke-width="1.75" aria-hidden="true" />
                  <span class="agents-inbox-row-copy">
                    <span class="agents-inbox-prompt">{{ inboxPreview(item) }}</span>
                    <span class="agents-inbox-meta">
                      {{ item.agentName }} · {{ inboxKindLabel(item) }}
                      <span v-if="item.visibility === 'private'" class="agents-inbox-private-badge" data-testid="inbox-private-badge">
                        <Lock :size="10" :stroke-width="2" aria-hidden="true" />
                        <span>Private</span>
                      </span>
                    </span>
                  </span>
                  <ChevronRight :size="14" aria-hidden="true" />
                </button>
                <span class="agents-inbox-meta"><ResourceTimestamp :value="item.createdAt" label="Request created" /></span>
              </li>
            </ul>
          </div>
          <div v-if="viewingInbox || isWorkbench" :class="viewingInbox ? 'agents-inbox-review-tools' : 'agents-inbox-legacy-detail'">
            <div v-if="isWorkbench || pending.length > 1 || bulkDismiss" class="agents-attention-head">
              <h3 v-if="isWorkbench" :id="domID('agent-run-attention-heading')" class="agents-attention-title">Needs your attention ({{ pending.length }})</h3>
              <button
                v-if="pending.length > 1 || bulkDismiss"
                class="k-btn k-btn--ghost secondary agents-attention-dismiss-all"
                type="button"
                :disabled="bulkDismiss !== null"
                :aria-busy="bulkDismiss !== null || undefined"
                @click="dismissAll"
              ><X :stroke-width="1.75" aria-hidden="true" /> {{ bulkDismiss ? `Dismissing ${bulkDismiss.done} of ${bulkDismiss.total}…` : 'Dismiss all' }}</button>
            </div>
          </div>
          <div
            v-for="item in inboxDetails"
            :key="item.id"
            :class="viewingInbox ? 'agents-inbox-detail' : 'agents-question-inbox'"
          >
            <template v-if="viewingInbox">
              <div class="agents-inbox-mobile-nav">
                <button class="k-btn k-btn--ghost secondary" type="button" @click="showInboxQueue">
                  <ArrowLeft :size="16" aria-hidden="true" /> All requests
                </button>
                <span class="agents-inbox-meta">Request {{ selectedInboxIndex + 1 }} of {{ pending.length }}</span>
              </div>
              <div :ref="el => inboxDetail = el as HTMLElement | null" class="agents-inbox-detail-heading" tabindex="-1">
                <span class="agents-inbox-meta">
                  {{ item.agentName }} · {{ inboxKindLabel(item) }} · <ResourceTimestamp :value="item.createdAt" label="Request created" />
                  <span v-if="item.visibility === 'private'" class="agents-inbox-private-badge" data-testid="inbox-private-detail-badge">
                    <Lock :size="10" :stroke-width="2" aria-hidden="true" />
                    <span>Private thread</span>
                  </span>
                </span>
                <h2 v-if="!inboxIsQuestion(item) || !itemQuestions(item)?.length">{{ item.prompt }}</h2>
              </div>
            </template>
            <div :class="viewingInbox ? 'agents-inbox-detail-content' : 'agents-inbox-legacy-detail'">
              <div class="agents-approval-body">
                <div v-if="!inboxIsQuestion(item) && !viewingInbox" class="agents-approval-prompt">{{ item.prompt }}</div>
                <div class="agents-approval-meta">
                  <template v-if="!viewingInbox">
                    <span class="k-badge k-badge--muted k-badge--label agents-badge">{{ item.agentName }}</span>
                    <span v-if="item.visibility === 'private'" class="agents-inbox-private-badge" data-testid="inbox-private-agent-badge">
                      <Lock :size="10" :stroke-width="2" aria-hidden="true" />
                      <span>Private</span>
                    </span>
                    <ResourceTimestamp :value="item.createdAt" label="Request created" />
                  </template>
                  <button v-if="item.runID" class="k-dashboard-action" type="button" @click="openRequest(item)">View run</button>
                  <button v-else class="k-dashboard-action" type="button" @click="openRequest(item)"><MessageSquare :size="13" :stroke-width="1.75" aria-hidden="true" /> Open conversation</button>
                </div>
              </div>
              <AgentApprovalCard
                v-if="item.kind === 'approval'"
                :heading-level="!viewingInbox && agent ? 4 : 3"
                :tool="requestTool(item.payload)"
                :args="requestArgs(item.payload)"
                :busy="resolvingInbox.get(item.id) === 'approve' ? 'approve' : resolvingInbox.get(item.id) === 'deny' ? 'deny' : undefined"
                :disabled="locked(item.id)"
                approve-label="Approve & resume"
                approve-busy-label="Approving & resuming…"
                @decide="resolve(item, $event)"
              />
              <AgentQuestionCard
                v-else
                :question-id="item.id"
                :prompt="item.prompt"
                :questions="itemQuestions(item)"
                :blocking="true"
                :busy="resolvingInbox.get(item.id) === 'answer'"
                :disabled="locked(item.id)"
                @answer="response => resolve(item, 'answer', response)"
              />
            </div>
          </div>
        </section>
      </template>
      </component>
    </template>

    <component
      :is="isWorkbench ? AgentsWorkbenchSection : agent ? ResourceSectionCard : 'div'"
      v-show="!viewingInbox"
      class="agents-activity-run-history"
      :eyebrow="agent && !isWorkbench ? 'Execution history' : undefined"
      :title="isWorkbench ? 'Run history' : agent ? 'Runs' : undefined"
      :description="agent && !isWorkbench ? 'Interactive and background runs recorded for this agent.' : undefined"
      :heading-id="agent ? domID('agent-run-history-heading') : undefined"
    >
      <template v-if="agent" #actions>
        <div v-if="isAgentConsole" class="agents-live-actions">
          <span class="agents-live-pill" role="status" aria-live="polite">
            <span class="agents-live-pill__dot" :class="liveStatus.dotClass" aria-hidden="true" />
            {{ liveStatus.label }}
          </span>
          <button
            class="k-btn k-btn--text agents-runs-refresh"
            type="button"
            aria-label="Refresh runs"
            :disabled="refreshingRuns"
            :aria-busy="refreshingRuns || undefined"
            @click="reload('foreground')"
          ><RefreshCw :size="14" :class="{ 'k-spin': refreshingRuns }" :stroke-width="1.75" aria-hidden="true" /> Refresh</button>
        </div>
        <button
          v-else
          class="k-btn k-btn--text agents-runs-refresh"
          type="button"
          aria-label="Refresh runs"
          :disabled="refreshingRuns"
          :aria-busy="refreshingRuns || undefined"
          @click="reload('foreground')"
        ><RefreshCw :class="{ 'k-spin': refreshingRuns }" :stroke-width="1.75" aria-hidden="true" /> {{ refreshingRuns ? 'Refreshing…' : 'Refresh runs' }}</button>
      </template>
      <ResourceTable
        :columns="columns"
        :rows="tableRows"
        aria-label="Runs"
        variant="queryable"
        :appearance="isWorkbench ? 'workbench' : undefined"
        row-key="id"
        :loaded="loaded"
        :loading="loading"
        :refresh-mode="refreshMode"
        :error="error"
        :stale="loaded && !!error"
        retryable
        searchable
        search-placeholder="Search runs…"
        :search-keys="searchKeys"
        :filters="filters"
        v-model:filter-values="tableFilters"
        pagination-mode="client"
        paginated
        v-model:page="tablePage"
        v-model:page-size="tablePageSize"
        v-model:query="tableQuery"
        :page-size-options="[25, 50, 100]"
        empty-text="No runs yet. Fire a schedule, a trigger or the run verb to see one here."
        filter-empty-text="No runs match these filters."
        :interactive="true"
        :row-aria-label="row => `Open run ${String(row.id)}`"
        @retry="reload('foreground')"
        @row-click="openRun"
      >
        <template v-if="isAgentConsole" #toolbar-end>
          <button
            ref="moreFiltersTrigger"
            type="button"
            class="agents-chip-toggle"
            :class="{ 'is-active': moreFilterCount > 0 || moreFiltersOpen }"
            :aria-expanded="moreFiltersOpen"
            aria-haspopup="dialog"
            @click="toggleMoreFilters"
          >
            More filters
            <span v-if="moreFilterCount > 0" class="agents-chip-toggle__count">{{ moreFilterCount }}</span>
          </button>
          <Teleport :to="moreFiltersHost">
            <div
              v-if="moreFiltersOpen"
              ref="moreFiltersPanel"
              class="agents-more-filters__panel k-menu"
              :style="moreFiltersStyle"
              role="dialog"
              aria-label="More run filters"
              @keydown="onMoreFiltersKeydown"
            >
              <div class="agents-more-filters__field">
                <span :id="domID('runs-filter-class-label')">Class</span>
                <FormSelect
                  :model-value="String(tableFilters.class || '')"
                  :options="classFilterOptions"
                  :labelledby="domID('runs-filter-class-label')"
                  @update:model-value="value => setMoreFilter('class', value)"
                />
              </div>
              <div class="agents-more-filters__field">
                <span :id="domID('runs-filter-range-label')">Range</span>
                <FormSelect
                  :model-value="String(tableFilters.range || '')"
                  :options="rangeFilterOptions"
                  :labelledby="domID('runs-filter-range-label')"
                  @update:model-value="value => setMoreFilter('range', value)"
                />
              </div>
              <button
                v-if="moreFilterCount > 0"
                type="button"
                class="k-btn k-btn--text k-btn--sm"
                @click="clearMoreFilters"
              >
                Clear filters
              </button>
            </div>
          </Teleport>
        </template>
        <template #input="{ row }">
          <strong class="agents-run-preview">{{ row.input }}</strong>
          <span v-if="isWorkbench" class="agents-run-compact-meta agents-run-secondary">
            <span>{{ row.trigger }} · {{ row.class }}</span>
            <span v-if="row.durationMS">{{ fmtDuration(Number(row.durationMS)) }}</span>
            <ResourceTimestamp :value="String(row.when)" label="Run started" />
            <span v-if="ranOnHarness(row)" class="k-badge k-badge--muted k-badge--label agents-badge" title="This run's turn ran on a coding harness on an edge machine.">harness</span>
          </span>
          <template v-else-if="!agent">
            <br><span class="agents-run-secondary">{{ row.agent }}<template v-if="row.sessionID"> · <a class="k-dashboard-action" href="#" @click.stop.prevent="openSession(row)">conversation</a></template></span>
          </template>
          <template v-else-if="row.sessionID">
            <br><span class="agents-run-secondary"><a class="k-dashboard-action" href="#" @click.stop.prevent="openSession(row)">Open conversation</a></span>
          </template>
        </template>
        <template #trigger="{ row }">
          <span class="agents-run-cell">
            <span><span class="mono">{{ row.trigger }}</span><span v-if="ranOnHarness(row)" class="k-badge k-badge--muted k-badge--label agents-badge" title="This run's turn ran on a coding harness on an edge machine.">harness</span></span>
            <span class="agents-run-secondary">{{ row.class }}</span>
          </span>
        </template>
        <template #phase="{ row }"><span :class="{ 'agents-run-compact-phase': isWorkbench }"><StatusBadge class="agents-phase" :class="`agents-phase-${phaseMeta(row.phase as RunPhase).cls}`" :status="phaseMeta(row.phase as RunPhase).label" :tone="phaseMeta(row.phase as RunPhase).tone" /></span></template>
        <template #duration="{ row }"><span class="muted">{{ row.durationMS ? fmtDuration(Number(row.durationMS)) : '—' }}</span></template>
        <template #usage="{ row }"><span class="agents-run-cell mono">{{ fmtTokens(Number(row.inputTokens) + Number(row.outputTokens)) }}<span class="agents-run-secondary">{{ fmtUSD(Number(row.usdMicros)) }}</span></span></template>
        <template #when="{ row }"><ResourceTimestamp :value="String(row.when)" label="Run started" /></template>
      </ResourceTable>
    </component>
  </component>
</template>
