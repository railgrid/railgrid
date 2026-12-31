/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import * as Vue from 'vue'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function loadTs(filePath, imports = {}) {
  const source = await readFile(filePath, 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  const req = (id) => {
    if (id in imports) return imports[id]
    throw new Error(`Unexpected import: ${id}`)
  }
  new Function('require', 'module', 'exports', outputText)(req, mod, mod.exports)
  return mod.exports
}

const mcpApi = await loadTs(path.join(here, '../lib/mcpApi.ts'), {
  './constants': { TENANCY_API: '/services/tenancy' },
})
const { useWorkspaceMcpHealth } = await loadTs(path.join(here, 'useWorkspaceMcpHealth.ts'), {
  vue: Vue,
  '@/auth/session': { authFetch: async () => { throw new Error('unused') } },
  '@/auth/token': { authSessionRevision: () => 0 },
  '@/lib/mcpApi': mcpApi,
})

function addonsResponse(addons) {
  return new Response(
    JSON.stringify({
      jsonrpc: '2.0',
      id: 1,
      result: { contents: [{ text: JSON.stringify({ addons }) }] },
    }),
    { status: 200 },
  )
}

function createVisibilityTarget() {
  let state = 'visible'
  const listeners = new Set()
  return {
    get visibilityState() { return state },
    setState(next) { state = next },
    listenerCount() { return listeners.size },
    addEventListener(type, fn) {
      if (type === 'visibilitychange') listeners.add(fn)
    },
    removeEventListener(type, fn) {
      if (type === 'visibilitychange') listeners.delete(fn)
    },
    emit() {
      for (const fn of [...listeners]) fn()
    },
  }
}

async function flush() {
  await Vue.nextTick()
  await new Promise((resolve) => setTimeout(resolve, 0))
  await Vue.nextTick()
}

function createHarness({ fetchImpl, initial = {} } = {}) {
  const state = Vue.reactive({
    orgUUID: 'org-1',
    workspaceUUID: 'ws-1',
    hasWorkspace: true,
    clusterName: 'cluster-1',
    workspaceType: 'Workspace',
    authToken: 'tok-1',
    section: 'ws-general',
    sessionRevision: 1,
    ...initial,
  })
  const timers = new Map()
  let nextTimerId = 1
  const clearedTimers = []
  const visibilityTarget = createVisibilityTarget()

  const scope = Vue.effectScope()
  const health = scope.run(() =>
    useWorkspaceMcpHealth({
      orgUUID: () => state.orgUUID,
      workspaceUUID: () => state.workspaceUUID,
      hasWorkspace: () => state.hasWorkspace,
      clusterName: () => state.clusterName,
      workspaceType: () => state.workspaceType,
      authToken: () => state.authToken,
      isMcpActive: () => state.section === 'ws-mcp',
      fetchImpl,
      getSessionRevision: () => state.sessionRevision,
      pollMs: 30_000,
      setIntervalImpl: (cb) => {
        const id = nextTimerId++
        timers.set(id, cb)
        return id
      },
      clearIntervalImpl: (id) => {
        clearedTimers.push(id)
        timers.delete(id)
      },
      visibilityTarget,
    }),
  )

  return {
    state,
    health,
    timers,
    clearedTimers,
    visibilityTarget,
    async tickPoll() {
      for (const cb of [...timers.values()]) cb()
      await flush()
    },
    cleanup() {
      health.dispose()
      scope.stop()
    },
  }
}

test('sets unreachableCount from probe response and starts/stops polling on recovery', async () => {
  let addons = [
    { name: 'a', tools: 1 },
    { name: 'b', tools: 0, error: 'connection refused' },
  ]
  let calls = 0
  const h = createHarness({
    fetchImpl: async () => {
      calls++
      return addonsResponse(addons)
    },
  })
  try {
    await flush()
    assert.equal(calls, 1)
    assert.equal(h.health.unreachableCount.value, 1)
    assert.equal(h.timers.size, 1)

    // Recovery clears badge and stops polling.
    addons = [{ name: 'a', tools: 1 }, { name: 'b', tools: 2 }]
    await h.tickPoll()
    assert.equal(calls, 2)
    assert.equal(h.health.unreachableCount.value, 0)
    assert.equal(h.timers.size, 0)
  } finally {
    h.cleanup()
  }
})

test('does not re-probe when switching non-MCP sections or on silent bearer refresh', async () => {
  let calls = 0
  const h = createHarness({
    fetchImpl: async () => {
      calls++
      return addonsResponse([{ name: 'a', tools: 1 }])
    },
  })
  try {
    await flush()
    assert.equal(calls, 1)
    assert.equal(h.timers.size, 0)

    // Navigating across non-MCP sections keeps isMcpActive false.
    h.state.section = 'ws-members'
    await flush()
    h.state.section = 'org-general'
    await flush()
    h.state.section = 'org-billing'
    await flush()
    assert.equal(calls, 1)

    // Silent token refresh keeps sessionRevision identical.
    h.state.authToken = 'tok-2'
    await flush()
    assert.equal(calls, 1)

    // Real session change advances sessionRevision and triggers a probe.
    h.state.sessionRevision = 2
    h.state.authToken = 'tok-3'
    await flush()
    assert.equal(calls, 2)
  } finally {
    h.cleanup()
  }
})

test('stops polling on entering ws-mcp and re-probes when leaving only if alert is active', async () => {
  let addons = [{ name: 'edges', tools: 0, error: 'down' }]
  let calls = 0
  const h = createHarness({
    initial: { section: 'ws-mcp' },
    fetchImpl: async () => {
      calls++
      return addonsResponse(addons)
    },
  })
  try {
    await flush()
    assert.equal(calls, 0)

    // Active alert emitted by WorkspaceMCPSettings triggers probe + polling on leave.
    h.health.setUnreachableCount(1)
    assert.equal(h.timers.size, 0)

    h.state.section = 'ws-general'
    await flush()
    assert.equal(calls, 1)
    assert.equal(h.health.unreachableCount.value, 1)
    assert.equal(h.timers.size, 1)

    // Entering ws-mcp stops polling; emitting 0 and leaving does not probe.
    h.state.section = 'ws-mcp'
    await flush()
    assert.equal(h.timers.size, 0)
    h.health.setUnreachableCount(0)

    h.state.section = 'ws-members'
    await flush()
    assert.equal(calls, 1)
    assert.equal(h.timers.size, 0)
  } finally {
    h.cleanup()
  }
})

test('resets on org/workspace switch and Addon workspace, and drops stale responses', async () => {
  const resolvers = []
  const h = createHarness({
    fetchImpl: () => new Promise((resolve) => { resolvers.push(resolve) }),
  })
  try {
    await Vue.nextTick()
    assert.equal(resolvers.length, 1)

    h.health.setUnreachableCount(2)
    h.state.workspaceUUID = 'ws-2'
    h.state.clusterName = 'cluster-2'
    await Vue.nextTick()

    assert.equal(h.health.unreachableCount.value, 0)
    assert.equal(resolvers.length, 2)

    // Resolve stale probe from ws-1 first — must be ignored.
    resolvers[0](addonsResponse([{ name: 'a', tools: 0, error: 'stale error' }]))
    await flush()
    assert.equal(h.health.unreachableCount.value, 0)

    // Resolve current probe from ws-2.
    resolvers[1](addonsResponse([{ name: 'b', tools: 0, error: 'live error' }]))
    await flush()
    assert.equal(h.health.unreachableCount.value, 1)
    assert.equal(h.timers.size, 1)

    // Switching to an Addon workspace clears alert and stops polling.
    h.state.workspaceType = 'Addon'
    await flush()
    assert.equal(h.health.unreachableCount.value, 0)
    assert.equal(h.timers.size, 0)
    assert.equal(resolvers.length, 2)
  } finally {
    h.cleanup()
  }
})

test('re-probes on visibilitychange only when alert is active and cleans up on dispose', async () => {
  let calls = 0
  const h = createHarness({
    fetchImpl: async () => {
      calls++
      return addonsResponse([{ name: 'a', tools: 0, error: 'down' }])
    },
  })
  try {
    await flush()
    assert.equal(calls, 1)
    assert.equal(h.health.unreachableCount.value, 1)
    assert.equal(h.visibilityTarget.listenerCount(), 1)

    h.visibilityTarget.setState('hidden')
    h.visibilityTarget.emit()
    await flush()
    assert.equal(calls, 1)

    h.visibilityTarget.setState('visible')
    h.visibilityTarget.emit()
    await flush()
    assert.equal(calls, 2)

    h.health.dispose()
    assert.equal(h.timers.size, 0)
    assert.equal(h.visibilityTarget.listenerCount(), 0)

    h.visibilityTarget.emit()
    await flush()
    assert.equal(calls, 2)
  } finally {
    h.cleanup()
  }
})
