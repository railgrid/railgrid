import ts from 'typescript'
import { computed, effectScope, nextTick, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import agentsListSource from './AgentsList.vue?raw'
import agentManageSource from './AgentManageView.vue?raw'
import statusBadgeSource from '@portal/portalkit/StatusBadge.vue?raw'
import { isReady, type Agent } from '../types'
import { isDeleting } from './hrefs'
import { mutate } from '../mutate'

const agentsListScript = agentsListSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const agentsListTemplate = agentsListSource.match(/<template>([\s\S]*)<\/template>/)?.[1] ?? ''

const compiledAgentsList = ts.transpileModule(
  agentsListScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function makeAgent(overrides: {
  name?: string
  uid?: string
  displayName?: string
  deletionTimestamp?: string
} = {}): Agent {
  const name = overrides.name ?? 'deathstar-agy'
  return {
    apiVersion: 'agents.ai.railgrid.ai/v1alpha1',
    kind: 'Agent',
    metadata: {
      name,
      uid: overrides.uid ?? `uid-${name}`,
      ...(overrides.deletionTimestamp ? { deletionTimestamp: overrides.deletionTimestamp } : {}),
    },
    spec: {
      displayName: overrides.displayName ?? name,
      runtime: {
        type: 'Harness',
        harness: { edgeRef: { kind: 'LinuxServer', name: 'box' }, harness: '' },
      },
    },
    status: { conditions: [] },
  }
}

function makeStore(initialAgents: Agent[], refreshImpl?: (key: string) => Promise<void>) {
  const store = reactive({
    agents: {
      data: initialAgents,
      loaded: true,
      hasSnapshot: true,
      loading: false,
      error: null as string | null,
    },
    schedules: { data: [] as Array<{ spec: { agentRef: string } }> },
    triggers: { data: [] as Array<{ spec: { agentRef: string } }> },
    pendingInbox: () => [] as Array<{ agentName: string }>,
    agent(name: string) {
      return this.agents.data.find((a: Agent) => a.metadata.name === name)
    },
    refresh: vi.fn(refreshImpl ?? (async () => {})),
  })
  return store
}

function deferred<T = void>() {
  let resolve!: (value: T | PromiseLike<T>) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function setupAgentsList(opts?: {
  agents?: Agent[]
  deleteAgent?: ReturnType<typeof vi.fn>
  refresh?: (key: string) => Promise<void>
  confirm?: boolean
}) {
  const scope = effectScope()
  const initialStore = makeStore(opts?.agents ?? [makeAgent()], opts?.refresh)
  const props = reactive({
    store: initialStore,
    api: {
      ctx: { basePath: '/' },
      agentTemplates: vi.fn(async () => ({ templates: [] })),
      deleteAgent: opts?.deleteAgent ?? vi.fn(async () => {}),
    },
  })
  const emit = vi.fn()
  const deleteFeedback = {
    failures: ref<Record<string, unknown>>({}),
    fail: vi.fn(() => true),
    clear: vi.fn(),
  }
  const confirmDialog = vi.fn(async () => opts?.confirm ?? true)
  const useStoreRevision = () => ref(0)
  const useAuthorityGuard = (getStore: () => typeof initialStore, getApi: () => typeof props.api) => ({
    captureAuthority: () => ({ store: getStore(), api: getApi() }),
    authorityIsCurrent: (authority: { store: typeof initialStore; api: typeof props.api }) =>
      authority.store === props.store && authority.api === props.api,
  })
  const runtimeSummary = () => ({ label: 'Coding harness', blocker: 'Choose a harness in Config' })
  const isHarnessAgent = () => true
  const filterTableRows = (rows: unknown[]) => rows

  let state!: {
    agentRows: { value: Array<{ resourceName: string; deleting: boolean; blocker: string; configuration: string }> }
    deletingAgent: { value: string }
    deletingAgentUID: { value: string }
    requestedDeletes: { value: Record<string, string> }
    selectAgentAction: (name: string, action: string) => Promise<void>
    openAgentRow: (row: Record<string, unknown>) => void
  }

  scope.run(() => {
    state = new Function(
      'LoadingSkeleton', 'ResourceDeleteFailure', 'useTableDeletionFeedback',
      'computed', 'nextTick', 'onMounted', 'ref', 'useId', 'watch',
      'AgentTemplateCards', 'AlertCircle', 'Bot', 'History', 'Loader2', 'Megaphone', 'MessageSquare', 'Plus', 'Search',
      'ActionMenu', 'LayoutSelector', 'ResourcePage', 'ResourceTable', 'ResourceTableActionButton',
      'ResourceTableDeleteButton', 'ResourceTableFilter', 'StatusBadge',
      'confirmDialog', 'readLayoutPreference', 'writeLayoutPreference', 'filterTableRows',
      'pathFor', 'mutate', 'isReady', 'isHarnessAgent', 'runtimeSummary',
      'useAuthorityGuard', 'useStoreRevision', 'isDeleting',
      'defineProps', 'defineEmits',
      `${compiledAgentsList}
      return { agentRows, deletingAgent, deletingAgentUID, requestedDeletes, selectAgentAction, openAgentRow }`,
    )(
      {}, {}, () => deleteFeedback,
      computed, nextTick, () => {}, ref, () => 'desc', watch,
      {}, {}, {}, {}, {}, {}, {}, {}, {},
      {}, {}, {}, {}, {},
      {}, {}, {},
      confirmDialog, () => 'grid', () => {}, filterTableRows,
      (route: { name?: string }) => `agents/${route.name ?? ''}`, mutate, isReady, isHarnessAgent, runtimeSummary,
      useAuthorityGuard, useStoreRevision, isDeleting,
      () => props, () => emit,
    )
  })

  return {
    state,
    props,
    store: initialStore,
    emit,
    deleteFeedback,
    confirmDialog,
    dispose: () => scope.stop(),
  }
}

describe('AgentsList deletion loading state', () => {
  it('renders deleting overlay on cards and standard Deleting badge/actions in the table', () => {
    expect(agentsListTemplate).toContain(":class=\"{ 'agents-card--deleting': row.deleting }\"")
    expect(agentsListTemplate).toContain(':aria-busy="row.deleting || undefined"')
    expect(agentsListTemplate).toContain(":is=\"row.deleting ? 'div' : 'a'\"")
    expect(agentsListTemplate).toContain('class="agents-card__deleting"')
    expect(agentsListTemplate).toContain('<Loader2 class="k-spin"')
    expect(agentsListTemplate).toContain('Deleting {{ row.name }}…')
    expect(agentsListTemplate).toContain('Cleanup continues in the background.')
    expect(agentsListTemplate).toContain(':disabled="!!deletingAgent || row.deleting"')
    expect(agentsListTemplate).toContain(':busy="row.deleting"')

    expect(agentsListTemplate).toContain(':row-interactive="(row: Record<string, unknown>) => !row.deleting"')
    expect(agentsListTemplate).toContain('<template v-if="row.deleting">')
    expect(agentsListTemplate).toContain('<StatusBadge status="Deleting" tone="warning" />')
    expect(agentsListTemplate).not.toContain('Removing agent and its resources…')
    expect(agentsListTemplate).toContain(':busy="Boolean(row.deleting)"')
    expect(agentsListTemplate).toContain(':disabled="!!deletingAgent || Boolean(row.deleting)"')
  })

  it('marks agents with deletionTimestamp as deleting and blocks navigation and actions', async () => {
    const deleteAgent = vi.fn(async () => {})
    const { state, emit, confirmDialog, dispose } = setupAgentsList({
      agents: [makeAgent({ name: 'deathstar-agy', deletionTimestamp: '2026-12-22T12:43:20Z' })],
      deleteAgent,
    })
    try {
      expect(state.agentRows.value[0].deleting).toBe(true)
      expect(state.agentRows.value[0].configuration).toBe('needs-setup')

      state.openAgentRow(state.agentRows.value[0])
      await state.selectAgentAction('deathstar-agy', 'chat')
      await state.selectAgentAction('deathstar-agy', 'runs')
      await state.selectAgentAction('deathstar-agy', 'delete')

      expect(emit).not.toHaveBeenCalled()
      expect(confirmDialog).not.toHaveBeenCalled()
      expect(deleteAgent).not.toHaveBeenCalled()
    } finally {
      dispose()
    }
  })

  it('keeps the agent marked deleting while delete and reload are in flight and after a stale reload', async () => {
    const deleteReq = deferred<void>()
    const reloadReq = deferred<void>()
    const deleteAgent = vi.fn(() => deleteReq.promise)
    const { state, store, dispose } = setupAgentsList({
      agents: [makeAgent({ name: 'deathstar-agy', uid: 'uid-1' })],
      deleteAgent,
      refresh: () => reloadReq.promise,
    })
    try {
      const actionPromise = state.selectAgentAction('deathstar-agy', 'delete')
      await nextTick()
      await Promise.resolve()

      expect(deleteAgent).toHaveBeenCalledWith('deathstar-agy', 'uid-1')
      expect(state.deletingAgent.value).toBe('deathstar-agy')
      expect(state.agentRows.value[0].deleting).toBe(true)

      deleteReq.resolve()
      await nextTick()
      await Promise.resolve()

      // awaitReload keeps deletingAgent active until store.refresh('agents') settles.
      expect(store.refresh).toHaveBeenCalledWith('agents')
      expect(state.deletingAgent.value).toBe('deathstar-agy')
      expect(state.requestedDeletes.value).toEqual({ 'deathstar-agy': 'uid-1' })
      expect(state.agentRows.value[0].deleting).toBe(true)

      // Even if reload returns a stale snapshot without deletionTimestamp, requestedDeletes bridges the gap.
      reloadReq.resolve()
      await actionPromise
      expect(state.deletingAgent.value).toBe('')
      expect(state.deletingAgentUID.value).toBe('')
      expect(state.agentRows.value[0].deleting).toBe(true)
    } finally {
      dispose()
    }
  })

  it('prunes requestedDeletes when the agent disappears or is recreated with a new UID', async () => {
    const { state, store, dispose } = setupAgentsList({
      agents: [makeAgent({ name: 'deathstar-agy', uid: 'uid-1' })],
    })
    try {
      await state.selectAgentAction('deathstar-agy', 'delete')
      expect(state.requestedDeletes.value).toEqual({ 'deathstar-agy': 'uid-1' })
      expect(state.agentRows.value[0].deleting).toBe(true)

      store.agents.data = []
      await nextTick()
      expect(state.requestedDeletes.value).toEqual({})

      // Recreating with the same name and a new UID starts clean.
      store.agents.data = [makeAgent({ name: 'deathstar-agy', uid: 'uid-2' })]
      await nextTick()
      expect(state.agentRows.value[0].deleting).toBe(false)

      // Direct replacement with a new UID also prunes the old pending delete.
      await state.selectAgentAction('deathstar-agy', 'delete')
      expect(state.requestedDeletes.value).toEqual({ 'deathstar-agy': 'uid-2' })
      store.agents.data = [makeAgent({ name: 'deathstar-agy', uid: 'uid-3' })]
      await nextTick()
      expect(state.requestedDeletes.value).toEqual({})
      expect(state.agentRows.value[0].deleting).toBe(false)
    } finally {
      dispose()
    }
  })

  it('clears deleting state if deleteAgent rejects', async () => {
    const deleteAgent = vi.fn(async () => { throw new Error('boom') })
    const { state, deleteFeedback, dispose } = setupAgentsList({
      agents: [makeAgent({ name: 'deathstar-agy', uid: 'uid-1' })],
      deleteAgent,
    })
    try {
      await state.selectAgentAction('deathstar-agy', 'delete')
      expect(state.deletingAgent.value).toBe('')
      expect(state.deletingAgentUID.value).toBe('')
      expect(state.requestedDeletes.value).toEqual({})
      expect(state.agentRows.value[0].deleting).toBe(false)
      expect(deleteFeedback.fail).toHaveBeenCalledWith('uid-1', 'agent', 'deathstar-agy', 'boom')
    } finally {
      dispose()
    }
  })

  it('resets local deletion tracking when props.store changes', async () => {
    const { state, props, dispose } = setupAgentsList({
      agents: [makeAgent({ name: 'deathstar-agy', uid: 'uid-1' })],
    })
    try {
      await state.selectAgentAction('deathstar-agy', 'delete')
      expect(state.requestedDeletes.value).toEqual({ 'deathstar-agy': 'uid-1' })

      props.store = makeStore([makeAgent({ name: 'deathstar-agy', uid: 'uid-1' })])
      expect(state.deletingAgent.value).toBe('')
      expect(state.deletingAgentUID.value).toBe('')
      expect(state.requestedDeletes.value).toEqual({})
      expect(state.agentRows.value[0].deleting).toBe(false)
    } finally {
      dispose()
    }
  })
})

describe('AgentManageView and StatusBadge deleting indicators', () => {
  it('awaits agents reload on deletion and disables deleting actions in AgentManageView', () => {
    expect(agentManageSource).toContain('awaitReload: true')
    expect(agentManageSource).toContain("label: (deleteBusy.value || deleting.value) ? 'Deleting agent…' : 'Delete agent'")
    expect(agentManageSource).toContain('busy: deleteBusy.value || deleting.value')
    expect(agentManageSource).toContain('if (!target || deleting.value) return')
  })

  it('treats deleting statuses as in-progress in StatusBadge', () => {
    expect(statusBadgeSource).toContain("'deleting'")
    expect(statusBadgeSource).toContain("'deleting…'")
  })
})
