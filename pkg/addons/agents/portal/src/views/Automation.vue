<script setup lang="ts">
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import ResourceDeleteFailure from '@portal/portalkit/ResourceDeleteFailure.vue'
import { sameDeleteTarget, useTableDeletionFeedback } from '../vue/tableDeletion'
import { vFocusOnRecovery } from '../vue/noticeFocus'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ModalDialog from '@portal/portalkit/ModalDialog.vue'
import { containModalTab } from '@portal/portalkit/modal-focus'
import { trackAddon } from '@portal/portalkit/telemetry'

import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { CalendarClock, ChevronRight, Loader2, Plus, X } from 'lucide-vue-next'
import type { ApiClient } from '../api'
import { mutate } from '../mutate'
import { pathFor, type Route } from '../routes'
import type { AppStore } from '../store'
import {
  fmtTime,
  type Condition,
  type RunSessionSettings,
  type Schedule,
  type Trigger,
  type Webhook,
} from '../types'
import { isDeleting as objectDeleting, routeHref } from './hrefs'
import { confirmDialog } from '@portal/portalkit/confirm'
import ActionMenu, { type ActionMenuItem } from '@portal/portalkit/ActionMenu.vue'
import FormSelect from '@portal/portalkit/FormSelect.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTableExpandButton from '@portal/portalkit/ResourceTableExpandButton.vue'
import AutomationTimestampStatus from './AutomationTimestampStatus.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { toast } from '@portal/portalkit/toast'
import { followRun } from '../vue/followRun'
import { useAgentDOMID, useAgentsRuntime, useAuthorityGuard, useStoreRevision } from '../vue/runtime'
import AgentsWorkbenchSection from './AgentsWorkbenchSection.vue'
import ScheduleFormFields from '../components/ScheduleFormFields.vue'
import TriggerFilterTester from './TriggerFilterTester.vue'
import { deliveryOutcomeLabel } from './webhook-deliveries'
import { knownTimeZone, validDigestCron } from '../agent-digest-cron'
import { DEFAULT_SCHEDULE_CRON, detectLocalTimeZone, isIntlTimeZone, slugifyScheduleName } from '../schedule-builder'
import { parseScheduleInstant } from '../schedule-time'
import { agentReadiness } from '../readiness'

export type AutomationKind = 'schedule' | 'trigger'
type Automation = Schedule | Trigger

interface Meta {
  title: string
  one: string
  blurb: string
  empty: string
  whenHeader: string
  namePlaceholder: string
  taskPlaceholder: string
}

interface Draft {
  name: string
  type: string
  schedule: string
  runAt: string
  timeZone: string
  /** spec.webhookRef: the workspace Webhook this trigger routes from. */
  webhookRef: string
  /** Which layout the filter fields currently hold: the GitHub flavour (the
   *  structured event/action/repository fields) or the generic lines. It
   *  follows the selected webhook's spec.source; see the flavour watch. */
  github: boolean
  /** filter is the generic key=value editor; in GitHub mode it holds only the
   *  keys the structured fields below do not own (match, header.<name>). */
  filter: string
  /** The GitHub flavour's structured half of spec.filter — see GITHUB_EVENTS. */
  ghEvents: string[]
  ghOtherEvents: string
  ghActions: string
  ghRepos: string
  task: string
  channelRef: string
  sessionMode: 'none' | 'folder' | 'project'
  sessionFolder: string
  sessionProject: string
  sessionTitle: string
  suspend: boolean
}

const domID = useAgentDOMID()

const META: Record<AutomationKind, Meta> = {
  schedule: {
    title: 'Schedules',
    one: 'schedule',
    blurb: 'Recurring or one-shot tasks that run as this agent, in the background.',
    empty: 'No schedules yet.',
    whenHeader: 'When',
    namePlaceholder: 'daily-digest',
    taskPlaceholder: "Summarise today's open PRs and post to my channel.",
  },
  trigger: {
    title: 'Triggers',
    one: 'trigger',
    blurb: 'Events that wake this agent. Each trigger routes from a workspace webhook and fires when its filter matches.',
    empty: 'No triggers yet.',
    whenHeader: 'Webhook',
    namePlaceholder: 'on-issue',
    taskPlaceholder: 'Triage the incoming event.',
  },
}

const EMPTY: Draft = {
  name: '',
  type: 'cron',
  schedule: '',
  runAt: '',
  timeZone: '',
  webhookRef: '',
  github: false,
  filter: '',
  ghEvents: [],
  ghOtherEvents: '',
  ghActions: '',
  ghRepos: '',
  task: '',
  channelRef: '',
  sessionMode: 'none',
  sessionFolder: '',
  sessionProject: '',
  sessionTitle: '',
  suspend: false,
}

const editHeading = ref<HTMLElement | null>(null)
const props = withDefaults(defineProps<{
  store: AppStore
  api: ApiClient
  kind: AutomationKind
  agent: string
  workbench?: boolean
  /** Closes the teleported row menu when the retained workbench pane hides. */
  workbenchActive?: boolean
  createRoute?: boolean
  createModal?: boolean
  editName?: string
}>(), { createRoute: false, editName: '', workbenchActive: true })

const emit = defineEmits<{ navigate: [route: Route, mode?: 'push' | 'replace'] }>()
const hashFor = (route: Route): string => routeHref(props.api, route)
const runtime = useAgentsRuntime()
const revision = useStoreRevision(() => props.store)
const { captureAuthority, authorityIsCurrent } = useAuthorityGuard(() => props.store, () => props.api)
const deleteFeedback = useTableDeletionFeedback(() => props.store)
const editing = ref<string | null>(null)
const draft = reactive<Draft>({ ...EMPTY })
const scheduleHydrationKey = ref(0)
const scheduleValidationNonce = ref(0)
const scheduleFormID = domID('automation-schedule-form')
const nameError = ref('')
const timeZoneError = ref('')
const runAtError = ref('')
const cronError = ref('')
watch(() => draft.type, () => { timeZoneError.value = ''; runAtError.value = ''; cronError.value = '' }, { flush: 'sync' })
const filterError = ref('')
const webhookError = ref('')
const formError = ref('')
const formBusy = ref(false)
const actionBusy = ref('')
const formSurface = ref<HTMLElement | null>(null)
let modalOpener: HTMLElement | null = null

const meta = computed(() => META[props.kind])
const formRoute = computed(() => props.createRoute || !!props.editName)
const showCreateModal = computed(() => props.createRoute && props.createModal)
const createButtonSelector = computed(() => `[data-automation-create="${props.kind}"]`)
const automationRoute = computed<Route>(() => ({ kind: 'agent', name: props.agent, tab: 'automation' }))
const slice = computed(() => {
  void revision.value
  return { ...(props.kind === 'schedule' ? props.store.schedules : props.store.triggers) }
})
const rows = computed<Automation[]>(() => {
  void revision.value
  const all = props.kind === 'schedule' ? props.store.schedules.data : props.store.triggers.data
  return all.filter(row => row.spec.agentRef === props.agent)
})
// A run of an agent that is not ready would fail on its first step: Run now
// waits for it the way the chat composer does (readiness.ts).
const agentRunReadiness = computed(() => { void revision.value; return agentReadiness(props.store.agent(props.agent)) })
const runBlockedReason = computed(() => agentRunReadiness.value.ready ? '' : agentRunReadiness.value.line)
const currentEdit = computed(() => rows.value.find(row => row.metadata.name === props.editName))
const editingScheduleHasRun = computed(() => {
  if (props.kind !== 'schedule' || !editing.value || !currentEdit.value) return false
  const status = automationStatus(currentEdit.value)
  return Boolean(status?.lastRun || status?.lastRunName)
})
const webhookSlice = computed(() => {
  void revision.value
  return { ...props.store.webhooks }
})
const webhooks = computed<Webhook[]>(() => webhookSlice.value.data)
const selectedWebhook = computed(() => webhooks.value.find(webhook => webhook.metadata.name === draft.webhookRef))
// wantsGitHub is the flavour the selected webhook asks for. Until the
// webhooks have loaded it is unknown, and the draft keeps the layout it has.
const wantsGitHub = computed<boolean | null>(() => selectedWebhook.value ? selectedWebhook.value.spec.source === 'github' : null)
// liveFilter is the filter the form currently describes, for the tester: it
// re-evaluates as the lines and the GitHub fields change.
const liveFilter = computed(() => draftFilter())
const expandedStatus = ref<string | null>(null)
const createControl = ref<HTMLButtonElement | null>(null)
const statusOwner = domID(`automation-${props.kind}-status-owner`)
watch([() => props.kind, () => props.agent, () => props.store, () => props.api], () => {
  const focused = document.activeElement instanceof HTMLElement && document.activeElement.dataset.automationStatusOwner === statusOwner ? document.activeElement : null
  expandedStatus.value = null
  if (focused) void nextTick(() => {
    if ((document.activeElement === focused || (!focused.isConnected && document.activeElement === document.body)) && createControl.value && !createControl.value.disabled) createControl.value.focus()
  })
}, { flush: 'sync' })
const statusDetailsID = (name: string) => domID(`automation-${props.kind}-status-${name}`)

