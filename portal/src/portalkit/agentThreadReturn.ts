import { computed, inject, provide, toValue, type ComputedRef, type InjectionKey, type MaybeRefOrGetter } from 'vue'
import type { AgentThreadReturn } from '../addons/addonContext'

const AGENT_THREAD_RETURN_KEY: InjectionKey<ComputedRef<AgentThreadReturn | undefined>> = Symbol('railgrid-agent-thread-return')

export function provideAgentThreadReturn(source: MaybeRefOrGetter<AgentThreadReturn | undefined>): void {
  provide(AGENT_THREAD_RETURN_KEY, computed(() => toValue(source)))
}

export function useProvidedAgentThreadReturn(): ComputedRef<AgentThreadReturn | undefined> | null {
  return inject(AGENT_THREAD_RETURN_KEY, null)
}
