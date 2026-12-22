import ts from 'typescript'
import { computed, nextTick, reactive, ref, shallowRef, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import source from './App.vue?raw'
import { activeMenu, parseRoute, pathFor } from './routes'
import type { RailgridContext } from './types'

const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''

const compiled = ts.transpileModule(script.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

function mountSetup(
  subPath: string,
  setFullBleed?: RailgridContext['setFullBleed'],
  overlay = false,
  setAssistantOverlay?: RailgridContext['setAssistantOverlay'],
) {
  let unmountHandler: (() => void) | undefined
  const props = reactive<{ ctx: RailgridContext | null; host?: HTMLElement }>({
    ctx: {
      addon: 'agents',
      user: { id: 'u-1', email: 'admin@example.com' },
      cluster: 'c-1',
      orgUUID: 'org-1',
      workspaceUUID: 'ws-1',
      theme: 'dark',
      basePath: '/org-1/ws-1/addons/agents',
      subPath,
      fetch: (async () => new Response('{"items":[]}', { status: 200 })) as RailgridContext['fetch'],
      navigate: () => {},
      openTerminal: () => {},
      downloadKubeconfig: async () => {},
      ...(setFullBleed ? { setFullBleed } : {}),
      ...(setAssistantOverlay ? { setAssistantOverlay } : {}),
      ...(overlay ? { overlay: { agent: 'helper', selectAgent: () => {}, pageContext: () => null, close: () => {} } } : {}),
    },
  })
  const defineProps = () => props
  const followCalls: string[][] = []
  const refreshCalls: string[] = []
  const refreshAllCalls: string[][] = []
  let stopCount = 0
  const fakeStore = {
    agents: { data: [] },
    pendingInbox: () => [],
    refreshAll: async (keys: string[]) => { refreshAllCalls.push([...keys]) },
    refresh: async (key: string) => { refreshCalls.push(key) },
    follow: (keys: string[]) => {
      followCalls.push([...keys])
      return () => { stopCount += 1 }
    },
  }
  const result = new Function(
    'computed', 'onBeforeUnmount', 'ref', 'shallowRef', 'watch',
    'defineProps', 'Bot', 'Gauge', 'Megaphone', 'Webhook',
    'resolveConfirm', 'ApiClient', 'activeMenu', 'parseRoute', 'pathFor',
    'createStore', 'provideAgentsRuntime', 'provideAgentThreadReturn', 'document', 'setInterval', 'clearInterval',
    `${compiled}
    return { workspaceActive }`,
  )(
    computed, (fn: () => void) => { unmountHandler = fn }, ref, shallowRef, watch,
    defineProps, {}, {}, {}, {},
    () => {}, class { constructor() {} }, activeMenu, parseRoute, pathFor,
    () => fakeStore, () => {}, () => {}, { visibilityState: 'hidden' }, () => 1, () => {},
  )
  return { props, unmount: () => unmountHandler?.(), followCalls, refreshCalls, refreshAllCalls, getStopCount: () => stopCount, ...result }
}

describe('Agents full-bleed layout negotiation', () => {
  it('requests full-bleed on threads and project preview routes and resets on unmount', () => {
    const setFullBleed = vi.fn()
    const app = mountSetup('threads', setFullBleed)
    expect(setFullBleed).toHaveBeenLastCalledWith(true)
    expect(app.workspaceActive.value).toBe(true)

    for (const subPath of ['threads/~agent/helper', 'threads/helper/s-1', 'projects/pto-tracker']) {
      app.props.ctx = { ...app.props.ctx!, subPath }
      expect(setFullBleed).toHaveBeenLastCalledWith(true)
      expect(app.workspaceActive.value).toBe(true)
    }

    for (const subPath of ['', 'agents/helper', 'agents/helper/config', 'agents/helper/tools', 'agents/helper/runs/r-1', 'agents/helper/schedules/create', 'projects', 'activity', 'channels', 'webhooks', 'create/agent', 'activity/r-1']) {
      app.props.ctx = { ...app.props.ctx!, subPath }
      expect(setFullBleed).toHaveBeenLastCalledWith(false)
      expect(app.workspaceActive.value).toBe(false)
    }

    app.props.ctx = { ...app.props.ctx!, subPath: 'threads' }
    expect(setFullBleed).toHaveBeenLastCalledWith(true)

    app.unmount()
    expect(setFullBleed).toHaveBeenLastCalledWith(false)
  })

  it('never enables full-bleed in overlay mode', () => {
    const overlayFullBleed = vi.fn()
    const app = mountSetup('threads', overlayFullBleed, true)
    expect(overlayFullBleed).toHaveBeenLastCalledWith(false)
    expect(app.workspaceActive.value).toBe(false)
    app.unmount()
  })

  it('requests setAssistantOverlay hidden only on threads routes and resets on projects/unmount', () => {
    const setAssistantOverlay = vi.fn()
    const app = mountSetup('threads', undefined, false, setAssistantOverlay)
    expect(setAssistantOverlay).toHaveBeenLastCalledWith('hidden')

    for (const subPath of ['threads/~agent/helper', 'threads/helper/s-1']) {
      app.props.ctx = { ...app.props.ctx!, subPath }
      expect(setAssistantOverlay).toHaveBeenLastCalledWith('hidden')
    }

    for (const subPath of ['', 'projects', 'projects/pto-tracker', 'agents/helper', 'activity']) {
      app.props.ctx = { ...app.props.ctx!, subPath }
      expect(setAssistantOverlay).toHaveBeenLastCalledWith('default')
    }

    app.props.ctx = { ...app.props.ctx!, subPath: 'threads' }
    expect(setAssistantOverlay).toHaveBeenLastCalledWith('hidden')

    app.unmount()
    expect(setAssistantOverlay).toHaveBeenLastCalledWith('default')

    const overlaySpy = vi.fn()
    const overlayApp = mountSetup('threads', undefined, true, overlaySpy)
    expect(overlaySpy).toHaveBeenLastCalledWith('default')
    overlayApp.unmount()
  })

  it('subscribes only to threads slices and keeps watches alive across thread switches', async () => {
    const app = mountSetup('threads')
    await nextTick()
    expect(app.followCalls).toEqual([['agents', 'projects', 'models', 'modelProviders', 'edges']])
    expect(app.refreshAllCalls).toEqual([['agents', 'projects', 'models', 'modelProviders', 'edges']])
    expect(app.refreshCalls).toEqual([])
    expect(app.getStopCount()).toBe(0)

    for (const subPath of ['threads/helper/s-1', 'threads/helper/s-2', 'threads/~agent/helper', 'threads']) {
      app.props.ctx = { ...app.props.ctx!, subPath }
      await nextTick()
    }
    expect(app.followCalls).toHaveLength(1)
    expect(app.refreshAllCalls).toHaveLength(1)
    expect(app.getStopCount()).toBe(0)

    app.props.ctx = { ...app.props.ctx!, subPath: 'agents/helper/config' }
    await nextTick()
    expect(app.getStopCount()).toBe(1)
    expect(app.followCalls).toHaveLength(2)
    expect(app.followCalls[1]).toContain('inbox')
    expect(app.refreshAllCalls).toHaveLength(2)
    expect(app.refreshAllCalls[1]).toContain('inbox')
    app.unmount()
  })
})
