// Follows one Agent until it is ready to talk to (readiness.ts). The kube
// client has no watch through the host fetch, so this reads the Agent on a
// short backoff while it is not ready and stops once it is; the shell's 30s
// poll keeps it current after that. What it reads goes into the store, so
// every page that shows the Agent sees the same object.

import { computed, onBeforeUnmount, ref, watch, type ComputedRef, type Ref } from 'vue'
import type { ApiClient } from '../api'
import { agentReadiness, applyRefusal, readinessPollDelay, refusalHolds, type AgentReadiness, type Refusal } from '../readiness'
import type { AppStore } from '../store'
import type { Agent } from '../types'

export interface AgentReadinessFollow {
  readiness: ComputedRef<AgentReadiness>
  // settled: the first read of this Agent answered (found or not).
  settled: Ref<boolean>
  // rearm is for a turn the server refused as not ready although the page
  // thought it was: the refusal is shown in place of the composer's line,
  // and the Agent is followed again until a read says it is ready.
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

export function useAgentReadiness(getStore: () => AppStore, getApi: () => ApiClient, getName: () => string): AgentReadinessFollow {
  const refusal = ref<Refusal | null>(null)
  const settled = ref(false)
  const readiness = computed<AgentReadiness>(() => {
    const agent = getStore().agent(getName())
    return applyRefusal(agentReadiness(agent), refusal.value, agent?.metadata.resourceVersion)
  })

  let timer: ReturnType<typeof setTimeout> | null = null
  let attempt = 0
  let serial = 0
  let stopped = false

  function clear(): void {
    if (timer) clearTimeout(timer)
    timer = null
  }

  function schedule(): void {
    clear()
    if (stopped || readiness.value.ready) return
    timer = setTimeout(() => { timer = null; void read() }, readinessPollDelay(attempt++))
  }

  async function read(): Promise<void> {
    const run = ++serial
    const store = getStore()
    const name = getName()
    try {
      const agent = await getApi().getAgent(name)
      if (run !== serial || stopped || name !== getName() || store !== getStore()) return
      upsert(store, agent)
      if (refusal.value && !refusalHolds(refusal.value, agent.metadata.resourceVersion, Date.now())) refusal.value = null
    } catch {
      // Not there yet (a create racing its first read) or a blip: the next
      // read tries again.
      if (run !== serial || stopped) return
    }
    settled.value = true
    schedule()
  }

  function start(): void {
    attempt = 0
    clear()
    if (!stopped) void read()
  }

  function rearm(message: string): void {
    const agent = getStore().agent(getName())
    refusal.value = { message, resourceVersion: agent?.metadata.resourceVersion ?? '', until: Date.now() + 10_000 }
    start()
  }

  watch([getStore, getApi, getName], () => { refusal.value = null; settled.value = false; start() }, { immediate: true })
  watch(() => readiness.value.ready, ready => {
    if (ready) clear()
    else if (!timer) start()
  })
  onBeforeUnmount(() => {
    stopped = true
    clear()
  })

  return { readiness, settled, rearm }
}