const tableRows = computed(() => rows.value.map(row => {
  const status = statusText(row)
  const summary = workbenchStatus(row, status)
  return {
    name: row.metadata.name,
    when: whenText(row),
    status,
    workbenchStatus: summary.label,
    workbenchTone: summary.tone,
    workbenchDetail: summary.detail,
    webhook: automationSpec(row).webhookRef,
    lastRun: automationStatus(row)?.lastRunName,
    actions: '',
    resource: row,
  }
}))
const columns = computed(() => {
  const actions = { key: 'actions', label: 'Actions', ariaLabel: 'Actions', align: 'end' as const }
  if (props.workbench) return [{ key: 'name', label: cap(meta.value.one), primary: true }, actions]
  return [
    { key: 'name', label: 'Name', primary: true },
    { key: 'when', label: meta.value.whenHeader },
    { key: 'status', label: 'Status' },
    actions,
  ]
})
const channels = computed(() => {
  void revision.value
  return props.store.agent(props.agent)?.spec?.channels || []
})
const SOURCE_LABEL: Record<string, string> = { webhook: 'generic', github: 'GitHub' }
// The Webhook select names each webhook and its sender, since the sender is
// what decides which filter fields the form offers. A webhookRef that names no
// loaded webhook (deleted, or a typo through another writer) stays selectable
// so an edit does not silently retarget the trigger.
const webhookOptions = computed(() => {
  const options = webhooks.value.map(webhook => ({
    value: webhook.metadata.name,
    label: `${webhook.spec.displayName ? `${webhook.spec.displayName} (${webhook.metadata.name})` : webhook.metadata.name} · ${SOURCE_LABEL[webhook.spec.source] ?? webhook.spec.source}`,
  }))
  if (draft.webhookRef && !options.some(option => option.value === draft.webhookRef)) {
    options.unshift({ value: draft.webhookRef, label: `${draft.webhookRef} · not found` })
  }
  return options
})

// GITHUB_EVENTS is the catalog the GitHub flavour offers as checkboxes: the
// X-GitHub-Event names a repository or organization webhook sends that an
// agent is usually asked to react to. Anything else goes in "other events".
const GITHUB_EVENTS: readonly { name: string; label: string; hint: string }[] = [
  { name: 'pull_request', label: 'Pull requests', hint: 'opened, synchronize, closed, …' },
  { name: 'pull_request_review', label: 'PR reviews', hint: 'a review is submitted or dismissed' },
  { name: 'pull_request_review_comment', label: 'PR review comments', hint: 'a comment on the diff' },
  { name: 'issues', label: 'Issues', hint: 'opened, labeled, closed, …' },
  { name: 'issue_comment', label: 'Issue & PR comments', hint: 'a comment on an issue or PR thread' },
  { name: 'push', label: 'Pushes', hint: 'commits or tags pushed' },
  { name: 'release', label: 'Releases', hint: 'published, created, …' },
  { name: 'workflow_run', label: 'Workflow runs', hint: 'an Actions workflow finishes' },
  { name: 'check_suite', label: 'Check suites', hint: 'CI checks complete' },
  { name: 'discussion', label: 'Discussions', hint: 'created, answered, …' },
]
const PRIMARY_GITHUB_EVENT_NAMES = new Set(['pull_request', 'push', 'issues', 'issue_comment', 'workflow_run'])
const showMoreGithubEvents = ref(false)
const advancedFiltersOpen = ref(false)
const eventChipGroupRef = ref<HTMLElement | null>(null)
const visibleGithubEvents = computed(() => showMoreGithubEvents.value
  ? GITHUB_EVENTS
  : GITHUB_EVENTS.filter(event => PRIMARY_GITHUB_EVENT_NAMES.has(event.name) || draft.ghEvents.includes(event.name)))
const hiddenGithubEventCount = computed(() => GITHUB_EVENTS.length - visibleGithubEvents.value.length)
const hasAdvancedTriggerFilters = computed(() => Boolean(
  draft.ghOtherEvents.trim() || draft.ghActions.trim() || draft.ghRepos.trim() || draft.filter.trim(),
))
watch([hasAdvancedTriggerFilters, () => Boolean(filterError.value)], ([hasFilters, hasErr]) => {
  if (hasFilters || hasErr) advancedFiltersOpen.value = true
}, { immediate: true })
function toggleMoreGithubEvents(): void {
  const collapsing = showMoreGithubEvents.value
  showMoreGithubEvents.value = !collapsing
  if (collapsing) {
    void nextTick(() => {
      if (hiddenGithubEventCount.value === 0) {
        eventChipGroupRef.value?.querySelector<HTMLButtonElement>('.agents-chip-toggle')?.focus()
      }
    })
  }
}
function toggleGithubEvent(name: string): void {
  if (formBusy.value) return
  if (draft.ghEvents.includes(name)) draft.ghEvents = draft.ghEvents.filter(item => item !== name)
  else draft.ghEvents = [...draft.ghEvents, name]
}

// A fresh GitHub trigger listens to pull requests: the review-on-PR agent is
// the case the flavour exists for, and an empty selection would fire on
// everything the webhook sends.
const DEFAULT_GITHUB_EVENTS: string[] = ['pull_request']
// The spec.filter keys the structured GitHub fields own. The "more filters"
// lines may not restate them, or the two would silently fight over one key.
const GITHUB_FILTER_KEYS = ['eventType', 'action', 'repository']
// The filter keys the add-on's matcher knows, besides header.<name>. Any
// other key is stored, flagged by the reconciler (UnknownFilterKey) and then
// ignored — so a typo would silently widen the filter. Refuse it here.
const KNOWN_FILTER_KEYS = ['eventType', 'action', 'repository', 'match']

function unknownFilterKey(filter: Record<string, string>): string | undefined {
  return Object.keys(filter).find(key => !KNOWN_FILTER_KEYS.includes(key) && !/^header\.[^\s.][^\s]*$/.test(key))
}

const channelOptions = computed(() => [
  { value: '', label: '— primary channel —' },
  ...channels.value.map(channel => ({ value: channel.name, label: `${channel.name}${channel.primary ? ' (primary)' : ''}` })),
])

const sessionModeOptions = [
  { value: 'none', label: 'None (No project)' },
  { value: 'folder', label: 'Folder' },
  { value: 'project', label: 'Apps Project' },
]

const projectOptions = computed(() => {
  void revision.value
  const list = (props.store.projects?.data ?? []).map(project => ({
    value: project.name,
    label: project.displayName && project.displayName !== project.name ? `${project.displayName} (${project.name})` : project.name,
  }))
  if (draft.sessionProject && !list.some(option => option.value === draft.sessionProject)) {
    list.unshift({ value: draft.sessionProject, label: `${draft.sessionProject} · not found` })
  }
  return list
})

// spec.filter is edited as one key=value per line: the map is small, the keys
// are a fixed vocabulary (see KNOWN_FILTER_KEYS) and a table editor
// would be heavier than the thing it edits.
function filterToText(filter: Record<string, string> | undefined): string {
  return Object.entries(filter ?? {}).map(([key, value]) => `${key}=${value}`).join('\n')
}

function parseFilterText(input: string): { filter: Record<string, string>; error: string } {
  const filter: Record<string, string> = {}
  for (const raw of input.split('\n')) {
    const line = raw.trim()
    if (!line) continue
    const at = line.indexOf('=')
    const key = at > 0 ? line.slice(0, at).trim() : ''
    const value = at > 0 ? line.slice(at + 1).trim() : ''
    if (!key || !value) return { filter, error: `Each filter line is key=value — “${line}” is not.` }
    filter[key] = value
  }
  return { filter, error: '' }
}

const splitList = (value: string | undefined): string[] => (value ?? '').split(',').map(entry => entry.trim()).filter(Boolean)

// splitGitHubFilter lifts the keys the structured GitHub fields own out of a
// spec.filter map; whatever is left is what the "more filters" lines show.
function splitGitHubFilter(filter: Record<string, string> | undefined): { events: string[]; otherEvents: string; actions: string; repos: string; rest: Record<string, string> } {
  const rest: Record<string, string> = {}
  for (const [key, value] of Object.entries(filter ?? {})) if (!GITHUB_FILTER_KEYS.includes(key)) rest[key] = value
  const events: string[] = []
  const other: string[] = []
  for (const name of splitList(filter?.eventType)) (GITHUB_EVENTS.some(event => event.name === name) ? events : other).push(name)
  return {
    events,
    otherEvents: other.join(', '),
    actions: splitList(filter?.action).join(', '),
    repos: splitList(filter?.repository).join(', '),
    rest,
  }
}

