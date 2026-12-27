import ts from 'typescript'
import { computed, effectScope, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import { knownTimeZone, validDigestCron } from '../agent-digest-cron'
import * as scheduleBuilder from '../schedule-builder'
import { parseScheduleInstant } from '../schedule-time'
import type { Schedule } from '../types'
import automationSource from './Automation.vue?raw'
import scheduleFieldsSource from '../components/ScheduleFormFields.vue?raw'

const fieldsScript = scheduleFieldsSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const compiledFields = ts.transpileModule(
  fieldsScript.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

const automationScript = automationSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const compiledAutomation = ts.transpileModule(
  automationScript
    .replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
    .replace(/export type AutomationKind =[^\n]+\n/, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function mountScheduleFields(overrides: Record<string, unknown> = {}) {
  const props = reactive({
    editing: false,
    disabled: false,
    autofocusName: false,
    hydrationKey: 1,
    name: 'daily-digest',
    type: 'cron',
    schedule: '0 9 * * 1-5',
    runAt: '',
    timeZone: 'Europe/Vilnius',
    task: '',
    channelRef: '',
    suspend: false,
    channelOptions: [
      { value: '', label: '— primary channel —' },
      { value: 'engineering', label: 'engineering' },
    ],
    nameError: '',
    timeZoneError: '',
    runAtError: '',
    cronError: '',
    domPrefix: 'sched-test',
    ...overrides,
  })

  const scope = effectScope()
  const emit = (event: string, value: unknown) => {
    if (event.startsWith('update:')) {
      const key = event.slice('update:'.length) as keyof typeof props
      ;(props as Record<string, unknown>)[key] = value
    }
  }

  const state = scope.run(() =>
    new Function(
      'computed', 'nextTick', 'onBeforeUnmount', 'reactive', 'ref', 'watch',
      'Activity', 'ChevronDown', 'ChevronRight', 'Clock', 'Repeat', 'X',
      'FormSelect', 'usePopupHosting', 'knownTimeZone', 'validDigestCron',
      'buildCronFromBuilderState', 'buildWakeupRFC3339', 'computeNextCronRuns',
      'computeQuickWakeup', 'defaultBuilderState', 'describeCronPlain',
      'effectiveCronTimeZone', 'filterTimeZones', 'formatRelativeFromNow',
      'formatRunTimestamp', 'INTERVAL_PRESETS', 'isIntlTimeZone', 'ordinalDay',
      'parseCronToBuilderState', 'parseRunAtToLocal', 'slugifyScheduleName',
      'tzOffsetLabel', 'WEEKDAY_ITEMS', 'parseScheduleInstant',
      'defineProps', 'withDefaults', 'defineEmits',
      `${compiledFields}
      return {
        builder, wakeupDate, wakeupTime, tzQuery, tzFiltering, lastCommittedTimeZone,
        tzOpen, tzHighlightedIndex, disclosureOpen, filteredZones, wakeupRFC3339,
        readoutSummary, readoutNext, readoutTone, disclosureSummary,
        threadPlacementHint, threadTitleHint,
        syncFromProps, selectMode, selectCadence, onIntervalChange, onMonthlyDayChange, toggleWeekday,
        openTzList, closeTzList, selectTimeZone, onTzInput, onTzKeydown,
      }`,
    )(
      computed, nextTick, () => {}, reactive, ref, watch,
      {}, {}, {}, {}, {}, {},
      {}, () => ({ host: ref('body'), reset: () => {} }), knownTimeZone, validDigestCron,
      scheduleBuilder.buildCronFromBuilderState,
      scheduleBuilder.buildWakeupRFC3339,
      scheduleBuilder.computeNextCronRuns,
      scheduleBuilder.computeQuickWakeup,
      scheduleBuilder.defaultBuilderState,
      scheduleBuilder.describeCronPlain,
      scheduleBuilder.effectiveCronTimeZone,
      scheduleBuilder.filterTimeZones,
      scheduleBuilder.formatRelativeFromNow,
      scheduleBuilder.formatRunTimestamp,
      scheduleBuilder.INTERVAL_PRESETS,
      scheduleBuilder.isIntlTimeZone,
      scheduleBuilder.ordinalDay,
      scheduleBuilder.parseCronToBuilderState,
      scheduleBuilder.parseRunAtToLocal,
      scheduleBuilder.slugifyScheduleName,
      scheduleBuilder.tzOffsetLabel,
      scheduleBuilder.WEEKDAY_ITEMS,
      parseScheduleInstant,
      () => props,
      () => props,
      () => emit,
    ),
  )!

  void onBeforeUnmount
  return { ...state, props, dispose: () => scope.stop() }
}

function mountAutomation(options: {
  kind?: 'schedule' | 'trigger'
  agent?: string
  createRoute?: boolean
  createModal?: boolean
  editName?: string
  schedules?: Schedule[]
} = {}) {
  const createSchedule = vi.fn(async (obj: Schedule) => obj)
  const updateSchedule = vi.fn(async (obj: Schedule) => obj)
  const createTrigger = vi.fn(async (obj: unknown) => obj)
  const updateTrigger = vi.fn(async (obj: unknown) => obj)
  const emitted: Array<{ event: string; args: unknown[] }> = []

  const store = reactive({
    schedules: {
      data: options.schedules ?? [],
      loaded: true,
      hasSnapshot: true,
      loading: false,
      error: null as string | null,
    },
    triggers: {
      data: [],
      loaded: true,
      hasSnapshot: true,
      loading: false,
      error: null as string | null,
    },
    webhooks: {
      data: [],
      loaded: true,
      hasSnapshot: true,
      loading: false,
      error: null as string | null,
    },
    projects: {
      data: [],
    },
    agent: () => ({ spec: { channels: [{ name: 'primary', primary: true }] }, status: { conditions: [{ type: 'Ready', status: 'True' }] } }),
    refresh: vi.fn(async () => {}),
  })

  const api = {
    ctx: {},
    createSchedule,
    updateSchedule,
    createTrigger,
    updateTrigger,
    deleteSchedule: vi.fn(),
    deleteTrigger: vi.fn(),
    enableSchedule: vi.fn(),
    enableTrigger: vi.fn(),
    runSchedule: vi.fn(),
    runTrigger: vi.fn(),
  }

  const props = reactive({
    store,
    api,
    kind: options.kind ?? 'schedule',
    agent: options.agent ?? 'repo-assistant',
    workbench: false,
    workbenchActive: true,
    createRoute: options.createRoute ?? false,
    createModal: options.createModal ?? false,
    editName: options.editName ?? '',
  })

  const scope = effectScope()
  const state = scope.run(() =>
    new Function(
      'LoadingSkeleton', 'ResourceDeleteFailure', 'sameDeleteTarget', 'useTableDeletionFeedback',
      'vFocusOnRecovery', 'InlineNotification', 'ModalDialog', 'containModalTab', 'trackAddon',
      'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'reactive', 'ref', 'watch',
      'CalendarClock', 'ChevronRight', 'Loader2', 'Plus', 'X',
      'mutate', 'pathFor', 'fmtTime', 'objectDeleting', 'routeHref',
      'confirmDialog', 'ActionMenu', 'FormSelect', 'ResourceSectionCard', 'ResourceBackLink',
      'ResourceTable', 'ResourceTableExpandButton', 'AutomationTimestampStatus', 'StatusBadge',
      'toast', 'followRun', 'useAgentDOMID', 'useAgentsRuntime', 'useAuthorityGuard', 'useStoreRevision',
      'AgentsWorkbenchSection', 'ScheduleFormFields', 'TriggerFilterTester', 'deliveryOutcomeLabel',
      'knownTimeZone', 'validDigestCron', 'DEFAULT_SCHEDULE_CRON', 'detectLocalTimeZone',
      'isIntlTimeZone', 'slugifyScheduleName', 'parseScheduleInstant', 'agentReadiness',
      'defineProps', 'withDefaults', 'defineEmits',
      `${compiledAutomation}
      return { draft, editing, scheduleHydrationKey, nameError, timeZoneError, runAtError, cronError, formError, formBusy, resetDraft, hydrateEdit, specOf, save }`,
    )(
      {}, {}, () => false, () => ({ failures: ref({}), fail: () => {}, clear: () => {} }),
      {}, {}, {}, () => {}, () => {},
      computed, nextTick, () => {}, () => {}, reactive, ref, watch,
      {}, {}, {}, {}, {},
      async (_store: unknown, opts: { run: () => Promise<unknown>; onFailure?: (err: unknown) => void }) => {
        try {
          return await opts.run()
        } catch (err) {
          opts.onFailure?.(err)
          return undefined
        }
      },
      () => 'agents/repo-assistant/automation',
      (v: string) => v,
      () => false,
      () => '#',
      async () => true,
      {}, {}, {}, {},
      {}, {}, {}, {},
      () => {},
      () => {},
      () => (id: string) => id,
      () => null,
      () => ({ captureAuthority: () => ({ store, api }), authorityIsCurrent: () => true }),
      () => ref(0),
      {}, {}, {}, () => 'fired',
      knownTimeZone,
      validDigestCron,
      scheduleBuilder.DEFAULT_SCHEDULE_CRON,
      scheduleBuilder.detectLocalTimeZone,
      scheduleBuilder.isIntlTimeZone,
      scheduleBuilder.slugifyScheduleName,
      parseScheduleInstant,
      () => ({ ready: true, line: '' }),
      () => props,
      () => props,
      () => (event: string, ...args: unknown[]) => emitted.push({ event, args }),
    ),
  )!

  void onMounted
  return {
    ...state,
    props,
    store,
    createSchedule,
    updateSchedule,
    emitted,
    dispose: () => scope.stop(),
  }
}

describe('Automation schedule redesign', () => {
  it('mounts ModalDialog and ScheduleFormFields for schedules while preserving triggers', () => {
    expect(automationSource).toContain("import ModalDialog from '@portal/portalkit/ModalDialog.vue'")
    expect(automationSource).toContain("import ScheduleFormFields from '../components/ScheduleFormFields.vue'")
    expect(automationSource).toContain(':teleport-to="false"')
    expect(automationSource).toContain(':restore-focus-on-close="false"')
    expect(automationSource).toContain('<TriggerFilterTester')
    expect(automationSource).toContain('GITHUB_EVENTS')

    expect(automationSource).not.toContain('crontab.guru')
    expect(automationSource).not.toContain('recurring (cron)')
    expect(automationSource).not.toContain('one-shot (runAt)')
    expect(automationSource).not.toContain('heartbeat (checklist)')
    expect(scheduleFieldsSource).toContain('role="radiogroup"')
    expect(scheduleFieldsSource).toContain('role="combobox"')
    expect(scheduleFieldsSource).toContain('role="switch"')
    expect(scheduleFieldsSource).toContain('<FormSelect')
    expect(scheduleFieldsSource).not.toContain('crontab.guru')
  })
})

describe('Automation.vue schedule behavior', () => {
  it('defaults a fresh create schedule to DEFAULT_SCHEDULE_CRON and detected local time zone', () => {
    const a = mountAutomation({ kind: 'schedule', createRoute: true, createModal: true })
    try {
      expect(a.draft.type).toBe('cron')
      expect(a.draft.schedule).toBe(scheduleBuilder.DEFAULT_SCHEDULE_CRON)
      expect(a.draft.timeZone).toBe(scheduleBuilder.detectLocalTimeZone())
      expect(a.draft.suspend).toBe(false)
    } finally {
      a.dispose()
    }
  })

  it('slugifies valid names on create and rejects blank or symbol-only names', async () => {
    const a = mountAutomation({ kind: 'schedule', createRoute: true, createModal: true })
    try {
      a.draft.name = '   '
      await a.save()
      expect(a.nameError.value).toBe('Enter a name for this schedule.')
      expect(a.createSchedule).not.toHaveBeenCalled()

      a.draft.name = '!!!'
      await a.save()
      expect(a.nameError.value).toBe('Name must include at least one letter or number.')
      expect(a.createSchedule).not.toHaveBeenCalled()

      a.nameError.value = ''
      a.draft.name = 'Daily PR Digest'
      a.draft.timeZone = 'Europe/Vilnius'
      a.draft.schedule = '0 9 * * 1-5'
      a.draft.task = 'Summarize open PRs'
      await a.save()

      expect(a.createSchedule).toHaveBeenCalledTimes(1)
      const created = a.createSchedule.mock.calls[0][0]
      expect(created.metadata.name).toBe('daily-pr-digest')
      expect(created.spec.timeZone).toBe('Europe/Vilnius')
      expect(created.spec.schedule).toBe('0 9 * * 1-5')
      expect(created.spec.task).toBe('Summarize open PRs')
      expect(a.emitted).toEqual([{ event: 'navigate', args: [{ kind: 'agent', name: 'repo-assistant', tab: 'automation' }] }])
    } finally {
      a.dispose()
    }
  })

  it('omits timeZone in specOf for wakeup and UTC, while keeping it for non-UTC cron and heartbeat', () => {
    const a = mountAutomation({ kind: 'schedule', createRoute: true })
    try {
      a.draft.type = 'wakeup'
      a.draft.timeZone = 'Europe/Vilnius'
      a.draft.runAt = '2026-12-20T14:00:00+02:00'
      a.draft.task = 'Remind me'
      const wakeupSpec = a.specOf('schedule', 'repo-assistant')
      expect(wakeupSpec.timeZone).toBeUndefined()
      expect(wakeupSpec.schedule).toBeUndefined()
      expect(wakeupSpec.runAt).toBe('2026-12-20T14:00:00+02:00')
      expect(wakeupSpec.task).toBe('Remind me')

      a.draft.type = 'cron'
      a.draft.timeZone = 'UTC'
      a.draft.schedule = '0 9 * * 1-5'
      const utcCronSpec = a.specOf('schedule', 'repo-assistant')
      expect(utcCronSpec.timeZone).toBeUndefined()
      expect(utcCronSpec.schedule).toBe('0 9 * * 1-5')

      a.draft.timeZone = 'Europe/Vilnius'
      expect(a.specOf('schedule', 'repo-assistant').timeZone).toBe('Europe/Vilnius')

      a.draft.type = 'heartbeat'
      a.draft.timeZone = 'America/New_York'
      a.draft.task = '- check deploys'
      const heartbeatSpec = a.specOf('schedule', 'repo-assistant')
      expect(heartbeatSpec.timeZone).toBe('America/New_York')
      expect(heartbeatSpec.checklist).toBe('- check deploys')
      expect(heartbeatSpec.task).toBeUndefined()
    } finally {
      a.dispose()
    }
  })

  it('hydrates edit defaults for missing zone, empty cron/heartbeat schedule, and wakeup runAt zones', () => {
    const cronNoZone: Schedule = {
      metadata: { name: 'cron-no-zone', uid: 'u1', resourceVersion: '1' },
      spec: { agentRef: 'repo-assistant', type: 'cron', schedule: '' },
    }
    const heartbeatEmpty: Schedule = {
      metadata: { name: 'hb-empty', uid: 'u2', resourceVersion: '1' },
      spec: { agentRef: 'repo-assistant', type: 'heartbeat', schedule: '', checklist: '- check' },
    }
    const wakeupUtc: Schedule = {
      metadata: { name: 'wake-utc', uid: 'u3', resourceVersion: '1' },
      spec: { agentRef: 'repo-assistant', type: 'wakeup', runAt: '2026-12-20T14:00:00Z' },
    }
    const wakeupOffset: Schedule = {
      metadata: { name: 'wake-offset', uid: 'u4', resourceVersion: '1' },
      spec: { agentRef: 'repo-assistant', type: 'wakeup', runAt: '2026-12-20T14:00:00+02:00' },
    }

    const a = mountAutomation({
      kind: 'schedule',
      editName: 'cron-no-zone',
      schedules: [cronNoZone, heartbeatEmpty, wakeupUtc, wakeupOffset],
    })
    try {
      expect(a.draft.timeZone).toBe('UTC')
      expect(a.draft.schedule).toBe(scheduleBuilder.DEFAULT_SCHEDULE_CRON)

      a.hydrateEdit(heartbeatEmpty)
      expect(a.draft.schedule).toBe(scheduleBuilder.DEFAULT_SCHEDULE_CRON)
      expect(a.draft.task).toBe('- check')

      a.hydrateEdit(wakeupUtc)
      expect(a.draft.timeZone).toBe('UTC')

      a.hydrateEdit(wakeupOffset)
      expect(a.draft.timeZone).toBe(scheduleBuilder.detectLocalTimeZone())
    } finally {
      a.dispose()
    }
  })

  it('rejects wakeup save when timeZone is Go-known pseudo-zone or unrecognized', async () => {
    const a = mountAutomation({ kind: 'schedule', createRoute: true, createModal: true })
    try {
      a.draft.name = 'release-reminder'
      a.draft.type = 'wakeup'
      a.draft.runAt = '2026-12-20T14:00:00Z'

      a.draft.timeZone = 'Local'
      await a.save()
      expect(a.timeZoneError.value).toBe('Choose a specific IANA time zone or UTC for a one-time schedule.')
      expect(a.createSchedule).not.toHaveBeenCalled()

      a.timeZoneError.value = ''
      a.draft.timeZone = 'Mars/Olympus'
      await a.save()
      expect(a.timeZoneError.value).toContain('Unrecognized IANA time zone')
      expect(a.createSchedule).not.toHaveBeenCalled()
    } finally {
      a.dispose()
    }
  })
})

describe('ScheduleFormFields reactive behavior', () => {
  it('filters the timezone listbox live while typing and resets after selection', () => {
    const f = mountScheduleFields()
    try {
      f.openTzList()
      expect(f.tzFiltering.value).toBe(false)
      expect(f.filteredZones.value).toContain('UTC')
      expect(f.filteredZones.value).toContain('Europe/Vilnius')

      f.onTzInput({ target: { value: 'tokyo' } } as unknown as Event)
      expect(f.props.timeZone).toBe('tokyo')
      expect(f.tzFiltering.value).toBe(true)
      expect(f.filteredZones.value).toEqual(['Asia/Tokyo'])

      f.onTzInput({ target: { value: 'anchorage' } } as unknown as Event)
      expect(f.filteredZones.value).toContain('America/Anchorage')

      f.selectTimeZone('Asia/Tokyo')
      expect(f.props.timeZone).toBe('Asia/Tokyo')
      expect(f.tzOpen.value).toBe(false)
      expect(f.tzFiltering.value).toBe(false)

      f.openTzList()
      expect(f.filteredZones.value).toContain('UTC')
      expect(f.filteredZones.value.length).toBeGreaterThan(1)
    } finally {
      f.dispose()
    }
  })

  it('re-syncs runAt when switching wakeup -> cron -> change timezone -> wakeup', () => {
    const f = mountScheduleFields({ type: 'cron', timeZone: 'Europe/Vilnius', runAt: '' })
    try {
      f.selectMode('wakeup')
      expect(f.props.type).toBe('wakeup')
      expect(f.props.runAt).toBe(f.wakeupRFC3339.value)
      expect(f.props.runAt).toMatch(/[+-]0[23]:00$/)

      f.selectMode('cron')
      expect(f.props.type).toBe('cron')

      f.selectTimeZone('America/New_York')
      expect(f.props.timeZone).toBe('America/New_York')

      f.selectMode('wakeup')
      expect(f.props.type).toBe('wakeup')
      expect(f.props.runAt).toBe(f.wakeupRFC3339.value)
      expect(f.props.runAt).toMatch(/-0[45]:00$/)
    } finally {
      f.dispose()
    }
  })

  it('restores lastCommittedTimeZone and runAt when pressing Escape in the combobox', () => {
    const f = mountScheduleFields({ type: 'cron', timeZone: 'Europe/Vilnius' })
    try {
      f.selectMode('wakeup')
      const originalRunAt = f.props.runAt
      expect(originalRunAt).toMatch(/[+-]0[23]:00$/)
      f.openTzList()
      f.onTzInput({ target: { value: 'invalid-zone' } } as unknown as Event)
      expect(f.props.timeZone).toBe('invalid-zone')
      expect(f.props.runAt).toBe('')

      let prevented = false
      let stopped = false
      f.onTzKeydown({
        key: 'Escape',
        preventDefault: () => { prevented = true },
        stopPropagation: () => { stopped = true },
      } as unknown as KeyboardEvent)

      expect(prevented).toBe(true)
      expect(stopped).toBe(true)
      expect(f.tzOpen.value).toBe(false)
      expect(f.tzQuery.value).toBe('Europe/Vilnius')
      expect(f.props.timeZone).toBe('Europe/Vilnius')
      expect(f.props.runAt).toBe(originalRunAt)
    } finally {
      f.dispose()
    }
  })

  it('keeps at least one weekday selected and resets tzOpen/tzFiltering on syncFromProps', () => {
    const f = mountScheduleFields({ type: 'cron', schedule: '0 9 * * 1' })
    try {
      expect(f.builder.weeklyDays).toEqual([1])
      f.toggleWeekday(1)
      expect(f.builder.weeklyDays).toEqual([1])

      f.toggleWeekday(3)
      expect(f.builder.weeklyDays).toEqual([1, 3])
      expect(f.props.schedule).toBe('0 9 * * 1,3')

      f.openTzList()
      f.onTzInput({ target: { value: 'london' } } as unknown as Event)
      expect(f.tzOpen.value).toBe(true)
      expect(f.tzFiltering.value).toBe(true)

      f.props.hydrationKey += 1
      f.syncFromProps()
      expect(f.tzOpen.value).toBe(false)
      expect(f.tzFiltering.value).toBe(false)
    } finally {
      f.dispose()
    }
  })

  it('updates interval and monthly day via FormSelect handlers and ignores invalid monthly days', () => {
    const f = mountScheduleFields({ type: 'cron', schedule: '0 9 * * 1-5' })
    try {
      f.selectCadence('interval')
      f.onIntervalChange('*/15 * * * *')
      expect(f.builder.intervalExpr).toBe('*/15 * * * *')
      expect(f.props.schedule).toBe('*/15 * * * *')

      f.selectCadence('monthly')
      f.onMonthlyDayChange('15')
      expect(f.builder.monthlyDay).toBe(15)
      expect(f.props.schedule).toBe('0 9 15 * *')

      for (const invalid of ['0', '31', 'abc']) {
        f.onMonthlyDayChange(invalid)
        expect(f.builder.monthlyDay).toBe(15)
        expect(f.props.schedule).toBe('0 9 15 * *')
      }
    } finally {
      f.dispose()
    }
  })

  it('explains that thread placement and title apply only when first created', () => {
    const creating = mountScheduleFields({ editing: false, hasExistingThread: false })
    try {
      expect(creating.threadPlacementHint.value).toBe('Where this schedule’s thread appears in Threads when first created.')
      expect(creating.threadTitleHint.value).toBe('Optional title applied when this schedule’s thread is first created.')
    } finally {
      creating.dispose()
    }

    const editingFresh = mountScheduleFields({ editing: true, hasExistingThread: false })
    try {
      expect(editingFresh.threadPlacementHint.value).toBe('Where this schedule’s thread appears in Threads when first created.')
      expect(editingFresh.threadTitleHint.value).toBe('Optional title applied when this schedule’s thread is first created.')
    } finally {
      editingFresh.dispose()
    }

    const editingExisting = mountScheduleFields({ editing: true, hasExistingThread: true })
    try {
      expect(editingExisting.threadPlacementHint.value).toBe('Applies only when this schedule’s thread is first created. This schedule has already run — move its existing thread in Threads.')
      expect(editingExisting.threadTitleHint.value).toBe('Applies only when this schedule’s thread is first created. This schedule has already run — rename its existing thread in Threads.')
    } finally {
      editingExisting.dispose()
    }
  })
})
