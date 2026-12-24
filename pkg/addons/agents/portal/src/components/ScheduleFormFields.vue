<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { Activity, ChevronDown, ChevronRight, Clock, Repeat, X } from 'lucide-vue-next'
import FormSelect from '@portal/portalkit/FormSelect.vue'
import { usePopupHosting } from '@portal/portalkit/useAnchoredPopover'
import { knownTimeZone, validDigestCron } from '../agent-digest-cron'
import {
  buildCronFromBuilderState,
  buildWakeupRFC3339,
  computeNextCronRuns,
  computeQuickWakeup,
  defaultBuilderState,
  describeCronPlain,
  effectiveCronTimeZone,
  filterTimeZones,
  formatRelativeFromNow,
  formatRunTimestamp,
  INTERVAL_PRESETS,
  isIntlTimeZone,
  ordinalDay,
  parseCronToBuilderState,
  parseRunAtToLocal,
  slugifyScheduleName,
  tzOffsetLabel,
  WEEKDAY_ITEMS,
  type QuickWakeupPreset,
  type ScheduleBuilderState,
  type ScheduleCadence,
  type ScheduleMode,
} from '../schedule-builder'
import { parseScheduleInstant } from '../schedule-time'

const props = withDefaults(defineProps<{
  editing: boolean
  hasExistingThread?: boolean
  disabled: boolean
  autofocusName?: boolean
  hydrationKey: number
  name: string
  type: string
  schedule: string
  runAt: string
  timeZone: string
  task: string
  channelRef: string
  sessionMode?: 'none' | 'folder' | 'project'
  sessionFolder?: string
  sessionProject?: string
  sessionTitle?: string
  suspend: boolean
  channelOptions: readonly { value: string; label: string }[]
  sessionModeOptions?: readonly { value: string; label: string }[]
  projectOptions?: readonly { value: string; label: string }[]
  nameError?: string
  timeZoneError?: string
  runAtError?: string
  cronError?: string
  validationNonce?: number
  domPrefix: string
}>(), {
  autofocusName: false,
  hasExistingThread: false,
  sessionMode: 'none',
  sessionFolder: '',
  sessionProject: '',
  sessionTitle: '',
  sessionModeOptions: () => [
    { value: 'none', label: 'None (No project)' },
    { value: 'folder', label: 'Folder' },
    { value: 'project', label: 'Apps Project' },
  ],
  projectOptions: () => [],
  nameError: '',
  timeZoneError: '',
  runAtError: '',
  cronError: '',
  validationNonce: 0,
})

const emit = defineEmits<{
  'update:name': [value: string]
  'update:type': [value: string]
  'update:schedule': [value: string]
  'update:runAt': [value: string]
  'update:timeZone': [value: string]
  'update:task': [value: string]
  'update:channelRef': [value: string]
  'update:sessionMode': [value: 'none' | 'folder' | 'project']
  'update:sessionFolder': [value: string]
  'update:sessionProject': [value: string]
  'update:sessionTitle': [value: string]
  'update:suspend': [value: boolean]
  'clear-error': [field: 'name' | 'timeZone' | 'runAt' | 'cron']
}>()

const MODE_OPTIONS: readonly { value: ScheduleMode; label: string; description: string }[] = [
  { value: 'cron', label: 'Recurring', description: 'Repeats on a cadence' },
  { value: 'wakeup', label: 'One-time', description: 'Runs once at a set time' },
  { value: 'heartbeat', label: 'Heartbeat', description: 'Quiet unless actionable' },
]

const CADENCE_OPTIONS: readonly { value: ScheduleCadence; label: string }[] = [
  { value: 'interval', label: 'Interval' },
  { value: 'daily', label: 'Daily' },
  { value: 'weekly', label: 'Weekly' },
  { value: 'monthly', label: 'Monthly' },
  { value: 'cron', label: 'Cron' },
]

const QUICK_WAKEUP_OPTIONS: readonly { preset: QuickWakeupPreset; label: string }[] = [
  { preset: '1h', label: 'In 1 hour' },
  { preset: 'tomorrow9', label: 'Tomorrow 09:00' },
  { preset: 'nextmon9', label: 'Next Mon 09:00' },
]

const MONTHLY_DAYS = Array.from({ length: 28 }, (_, idx) => ({
  value: String(idx + 1),
  label: ordinalDay(idx + 1),
}))

const builder = reactive<ScheduleBuilderState>(defaultBuilderState())
const wakeupDate = ref('')
const wakeupTime = ref('09:00')
const tzQuery = ref('')
const tzFiltering = ref(false)
const lastCommittedTimeZone = ref('UTC')
const tzOpen = ref(false)
const tzHighlightedIndex = ref(0)
const disclosureOpen = ref(false)

const rawCronInput = ref<HTMLInputElement | null>(null)
const tzInput = ref<HTMLInputElement | null>(null)
const tzListbox = ref<HTMLElement | null>(null)
const tzMenuStyle = ref<Record<string, string>>({})
const { host: tzHost, reset: resetTzHost } = usePopupHosting(tzInput)
const typeGroup = ref<HTMLElement | null>(null)
let tzBlurTimer: ReturnType<typeof setTimeout> | null = null