// draftFilter assembles the spec.filter the form currently describes: the
// key=value lines, plus — in GitHub mode — the structured fields. Each list
// key is written comma-separated, which the provider matches as any-of.
function draftFilter(): { filter: Record<string, string>; error: string } {
  const parsed = parseFilterText(draft.filter)
  if (parsed.error) return parsed
  const unknown = unknownFilterKey(parsed.filter)
  if (unknown) return { filter: parsed.filter, error: `“${unknown}” is not a filter key — use eventType, action, repository, match or header.<name>.` }
  if (!draft.github) return parsed
  const owned = Object.keys(parsed.filter).find(key => GITHUB_FILTER_KEYS.includes(key))
  if (owned) return { filter: parsed.filter, error: `${owned} is set by the fields above — remove that line.` }
  const filter = { ...parsed.filter }
  const picked = GITHUB_EVENTS.filter(event => draft.ghEvents.includes(event.name)).map(event => event.name)
  const events = [...picked, ...splitList(draft.ghOtherEvents).filter(name => !picked.includes(name))]
  if (events.length) filter.eventType = events.join(',')
  const actions = splitList(draft.ghActions)
  if (actions.length) filter.action = actions.join(',')
  const repos = splitList(draft.ghRepos)
  if (repos.length) filter.repository = repos.join(',')
  return { filter, error: '' }
}

// switchFlavour changes the layout without losing the filter: going to GitHub
// lifts eventType/action/repository into the structured fields, going back
// folds them into the lines. A new trigger with no events yet gets the
// default selection; an existing one keeps exactly the filter it has.
function switchFlavour(github: boolean): void {
  if (github === draft.github) return
  if (github) {
    const parsed = parseFilterText(draft.filter)
    if (!parsed.error) {
      const split = splitGitHubFilter(parsed.filter)
      draft.ghEvents = split.events.length || split.otherEvents || editing.value ? split.events : [...DEFAULT_GITHUB_EVENTS]
      draft.ghOtherEvents = split.otherEvents
      draft.ghActions = split.actions
      draft.ghRepos = split.repos
      draft.filter = filterToText(split.rest)
      filterError.value = ''
    }
  } else {
    const built = draftFilter()
    if (!built.error) {
      draft.filter = filterToText(built.filter)
      filterError.value = ''
    }
  }
  draft.github = github
}

// The flavour follows the selected webhook: picking another webhook, or the
// webhooks arriving after the form hydrated, re-lays the filter fields.
watch(wantsGitHub, (github) => {
  if (props.kind === 'trigger' && formRoute.value && github !== null) switchFlavour(github)
})

function automationSpec(row: Automation): Schedule['spec'] & Trigger['spec'] {
  return row.spec as Schedule['spec'] & Trigger['spec']
}

function automationStatus(row: Automation): (Schedule['status'] & Trigger['status']) | undefined {
  return row.status as (Schedule['status'] & Trigger['status']) | undefined
}

function whenText(row: Automation): string {
  const spec = automationSpec(row)
  if (props.kind === 'schedule') return `${spec.type === 'wakeup' ? spec.runAt || '' : spec.schedule || ''}${spec.timeZone ? ` ${spec.timeZone}` : ''}`
  return spec.webhookRef || '—'
}

// invalidCondition is a trigger's Validated=False condition: a webhookRef that
// names no webhook (UnknownWebhookRef, MissingWebhookRef) or a filter key the
// matcher ignores (UnknownFilterKey). It is shown on the row because each one
// means the trigger is not doing what its form says.
function invalidCondition(row: Automation): Condition | undefined {
  if (props.kind !== 'trigger') return undefined
  const condition = (automationStatus(row)?.conditions ?? []).find(c => c.type === 'Validated')
  return condition?.status === 'False' ? condition : undefined
}

function conditionText(condition: Condition): string {
  return condition.message || (condition.reason ? `Validation failed (${condition.reason}). Review the trigger configuration.` : 'Validation failed. Review the trigger configuration.')
}

function statusText(row: Automation): string {
  const spec = automationSpec(row)
  const status = automationStatus(row)
  if (status?.disabledReason) return status.disabledReason
  if (spec.suspend) return 'paused'
  if (props.kind === 'schedule') return status?.nextRun ? `next ${fmtTime(status.nextRun)}` : 'armed'
  const fired = status?.lastFired ? `last fired ${fmtTime(status.lastFired)}` : 'armed'
  // A delivery that arrived and did not fire is the thing status used to
  // hide: say so on the row, so "armed" is never read as "nothing arrived".
  const last = status?.lastDelivery
  if (last && last.outcome !== 'fired') {
    const when = status?.lastReceived || last.time
    return `${fired} · last delivery ${fmtTime(when)} ${deliveryOutcomeLabel(last.outcome).toLowerCase()}${last.reason ? `: ${last.reason}` : ''}`
  }
  return fired
}

function isDeleting(row: Automation): boolean {
  return objectDeleting(row)
}

function workbenchStatus(row: Automation, detail: string) {
  if (isDeleting(row)) return { label: 'Deleting', tone: 'warning' as const, detail: '' }
  if (automationStatus(row)?.disabledReason) return { label: 'Disabled', tone: 'warning' as const, detail }
  const invalid = invalidCondition(row)
  if (invalid) return { label: 'Invalid', tone: 'warning' as const, detail: conditionText(invalid) }
  if (row.spec.suspend) return { label: 'Paused', tone: 'muted' as const, detail: '' }
  return { label: props.kind === 'schedule' ? 'Active' : 'Armed', tone: 'success' as const, detail: detail === 'armed' ? '' : detail }
}

function workbenchActions(row: Automation): ActionMenuItem[] {
  const items: ActionMenuItem[] = [
    { id: 'edit', label: 'Edit' },
    { id: 'toggle', label: row.spec.suspend ? 'Resume' : 'Pause' },
    { id: 'delete', label: 'Delete', tone: 'danger' },
  ]
  return items
}

function selectWorkbenchAction(row: Automation, action: string): void {
  if (!props.workbenchActive || actionBusy.value) return
  switch (action) {
    case 'edit': openEdit(row); break
    case 'toggle': void toggleSuspend(row); break
    case 'delete': void del(row.metadata.name); break
  }
}

function rowActions(row: Automation): ActionMenuItem[] {
  const items = workbenchActions(row).filter(item =>
    props.workbench || Boolean(automationStatus(row)?.disabledReason) || item.id !== 'toggle',
  )
  items.splice(items.length - 1, 0, { id: 'run', label: 'Run now', disabled: !!runBlockedReason.value, ...(runBlockedReason.value ? { description: runBlockedReason.value } : {}) })
  return items
}

function selectRowAction(row: Automation, action: string): void {
  if (actionBusy.value) return
  switch (action) {
    case 'run': if (!runBlockedReason.value) void runNow(row.metadata.name); break
    case 'edit': openEdit(row); break
    case 'toggle': void toggleSuspend(row); break
    case 'delete': void del(row.metadata.name); break
  }
}

function openWebhook(name: string): void {
  if (name && !formBusy.value) emit('navigate', { kind: 'edit', resource: 'webhook', name })
}

function createWebhook(): void {
  if (!formBusy.value) emit('navigate', { kind: 'create', resource: 'webhook' })
}

function followWebhookLink(event: MouseEvent, navigate: () => void): void {
  if (formBusy.value) { event.preventDefault(); return }
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  navigate()
}

function clearScheduleFieldError(field: 'name' | 'timeZone' | 'runAt' | 'cron'): void {
  if (field === 'name') nameError.value = ''
  else if (field === 'timeZone') timeZoneError.value = ''
  else if (field === 'runAt') runAtError.value = ''
  else if (field === 'cron') cronError.value = ''
}

function resetDraft(values?: Draft): void {
  if (values) {
    Object.assign(draft, values, { ghEvents: [...values.ghEvents] })
  } else if (props.kind === 'schedule') {
    Object.assign(draft, EMPTY, {
      ghEvents: [],
      type: 'cron',
      schedule: DEFAULT_SCHEDULE_CRON,
      timeZone: detectLocalTimeZone(),
      runAt: '',
      suspend: false,
    })
  } else {
    Object.assign(draft, EMPTY, { ghEvents: [...EMPTY.ghEvents] })
  }
  showMoreGithubEvents.value = false
  advancedFiltersOpen.value = hasAdvancedTriggerFilters.value || Boolean(filterError.value)
  if (props.kind === 'schedule') scheduleHydrationKey.value++
}

function openCreate(): void {
	emit('navigate', { kind: 'automation', resource: props.kind, agent: props.agent, action: 'create' })
}

function openEdit(row: Automation): void {
	emit('navigate', { kind: 'automation', resource: props.kind, agent: props.agent, action: 'edit', name: row.metadata.name })
}

