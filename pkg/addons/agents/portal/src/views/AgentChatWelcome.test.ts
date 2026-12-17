import ts from 'typescript'
import { computed, nextTick, reactive, ref, shallowRef, watch } from 'vue'
import { describe, expect, it } from 'vitest'
import { welcomeFirstName as extractWelcomeFirstName } from '@portal/agentkit/welcome'
import appSource from '../App.vue?raw'
import { activeMenu, parseRoute, pathFor } from '../routes'
import chatSource from './AgentChat.vue?raw'
import type { RailgridContext } from '../types'

function mountWelcomeLogic(options: {
  initialUser?: RailgridContext['user']
  pendingProject?: string
  projects?: Array<{ name: string; displayName?: string }>
  description?: string
} = {}) {
  const userSlice = chatSource.match(/const agentsRuntime = useAgentsRuntime\(\)[\s\S]*?(?=\n\/\/ ---- sessions)/)?.[0] ?? ''
  expect(userSlice).toContain('liveCtx')
  expect(userSlice).toContain('const user = computed')

  const welcomeSlice = chatSource.match(/const welcomeFirstName = computed[\s\S]*?(?=\n\/\/ A new chat after a sent one)/)?.[0] ?? ''
  expect(welcomeSlice).toContain('welcomeFirstName')
  expect(welcomeSlice).toContain('welcomeHeading')
  expect(welcomeSlice).toContain('extractWelcomeFirstName(')

  const compiled = ts.transpileModule(`${userSlice}\n${welcomeSlice}`, {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText

  const ctxRef = shallowRef<RailgridContext>({
    addon: 'agents',
    user: options.initialUser ?? null,
    cluster: 'c-1',
    orgUUID: 'org-1',
    workspaceUUID: 'ws-1',
    theme: 'light',
    basePath: '/org-1/ws-1/addons/agents',
    subPath: 'threads',
    fetch: (async () => new Response()) as unknown as RailgridContext['fetch'],
    navigate: () => {},
    openTerminal: () => {},
    downloadKubeconfig: async () => {},
  })
  const props = {
    api: { ctx: ctxRef.value },
    pendingProject: options.pendingProject ?? '',
    projects: options.projects ?? [],
  }
  const agentsRuntime = { ctx: ctxRef }
  const agent = ref(options.description ? { spec: { description: options.description } } : undefined)

  const res = new Function(
    'computed', 'props', 'useAgentsRuntime', 'agent', 'extractWelcomeFirstName',
    `${compiled}
    return { user, welcomeFirstName, welcomeHeading, welcomeDescription }`,
  )(computed, props, () => agentsRuntime, agent, extractWelcomeFirstName) as {
    user: { value: RailgridContext['user'] }
    welcomeFirstName: { value: string }
    welcomeHeading: { value: string }
    welcomeDescription: { value: string }
  }

  return {
    ...res,
    setContextUser(nextUser: RailgridContext['user']) {
      ctxRef.value = { ...ctxRef.value, user: nextUser }
    },
  }
}

function mountAppRuntime() {
  const script = appSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const compiled = ts.transpileModule(script.replace(/^import .*$/gm, ''), {
    compilerOptions: { target: ts.ScriptTarget.ES2020 },
  }).outputText

  let unmountHandler: (() => void) | undefined
  let providedRuntime: { ctx: { value: RailgridContext | null }; authorityEpoch: { value: number } } | null = null
  const props = reactive<{ ctx: RailgridContext | null; host?: HTMLElement }>({
    ctx: {
      addon: 'agents',
      user: { id: 'u-1', email: 'cdwilhite0601@example.com' },
      cluster: 'c-1',
      orgUUID: 'org-1',
      workspaceUUID: 'ws-1',
      theme: 'light',
      basePath: '/org-1/ws-1/addons/agents',
      subPath: 'threads',
      fetch: (async () => new Response('{"items":[]}', { status: 200 })) as RailgridContext['fetch'],
      navigate: () => {},
      openTerminal: () => {},
      downloadKubeconfig: async () => {},
    },
  })
  const fakeStore = {
    agents: { data: [] },
    pendingInbox: () => [],
    refreshAll: async () => {},
    refresh: async () => {},
    follow: () => () => {},
  }
  new Function(
    'computed', 'onBeforeUnmount', 'ref', 'shallowRef', 'watch',
    'defineProps', 'Bot', 'Gauge', 'Megaphone', 'Webhook',
    'resolveConfirm', 'ApiClient', 'activeMenu', 'parseRoute', 'pathFor',
    'createStore', 'provideAgentsRuntime', 'provideAgentThreadReturn', 'document', 'setInterval', 'clearInterval',
    compiled,
  )(
    computed, (fn: () => void) => { unmountHandler = fn }, ref, shallowRef, watch,
    () => props, {}, {}, {}, {},
    () => {}, class { constructor() {} }, activeMenu, parseRoute, pathFor,
    () => fakeStore, (runtime: typeof providedRuntime) => { providedRuntime = runtime }, () => {}, { visibilityState: 'hidden' }, () => 1, () => {},
  )
  return { props, getRuntime: () => providedRuntime!, unmount: () => unmountHandler?.() }
}

describe('AgentChat welcome greeting', () => {
  it('reads user from liveCtx and formats welcomeFirstName via welcomeFirstName', () => {
    expect(chatSource).toContain('const liveCtx = computed(() => agentsRuntime?.ctx.value ?? props.api.ctx)')
    expect(chatSource).toContain('const user = computed(() => liveCtx.value?.user ?? null)')
    expect(chatSource).toContain('extractWelcomeFirstName(user.value?.displayName, user.value?.email)')
  })

  it('prefers the first name from displayName over the email local-part', () => {
    const mounted = mountWelcomeLogic({
      initialUser: {
        id: 'u-1',
        email: 'cdwilhite0601@example.com',
        displayName: 'Craig Wilhite',
      },
    })
    expect(mounted.welcomeFirstName.value).toBe('Craig')
    expect(mounted.welcomeHeading.value).toBe('Hey Craig, what should we build today?')
  })

  it('updates reactively when liveCtx.user receives displayName after initial mount', () => {
    const mounted = mountWelcomeLogic({
      initialUser: {
        id: 'u-1',
        email: 'cdwilhite0601@example.com',
      },
    })
    expect(mounted.welcomeHeading.value).toBe('Hey Cdwilhite0601, what should we build today?')

    mounted.setContextUser({
      id: 'u-1',
      email: 'cdwilhite0601@example.com',
      displayName: 'Craig Wilhite',
    })
    expect(mounted.welcomeHeading.value).toBe('Hey Craig, what should we build today?')
  })

  it('propagates updated user.displayName through App.vue runtime ctx without resetting authorityEpoch', async () => {
    const app = mountAppRuntime()
    const runtime = app.getRuntime()
    expect(runtime.authorityEpoch.value).toBe(1)
    expect(runtime.ctx.value?.user).toEqual({ id: 'u-1', email: 'cdwilhite0601@example.com' })

    app.props.ctx = {
      ...app.props.ctx!,
      user: { id: 'u-1', email: 'cdwilhite0601@example.com', displayName: 'Craig Wilhite' },
    }
    await nextTick()

    expect(runtime.authorityEpoch.value).toBe(1)
    expect(runtime.ctx.value?.user).toEqual({
      id: 'u-1',
      email: 'cdwilhite0601@example.com',
      displayName: 'Craig Wilhite',
    })
    app.unmount()
  })

  it('falls back to email local-part when displayName is empty or an email, and to generic greeting when both are empty', () => {
    expect(mountWelcomeLogic({
      initialUser: { id: 'u-1', email: 'craig.wilhite@railgrid.ai', displayName: '' },
    }).welcomeHeading.value).toBe('Hey Craig, what should we build today?')

    expect(mountWelcomeLogic({
      initialUser: { id: 'u-1', email: 'craig.wilhite@railgrid.ai', displayName: 'craig@railgrid.ai' },
    }).welcomeHeading.value).toBe('Hey Craig, what should we build today?')

    expect(mountWelcomeLogic({
      initialUser: { id: 'u-1', email: '' },
    }).welcomeHeading.value).toBe('What should we build today?')
  })

  it('uses the project heading when pendingProject is set', () => {
    const mounted = mountWelcomeLogic({
      initialUser: { id: 'u-1', email: 'cdwilhite0601@example.com', displayName: 'Craig Wilhite' },
      pendingProject: 'billing-app',
      projects: [{ name: 'billing-app', displayName: 'Billing App' }],
    })
    expect(mounted.welcomeHeading.value).toBe('What should we build in Billing App?')
  })
})