function updateTzMenuPosition(): void {
  const input = tzInput.value
  if (!input || typeof window === 'undefined') return
  const rect = input.getBoundingClientRect()
  const viewportHeight = window.innerHeight
  const viewportWidth = window.innerWidth
  const gap = 4
  const edge = 8
  const width = Math.min(rect.width, Math.max(viewportWidth - edge * 2, 0))
  const left = Math.min(Math.max(rect.left, edge), Math.max(viewportWidth - width - edge, edge))
  const roomBelow = viewportHeight - rect.bottom - gap - edge
  const roomAbove = rect.top - gap - edge
  const openAbove = roomBelow < 200 && roomAbove > roomBelow
  const maxHeight = Math.min(208, Math.max(openAbove ? roomAbove : roomBelow, 80))
  tzMenuStyle.value = openAbove
    ? {
        position: 'fixed',
        left: `${Math.round(left)}px`,
        bottom: `${Math.round(viewportHeight - rect.top + gap)}px`,
        width: `${Math.round(width)}px`,
        maxHeight: `${Math.round(maxHeight)}px`,
      }
    : {
        position: 'fixed',
        left: `${Math.round(left)}px`,
        top: `${Math.round(rect.bottom + gap)}px`,
        width: `${Math.round(width)}px`,
        maxHeight: `${Math.round(maxHeight)}px`,
      }
}

watch(tzOpen, (open) => {
  if (typeof window === 'undefined') return
  if (open) {
    resetTzHost()
    updateTzMenuPosition()
    window.addEventListener('resize', updateTzMenuPosition, { passive: true })
    window.addEventListener('scroll', updateTzMenuPosition, { capture: true, passive: true })
    void nextTick(() => updateTzMenuPosition())
  } else {
    window.removeEventListener('resize', updateTzMenuPosition)
    window.removeEventListener('scroll', updateTzMenuPosition, true)
  }
})

onBeforeUnmount(() => {
  if (tzBlurTimer) {
    clearTimeout(tzBlurTimer)
    tzBlurTimer = null
  }
  if (typeof window !== 'undefined') {
    window.removeEventListener('resize', updateTzMenuPosition)
    window.removeEventListener('scroll', updateTzMenuPosition, true)
  }
})

const isWakeup = computed(() => props.type === 'wakeup')
const isHeartbeat = computed(() => props.type === 'heartbeat')
const activeTimeZone = computed(() => props.timeZone.trim() || 'UTC')
const isUTC = computed(() => activeTimeZone.value === 'UTC')

const slugPreview = computed(() => slugifyScheduleName(props.name))
const showSlugHelper = computed(() => {
  const trimmed = props.name.trim()
  return !props.editing && Boolean(trimmed) && Boolean(slugPreview.value) && slugPreview.value !== trimmed
})

const currentCron = computed(() => buildCronFromBuilderState(builder))
const effectiveZone = computed(() => effectiveCronTimeZone(currentCron.value, activeTimeZone.value))
const tzValid = computed(() => {
  const trimmed = props.timeZone.trim()
  if (!trimmed || trimmed === 'UTC') return true
  if (!knownTimeZone(trimmed)) return false
  return isWakeup.value ? isIntlTimeZone(trimmed) : true
})
const cronValid = computed(() => validDigestCron(currentCron.value))

const filteredZones = computed(() => filterTimeZones(tzFiltering.value ? tzQuery.value : ''))

const wakeupRFC3339 = computed(() => buildWakeupRFC3339(wakeupDate.value, wakeupTime.value, activeTimeZone.value))
const wakeupValid = computed(() => Boolean(parseScheduleInstant(wakeupRFC3339.value)))
const wakeupInPast = computed(() => {
  const canonical = parseScheduleInstant(wakeupRFC3339.value)
  return Boolean(canonical && Date.parse(canonical) <= Date.now())
})

const readoutValid = computed(() => isWakeup.value ? wakeupValid.value && tzValid.value : cronValid.value && tzValid.value)
const readoutTone = computed<'ok' | 'warn' | 'error'>(() => {
  if (!readoutValid.value) return 'error'
  if (isWakeup.value && wakeupInPast.value) return 'warn'
  return 'ok'
})

const readoutSummary = computed(() => {
  if (!tzValid.value) return 'Unrecognized time zone'
  if (isWakeup.value) {
    if (!wakeupValid.value) return 'Pick a date and time'
    const date = new Date(parseScheduleInstant(wakeupRFC3339.value)!)
    return `Runs once · ${formatRunTimestamp(date, activeTimeZone.value)} (${tzOffsetLabel(activeTimeZone.value, date)})`
  }
  return describeCronPlain(currentCron.value, activeTimeZone.value, builder)
})

const readoutNext = computed(() => {
  if (!tzValid.value) return 'Pick a valid IANA time zone in Delivery & options below'
  if (isWakeup.value) {
    if (!wakeupValid.value) return ''
    if (wakeupInPast.value) return 'Scheduled time is in the past'
    return `Starts ${formatRelativeFromNow(wakeupRFC3339.value)}`
  }
  if (!cronValid.value) return 'Fix the schedule above'
  if (!isIntlTimeZone(effectiveZone.value)) return 'Next run depends on server time zone'
  const runs = computeNextCronRuns(currentCron.value, activeTimeZone.value, 2)
  if (!runs.length) return 'No upcoming run found'
  return `Next: ${runs.map(run => formatRunTimestamp(run, effectiveZone.value)).join('  ·  ')}`
})

const readoutBadgeText = computed(() => {
  if (isWakeup.value) return wakeupValid.value ? wakeupRFC3339.value : 'RFC3339'
  return currentCron.value || '—'
})