function hydrateFilter(github: boolean, filter: Record<string, string> | undefined): Pick<Draft, 'github' | 'filter' | 'ghEvents' | 'ghOtherEvents' | 'ghActions' | 'ghRepos'> {
  if (!github) return { github, filter: filterToText(filter), ghEvents: [], ghOtherEvents: '', ghActions: '', ghRepos: '' }
  const split = splitGitHubFilter(filter)
  return { github, filter: filterToText(split.rest), ghEvents: split.events, ghOtherEvents: split.otherEvents, ghActions: split.actions, ghRepos: split.repos }
}

function hydrateEdit(row: Automation): void {
  const spec = automationSpec(row)
  const session = spec.session
  const sessionMode: Draft['sessionMode'] = session?.project ? 'project' : session?.folder ? 'folder' : 'none'
  editing.value = row.metadata.name
  const hydratedZone = props.kind === 'schedule'
    ? (spec.timeZone || (spec.type === 'wakeup' && spec.runAt && !spec.runAt.trim().endsWith('Z') ? detectLocalTimeZone() : 'UTC'))
    : (spec.timeZone || '')
  nameError.value = ''
  timeZoneError.value = ''
  runAtError.value = ''
  cronError.value = ''
  filterError.value = ''
  webhookError.value = ''
  resetDraft({
    name: row.metadata.name,
    type: spec.type || 'cron',
    schedule: spec.schedule || (props.kind === 'schedule' && spec.type !== 'wakeup' ? DEFAULT_SCHEDULE_CRON : ''),
    runAt: spec.runAt || '',
    timeZone: hydratedZone,
    webhookRef: spec.webhookRef || '',
    ...hydrateFilter(props.store.webhooks.data.find(webhook => webhook.metadata.name === spec.webhookRef)?.spec.source === 'github', spec.filter),
    task: (spec.type === 'heartbeat' ? spec.checklist : spec.task) || '',
    channelRef: spec.channelRef || '',
    sessionMode,
    sessionFolder: session?.folder || '',
    sessionProject: session?.project || '',
    sessionTitle: session?.title || '',
    suspend: !!spec.suspend,
  })
}

function returnToAutomation(): void {
  if (!formBusy.value) emit('navigate', automationRoute.value)
}

onMounted(() => {
  if (showCreateModal.value && props.kind === 'schedule') {
    const active = document.activeElement
    if (active instanceof HTMLElement && active.matches(createButtonSelector.value) && runtime?.host.value?.contains(active)) {
      modalOpener = active
    }
    void nextTick(() => nextTick(() => {
      formSurface.value?.querySelector<HTMLInputElement>('input[name="name"]')?.focus()
    }))
    return
  }
  if (!(formSurface.value instanceof HTMLDialogElement)) return
  const active = document.activeElement
  if (active instanceof HTMLElement && active.matches(createButtonSelector.value) && runtime?.host.value?.contains(active)) {
    modalOpener = active
  }
  formSurface.value.showModal()
  formSurface.value.querySelector<HTMLInputElement>('input[name="name"]')?.focus()
})

onBeforeUnmount(() => {
  if (showCreateModal.value && props.kind === 'schedule') {
    const collectionHash = pathFor(automationRoute.value)
    const selector = createButtonSelector.value
    void nextTick(() => {
      if (!runtime || pathFor(runtime.route.value) !== collectionHash) return
      const trigger = modalOpener?.isConnected ? modalOpener : runtime.host.value?.querySelector<HTMLElement>(selector)
      trigger?.focus({ preventScroll: true })
    })
    return
  }
  if (!(formSurface.value instanceof HTMLDialogElement)) return
  formSurface.value.close()
  const collectionHash = pathFor(automationRoute.value)
  const selector = createButtonSelector.value
  void nextTick(() => {
    if (!runtime || pathFor(runtime.route.value) !== collectionHash) return
    const trigger = modalOpener?.isConnected ? modalOpener : runtime.host.value?.querySelector<HTMLElement>(selector)
    trigger?.focus({ preventScroll: true })
  })
})

function focusInvalidField(): void {
  void nextTick(() => {
    const field = formSurface.value?.querySelector<HTMLElement>('[aria-invalid="true"]')
      ?? formSurface.value?.querySelector<HTMLElement>('button[aria-describedby="automation-trigger-webhook-empty"]')
    field?.focus()
  })
}

function draftSession(base?: Automation): RunSessionSettings | undefined {
  const title = draft.sessionTitle.trim()
  const folder = draft.sessionMode === 'folder' ? draft.sessionFolder.trim() : ''
  const project = draft.sessionMode === 'project' ? draft.sessionProject.trim() : ''
  const hidden = base?.spec.session?.hidden
  if (!title && !folder && !project && hidden === undefined) return undefined
  return {
    ...(title ? { title } : {}),
    ...(folder ? { folder } : {}),
    ...(project ? { project } : {}),
    ...(hidden !== undefined ? { hidden } : {}),
  }
}

// specOf is the spec the form describes. A save replaces the spec whole, at
// the resourceVersion it was read at, so fields the form does not show are
// carried over from the object.
function specOf(kind: AutomationKind, agent: string, base?: Automation): Schedule['spec'] | Trigger['spec'] {
  const session = draftSession(base)
  if (kind === 'schedule') {
    const trimmedZone = draft.timeZone.trim()
    const spec: Schedule['spec'] = {
      ...(base?.spec as Schedule['spec'] | undefined),
      agentRef: agent,
      type: draft.type,
      timeZone: draft.type !== 'wakeup' && trimmedZone && trimmedZone !== 'UTC' ? trimmedZone : undefined,
      suspend: draft.suspend || undefined,
      channelRef: draft.channelRef || undefined,
      session,
    }
    delete spec.runAt
    delete spec.schedule
    delete spec.task
    delete spec.checklist
    if (draft.type === 'wakeup') spec.runAt = draft.runAt
    else spec.schedule = draft.schedule
    if (draft.type === 'heartbeat') spec.checklist = draft.task || undefined
    else spec.task = draft.task || undefined
    return spec
  }
  // The URL, its token and the delivery log belong to the Webhook; a trigger
  // only names which webhook it routes from and what it fires on.
  const filter = draftFilter().filter
  return {
    ...(base?.spec as Trigger['spec'] | undefined),
    agentRef: agent,
    webhookRef: draft.webhookRef,
    task: draft.task || undefined,
    suspend: draft.suspend || undefined,
    channelRef: draft.channelRef || undefined,
    session,
    filter: Object.keys(filter).length ? filter : undefined,
  }
}

async function save(): Promise<void> {
  if (formBusy.value) return
  formError.value = ''
  const authority = captureAuthority()
  const kind = props.kind
  const agent = props.agent
  const editingName = editing.value
  const one = META[kind].one
  if (!editingName && (kind === 'schedule' ? !slugifyScheduleName(draft.name) : !draft.name.trim())) {
    nameError.value = kind === 'schedule'
      ? (draft.name.trim() ? 'Name must include at least one letter or number.' : 'Enter a name for this schedule.')
      : 'A name is required.'
    focusInvalidField()
    return
  }
  if (kind === 'schedule') {
    const zone = draft.timeZone.trim()
    if (zone && zone !== 'UTC' && !knownTimeZone(zone)) {
      timeZoneError.value = `Unrecognized IANA time zone “${zone}”. Pick one from the list or use UTC.`
      scheduleValidationNonce.value += 1
      await nextTick()
      focusInvalidField()
      return
    }
    if (draft.type === 'wakeup' && zone && zone !== 'UTC' && !isIntlTimeZone(zone)) {
      timeZoneError.value = 'Choose a specific IANA time zone or UTC for a one-time schedule.'
      scheduleValidationNonce.value += 1
      await nextTick()
      focusInvalidField()
      return
    }
  }
  if (kind === 'schedule' && draft.type === 'wakeup' && !parseScheduleInstant(draft.runAt)) {
    runAtError.value = 'Choose a valid date and time.'
    focusInvalidField()
    return
  }
  if (kind === 'schedule' && draft.type !== 'wakeup' && !validDigestCron(draft.schedule)) {
    cronError.value = draft.schedule.trim()
      ? 'Enter a valid 5-field cron expression, such as 0 9 * * 1-5.'
      : 'Choose a time, or switch to Cron to enter an expression.'
    focusInvalidField()
    return
  }
  if (kind === 'trigger') {
    if (!draft.webhookRef) {
      webhookError.value = 'Choose the webhook this trigger routes from.'
      focusInvalidField()
      return
    }
    const built = draftFilter()
    if (built.error) {
      filterError.value = built.error
      focusInvalidField()
      return
    }
  }
  const base = editingName ? currentEdit.value : undefined
  if (editingName && !base) return
  const spec = specOf(kind, agent, base)
  formBusy.value = true
  try {
    const name = kind === 'schedule' ? slugifyScheduleName(draft.name) : draft.name.trim()
    const result = editingName
      ? await mutate(authority.store, {
          run: (): Promise<Automation> => kind === 'schedule'
            ? authority.api.updateSchedule({ metadata: base!.metadata, spec: spec as Schedule['spec'] })
            : authority.api.updateTrigger({ metadata: base!.metadata, spec: spec as Trigger['spec'] }),
          success: `${cap(one)} saved.`,
          failure: 'Save failed',
          reload: [kind === 'schedule' ? 'schedules' : 'triggers'],
        })
      : await mutate(authority.store, {
          run: (): Promise<Automation> => kind === 'schedule'
            ? authority.api.createSchedule({ metadata: { name }, spec: spec as Schedule['spec'] })
            : authority.api.createTrigger({ metadata: { name }, spec: spec as Trigger['spec'] }),
          success: `${cap(one)} “${name}” created.`,
          failure: 'Create failed',
          onFailure: error => {
            if (showCreateModal.value && authorityIsCurrent(authority) && kind === props.kind && agent === props.agent) {
              formError.value = error instanceof Error && error.message ? error.message : 'Try again.'
            }
          },
          reload: [kind === 'schedule' ? 'schedules' : 'triggers'],
        })
    if (result && authorityIsCurrent(authority) && kind === props.kind && agent === props.agent) {
      if (!editingName) {
        trackAddon(authority.api.ctx, 'automation_created', { kind: kind === 'schedule' ? 'schedule' : 'trigger' })
      }
      emit('navigate', automationRoute.value)
    }
  } finally {
    formBusy.value = false
  }
}

