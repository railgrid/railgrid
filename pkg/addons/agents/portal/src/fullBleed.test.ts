import ts from 'typescript'
import { computed, reactive, ref, shallowRef, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import source from './App.vue?raw'
import { activeMenu, parseRoute, pathFor } from './routes'
import type { RailgridContext } from './types'

const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''

const compiled = ts.transpileModule(script.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

function mountSetup(subPath: string, setFullBleed?: RailgridContext['setFullBleed'], overlay = false) {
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
      ...(overlay ? { overlay: { agent: 'helper', selectAgent: () => {}, pageContext: () => null, close: () => {} } } : {}),
    },
  })
  const defineProps = () => props
  const fakeStore = {
    agents: { data: [] },
    pendingInbox: () => [],
    refreshAll: async () => {},
    refresh: async () => {},
    follow: () => () => {},
  }
  const result = new Function(
    'computed', 'onBeforeUnmount', 'ref', 'shallowRef', 'watch',
    'defineProps', 'Bot', 'Gauge', 'Megaphone', 'Webhook',
    'resolveConfirm', 'ApiClient', 'activeMenu', 'parseRoute', 'pathFor',
    'createStore', 'provideAgentsRuntime', 'document', 'setInterval', 'clearInterval',
    `${compiled}
    return { workspaceActive }`,
  )(
    computed, (fn: () => void) => { unmountHandler = fn }, ref, shallowRef, watch,
    defineProps, {}, {}, {}, {},
    () => {}, class { constructor() {} }, activeMenu, parseRoute, pathFor,
    () => fakeStore, () => {}, { visibilityState: 'hidden' }, () => 1, () => {},
  )
  return { props, unmount: () => unmountHandler?.(), ...result }
}

describe('Agents full-bleed layout negotiation', () => {
  it('requests full-bleed on agent workspace routes and resets on unmount', () => {
    const setFullBleed = vi.fn()
    const app = mountSetup('agents/helper/chat', setFullBleed)
    expect(setFullBleed).toHaveBeenLastCalledWith(true)
    expect(app.workspaceActive.value).toBe(true)

    for (const subPath of ['agents/helper/config', 'agents/helper/runs/r-1', 'agents/helper/schedules/create']) {
      app.props.ctx = { ...app.props.ctx!, subPath }
      expect(setFullBleed).toHaveBeenLastCalledWith(true)
    }

    for (const subPath of ['', 'activity', 'channels', 'webhooks', 'create/agent', 'activity/r-1']) {
      app.props.ctx = { ...app.props.ctx!, subPath }
      expect(setFullBleed).toHaveBeenLastCalledWith(false)
      expect(app.workspaceActive.value).toBe(false)
    }

    app.props.ctx = { ...app.props.ctx!, subPath: 'agents/helper/chat' }
    expect(setFullBleed).toHaveBeenLastCalledWith(true)

    app.unmount()
    expect(setFullBleed).toHaveBeenLastCalledWith(false)
  })

  it('never enables full-bleed in overlay mode', () => {
    const overlayFullBleed = vi.fn()
    const app = mountSetup('agents/helper/chat', overlayFullBleed, true)
    expect(overlayFullBleed).toHaveBeenLastCalledWith(false)
    expect(app.workspaceActive.value).toBe(false)
    app.unmount()
  })
})