const disclosureSummary = computed(() => {
  const channelLabel = props.channelOptions.find(option => option.value === props.channelRef)?.label
    ?? (props.channelRef || 'Primary channel')
  const compactChannel = props.channelRef ? channelLabel : 'Primary channel'
  const stateLabel = props.editing
    ? (props.suspend ? 'Paused' : 'Active')
    : (props.suspend ? 'Starts paused' : 'Starts active')
  return `${activeTimeZone.value} · ${compactChannel} · ${stateLabel}`
})

const CADENCE_SELECT_OPTIONS = computed(() => CADENCE_OPTIONS.map(item => ({ value: item.value, label: item.label })))

watch([() => props.timeZoneError, () => props.validationNonce], ([err]) => {
  if (err) disclosureOpen.value = true
})

function syncFromProps(): void {
  const parsed = parseCronToBuilderState(props.schedule)
  Object.assign(builder, parsed, { weeklyDays: [...parsed.weeklyDays] })

  if (props.runAt) {
    const local = parseRunAtToLocal(props.runAt, props.timeZone.trim() || undefined)
    wakeupDate.value = local.date
    wakeupTime.value = local.time
    const resolvedZone = props.timeZone.trim() || local.timeZone
    tzQuery.value = resolvedZone
    lastCommittedTimeZone.value = resolvedZone
  } else {
    const fallback = computeQuickWakeup('tomorrow9', activeTimeZone.value)
    wakeupDate.value = fallback.date
    wakeupTime.value = fallback.time
    const resolvedZone = props.timeZone.trim() || 'UTC'
    tzQuery.value = resolvedZone
    lastCommittedTimeZone.value = resolvedZone
  }

  tzOpen.value = false
  tzFiltering.value = false
  disclosureOpen.value = props.editing && (
    Boolean(props.channelRef)
    || props.suspend
    || props.sessionMode !== 'none'
    || Boolean(props.sessionFolder)
    || Boolean(props.sessionProject)
    || Boolean(props.sessionTitle)
  )
}

watch(() => props.hydrationKey, () => {
  syncFromProps()
}, { immediate: true })

watch(() => props.timeZone, (zone) => {
  if (!tzOpen.value) tzQuery.value = zone.trim() || 'UTC'
})

function commitCron(): void {
  emit('clear-error', 'cron')
  emit('update:schedule', buildCronFromBuilderState(builder))
}

function commitWakeup(zoneOverride?: string): void {
  emit('clear-error', 'runAt')
  const zone = (zoneOverride ?? activeTimeZone.value).trim() || 'UTC'
  emit('update:runAt', buildWakeupRFC3339(wakeupDate.value, wakeupTime.value, zone))
}

function selectMode(mode: ScheduleMode): void {
  if (props.disabled || props.type === mode) return
  emit('update:type', mode)
  if (mode === 'wakeup') {
    if (!wakeupDate.value || !wakeupTime.value) {
      const next = computeQuickWakeup('tomorrow9', activeTimeZone.value)
      wakeupDate.value = next.date
      wakeupTime.value = next.time
    }
    commitWakeup()
  } else if (!props.schedule.trim()) {
    emit('update:schedule', currentCron.value)
  }
}

async function onModeKeydown(event: KeyboardEvent, currentIndex: number): Promise<void> {
  if (props.disabled) return
  let delta = 0
  if (event.key === 'ArrowRight' || event.key === 'ArrowDown') delta = 1
  else if (event.key === 'ArrowLeft' || event.key === 'ArrowUp') delta = -1
  if (!delta) return
  event.preventDefault()
  const nextIndex = (currentIndex + delta + MODE_OPTIONS.length) % MODE_OPTIONS.length
  selectMode(MODE_OPTIONS[nextIndex].value)
  await nextTick()
  const buttons = typeGroup.value?.querySelectorAll<HTMLButtonElement>('[role="radio"]')
  buttons?.[nextIndex]?.focus()
}

function selectCadence(cadence: ScheduleCadence): void {
  if (props.disabled) return
  if (cadence === 'cron' && builder.cadence !== 'cron') {
    builder.rawCron = buildCronFromBuilderState(builder)
  }
  builder.cadence = cadence
  commitCron()
}

function onIntervalChange(value: string): void {
  builder.intervalExpr = value
  commitCron()
}

function onDailyTimeInput(event: Event): void {
  builder.dailyTime = (event.target as HTMLInputElement).value
  commitCron()
}

function onWeeklyTimeInput(event: Event): void {
  builder.weeklyTime = (event.target as HTMLInputElement).value
  commitCron()
}

function toggleWeekday(day: number): void {
  if (props.disabled) return
  const next = new Set(builder.weeklyDays)
  if (next.has(day)) {
    if (next.size === 1) return
    next.delete(day)
  } else {
    next.add(day)
  }
  builder.weeklyDays = [...next].sort((a, b) => a - b)
  commitCron()
}

function setWeekdays(): void {
  if (props.disabled) return
  builder.weeklyDays = [1, 2, 3, 4, 5]
  commitCron()
}

function setEveryDay(): void {
  if (props.disabled) return
  builder.weeklyDays = [0, 1, 2, 3, 4, 5, 6]
  commitCron()
}

function onMonthlyDayChange(value: string): void {
  const day = Number(value)
  if (!Number.isInteger(day) || day < 1 || day > 28) return
  builder.monthlyDay = day
  commitCron()
}