async function toggleSuspend(row: Automation): Promise<void> {
  if (actionBusy.value) return
  const authority = captureAuthority()
  const kind = props.kind
  const name = row.metadata.name
  const next = !row.spec.suspend
  actionBusy.value = `toggle:${name}`
  try {
    // The enable verb sets spec.suspend.
    await mutate(authority.store, {
      run: () => kind === 'schedule'
        ? authority.api.enableSchedule(name, !next)
        : authority.api.enableTrigger(name, !next),
      success: next ? `${cap(META[kind].one)} paused.` : `${cap(META[kind].one)} resumed.`,
      failure: 'Update failed',
      optimistic: () => { row.spec.suspend = next },
      rollback: () => { row.spec.suspend = !next },
      reload: [kind === 'schedule' ? 'schedules' : 'triggers'],
    })
  } finally {
    actionBusy.value = ''
  }
}

async function del(name: string): Promise<void> {
  if (actionBusy.value) return
  const authority = captureAuthority()
  const kind = props.kind
  const collection = kind === 'schedule' ? 'schedules' : 'triggers'
  const lookup = () => authority.store[collection].data.find(item => item.metadata.name === name)
  const target = lookup()
  if (!target || objectDeleting(target)) return
  const one = META[kind].one
  const confirmationLock = `confirm-delete:${name}`
  actionBusy.value = confirmationLock
  try {
    const ok = await confirmDialog({
      title: `Delete ${one} “${name}”?`,
      message: kind === 'schedule'
        ? 'This schedule will no longer start runs. Pause it instead to stop it temporarily.'
        : 'This trigger will no longer start runs when events match. Pause it instead to stop it temporarily.',
      danger: true,
      confirmLabel: 'Delete',
    })
    if (!ok || !authorityIsCurrent(authority) || kind !== props.kind) return
    const current = lookup()
    if (!sameDeleteTarget(target, current, item => item.metadata.uid) || !current ||
        objectDeleting(current)) return
    actionBusy.value = `delete:${name}`
    const done = await mutate(authority.store, {
      run: async () => {
        await (kind === 'schedule' ? authority.api.deleteSchedule(name, target.metadata.uid) : authority.api.deleteTrigger(name, target.metadata.uid))
        return true
      },
      success: `${cap(one)} deletion requested.`,
      failure: 'Delete failed', onFailure: () => !authorityIsCurrent(authority) || deleteFeedback.fail(kind + ':' + name, one, name, 'The request failed.'),
      reload: [collection],
      awaitReload: true,
    })
    if (done && authorityIsCurrent(authority)) deleteFeedback.clear(kind + ':' + name)
  } finally {
    if (actionBusy.value === confirmationLock || actionBusy.value === `delete:${name}`) actionBusy.value = ''
  }
}

async function runNow(name: string): Promise<void> {
  if (actionBusy.value || runBlockedReason.value) return
  const authority = captureAuthority()
  const kind = props.kind
  actionBusy.value = `run:${name}`
  try {
    const result = await mutate(authority.store, {
      run: (): Promise<{ runId?: string }> => kind === 'schedule' ? authority.api.runSchedule(name) : authority.api.runTrigger(name),
      failure: 'Run failed',
    })
    if (!result?.runId || !authorityIsCurrent(authority) || kind !== props.kind) return
    const id = result.runId
    const view = () => emit('navigate', { kind: 'run', id })
    toast('ok', `${name} queued.`, { label: 'View run', run: view })
    // Wait on the run and say how it went, instead of leaving it to a poll.
    void followRun(authority.api, id, `Run of ${name}`, view, () => authorityIsCurrent(authority))
  } finally {
    actionBusy.value = ''
  }
}

watch(() => [props.kind, props.agent] as const, () => {
  editing.value = null
  nameError.value = ''
  timeZoneError.value = ''
  runAtError.value = ''
  cronError.value = ''
  filterError.value = ''
  webhookError.value = ''
  formError.value = ''
  formBusy.value = false
  actionBusy.value = ''
  resetDraft()
})

watch([() => props.createRoute, () => props.editName, () => revision.value], () => {
	if (!formRoute.value) {
		editing.value = null
		return
	}
	if (props.createRoute) {
		if (editing.value !== '') {
			nameError.value = ''
			timeZoneError.value = ''
			runAtError.value = ''
			cronError.value = ''
			filterError.value = ''
			webhookError.value = ''
			formError.value = ''
			resetDraft()
			editing.value = ''
			// A workspace with exactly one webhook has only one answer; pick it
			// so the common case is one less step.
			if (props.kind === 'trigger' && webhooks.value.length === 1) draft.webhookRef = webhooks.value[0].metadata.name
			if (wantsGitHub.value !== null) switchFlavour(wantsGitHub.value)
		}
		return
	}
	if (editing.value !== props.editName && (slice.value.loading || slice.value.error)) return
	if (currentEdit.value && editing.value !== props.editName) hydrateEdit(currentEdit.value)
}, { immediate: true })

const cap = (value: string): string => value.charAt(0).toUpperCase() + value.slice(1)
</script>

