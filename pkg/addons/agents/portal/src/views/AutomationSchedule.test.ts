import ts from 'typescript'
import { computed, effectScope, nextTick, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { describe, expect, it } from 'vitest'
import { knownTimeZone, validDigestCron } from '../agent-digest-cron'
import * as scheduleBuilder from '../schedule-builder'
import { parseScheduleInstant } from '../schedule-time'
import automationSource from './Automation.vue?raw'
import scheduleFieldsSource from '../components/ScheduleFormFields.vue?raw'

const fieldsScript = scheduleFieldsSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const compiledFields = ts.transpileModule(
  fieldsScript.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, ''),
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
      'FormSelect', 'knownTimeZone', 'validDigestCron',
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
        syncFromProps, selectMode, selectCadence, toggleWeekday,
        openTzList, closeTzList, selectTimeZone, onTzInput, onTzKeydown,
      }`,
    )(
      computed, nextTick, () => {}, reactive, ref, watch,
      {}, {}, {}, {}, {}, {},
      {}, knownTimeZone, validDigestCron,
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

  // Reference onBeforeUnmount import so TS unused-local check stays satisfied.
  void onBeforeUnmount
  return { ...state, props, dispose: () => scope.stop() }
}

describe('Automation schedule redesign', () => {
  it('uses canonical ModalDialog and ScheduleFormFields for schedule creation while keeping triggers intact', () => {
    expect(automationSource).toContain("import ModalDialog from '@portal/portalkit/ModalDialog.vue'")
    expect(automationSource).toContain("import ScheduleFormFields from '../components/ScheduleFormFields.vue'")
    expect(automationSource).toContain('v-else-if="showCreateModal && kind === \'schedule\'"')
    expect(automationSource).toContain(':teleport-to="false"')
    expect(automationSource).toContain(':restore-focus-on-close="false"')
    expect(automationSource).toContain('panel-class="agents-schedule-dialog"')
    expect(automationSource).toContain('v-else-if="kind === \'schedule\'"')
    expect(automationSource).toContain('slugifyScheduleName')
    expect(automationSource).toContain('detectLocalTimeZone')
    expect(automationSource).toContain("draft.type === 'wakeup' && zone && zone !== 'UTC' && !isIntlTimeZone(zone)")
    expect(automationSource).toContain('Name must include at least one letter or number.')
    expect(automationSource).toContain("spec.schedule || (props.kind === 'schedule' && spec.type !== 'wakeup' ? DEFAULT_SCHEDULE_CRON : '')")

    // Trigger flow stays intact.
    expect(automationSource).toContain('<TriggerFilterTester')
    expect(automationSource).toContain('GITHUB_EVENTS')

    // Removed raw CRD jargon & external cron lookup hint.
    expect(automationSource).not.toContain('crontab.guru')
    expect(automationSource).not.toContain('recurring (cron)')
    expect(automationSource).not.toContain('one-shot (runAt)')
    expect(automationSource).not.toContain('heartbeat (checklist)')
    expect(automationSource).not.toContain('Run at (RFC3339)')
  })

  it('implements accessible visual controls in ScheduleFormFields', () => {
    expect(scheduleFieldsSource).toContain('role="radiogroup"')
    expect(scheduleFieldsSource).toContain('role="combobox"')
    expect(scheduleFieldsSource).toContain('aria-activedescendant')
    expect(scheduleFieldsSource).toContain('@click="selectTimeZone(\'UTC\')"')
    expect(scheduleFieldsSource).toContain('onBeforeUnmount')
    expect(scheduleFieldsSource).toContain('role="listbox"')
    expect(scheduleFieldsSource).toContain('role="switch"')
    expect(scheduleFieldsSource).toContain('class="k-toggle"')
    expect(scheduleFieldsSource).toContain('<FormSelect')
    expect(scheduleFieldsSource).toContain('Delivery &amp; options')
    expect(scheduleFieldsSource).toContain("editing ? 'Active' : 'Start active'")
    expect(scheduleFieldsSource).toContain('Saved as:')
    expect(scheduleFieldsSource).not.toContain('crontab.guru')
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
})