function onMonthlyTimeInput(event: Event): void {
  builder.monthlyTime = (event.target as HTMLInputElement).value
  commitCron()
}

function onRawCronInput(event: Event): void {
  builder.rawCron = (event.target as HTMLInputElement).value
  commitCron()
}

async function jumpToRawCron(): Promise<void> {
  if (isWakeup.value || props.disabled) return
  builder.rawCron = currentCron.value
  builder.cadence = 'cron'
  commitCron()
  await nextTick()
  rawCronInput.value?.focus()
}

function applyQuickWakeup(preset: QuickWakeupPreset): void {
  if (props.disabled) return
  const next = computeQuickWakeup(preset, activeTimeZone.value)
  wakeupDate.value = next.date
  wakeupTime.value = next.time
  commitWakeup()
}

function onWakeupDateInput(event: Event): void {
  wakeupDate.value = (event.target as HTMLInputElement).value
  commitWakeup()
}

function onWakeupTimeInput(event: Event): void {
  wakeupTime.value = (event.target as HTMLInputElement).value
  commitWakeup()
}

function openTzList(): void {
  if (props.disabled) return
  if (tzBlurTimer) {
    clearTimeout(tzBlurTimer)
    tzBlurTimer = null
  }
  tzOpen.value = true
  tzFiltering.value = false
  const currentIdx = filteredZones.value.indexOf(activeTimeZone.value)
  tzHighlightedIndex.value = currentIdx >= 0 ? currentIdx : 0
  void nextTick(() => {
    tzListbox.value?.scrollIntoView?.({ block: 'nearest' })
  })
}

function closeTzList(): void {
  tzOpen.value = false
  tzFiltering.value = false
}

function selectTimeZone(zone: string): void {
  if (tzBlurTimer) {
    clearTimeout(tzBlurTimer)
    tzBlurTimer = null
  }
  tzQuery.value = zone
  tzFiltering.value = false
  lastCommittedTimeZone.value = zone
  emit('update:timeZone', zone)
  emit('clear-error', 'timeZone')
  if (isWakeup.value) commitWakeup(zone)
  tzOpen.value = false
}

function onTzInput(event: Event): void {
  const value = (event.target as HTMLInputElement).value
  tzQuery.value = value
  tzOpen.value = true
  tzFiltering.value = true
  tzHighlightedIndex.value = 0
  emit('clear-error', 'timeZone')
  const nextZone = value.trim() || 'UTC'
  emit('update:timeZone', nextZone)
  if (isWakeup.value) commitWakeup(nextZone)
}

function onTzBlur(): void {
  tzBlurTimer = setTimeout(() => {
    tzOpen.value = false
    const trimmed = tzQuery.value.trim()
    if (!trimmed) {
      selectTimeZone('UTC')
      return
    }
    if (knownTimeZone(trimmed)) {
      tzQuery.value = trimmed
      lastCommittedTimeZone.value = trimmed
      emit('update:timeZone', trimmed)
    }
  }, 120)
}

async function scrollTzHighlightIntoView(): Promise<void> {
  await nextTick()
  const options = tzListbox.value?.querySelectorAll<HTMLElement>('[role="option"]')
  options?.[tzHighlightedIndex.value]?.scrollIntoView?.({ block: 'nearest' })
}

function onTzKeydown(event: KeyboardEvent): void {
  const list = filteredZones.value
  if (event.key === 'ArrowDown') {
    event.preventDefault()
    if (!tzOpen.value) { openTzList(); void scrollTzHighlightIntoView(); return }
    if (list.length) {
      tzHighlightedIndex.value = (tzHighlightedIndex.value + 1) % list.length
      void scrollTzHighlightIntoView()
    }
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    if (!tzOpen.value) { openTzList(); void scrollTzHighlightIntoView(); return }
    if (list.length) {
      tzHighlightedIndex.value = (tzHighlightedIndex.value - 1 + list.length) % list.length
      void scrollTzHighlightIntoView()
    }
  } else if (event.key === 'Enter' && tzOpen.value) {
    if (list[tzHighlightedIndex.value]) {
      event.preventDefault()
      selectTimeZone(list[tzHighlightedIndex.value])
    }
  } else if (event.key === 'Escape' && tzOpen.value) {
    event.preventDefault()
    event.stopPropagation()
    tzQuery.value = lastCommittedTimeZone.value
    emit('update:timeZone', lastCommittedTimeZone.value)
    if (isWakeup.value) commitWakeup(lastCommittedTimeZone.value)
    closeTzList()
  }
}

function toggleTzDropdown(): void {
  if (props.disabled) return
  if (tzOpen.value) {
    closeTzList()
  } else {
    tzInput.value?.focus()
    openTzList()
  }
}

function toggleActive(): void {
  if (props.disabled) return
  emit('update:suspend', !props.suspend)
}

function onNameInput(event: Event): void {
  emit('clear-error', 'name')
  emit('update:name', (event.target as HTMLInputElement).value)
}

function onTaskInput(event: Event): void {
  emit('update:task', (event.target as HTMLTextAreaElement).value)
}

function onChannelUpdate(value: string): void {
  emit('update:channelRef', value)
}

function onSessionModeUpdate(value: string): void {
  emit('update:sessionMode', value as 'none' | 'folder' | 'project')
}