<template>
  <component
    :is="workbench ? AgentsWorkbenchSection : ResourceSectionCard"
    v-if="!formRoute"
    class="agents-config-sec"
    :class="{ 'agents-automation-section': workbench }"
    :heading-id="domID(`agent-${kind}-heading`)"
    :title="meta.title"
    :description="meta.blurb"
  >
    <template #actions>
      <button
        ref="createControl"
        class="k-btn k-btn--ghost secondary"
        type="button"
        :data-automation-create="workbench ? kind : undefined"
        :aria-haspopup="workbench ? 'dialog' : undefined"
        @click="openCreate"
      ><Plus :stroke-width="1.75" aria-hidden="true" /> New {{ meta.one }}</button>
    </template>

    <ResourceDeleteFailure
      v-for="(failure, key) in deleteFeedback.failures.value"
      v-show="String(key).startsWith(kind + ':')"
      :key="key"
      v-bind="failure"
      :return-focus="createControl"
      @dismiss="deleteFeedback.clear(String(key))"
    />
    <div :class="{ 'agents-tablewrap': !workbench }">
      <ResourceTable
        :columns="columns"
        :rows="tableRows"
        :aria-label="meta.title"
        variant="simple"
        :appearance="workbench ? 'workbench' : undefined"
        :interactive="false"
        row-key="name"
        :loaded="slice.hasSnapshot"
        :loading="slice.loading"
        :error="slice.error"
        :stale="slice.hasSnapshot && !!slice.error"
        retryable
        :empty-text="meta.empty"
        @retry="store.refresh(kind === 'schedule' ? 'schedules' : 'triggers')"
      >
        <template #name="{ row }">
          <strong>{{ row.name }}</strong>
          <template v-if="workbench">
            <span class="agents-automation-when">
              <a
                v-if="row.webhook"
                class="k-dashboard-action"
                :href="hashFor({ kind: 'edit', resource: 'webhook', name: String(row.webhook) })"
                @click="followWebhookLink($event, () => openWebhook(String(row.webhook)))"
              >{{ row.when }}</a>
              <span v-else class="mono">{{ row.when }}</span>
            </span>
            <span class="agents-automation-status">
              <StatusBadge :status="String(row.workbenchStatus)" :tone="row.workbenchTone as ReturnType<typeof workbenchStatus>['tone']" />
              <span v-if="row.workbenchDetail"><template v-if="automationStatus(row.resource as Automation)?.disabledReason || invalidCondition(row.resource as Automation) || automationSpec(row.resource as Automation).suspend">{{ row.workbenchDetail }}</template><template v-else><AutomationTimestampStatus :kind="kind" :status="automationStatus(row.resource as Automation)" /></template></span>
              <button
                v-if="row.lastRun"
                class="k-dashboard-action"
                type="button"
                @click="emit('navigate', { kind: 'run', id: String(row.lastRun) })"
              >Last run</button>
            </span>
          </template>
        </template>
        <template #when="{ row }">
          <a v-if="kind === 'trigger' && automationSpec(row.resource as Automation).webhookRef" class="mono k-dashboard-action" :href="hashFor({ kind: 'edit', resource: 'webhook', name: automationSpec(row.resource as Automation).webhookRef })" @click="followWebhookLink($event, () => openWebhook(automationSpec(row.resource as Automation).webhookRef))">{{ row.when }}</a>
          <span v-else class="mono">{{ row.when }}</span>
        </template>
        <template #status="{ row }">
          <span class="agents-automation-status-cell muted">
            <button
              v-if="!workbench && !isDeleting(row.resource as Automation) && !automationStatus(row.resource as Automation)?.disabledReason"
              type="button"
              class="k-toggle"
              role="switch"
              :aria-checked="!automationSpec(row.resource as Automation).suspend"
              :aria-label="`${automationSpec(row.resource as Automation).suspend ? 'Resume' : 'Pause'} ${meta.one} ${row.name}`"
              :aria-busy="actionBusy === `toggle:${row.name}` || undefined"
              :disabled="Boolean(actionBusy)"
              @click="toggleSuspend(row.resource as Automation)"
            >
              <span class="k-toggle__knob" />
            </button>
            <StatusBadge v-if="isDeleting(row.resource as Automation)" status="Deleting" tone="warning" />
            <template v-else-if="automationStatus(row.resource as Automation)?.disabledReason"><StatusBadge class="agents-badge" status="Disabled" tone="warning" /> <ResourceTableExpandButton :data-automation-status-owner="statusOwner" :expanded="expandedStatus === row.name" :label="`Show status details for ${row.name}`" :expanded-label="`Hide status details for ${row.name}`" :controls="statusDetailsID(String(row.name))" @click="expandedStatus = expandedStatus === row.name ? null : String(row.name)" /></template>
            <template v-else-if="invalidCondition(row.resource as Automation)"><StatusBadge class="agents-badge" status="Invalid" tone="warning" /> <ResourceTableExpandButton :data-automation-status-owner="statusOwner" :expanded="expandedStatus === row.name" :label="`Show status details for ${row.name}`" :expanded-label="`Hide status details for ${row.name}`" :controls="statusDetailsID(String(row.name))" @click="expandedStatus = expandedStatus === row.name ? null : String(row.name)" /></template>
            <StatusBadge v-else-if="automationSpec(row.resource as Automation).suspend" class="agents-badge" status="paused" tone="muted" />
            <AutomationTimestampStatus v-else :kind="kind" :status="automationStatus(row.resource as Automation)" />
            <button v-if="automationStatus(row.resource as Automation)?.lastRunName" class="k-dashboard-action" type="button" @click="emit('navigate', { kind: 'run', id: automationStatus(row.resource as Automation)!.lastRunName! })">last run</button>
          </span>
        </template>
        <template v-if="!workbench" #after-row="{ row, columnCount }">
          <tr v-if="expandedStatus === row.name && (automationStatus(row.resource as Automation)?.disabledReason || invalidCondition(row.resource as Automation))" :id="statusDetailsID(String(row.name))">
            <td :colspan="columnCount" class="agents-automation-detail">{{ automationStatus(row.resource as Automation)?.disabledReason || conditionText(invalidCondition(row.resource as Automation)!) }}</td>
          </tr>
        </template>
        <template #actions="{ row }">
          <template v-if="workbench">
            <button
              class="k-btn k-btn--text agents-automation-run"
              type="button"
              :aria-label="`Run now: ${row.name}`"
              :aria-busy="actionBusy === `run:${row.name}` || undefined"
              :title="runBlockedReason || undefined"
              :disabled="!workbenchActive || !!actionBusy || !!runBlockedReason"
              @click="runNow(String(row.name))"
            ><Loader2 v-if="actionBusy === `run:${row.name}`" class="k-spin" :size="14" aria-hidden="true" />Run now</button>
            <ActionMenu
              :label="`More actions for ${row.name}`"
              :items="workbenchActions(row.resource as Automation)"
              :disabled="!workbenchActive || (!!actionBusy && actionBusy !== `confirm-delete:${row.name}`)"
              :busy="actionBusy === `toggle:${row.name}` || actionBusy === `delete:${row.name}` || isDeleting(row.resource as Automation)"
              :busy-label="actionBusy === `delete:${row.name}` || isDeleting(row.resource as Automation) ? `Deleting ${meta.one} ${row.name}…` : `Updating ${row.name}…`"
              @select="selectWorkbenchAction(row.resource as Automation, $event)"
            />
          </template>
          <template v-else>
            <ActionMenu :label="`More actions for ${row.name}`" :items="rowActions(row.resource as Automation)" :disabled="!!actionBusy" :busy="(!!actionBusy && actionBusy.endsWith(`:${row.name}`)) || isDeleting(row.resource as Automation)" :busy-label="actionBusy === `delete:${row.name}` || isDeleting(row.resource as Automation) ? `Deleting ${meta.one} ${row.name}…` : `Updating ${row.name}…`" @select="selectRowAction(row.resource as Automation, $event)" />
          </template>
        </template>
      </ResourceTable>
    </div>
  </component>

  <ModalDialog
    v-else-if="showCreateModal && kind === 'schedule'"
    :open="true"
    :teleport-to="false"
    :restore-focus-on-close="false"
    :busy="formBusy"
    panel-class="agents-schedule-dialog"
    title="New schedule"
    :description="`Run ${agent} automatically in the background.`"
    @close="returnToAutomation"
  >
    <template #icon>
      <CalendarClock :size="18" :stroke-width="1.75" aria-hidden="true" />
    </template>
    <template #header-extra>
      <button
        class="k-icon-action k-icon-action--quiet"
        type="button"
        aria-label="Close schedule form"
        :disabled="formBusy"
        @click="returnToAutomation"
      >
        <X :size="16" :stroke-width="1.75" aria-hidden="true" />
      </button>
    </template>

    <form
      :id="scheduleFormID"
      ref="formSurface"
      class="agents-sched-form"
      novalidate
      :aria-busy="formBusy"
      @submit.prevent="save"
    >
      <ScheduleFormFields
        v-model:name="draft.name"
        v-model:type="draft.type"
        v-model:schedule="draft.schedule"
        v-model:run-at="draft.runAt"
        v-model:time-zone="draft.timeZone"
        v-model:task="draft.task"
        v-model:channel-ref="draft.channelRef"
        v-model:session-mode="draft.sessionMode"
        v-model:session-folder="draft.sessionFolder"
        v-model:session-project="draft.sessionProject"
        v-model:session-title="draft.sessionTitle"
        v-model:suspend="draft.suspend"
        :editing="false"
        :disabled="formBusy"
        autofocus-name
        :hydration-key="scheduleHydrationKey"
        :channel-options="channelOptions"
        :session-mode-options="sessionModeOptions"
        :project-options="projectOptions"
        :name-error="nameError"
        :time-zone-error="timeZoneError"
        :run-at-error="runAtError"
        :cron-error="cronError"
        :validation-nonce="scheduleValidationNonce"
        :dom-prefix="domID('automation-schedule-modal')"
        @clear-error="clearScheduleFieldError"
      />
    </form>

    <template #footer>
      <InlineNotification v-if="formError" tone="error" class="agents-sched-dialog__error">
        Could not create this schedule. {{ formError }}
      </InlineNotification>
      <div class="agents-sched-dialog__foot-row">
        <span class="agents-sched-footer-agent">
          <span class="agents-sched-live-dot" aria-hidden="true" />
          <code>{{ agent }}</code>
        </span>
        <div class="agents-sched-dialog__foot-actions">
          <button type="button" class="k-btn k-btn--ghost secondary" :disabled="formBusy" @click="returnToAutomation">Cancel</button>
          <button
            class="k-btn k-btn--primary"
            type="submit"
            :form="scheduleFormID"
            :aria-disabled="formBusy || undefined"
            :aria-busy="formBusy || undefined"
          >{{ formBusy ? 'Creating…' : 'Create schedule' }}</button>
        </div>
      </div>
    </template>
  </ModalDialog>

  <component
    v-else
    :is="showCreateModal ? 'dialog' : 'div'"
    ref="formSurface"
    @keydown="containModalTab"
    :class="showCreateModal ? ['k-modal', 'agents-automation-dialog', { 'agents-automation-dialog--wide': kind === 'trigger' }] : 'k-create-page'"
    :aria-labelledby="showCreateModal ? domID(`automation-${kind}-dialog-title`) : undefined"
    :aria-describedby="showCreateModal ? domID(`automation-${kind}-dialog-description`) : undefined"
    @cancel.prevent="returnToAutomation"
  >
    <ResourceBackLink v-if="!showCreateModal" :href="hashFor(automationRoute)" :disabled="formBusy" @back="returnToAutomation">Agent schedules &amp; triggers</ResourceBackLink>
    <header v-if="showCreateModal" class="agents-automation-dialog__header">
      <div>
        <h2 :id="domID(`automation-${kind}-dialog-title`)" class="k-modal__title">New {{ meta.one }}</h2>
        <p :id="domID(`automation-${kind}-dialog-description`)">{{ meta.blurb }}</p>
      </div>
      <button class="k-icon-action" type="button" :aria-label="`Close ${meta.one} form`" :disabled="formBusy" @click="returnToAutomation">
        <X :size="16" :stroke-width="1.75" aria-hidden="true" />
      </button>
    </header>
    <header v-else class="k-create-header">
      <h1 ref="editHeading" class="k-create-title" tabindex="-1">{{ createRoute ? `New ${meta.one}` : `Edit ${meta.one} ${editName}` }}</h1>
      <p class="k-create-description">{{ meta.blurb }}</p>
    </header>

    <InlineNotification
      v-if="!createRoute && editing && slice.error && slice.hasSnapshot"
      tone="warning"
      action-label="Retry"
      action-busy-label="Retrying…"
      :action-busy="slice.loading"
      v-focus-on-recovery="() => editHeading?.focus({ preventScroll: true })"
      @action="store.refresh(kind === 'schedule' ? 'schedules' : 'triggers')"
    >
      Could not refresh {{ meta.title.toLowerCase() }}. Showing the last loaded data. {{ slice.error }}
    </InlineNotification>

    <LoadingSkeleton v-if="!createRoute && !editing && !slice.error && !slice.hasSnapshot" :label="`Loading ${meta.one}…`" />
    <div v-else-if="!createRoute && !editing" class="k-card agents-state" :class="slice.error ? 'agents-state-error' : 'agents-state-empty'" :role="slice.error ? 'alert' : 'status'">
      <p class="muted">{{ slice.error ? `Could not load this ${meta.one}. ${slice.error}` : `No ${meta.one} named “${editName}” belongs to this agent.` }}</p>
      <button v-if="slice.error" class="k-btn k-btn--ghost secondary" type="button" :disabled="slice.loading" @click="store.refresh(kind === 'schedule' ? 'schedules' : 'triggers')">{{ slice.loading ? 'Retrying…' : 'Retry' }}</button>
    </div>

    <form
      v-else-if="kind === 'schedule'"
      class="agents-obj-form agents-guided-form agents-sched-form k-create-surface"
      novalidate
      :aria-busy="formBusy"
      @submit.prevent="save"
    >
      <div class="k-create-body">
        <ScheduleFormFields
          v-model:name="draft.name"
          v-model:type="draft.type"
          v-model:schedule="draft.schedule"
          v-model:run-at="draft.runAt"
          v-model:time-zone="draft.timeZone"
          v-model:task="draft.task"
          v-model:channel-ref="draft.channelRef"
          v-model:session-mode="draft.sessionMode"
          v-model:session-folder="draft.sessionFolder"
          v-model:session-project="draft.sessionProject"
          v-model:session-title="draft.sessionTitle"
          v-model:suspend="draft.suspend"
          :editing="!!editing"
          :has-existing-thread="editingScheduleHasRun"
          :disabled="formBusy"
          :hydration-key="scheduleHydrationKey"
          :channel-options="channelOptions"
          :session-mode-options="sessionModeOptions"
          :project-options="projectOptions"
          :name-error="nameError"
          :time-zone-error="timeZoneError"
          :run-at-error="runAtError"
          :cron-error="cronError"
          :validation-nonce="scheduleValidationNonce"
          :dom-prefix="domID('automation-schedule-page')"
          @clear-error="clearScheduleFieldError"
        />
      </div>
      <div class="k-create-actions">
        <button type="button" class="k-btn k-btn--ghost secondary" :disabled="formBusy" @click="returnToAutomation">Cancel</button>
        <button class="k-btn k-btn--primary" type="submit" :aria-disabled="formBusy || undefined" :aria-busy="formBusy || undefined">{{ formBusy ? (editing ? 'Saving…' : 'Creating…') : editing ? 'Save' : 'Create schedule' }}</button>
      </div>
    </form>

    <!-- The trigger form carries the GitHub event grid and the filter tester
         with its delivery picker, so it takes the wide surface. -->
    <form
      v-else
      class="agents-obj-form agents-guided-form"
      :class="showCreateModal ? 'agents-automation-dialog__form' : 'k-create-surface k-create-surface--wide'"
      novalidate
      :aria-busy="formBusy"
      @submit.prevent="save"
    >
      <div class="k-create-body" :class="{ 'agents-automation-dialog__body': showCreateModal }">
        <label v-if="!editing" :for="`automation-${kind}-name`">Name *
          <input :id="`automation-${kind}-name`" v-model="draft.name" class="k-input" name="name" aria-label="Name" required aria-required="true" :placeholder="meta.namePlaceholder" autocomplete="off" :autofocus="showCreateModal" :disabled="formBusy" :aria-invalid="nameError ? 'true' : undefined" :aria-describedby="nameError ? `automation-${kind}-name-error` : undefined" @input="nameError = ''" />
          <span v-if="nameError" :id="`automation-${kind}-name-error`" class="agents-fielderr" role="alert">{{ nameError }}</span>
        </label>
        <template v-if="webhooks.length || draft.webhookRef">
          <label><span :id="`automation-${kind}-webhook-label`">Webhook *</span><FormSelect v-model="draft.webhookRef" :options="webhookOptions" placeholder="Choose a webhook" :disabled="formBusy" required :invalid="!!webhookError" :labelledby="`automation-${kind}-webhook-label`" :describedby="webhookError ? `automation-${kind}-webhook-error` : `automation-${kind}-webhook-hint`" name="webhookRef" @update:model-value="webhookError = ''" /><span v-if="webhookError" :id="`automation-${kind}-webhook-error`" class="agents-fielderr" role="alert">{{ webhookError }}</span><span v-else :id="`automation-${kind}-webhook-hint`" class="agents-hint">{{ draft.github ? 'A GitHub webhook. Pick the events below; GitHub’s ping on setup is acknowledged and ignored.' : 'Deliveries to this webhook’s URL are offered to every trigger routing from it; this trigger fires on the ones its filter matches.' }}</span></label>
          <p class="agents-webhook-links">
            <span v-if="selectedWebhook" class="agents-hint">The URL to give the sender and the delivery log live on the webhook.</span>
            <a v-if="selectedWebhook" class="k-dashboard-action" :href="formBusy ? undefined : hashFor({ kind: 'edit', resource: 'webhook', name: draft.webhookRef })" :aria-disabled="formBusy || undefined" :tabindex="formBusy ? -1 : undefined" @click="followWebhookLink($event, () => openWebhook(draft.webhookRef))">Open webhook {{ draft.webhookRef }}</a>
            <a class="k-dashboard-action" :href="formBusy ? undefined : hashFor({ kind: 'create', resource: 'webhook' })" :aria-disabled="formBusy || undefined" :tabindex="formBusy ? -1 : undefined" @click="followWebhookLink($event, createWebhook)">New webhook</a>
          </p>
        </template>
        <div v-else class="agents-webhook-empty" role="status">
          <span id="automation-trigger-webhook-empty" class="agents-hint">{{ webhookSlice.hasSnapshot ? 'A trigger routes from a webhook, and this workspace has none yet. Create one — it gives you the URL to paste into GitHub or any sender — then come back.' : webhookSlice.error ? `Could not load webhooks. ${webhookSlice.error}` : 'Loading webhooks…' }}</span>
          <span v-if="webhookError" :id="`automation-${kind}-webhook-error`" class="agents-fielderr" role="alert">{{ webhookError }}</span>
          <button v-if="webhookSlice.hasSnapshot" type="button" class="k-btn k-btn--ghost secondary" :disabled="formBusy" aria-describedby="automation-trigger-webhook-empty" @click="createWebhook"><Plus :stroke-width="1.75" aria-hidden="true" /> Create a webhook</button>
          <button v-else-if="webhookSlice.error" type="button" class="k-btn k-btn--ghost secondary" :disabled="webhookSlice.loading" @click="store.refresh('webhooks')">{{ webhookSlice.loading ? 'Retrying…' : 'Retry' }}</button>
        </div>
        <template v-if="draft.github">
          <fieldset class="agents-fieldset" :aria-describedby="`automation-${kind}-events-hint`">
            <legend class="agents-fieldset-legend">Events</legend>
            <div ref="eventChipGroupRef" class="agents-chip-group">
              <button
                v-for="event in visibleGithubEvents"
                :key="event.name"
                type="button"
                class="agents-chip-toggle"
                :class="{ 'is-active': draft.ghEvents.includes(event.name) }"
                :aria-pressed="draft.ghEvents.includes(event.name)"
                :title="event.hint"
                :disabled="formBusy"
                @click="toggleGithubEvent(event.name)"
              >{{ event.label }}</button>
              <button
                v-if="hiddenGithubEventCount > 0 || showMoreGithubEvents"
                type="button"
                class="k-btn k-btn--text k-btn--sm"
                :disabled="formBusy"
                :aria-expanded="showMoreGithubEvents"
                @click="toggleMoreGithubEvents"
              >{{ showMoreGithubEvents ? 'Fewer events' : `+${hiddenGithubEventCount} more events` }}</button>
            </div>
            <span :id="`automation-${kind}-events-hint`" class="agents-hint">Nothing selected fires on every event the webhook sends.</span>
          </fieldset>
          <details
            class="agents-inline-disclosure"
            :open="advancedFiltersOpen"
            @toggle="advancedFiltersOpen = ($event.target as HTMLDetailsElement).open"
          >
            <summary class="agents-inline-disclosure__summary">
              <span class="agents-inline-disclosure__title">
                <ChevronRight :size="14" :stroke-width="2" class="agents-inline-disclosure__chevron" aria-hidden="true" />
                Advanced filters
              </span>
              <span class="agents-inline-disclosure__meta">{{ hasAdvancedTriggerFilters ? 'Active' : 'All actions & repos' }}</span>
            </summary>
            <div class="agents-inline-disclosure__body">
              <div class="agents-grid2">
                <label>Other events<input v-model="draft.ghOtherEvents" class="k-input mono" name="ghOtherEvents" aria-label="Other events" placeholder="deployment_status, create" :aria-describedby="`automation-${kind}-other-events-hint`" :disabled="formBusy" /><span :id="`automation-${kind}-other-events-hint`" class="agents-hint">Comma-separated event names not listed above.</span></label>
                <label>Actions<input v-model="draft.ghActions" class="k-input mono" name="ghActions" aria-label="Actions" placeholder="opened, synchronize, reopened" :aria-describedby="`automation-${kind}-actions-hint`" :disabled="formBusy" /><span :id="`automation-${kind}-actions-hint`" class="agents-hint">Comma-separated payload actions. Empty fires on every action.</span></label>
              </div>
              <label>Repositories<input v-model="draft.ghRepos" class="k-input mono" name="ghRepos" aria-label="Repositories" placeholder="octo-org/api, octo-org/web" :aria-describedby="`automation-${kind}-repos-hint`" :disabled="formBusy" /><span :id="`automation-${kind}-repos-hint`" class="agents-hint">Comma-separated owner/repo. Empty accepts every repository.</span></label>
              <label>More filters<textarea v-model="draft.filter" class="k-input mono" name="filter" :aria-label="draft.github ? 'More filters' : 'Filter'" rows="2" :aria-describedby="filterError ? `automation-${kind}-filter-error` : `automation-${kind}-filter-hint`" :aria-invalid="filterError ? 'true' : undefined" placeholder="match=needs-review" :disabled="formBusy" @input="filterError = ''"></textarea><span v-if="filterError" :id="`automation-${kind}-filter-error`" class="agents-fielderr" role="alert">{{ filterError }}</span><span v-else :id="`automation-${kind}-filter-hint`" class="agents-hint">Optional, one key=value per line: match is a substring of the payload, header.&lt;name&gt; matches a request header.</span></label>
            </div>
          </details>
        </template>
        <label v-else>Filter<textarea v-model="draft.filter" class="k-input mono" name="filter" :aria-label="draft.github ? 'More filters' : 'Filter'" rows="2" :aria-describedby="filterError ? `automation-${kind}-filter-error` : `automation-${kind}-filter-hint`" :aria-invalid="filterError ? 'true' : undefined" placeholder="eventType=deployment.created" :disabled="formBusy" @input="filterError = ''"></textarea><span v-if="filterError" :id="`automation-${kind}-filter-error`" class="agents-fielderr" role="alert">{{ filterError }}</span><span v-else :id="`automation-${kind}-filter-hint`" class="agents-hint">One key=value per line. eventType matches the X-Event-Type header or the body’s type/action, action matches the body’s action, match is a substring of the payload, header.&lt;name&gt; matches a request header. eventType and action take a comma-separated list. Empty fires on every delivery.</span></label>
        <details v-if="editing && currentEdit" class="agents-inline-disclosure">
          <summary class="agents-inline-disclosure__summary">
            <span class="agents-inline-disclosure__title">
              <ChevronRight :size="14" :stroke-width="2" class="agents-inline-disclosure__chevron" aria-hidden="true" />
              Test filter against recent deliveries
            </span>
            <span class="agents-inline-disclosure__meta">Dry run</span>
          </summary>
          <div class="agents-inline-disclosure__body">
            <TriggerFilterTester :api="api" :store="store" :trigger="currentEdit as Trigger" :filter="liveFilter.filter" :filter-error="liveFilter.error || filterError" :draft-webhook="draft.webhookRef" @navigate="emit('navigate', $event)" />
          </div>
        </details>
        <label>Task on fire<textarea v-model="draft.task" class="k-input" name="task" rows="3" :placeholder="meta.taskPlaceholder" :disabled="formBusy"></textarea></label>
        <label><span :id="`automation-${kind}-channel-label`">Channel</span><FormSelect v-model="draft.channelRef" :options="channelOptions" :disabled="formBusy" :labelledby="`automation-${kind}-channel-label`" :describedby="`automation-${kind}-channel-hint`" /><span :id="`automation-${kind}-channel-hint`" class="agents-hint">Where output is delivered</span></label>
        <div class="agents-grid2">
          <label><span :id="`automation-${kind}-thread-mode-label`">Thread placement</span><FormSelect v-model="draft.sessionMode" :options="sessionModeOptions" :disabled="formBusy" :labelledby="`automation-${kind}-thread-mode-label`" :describedby="`automation-${kind}-thread-mode-hint`" /><span :id="`automation-${kind}-thread-mode-hint`" class="agents-hint">Where runs appear in Threads</span></label>
          <label v-if="draft.sessionMode === 'folder'">Folder name<input v-model="draft.sessionFolder" class="k-input" name="sessionFolder" aria-label="Folder name" maxlength="128" placeholder="Ops / Daily digest" :disabled="formBusy" :aria-describedby="`automation-${kind}-thread-folder-hint`" /><span :id="`automation-${kind}-thread-folder-hint`" class="agents-hint">Grouped in a Threads sidebar folder</span></label>
          <label v-else-if="draft.sessionMode === 'project'"><span :id="`automation-${kind}-thread-project-label`">Apps Project</span><FormSelect v-if="projectOptions.length" v-model="draft.sessionProject" :options="projectOptions" placeholder="Choose a project" :disabled="formBusy" :labelledby="`automation-${kind}-thread-project-label`" :describedby="`automation-${kind}-thread-project-hint`" /><input v-else v-model="draft.sessionProject" class="k-input" name="sessionProject" aria-label="Apps Project" maxlength="253" placeholder="my-app-project" :disabled="formBusy" :aria-describedby="`automation-${kind}-thread-project-hint`" /><span :id="`automation-${kind}-thread-project-hint`" class="agents-hint">Linked under this project in Threads</span></label>
        </div>
        <label>Thread title<input v-model="draft.sessionTitle" class="k-input" name="sessionTitle" aria-label="Thread title" maxlength="200" placeholder="Optional — defaults to run input" :disabled="formBusy" :aria-describedby="`automation-${kind}-thread-title-hint`" /><span :id="`automation-${kind}-thread-title-hint`" class="agents-hint">Optional title applied when a new thread is created</span></label>
        <label class="agents-check k-checkbox-hit"><input class="k-checkbox" v-model="draft.suspend" type="checkbox" name="suspend" :disabled="formBusy" /> Paused</label>
      </div>
      <div class="k-create-actions" :class="{ 'agents-automation-dialog__actions': showCreateModal }">
        <InlineNotification v-if="showCreateModal && formError" tone="error" class="agents-automation-dialog__error">
          Could not create this {{ meta.one }}. {{ formError }}
        </InlineNotification>
        <button type="button" class="k-btn k-btn--ghost secondary" :disabled="formBusy" @click="returnToAutomation">Cancel</button>
        <button class="k-btn k-btn--primary" type="submit" :aria-disabled="formBusy || undefined" :aria-busy="formBusy || undefined">{{ formBusy ? (editing ? 'Saving…' : 'Creating…') : editing ? 'Save' : `Create ${meta.one}` }}</button>
      </div>
    </form>
  </component>
</template>
