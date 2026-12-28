import ts from 'typescript'
import { computed, effectScope, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import { knownTimeZone, validDigestCron } from '../agent-digest-cron'
import * as scheduleBuilder from '../schedule-builder'
import { parseScheduleInstant } from '../schedule-time'
import automationSource from './Automation.vue?raw'
import scheduleFieldsSource from '../components/ScheduleFormFields.vue?raw'
import type { AutomationKind } from './Automation.vue'

const automationScript = automationSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const automationTemplate = automationSource.match(/<template>([\s\S]*)<\/template>/)?.[1] ?? ''
const scheduleFieldsTemplate = scheduleFieldsSource.match(/<template>([\s\S]*)<\/template>/)?.[1] ?? ''
const compiledAutomation = ts.transpileModule(
  automationScript
    .replace(/^export type .*$/gm, '')
    .replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function setupAutomation(opts?: {
  kind?: AutomationKind
  agent?: string
  createRoute?: boolean
  editName?: string
  schedules?: unknown[]
  triggers?: unknown[]
  projects?: { name: string; displayName?: string }[]
}) {
  const store = reactive({
    schedules: { data: opts?.schedules ?? [], loaded: true, hasSnapshot: true, loading: false, error: null },
    triggers: { data: opts?.triggers ?? [], loaded: true, hasSnapshot: true, loading: false, error: null },
    webhooks: { data: [{ metadata: { name: 'github' }, spec: { source: 'github' } }], loaded: true, hasSnapshot: true, loading: false, error: null },
    projects: { data: opts?.projects ?? [{ name: 'todo-app', displayName: 'Todo App' }], loaded: true, hasSnapshot: true, loading: false, error: null },
    agent: () => ({ metadata: { name: opts?.agent ?? 'helper' }, spec: { channels: [] }, status: {} }),
    refresh: vi.fn(async () => {}),
  })
  const props = reactive({
    store,
    api: { cluster: 'cluster-1', ctx: { basePath: '/o/w/addons/agents' } },
    kind: opts?.kind ?? 'schedule',
    agent: opts?.agent ?? 'helper',
    createRoute: opts?.createRoute ?? false,
    createModal: false,
    editName: opts?.editName ?? '',
    workbench: false,
    workbenchActive: true,
  })
  const emit = vi.fn()

  const scope = effectScope()
  const state = scope.run(() =>
    new Function(
      'LoadingSkeleton', 'ResourceDeleteFailure', 'sameDeleteTarget', 'useTableDeletionFeedback',
      'vFocusOnRecovery', 'InlineNotification', 'ModalDialog', 'containModalTab',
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
      return { draft, editing, editingScheduleHasRun, hydrateEdit, draftSession, specOf, projectOptions }`,
    )(
      {}, {}, () => false, () => ({ failures: ref({}), fail: vi.fn(), clear: vi.fn() }),
      {}, {}, {}, () => {},
      computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch,
      {}, {}, {}, {}, {},
      vi.fn(), () => 'automation', () => '', () => false, () => '#automation',
      vi.fn(), {}, {}, {}, {},
      {}, {}, {}, {},
      vi.fn(), vi.fn(), () => (id: string) => id, () => null, () => ({ captureAuthority: vi.fn(), authorityIsCurrent: () => true }), () => ref(0),
      {}, {}, {}, () => '',
      knownTimeZone, validDigestCron, scheduleBuilder.DEFAULT_SCHEDULE_CRON, scheduleBuilder.detectLocalTimeZone,
      scheduleBuilder.isIntlTimeZone, scheduleBuilder.slugifyScheduleName, parseScheduleInstant, () => ({ ready: true, line: '' }),
      () => props, <T,>(p: T) => p, () => emit,
    ),
  )!

  return { state, props, store, emit, dispose: () => scope.stop() }
}

describe('Automation thread placement and title settings', () => {
  it('renders Thread placement, conditional Folder/Apps Project controls, and Thread title', () => {
    expect(automationTemplate).toContain('Thread placement')
    expect(automationTemplate).toContain('v-model="draft.sessionMode"')
    expect(automationTemplate).toContain('v-model="draft.sessionFolder"')
    expect(automationTemplate).toContain('v-model="draft.sessionProject"')
    expect(automationTemplate).toContain('v-model="draft.sessionTitle"')

    expect(automationTemplate.match(/v-model:session-mode="draft\.sessionMode"/g)).toHaveLength(2)
    expect(automationTemplate.match(/v-model:session-folder="draft\.sessionFolder"/g)).toHaveLength(2)
    expect(automationTemplate.match(/v-model:session-project="draft\.sessionProject"/g)).toHaveLength(2)
    expect(automationTemplate.match(/v-model:session-title="draft\.sessionTitle"/g)).toHaveLength(2)
    expect(automationTemplate.match(/:session-mode-options="sessionModeOptions"/g)).toHaveLength(2)
    expect(automationTemplate.match(/:project-options="projectOptions"/g)).toHaveLength(2)
    expect(automationTemplate).toContain(':has-existing-thread="editingScheduleHasRun"')

    expect(scheduleFieldsTemplate).toContain('Thread placement')
    expect(scheduleFieldsTemplate).toContain(':model-value="sessionMode"')
    expect(scheduleFieldsTemplate).toContain(':value="sessionFolder"')
    expect(scheduleFieldsTemplate).toContain(':model-value="sessionProject"')
    expect(scheduleFieldsTemplate).toContain(':value="sessionProject"')
    expect(scheduleFieldsTemplate).toContain('Thread title')
    expect(scheduleFieldsTemplate).toContain(':value="sessionTitle"')
  })

  it('hydrates edit state from spec.session and preserves deleted project names', () => {
    const sched = {
      metadata: { name: 'nightly', uid: 's1' },
      spec: {
        agentRef: 'helper',
        type: 'cron',
        schedule: '0 2 * * *',
        task: 'audit',
        session: { title: 'Nightly Audit', project: 'removed-app' },
      },
    }
    const { state, dispose } = setupAutomation({
      kind: 'schedule',
      editName: 'nightly',
      schedules: [sched],
      projects: [{ name: 'todo-app', displayName: 'Todo App' }],
    })
    try {
      expect(state.draft.sessionMode).toBe('project')
      expect(state.draft.sessionProject).toBe('removed-app')
      expect(state.draft.sessionTitle).toBe('Nightly Audit')
      expect(state.projectOptions.value.map((o: { value: string; label: string }) => o.label)).toEqual([
        'removed-app · not found',
        'Todo App (todo-app)',
      ])
    } finally {
      dispose()
    }
  })

  it('serializes folder, project, title-only, and omitted session specs cleanly', () => {
    const { state, dispose } = setupAutomation({ kind: 'trigger', createRoute: true })
    try {
      state.draft.webhookRef = 'github'
      state.draft.task = 'review'
      state.draft.sessionMode = 'folder'
      state.draft.sessionFolder = '  GitHub / Reviews  '
      state.draft.sessionProject = 'ignored-when-folder-mode'
      state.draft.sessionTitle = '  PR Triage  '
      const folderSpec = state.specOf('trigger', 'helper')
      expect(folderSpec.session).toEqual({ title: 'PR Triage', folder: 'GitHub / Reviews' })

      state.draft.sessionMode = 'project'
      state.draft.sessionProject = 'todo-app'
      state.draft.sessionTitle = '   '
      const projectSpec = state.specOf('trigger', 'helper')
      expect(projectSpec.session).toEqual({ project: 'todo-app' })

      state.draft.sessionMode = 'none'
      state.draft.sessionTitle = 'Custom Title'
      expect(state.specOf('trigger', 'helper').session).toEqual({ title: 'Custom Title' })

      state.draft.sessionTitle = ''
      expect(state.specOf('trigger', 'helper').session).toBeUndefined()

      // Editing preserves base.spec.session.hidden for both true and false even when no other session fields are set.
      expect(state.specOf('trigger', 'helper', {
        metadata: { name: 't-hidden' },
        spec: { agentRef: 'helper', webhookRef: 'github', session: { hidden: true } },
      }).session).toEqual({ hidden: true })
      expect(state.specOf('trigger', 'helper', {
        metadata: { name: 't-visible' },
        spec: { agentRef: 'helper', webhookRef: 'github', session: { hidden: false } },
      }).session).toEqual({ hidden: false })
      state.draft.sessionMode = 'folder'
      state.draft.sessionFolder = 'Ops'
      expect(state.specOf('schedule', 'helper', {
        metadata: { name: 's-hidden' },
        spec: { agentRef: 'helper', type: 'cron', schedule: '0 2 * * *', session: { hidden: true } },
      }).session).toEqual({ folder: 'Ops', hidden: true })
    } finally {
      dispose()
    }
  })

  it('tracks whether the schedule being edited has already run', () => {
    const neverRun = {
      metadata: { name: 'fresh', uid: 's-fresh' },
      spec: { agentRef: 'helper', type: 'cron', schedule: '0 2 * * *', task: 'audit' },
      status: {},
    }
    const fresh = setupAutomation({ kind: 'schedule', editName: 'fresh', schedules: [neverRun] })
    try {
      expect(fresh.state.editingScheduleHasRun.value).toBe(false)
    } finally {
      fresh.dispose()
    }

    const withLastRun = {
      metadata: { name: 'ran-time', uid: 's-time' },
      spec: { agentRef: 'helper', type: 'cron', schedule: '0 2 * * *', task: 'audit' },
      status: { lastRun: '2026-12-24T02:00:00Z' },
    }
    const ranByTime = setupAutomation({ kind: 'schedule', editName: 'ran-time', schedules: [withLastRun] })
    try {
      expect(ranByTime.state.editingScheduleHasRun.value).toBe(true)
    } finally {
      ranByTime.dispose()
    }

    const withLastRunName = {
      metadata: { name: 'ran-name', uid: 's-name' },
      spec: { agentRef: 'helper', type: 'cron', schedule: '0 2 * * *', task: 'audit' },
      status: { lastRunName: 'ran-name-123' },
    }
    const ranByName = setupAutomation({ kind: 'schedule', editName: 'ran-name', schedules: [withLastRunName] })
    try {
      expect(ranByName.state.editingScheduleHasRun.value).toBe(true)
    } finally {
      ranByName.dispose()
    }
  })
})