function onSessionFolderInput(event: Event): void {
  emit('update:sessionFolder', (event.target as HTMLInputElement).value)
}

function onSessionProjectUpdate(value: string): void {
  emit('update:sessionProject', value)
}

function onSessionProjectInput(event: Event): void {
  emit('update:sessionProject', (event.target as HTMLInputElement).value)
}

function onSessionTitleInput(event: Event): void {
  emit('update:sessionTitle', (event.target as HTMLInputElement).value)
}

const threadPlacementHint = computed(() => (
  props.editing && props.hasExistingThread
    ? 'Applies only when this schedule’s thread is first created. This schedule has already run — move its existing thread in Threads.'
    : 'Where this schedule’s thread appears in Threads when first created.'
))

const threadTitleHint = computed(() => (
  props.editing && props.hasExistingThread
    ? 'Applies only when this schedule’s thread is first created. This schedule has already run — rename its existing thread in Threads.'
    : 'Optional title applied when this schedule’s thread is first created.'
))

const idFor = (suffix: string) => `${props.domPrefix}-${suffix}`
</script>

<template>
  <div class="agents-sched-fields">
    <!-- 1. Schedule type segmented cards -->
    <div class="agents-sched-group">
      <div :id="idFor('type-label')" class="agents-sched-label">Schedule type</div>
      <div ref="typeGroup" class="agents-sched-type-grid" role="radiogroup" :aria-labelledby="idFor('type-label')">
        <button
          v-for="(mode, index) in MODE_OPTIONS"
          :key="mode.value"
          type="button"
          role="radio"
          class="agents-sched-type-card"
          :tabindex="type === mode.value ? 0 : -1"
          :aria-checked="type === mode.value"
          :disabled="disabled"
          @click="selectMode(mode.value)"
          @keydown="onModeKeydown($event, index)"
        >
          <span class="agents-sched-type-card__head">
            <Repeat v-if="mode.value === 'cron'" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <Clock v-else-if="mode.value === 'wakeup'" :size="14" :stroke-width="1.75" aria-hidden="true" />
            <Activity v-else :size="14" :stroke-width="1.75" aria-hidden="true" />
            <strong>{{ mode.label }}</strong>
          </span>
          <span class="agents-sched-type-card__desc">{{ mode.description }}</span>
        </button>
      </div>
    </div>

    <!-- 2. Name with live DNS-1123 slug preview -->
    <div v-if="!editing" class="agents-sched-group">
      <div class="agents-sched-label-row">
        <label :for="idFor('name')" class="agents-sched-label">
          Name <span class="agents-sched-req" aria-hidden="true">*</span>
        </label>
        <span v-if="showSlugHelper" class="k-badge k-badge--muted agents-sched-slug-badge">
          Saved as: <strong>{{ slugPreview }}</strong>
        </span>
      </div>
      <input
        :id="idFor('name')"
        :value="name"
        class="k-input"
        name="name"
        aria-label="Name"
        required
        aria-required="true"
        placeholder="daily-digest"
        autocomplete="off"
        :autofocus="autofocusName"
        :disabled="disabled"
        :aria-invalid="nameError ? 'true' : undefined"
        :aria-describedby="nameError ? idFor('name-error') : undefined"
        @input="onNameInput"
      />
      <span v-if="nameError" :id="idFor('name-error')" class="agents-fielderr" role="alert">{{ nameError }}</span>
    </div>

    <!-- 3. When — Visual schedule builder -->
    <div class="agents-sched-when">
      <div class="agents-sched-label">When</div>

      <!-- Recurring / Heartbeat visual cadence builder -->
      <div v-if="!isWakeup" class="agents-sched-when__section">
        <div class="agents-sched-row">
          <div class="agents-sched-sublabel">
            <label :id="idFor('cadence-label')" :for="idFor('cadence')">Repeat</label>
            <FormSelect
              :id="idFor('cadence')"
              class="agents-sched-select-sm"
              :model-value="builder.cadence"
              :options="CADENCE_SELECT_OPTIONS"
              :disabled="disabled"
              :labelledby="idFor('cadence-label')"
              @update:model-value="selectCadence($event as ScheduleCadence)"
            />
          </div>
        </div>

        <div v-if="builder.cadence === 'interval'" class="agents-sched-row">
          <div class="agents-sched-sublabel">
            <label :id="idFor('interval-label')" :for="idFor('interval')">Repeat every</label>
            <FormSelect
              :id="idFor('interval')"
              class="agents-sched-select-sm"
              :model-value="builder.intervalExpr"
              :options="INTERVAL_PRESETS"
              :disabled="disabled"
              :labelledby="idFor('interval-label')"
              @update:model-value="onIntervalChange"
            />
          </div>
        </div>

        <div v-else-if="builder.cadence === 'daily'" class="agents-sched-row">
          <label :for="idFor('daily-time')" class="agents-sched-sublabel">
            At time
            <input
              :id="idFor('daily-time')"
              type="time"
              class="k-input mono agents-sched-time-input"
              :value="builder.dailyTime"
              :disabled="disabled"
              :aria-invalid="cronError ? 'true' : undefined"
              :aria-describedby="cronError ? idFor('cron-error') : undefined"
              @input="onDailyTimeInput"
            />
          </label>
        </div>

        <div v-else-if="builder.cadence === 'weekly'" class="agents-sched-weekly">
          <label :for="idFor('weekly-time')" class="agents-sched-sublabel agents-sched-weekly__time">
            At time
            <input
              :id="idFor('weekly-time')"
              type="time"
              class="k-input mono agents-sched-time-input"
              :value="builder.weeklyTime"
              :disabled="disabled"
              :aria-invalid="cronError ? 'true' : undefined"
              :aria-describedby="cronError ? idFor('cron-error') : undefined"
              @input="onWeeklyTimeInput"
            />
          </label>
          <div class="agents-sched-weekly__days">
            <div class="agents-sched-label-row">
              <span class="agents-sched-sublabel-text">Repeat on</span>
              <span class="agents-sched-quick-links">
                <button type="button" class="k-dashboard-action agents-sched-link" :disabled="disabled" @click="setWeekdays">Weekdays</button>
                <span aria-hidden="true" class="agents-sched-dot-sep">·</span>
                <button type="button" class="k-dashboard-action agents-sched-link" :disabled="disabled" @click="setEveryDay">Every day</button>
              </span>
            </div>
            <div class="agents-sched-days" role="group" aria-label="Days of week">
              <button
                v-for="day in WEEKDAY_ITEMS"
                :key="day.value"
                type="button"
                class="agents-sched-day-btn"
                :aria-label="day.name"
                :aria-pressed="builder.weeklyDays.includes(day.value)"
                :aria-disabled="builder.weeklyDays.length === 1 && builder.weeklyDays.includes(day.value) ? 'true' : undefined"
                :disabled="disabled"
                @click="toggleWeekday(day.value)"
              >{{ day.short }}</button>
            </div>
          </div>
        </div>

        <div v-else-if="builder.cadence === 'monthly'" class="agents-sched-row">
          <div class="agents-sched-sublabel">
            <label :id="idFor('monthly-day-label')" :for="idFor('monthly-day')">Day of month</label>
            <FormSelect
              :id="idFor('monthly-day')"
              class="agents-sched-select-sm"
              :model-value="String(builder.monthlyDay)"
              :options="MONTHLY_DAYS"
              :disabled="disabled"
              :labelledby="idFor('monthly-day-label')"
              @update:model-value="onMonthlyDayChange"
            />
          </div>
          <label :for="idFor('monthly-time')" class="agents-sched-sublabel">
            At time
            <input
              :id="idFor('monthly-time')"
              type="time"
              class="k-input mono agents-sched-time-input"
              :value="builder.monthlyTime"
              :disabled="disabled"
              :aria-invalid="cronError ? 'true' : undefined"
              :aria-describedby="cronError ? idFor('cron-error') : undefined"
              @input="onMonthlyTimeInput"
            />
          </label>
        </div>

        <div v-else class="agents-sched-cron">
          <label :for="idFor('raw-cron')" class="agents-sched-sublabel">
            <span>Cron expression <span class="agents-sched-req" aria-hidden="true">*</span></span>
            <input
              :id="idFor('raw-cron')"
              ref="rawCronInput"
              type="text"
              name="schedule"
              class="k-input mono"
              :value="builder.rawCron"
              placeholder="0 9 * * 1-5"
              autocomplete="off"
              :disabled="disabled"
              :aria-invalid="cronError ? 'true' : undefined"
              :aria-describedby="cronError ? `${idFor('cron-hint')} ${idFor('cron-error')}` : idFor('cron-hint')"
              @input="onRawCronInput"
            />
          </label>
          <div :id="idFor('cron-hint')" class="agents-sched-cron-chips">
            <span class="k-badge k-badge--muted"><em>1</em> min</span>
            <span class="k-badge k-badge--muted"><em>2</em> hour</span>
            <span class="k-badge k-badge--muted"><em>3</em> day</span>
            <span class="k-badge k-badge--muted"><em>4</em> mon</span>
            <span class="k-badge k-badge--muted"><em>5</em> dow</span>
            <span class="agents-hint agents-sched-cron-chips__alt">or <code>@daily</code>, <code>@every 30m</code></span>
          </div>
        </div>
        <span v-if="cronError" :id="idFor('cron-error')" class="agents-fielderr" role="alert">{{ cronError }}</span>
      </div>

      <!-- One-time (wakeup) date & time builder -->
      <div v-else class="agents-sched-when__section">
        <div class="agents-sched-quick-row">
          <span class="agents-hint">Quick set:</span>
          <button
            v-for="item in QUICK_WAKEUP_OPTIONS"
            :key="item.preset"
            type="button"
            class="agents-sched-preset-chip"
            :disabled="disabled"
            @click="applyQuickWakeup(item.preset)"
          >{{ item.label }}</button>
        </div>
        <div class="agents-sched-wakeup-grid">
          <label :for="idFor('wakeup-date')" class="agents-sched-sublabel">
            <span>Date <span class="agents-sched-req" aria-hidden="true">*</span></span>
            <input
              :id="idFor('wakeup-date')"
              type="date"
              class="k-input mono"
              name="runAtDate"
              :value="wakeupDate"
              :disabled="disabled"
              :aria-invalid="runAtError ? 'true' : undefined"
              :aria-describedby="runAtError ? idFor('run-at-error') : undefined"
              @input="onWakeupDateInput"
            />
          </label>
          <label :for="idFor('wakeup-time')" class="agents-sched-sublabel">
            <span>Time <span class="agents-sched-req" aria-hidden="true">*</span></span>
            <input
              :id="idFor('wakeup-time')"
              type="time"
              class="k-input mono"
              name="runAtTime"
              :value="wakeupTime"
              :disabled="disabled"
              :aria-invalid="runAtError ? 'true' : undefined"
              :aria-describedby="runAtError ? idFor('run-at-error') : undefined"
              @input="onWakeupTimeInput"
            />
          </label>
        </div>
        <span v-if="runAtError" :id="idFor('run-at-error')" class="agents-fielderr" role="alert">{{ runAtError }}</span>
      </div>

      <!-- Live Precision Schedule Readout Strip -->
      <div class="agents-sched-readout">
        <div class="agents-sched-readout__copy" aria-live="polite">
          <div class="agents-sched-readout__summary">
            <span
              class="agents-sched-readout__dot"
              :class="`is-${readoutTone}`"
              aria-hidden="true"
            />
            <span>{{ readoutSummary }}</span>
          </div>
          <div v-if="readoutNext" class="agents-sched-readout__next mono">{{ readoutNext }}</div>
        </div>
        <button
          v-if="!isWakeup"
          type="button"
          class="k-badge agents-sched-expr-badge"
          title="Click to edit raw cron expression"
          :disabled="disabled"
          @click="jumpToRawCron"
        >{{ readoutBadgeText }}</button>
        <span v-else class="k-badge agents-sched-expr-badge agents-sched-expr-badge--static">{{ readoutBadgeText }}</span>
      </div>
    </div>

    <!-- 4. Task prompt / Heartbeat checklist -->
    <div class="agents-sched-group">
      <div class="agents-sched-label-row">
        <label :for="idFor('task')" class="agents-sched-label">{{ isHeartbeat ? 'Checklist' : 'Task prompt' }}</label>
        <span v-if="isHeartbeat" class="agents-hint">Reviewed on each pulse</span>
      </div>
      <textarea
        :id="idFor('task')"
        class="k-input"
        :name="isHeartbeat ? 'checklist' : 'task'"
        :rows="isHeartbeat ? 4 : 3"
        :value="task"
        :placeholder="isHeartbeat
          ? '- Any failed deploys since the last pulse?\n- Any PRs waiting on review for more than a day?'
          : 'Summarise today\'s open PRs and post to my channel.'"
        :disabled="disabled"
        :aria-describedby="isHeartbeat ? idFor('checklist-hint') : undefined"
        @input="onTaskInput"
      />
      <span v-if="isHeartbeat" :id="idFor('checklist-hint')" class="agents-hint">The agent stays quiet unless something is actionable.</span>
    </div>

    <!-- 5. Delivery & options (Progressive disclosure — includes Time zone) -->
    <div class="agents-sched-disclosure">
      <button
        type="button"
        class="agents-sched-disclosure__head"
        :aria-expanded="disclosureOpen"
        :aria-controls="idFor('disclosure-panel')"
        @click="disclosureOpen = !disclosureOpen"
      >
        <span class="agents-sched-disclosure__title">
          <ChevronRight
            :size="14"
            :stroke-width="2"
            class="agents-sched-disclosure__chevron"
            :class="{ 'is-open': disclosureOpen }"
            aria-hidden="true"
          />
          Delivery &amp; options
        </span>
        <span class="agents-sched-disclosure__summary">{{ disclosureSummary }}</span>
      </button>
      <div v-show="disclosureOpen" :id="idFor('disclosure-panel')" class="agents-sched-disclosure__body">
        <!-- Searchable IANA Time Zone combobox -->
        <div class="agents-sched-tz">
          <div class="agents-sched-label-row">
            <label :for="idFor('tz')" class="agents-sched-sublabel-text">Time zone</label>
            <span v-if="!isWakeup && !isUTC" class="agents-hint">DST shifts may skip or repeat a local hour</span>
          </div>
          <div class="agents-sched-tz__control">
            <input
              :id="idFor('tz')"
              ref="tzInput"
              type="text"
              name="timeZone"
              role="combobox"
              class="k-input agents-sched-tz__input"
              :value="tzQuery"
              placeholder="Search IANA zone (e.g. Europe/Vilnius, UTC)"
              autocomplete="off"
              :disabled="disabled"
              :aria-expanded="tzOpen"
              aria-autocomplete="list"
              :aria-controls="idFor('tz-listbox')"
              :aria-activedescendant="tzOpen && filteredZones.length ? idFor(`tz-opt-${tzHighlightedIndex}`) : undefined"
              :aria-invalid="timeZoneError ? 'true' : undefined"
              :aria-describedby="timeZoneError ? idFor('tz-error') : undefined"
              @focus="openTzList"
              @blur="onTzBlur"
              @input="onTzInput"
              @keydown="onTzKeydown"
            />
            <button
              v-if="!isUTC"
              type="button"
              class="k-icon-action k-icon-action--quiet agents-sched-tz__clear"
              aria-label="Reset time zone to UTC"
              title="Use UTC"
              :disabled="disabled"
              @mousedown.prevent
              @click="selectTimeZone('UTC')"
            >
              <X :size="12" :stroke-width="2" aria-hidden="true" />
            </button>
            <button
              type="button"
              class="k-icon-action k-icon-action--quiet agents-sched-tz__toggle"
              tabindex="-1"
              aria-label="Toggle time zone list"
              :disabled="disabled"
              @mousedown.prevent
              @click="toggleTzDropdown"
            >
              <ChevronDown :size="14" :stroke-width="1.75" aria-hidden="true" />
            </button>
          </div>
          <Teleport :to="tzHost">
            <div
              v-if="tzOpen"
              :id="idFor('tz-listbox')"
              ref="tzListbox"
              role="listbox"
              class="agents-sched-tz__menu k-menu"
              :style="tzMenuStyle"
              @mousedown.prevent
            >
              <button
                v-for="(zone, index) in filteredZones"
                :id="idFor(`tz-opt-${index}`)"
                :key="zone"
                type="button"
                role="option"
                class="agents-sched-tz__option k-menu-item"
                :class="{ 'is-selected': zone === activeTimeZone, 'is-highlighted': index === tzHighlightedIndex }"
                :aria-selected="zone === activeTimeZone"
                @mousedown.prevent
                @click="selectTimeZone(zone)"
              >
                <span class="agents-sched-tz__name">{{ zone }}</span>
                <span class="mono agents-sched-tz__offset">{{ tzOffsetLabel(zone) }}</span>
              </button>
              <div v-if="!filteredZones.length" class="agents-sched-tz__empty">No matching IANA time zone</div>
            </div>
          </Teleport>
          <span v-if="timeZoneError" :id="idFor('tz-error')" class="agents-fielderr" role="alert">{{ timeZoneError }}</span>
        </div>

        <div class="agents-sched-group">
          <span :id="idFor('channel-label')" class="agents-sched-sublabel-text">Delivery channel</span>
          <FormSelect
            :model-value="channelRef"
            :options="[...channelOptions]"
            :disabled="disabled"
            :labelledby="idFor('channel-label')"
            :describedby="idFor('channel-hint')"
            @update:model-value="onChannelUpdate"
          />
          <span :id="idFor('channel-hint')" class="agents-hint">Where the agent posts results after each run.</span>
        </div>
        <div class="agents-grid2">
          <div class="agents-sched-group">
            <span :id="idFor('thread-mode-label')" class="agents-sched-sublabel-text">Thread placement</span>
            <FormSelect
              :model-value="sessionMode"
              :options="[...sessionModeOptions]"
              :disabled="disabled"
              :labelledby="idFor('thread-mode-label')"
              :describedby="idFor('thread-mode-hint')"
              @update:model-value="onSessionModeUpdate"
            />
            <span :id="idFor('thread-mode-hint')" class="agents-hint">{{ threadPlacementHint }}</span>
          </div>
          <label v-if="sessionMode === 'folder'" class="agents-sched-group">
            <span class="agents-sched-sublabel-text">Folder name</span>
            <input
              :value="sessionFolder"
              class="k-input"
              name="sessionFolder"
              aria-label="Folder name"
              maxlength="128"
              placeholder="Ops / Daily digest"
              :disabled="disabled"
              :aria-describedby="idFor('thread-folder-hint')"
              @input="onSessionFolderInput"
            />
            <span :id="idFor('thread-folder-hint')" class="agents-hint">Grouped in a Threads sidebar folder</span>
          </label>
          <div v-else-if="sessionMode === 'project'" class="agents-sched-group">
            <span :id="idFor('thread-project-label')" class="agents-sched-sublabel-text">Apps Project</span>
            <FormSelect
              v-if="projectOptions.length"
              :model-value="sessionProject"
              :options="[...projectOptions]"
              placeholder="Choose a project"
              :disabled="disabled"
              :labelledby="idFor('thread-project-label')"
              :describedby="idFor('thread-project-hint')"
              @update:model-value="onSessionProjectUpdate"
            />
            <input
              v-else
              :value="sessionProject"
              class="k-input"
              name="sessionProject"
              aria-label="Apps Project"
              maxlength="253"
              placeholder="my-app-project"
              :disabled="disabled"
              :aria-describedby="idFor('thread-project-hint')"
              @input="onSessionProjectInput"
            />
            <span :id="idFor('thread-project-hint')" class="agents-hint">Linked under this project in Threads</span>
          </div>
        </div>
        <label class="agents-sched-group">
          <span class="agents-sched-sublabel-text">Thread title</span>
          <input
            :value="sessionTitle"
            class="k-input"
            name="sessionTitle"
            aria-label="Thread title"
            maxlength="200"
            placeholder="Optional — defaults to run input"
            :disabled="disabled"
            :aria-describedby="idFor('thread-title-hint')"
            @input="onSessionTitleInput"
          />
          <span :id="idFor('thread-title-hint')" class="agents-hint">{{ threadTitleHint }}</span>
        </label>
        <div class="agents-sched-toggle-row">
          <div>
            <div :id="idFor('active-label')" class="agents-sched-toggle-row__title">{{ editing ? 'Active' : 'Start active' }}</div>
            <div :id="idFor('active-desc')" class="agents-hint">
              {{ editing
                ? (suspend ? 'Paused — will not start runs until resumed.' : 'Armed — runs automatically on schedule.')
                : (suspend ? 'Saved in paused state.' : 'Schedule will arm immediately after creation.') }}
            </div>
          </div>
          <button
            type="button"
            class="k-toggle"
            role="switch"
            :aria-checked="!suspend"
            :aria-labelledby="idFor('active-label')"
            :aria-describedby="idFor('active-desc')"
            :disabled="disabled"
            @click="toggleActive"
          >
            <span class="k-toggle__knob" />
          </button>
        </div>
      </div>
    </div>
  </div>
</template>
