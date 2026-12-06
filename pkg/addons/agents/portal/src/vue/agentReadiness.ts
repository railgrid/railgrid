// Follows one Agent until it is ready to talk to (readiness.ts), and after:
// a watch on the Agent (fieldSelector metadata.name, @portal/portalkit/watch)
// delivers each new version of it as the controller writes its conditions.
// What arrives goes into the store, so every page that shows the Agent sees
// the same object. While the watch is failing it reads the Agent on a short
// backoff instead, until it is ready.

import { computed, onBeforeUnmount, ref, watch, type ComputedRef, type Ref } from 'vue'
import { watchCollection } from '@portal/portalkit/watch'
import { R, type ApiClient } from '../api'
import { agentReadiness, applyRefusal, readinessPollDelay, refusalHolds, type AgentReadiness, type Refusal } from '../readiness'
import type { AppStore } from '../store'
import type { Agent } from '../types'

export interface AgentReadinessFollow {
  readiness: ComputedRef<AgentReadiness>
  // settled: the first read of this Agent answered (found or not).
  settled: Ref<boolean>
  // rearm is for a turn the server refused as not ready although the page
  // thought it was: the refusal is shown in place of the composer's line,
  // until a newer version of the Agent arrives or the refusal runs out.
  rearm: (message: string) => void
}

function upsert(store: AppStore, agent: Agent): void {
  const list = store.agents.data
  const index = list.findIndex(item => item.metadata.name === agent.metadata.name)
  if (index >= 0) {
    const current = list[index]
    if (current.metadata.resourceVersion === agent.metadata.resourceVersion && current.metadata.uid === agent.metadata.uid) return
    const next = [...list]
    next[index] = agent
    store.agents.data = next
    return
  }
  store.agents.data = [...list, agent].sort((a, b) => a.metadata.name.localeCompare(b.metadata.name))
}

const REFUSAL_MS = 10_000

export function useAgentReadiness(getStore: () => AppStore, getApi: () => ApiClient, getName: () => string): AgentReadinessFollow {
  const refusal = ref<Refusal | null>(null)
  const settled = ref(false)
  const readiness = computed<AgentReadiness>(() => {
    const agent = getStore().agent(getName())
    return applyRefusal(agentReadiness(agent), refusal.value, agent?.metadata.resourceVersion)
  })

  let timer: ReturnType<typeof setTimeout> | null = null
  let refusalTimer: ReturnType<typeof setTimeout> | null = null
  let attempt = 0
  let serial = 0
  let stopped = false
  let failing = false
  let unwatch: (() => void) | null = null

  function clear(): void {
    if (timer) clearTimeout(timer)
    timer = null
  }

  // took is one version of the Agent, from the watch or a read.
  function took(store: AppStore, agent: Agent): void {
    upsert(store, agent)
    if (refusal.value && !refusalHolds(refusal.value, agent.metadata.resourceVersion, Date.now())) refusal.value = null
  }

  // schedule is the fallback while the watch is failing.
  function schedule(): void {
    clear()
    if (stopped || !failing || readiness.value.ready) return
    timer = setTimeout(() => { timer = null; void read() }, readinessPollDelay(attempt++))
  }

  async function read(): Promise<void> {
    const run = ++serial
    const store = getStore()
    const name = getName()
    try {
      const agent = await getApi().getAgent(name)
      if (run !== serial || stopped || name !== getName() || store !== getStore()) return
      took(store, agent)
    } catch {
      // Not there yet (a create racing its first read) or a blip: the watch,
      // or the next read, has it.
      if (run !== serial || stopped) return
    }
    settled.value = true
    schedule()
  }

  function start(): void {
    attempt = 0
    clear()
    unwatch?.()
    unwatch = null
    failing = false
    if (stopped) return
    const store = getStore()
    const api = getApi()
    const name = getName()
    if (!store || !api || !name) return
    unwatch = watchCollection(api.ctx.fetch, {
      cluster: api.ctx.cluster,
      ref: R.agents,
      fieldSelector: `metadata.name=${name}`,
    }, {
      onSync: items => {
        if (stopped || store !== getStore()) return
        const agent = items.find(item => item.metadata.name === name) as unknown as Agent | undefined
        if (agent) took(store, agent)
        settled.value = true
      },
      onEvent: (event, items) => {
        if (stopped || store !== getStore() || event.type === 'DELETED') return
        const agent = items.find(item => item.metadata.name === name) as unknown as Agent | undefined
        if (agent) took(store, agent)
      },
      onError: error => {
        failing = !!error
        attempt = 0
        if (failing) void read()
        else clear()
      },
    })
  }

  function rearm(message: string): void {
    const agent = getStore().agent(getName())
    refusal.value = { message, resourceVersion: agent?.metadata.resourceVersion ?? '', until: Date.now() + REFUSAL_MS }
    // A refusal runs out with time, which nothing else would notice.
    if (refusalTimer) clearTimeout(refusalTimer)
    refusalTimer = setTimeout(() => {
      refusalTimer = null
      if (refusal.value && !refusalHolds(refusal.value, getStore().agent(getName())?.metadata.resourceVersion, Date.now())) refusal.value = null
    }, REFUSAL_MS + 50)
    void read()
  }

  watch([getStore, getApi, getName], () => { refusal.value = null; settled.value = false; start() }, { immediate: true })
  onBeforeUnmount(() => {
    stopped = true
    clear()
    if (refusalTimer) clearTimeout(refusalTimer)
    unwatch?.()
    unwatch = null
  })

  return { readiness, settled, rearm }
}
