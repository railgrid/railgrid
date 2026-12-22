<script setup lang="ts">
// An agent's delegates and its self-configuration: v1's Delegates section and
// Self-configuration disclosure, on the v2 Agent spec. Delegates and the
// self-configuration block save as they are toggled; the spawn limits with a
// button, like the other limits.
import FormSelect from '@portal/portalkit/FormSelect.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import { computed, reactive, ref, watch } from 'vue'
import { Check, ChevronRight } from 'lucide-vue-next'
import { errorMessage, type ApiClient } from '../api'
import { mutate } from '../mutate'
import type { AppStore } from '../store'
import { condition, type Agent, type AgentSelfConfiguration, type SelfConfigApproval, type SelfConfigScope } from '../types'
import { useAgentDOMID, useAuthorityGuard, useStoreRevision } from '../vue/runtime'
import AgentsWorkbenchSection from '../views/AgentsWorkbenchSection.vue'
import ConfigSaveFeedback, { type ConfigSaveStatus } from './ConfigSaveFeedback.vue'
import {
  SELF_CONFIG_APPROVAL_OPTIONS, SELF_CONFIG_SCOPES, delegateNames, delegatesNext, selfConfigBlock, selfConfigOf, validateSpawnLimit,
} from './delegation-config'

const props = withDefaults(defineProps<{
  store: AppStore
  api: ApiClient
  name: string
  surface?: 'workbench' | 'console'
  unifiedLimits?: boolean
  maxSpawnsPerRun?: string
  maxConcurrentSpawns?: string
  spawnsError?: string
  concurrentError?: string
}>(), { surface: 'workbench', unifiedLimits: false })
const emit = defineEmits<{
  'update:maxSpawnsPerRun': [value: string]
  'update:maxConcurrentSpawns': [value: string]
}>()
const domID = useAgentDOMID()
const revision = useStoreRevision(() => props.store)
const { captureAuthority, authorityIsCurrent } = useAuthorityGuard(() => props.store, () => props.api)

type Region = 'delegates' | 'limits' | 'selfConfiguration'
const saveState = reactive<Record<Region, { status: ConfigSaveStatus; error: string }>>({
  delegates: { status: 'idle', error: '' },
  limits: { status: 'idle', error: '' },
  selfConfiguration: { status: 'idle', error: '' },
})

const agent = computed<Agent | undefined>(() => { revision.value; return props.store.agent(props.name) })
const otherAgents = computed(() => { revision.value; return props.store.agents.data.filter(a => a.metadata.name !== props.name) })
const harnessStored = computed(() => agent.value?.spec.runtime?.type === 'Harness')
const delegatesCondition = computed(() => agent.value ? condition(agent.value, 'DelegatesResolved') : undefined)
const selfConfigured = computed(() => agent.value ? condition(agent.value, 'SelfConfigured') : undefined)
const selfConfig = computed(() => agent.value ? selfConfigOf(agent.value) : selfConfigOf(undefined))

const localMaxSpawnsPerRun = ref('')
const localMaxConcurrentSpawns = ref('')
const localLimitsDirty = ref(false)
let localHydrated = false
let localHydratedVersion = ''
let scopeGeneration = 0

function pickFreshAgent(patched: Agent): Agent {
  const stored = agent.value
  if (!stored) return patched
  const sGen = stored.metadata.generation
  const pGen = patched.metadata.generation
  if (typeof sGen === 'number' && typeof pGen === 'number' && sGen !== pGen) {
    return pGen > sGen ? patched : stored
  }
  const sVer = stored.metadata.resourceVersion || ''
  const pVer = patched.metadata.resourceVersion || ''
  if (!sVer) return patched
  if (!pVer) return stored
  if (/^\d+$/.test(sVer) && /^\d+$/.test(pVer)) {
    try { return BigInt(pVer) > BigInt(sVer) ? patched : stored } catch { /* fall through */ }
  }
  return pVer === sVer ? stored : patched
}

watch([() => props.store, () => props.name], () => {
  scopeGeneration += 1
  localLimitsDirty.value = false
  localHydrated = false
  localHydratedVersion = ''
  for (const region of Object.values(saveState)) {
    region.status = 'idle'
    region.error = ''
  }
  const current = agent.value
  if (current) {
    localMaxSpawnsPerRun.value = current.spec.limits?.maxSpawnsPerRun ? String(current.spec.limits.maxSpawnsPerRun) : ''
    localMaxConcurrentSpawns.value = current.spec.limits?.maxConcurrentSpawns ? String(current.spec.limits.maxConcurrentSpawns) : ''
    localHydrated = true
    localHydratedVersion = current.metadata.resourceVersion || ''
  } else {
    localMaxSpawnsPerRun.value = ''
    localMaxConcurrentSpawns.value = ''
  }
}, { flush: 'sync' })

watch(agent, a => {
  if (!a || saveState.limits.status === 'pending') return
  const version = a.metadata.resourceVersion || ''
  if (localHydrated && version && version === localHydratedVersion) return
  if (localHydrated && localLimitsDirty.value) {
    localHydratedVersion = version
    return
  }
  localHydrated = true
  localHydratedVersion = version
  localMaxSpawnsPerRun.value = a.spec.limits?.maxSpawnsPerRun ? String(a.spec.limits.maxSpawnsPerRun) : ''
  localMaxConcurrentSpawns.value = a.spec.limits?.maxConcurrentSpawns ? String(a.spec.limits.maxConcurrentSpawns) : ''
  localLimitsDirty.value = false
}, { immediate: true })
const maxSpawnsPerRun = computed({
  get: () => props.unifiedLimits ? (props.maxSpawnsPerRun ?? '') : localMaxSpawnsPerRun.value,
  set: (value: string) => {
    if (props.unifiedLimits) emit('update:maxSpawnsPerRun', value)
    else {
      localMaxSpawnsPerRun.value = value
      localLimitsDirty.value = true
    }
  },
})
const maxConcurrentSpawns = computed({
  get: () => props.unifiedLimits ? (props.maxConcurrentSpawns ?? '') : localMaxConcurrentSpawns.value,
  set: (value: string) => {
    if (props.unifiedLimits) emit('update:maxConcurrentSpawns', value)
    else {
      localMaxConcurrentSpawns.value = value
      localLimitsDirty.value = true
    }
  },
})
const spawnsError = computed(() => props.unifiedLimits ? (props.spawnsError ?? validateSpawnLimit(maxSpawnsPerRun.value, 20)) : validateSpawnLimit(localMaxSpawnsPerRun.value, 20))
const concurrentError = computed(() => props.unifiedLimits ? (props.concurrentError ?? validateSpawnLimit(maxConcurrentSpawns.value, 8)) : validateSpawnLimit(localMaxConcurrentSpawns.value, 8))

async function save(region: Region, spec: Record<string, unknown>, label: string): Promise<void> {
  if (saveState[region].status === 'pending' || !agent.value) return
  const authority = captureAuthority()
  const name = props.name
  const gen = scopeGeneration
  const submitted = region === 'limits'
    ? { maxSpawnsPerRun: localMaxSpawnsPerRun.value, maxConcurrentSpawns: localMaxConcurrentSpawns.value }
    : null
  const isCurrent = () => gen === scopeGeneration && authorityIsCurrent(authority, { ignoreRoute: true }) && props.name === name
  saveState[region].status = 'pending'
  saveState[region].error = ''
  const result = await mutate(authority.store, {
    run: () => authority.api.patchAgent(name, { spec }),
    failure: `Could not save ${label}`,
    reload: ['agents'],
    awaitReload: true,
    onFailure: e => {
      if (!isCurrent()) return false
      saveState[region].status = 'error'
      saveState[region].error = `Could not save ${label}. ${errorMessage(e)}`
      return true
    },
  })
  if (isCurrent() && result) {
    saveState[region].status = 'saved'
    if (region === 'limits' && submitted) {
      const unchanged = localMaxSpawnsPerRun.value === submitted.maxSpawnsPerRun
        && localMaxConcurrentSpawns.value === submitted.maxConcurrentSpawns
      if (unchanged) {
        const latest = pickFreshAgent(result)
        localMaxSpawnsPerRun.value = latest.spec.limits?.maxSpawnsPerRun ? String(latest.spec.limits.maxSpawnsPerRun) : ''
        localMaxConcurrentSpawns.value = latest.spec.limits?.maxConcurrentSpawns ? String(latest.spec.limits.maxConcurrentSpawns) : ''
        localLimitsDirty.value = false
        localHydrated = true
        localHydratedVersion = latest.metadata.resourceVersion || localHydratedVersion
      }
    }
  }
}

function setDelegate(delegate: string, on: boolean): void {
  if (!agent.value) return
  const next = delegatesNext(agent.value, delegate, on)
  void save('delegates', { delegates: next.length ? next.map(name => ({ name })) : null }, 'delegates')
}

function saveLimits(): void {
  if (spawnsError.value || concurrentError.value) return
  const n = (v: string) => (v.trim() ? Number(v.trim()) : null)
  void save('limits', { limits: { maxSpawnsPerRun: n(maxSpawnsPerRun.value), maxConcurrentSpawns: n(maxConcurrentSpawns.value) } }, 'delegation limits')
}

function setSelfConfig(change: Partial<ReturnType<typeof selfConfigOf>>): void {
  if (!agent.value) return
  const block: AgentSelfConfiguration | null = selfConfigBlock(agent.value, change)
  if (!block) return
  void save('selfConfiguration', { selfConfiguration: block }, 'self configuration')
}

function setScope(scope: SelfConfigScope, on: boolean): void {
  const scopes = selfConfig.value.scopes
  setSelfConfig({ scopes: on ? [...new Set([...scopes, scope])] : scopes.filter(name => name !== scope) })
}

function setApproval(value: string): void {
  const approval = SELF_CONFIG_APPROVAL_OPTIONS.find(option => option.value === value)?.value as SelfConfigApproval | undefined
  if (approval) setSelfConfig({ approval })
}
</script>

<template>
  <template v-if="agent">
    <component
      :is="surface === 'console' ? ResourceSectionCard : AgentsWorkbenchSection"
      v-if="otherAgents.length || delegateNames(agent).length"
      :class="surface === 'workbench' ? 'agents-config-sec' : undefined"
      :eyebrow="surface === 'console' ? 'Delegation' : undefined"
      :heading-id="domID('agent-delegates-heading')"
      title="Delegates"
      description="Agents this one may hand work to, with the delegate, spawn and join tools. A delegated task runs as the delegate, with the delegate’s tools and approvals; this agent is granted only the right to start it."
    >
      <div :class="surface === 'console' ? 'agents-console-form' : undefined">
        <div v-if="surface === 'console'" class="agents-console-switch-list" data-delegates>
          <div v-for="other in otherAgents" :key="other.metadata.name" class="agents-console-switch-row">
            <span class="agents-console-switch-row__label">{{ other.spec?.displayName || other.metadata.name }}</span>
            <button
              type="button"
              class="k-toggle"
              role="switch"
              :aria-checked="delegateNames(agent).includes(other.metadata.name)"
              :aria-label="`Allow delegating to ${other.spec?.displayName || other.metadata.name}`"
              :disabled="saveState.delegates.status === 'pending'"
              @click="setDelegate(other.metadata.name, !delegateNames(agent).includes(other.metadata.name))"
            >
              <span class="k-toggle__knob" />
            </button>
          </div>
        </div>
        <div v-else class="agents-checkrow" data-delegates>
          <label v-for="other in otherAgents" :key="other.metadata.name" class="agents-check k-checkbox-hit">
            <input class="k-checkbox" type="checkbox" :checked="delegateNames(agent).includes(other.metadata.name)" :disabled="saveState.delegates.status === 'pending'" @change="setDelegate(other.metadata.name, ($event.target as HTMLInputElement).checked)" />
            {{ other.spec?.displayName || other.metadata.name }}
          </label>
        </div>
        <p v-for="missing in delegateNames(agent).filter(n => !otherAgents.some(o => o.metadata.name === n))" :key="missing" class="agents-hint agents-warn-inline">
          Delegate “{{ missing }}” is not an agent of this workspace.
          <button class="k-btn k-btn--ghost" type="button" :disabled="saveState.delegates.status === 'pending'" @click="setDelegate(missing, false)">Remove</button>
        </p>
        <p v-if="delegatesCondition && delegatesCondition.status !== 'True'" class="agents-hint agents-warn-inline" role="status">{{ delegatesCondition.message }}</p>
        <ConfigSaveFeedback :id="domID('agent-delegates-save-feedback')" action="delegates" :status="saveState.delegates.status" :error="saveState.delegates.error" />

        <div v-if="delegateNames(agent).length" class="agents-grid2">
          <label>
            <span :id="domID('agent-max-spawns-label')">Tasks per turn</span>
            <input v-model="maxSpawnsPerRun" class="k-input" inputmode="numeric" placeholder="10" :aria-labelledby="domID('agent-max-spawns-label')" :aria-describedby="domID('agent-max-spawns-hint')" :aria-invalid="spawnsError ? 'true' : undefined" />
            <span :id="domID('agent-max-spawns-hint')" class="agents-hint" :class="{ 'agents-fielderr': spawnsError }">{{ spawnsError || 'How many tasks one turn may hand over, at most 20. Blank is 10.' }}</span>
          </label>
          <label>
            <span :id="domID('agent-max-concurrent-label')">Tasks at once</span>
            <input v-model="maxConcurrentSpawns" class="k-input" inputmode="numeric" placeholder="4" :aria-labelledby="domID('agent-max-concurrent-label')" :aria-describedby="domID('agent-max-concurrent-hint')" :aria-invalid="concurrentError ? 'true' : undefined" />
            <span :id="domID('agent-max-concurrent-hint')" class="agents-hint" :class="{ 'agents-fielderr': concurrentError }">{{ concurrentError || 'How many of them may work at the same time, at most 8. Blank is 4.' }}</span>
          </label>
        </div>
        <div v-if="delegateNames(agent).length && !unifiedLimits" class="agents-form-actions">
          <button class="k-btn k-btn--ghost" type="button" :disabled="saveState.limits.status === 'pending' || Boolean(spawnsError || concurrentError)" @click="saveLimits"><Check :stroke-width="1.75" aria-hidden="true" /> Save limits</button>
          <ConfigSaveFeedback :id="domID('agent-limits-save-feedback')" action="delegation limits" :status="saveState.limits.status" :error="saveState.limits.error" />
        </div>
        <p v-else-if="delegateNames(agent).length && unifiedLimits" class="agents-hint">Delegation limits save with the sticky Save changes bar below.</p>
      </div>
    </component>

    <ResourceSectionCard
      v-if="surface === 'console'"
      eyebrow="Autonomy"
      title="Self-configuration"
      description="Let this agent change its own setup as it learns what you need. It can never change its tools, runtime, autonomy, limits, channels, delegates, or these settings."
      data-self-configuration
    >
      <div class="agents-console-form">
        <p v-if="harnessStored" class="agents-hint" data-self-config-harness>
          The coding harness reaches these tools as an MCP server named <code>agent</code>: this add-on’s endpoint, through kcp, with the agent’s own token. The harness asks you before it calls one.
        </p>
        <div class="agents-console-switch-row">
          <span :id="domID('agent-self-config-switch-label')" class="agents-console-switch-row__label">Let this agent configure itself</span>
          <button
            type="button"
            class="k-toggle"
            role="switch"
            :aria-checked="selfConfig.enabled"
            :aria-labelledby="domID('agent-self-config-switch-label')"
            :disabled="saveState.selfConfiguration.status === 'pending'"
            @click="setSelfConfig({ enabled: !selfConfig.enabled })"
          >
            <span class="k-toggle__knob" />
          </button>
        </div>
        <template v-if="selfConfig.enabled">
          <fieldset class="agents-permission-group">
            <legend>It may change</legend>
            <div class="agents-checkrow">
              <label v-for="scope in SELF_CONFIG_SCOPES" :key="scope.name" class="agents-check k-checkbox-hit"><input class="k-checkbox" type="checkbox" :checked="selfConfig.scopes.includes(scope.name)" :disabled="saveState.selfConfiguration.status === 'pending' || (selfConfig.scopes.length === 1 && selfConfig.scopes.includes(scope.name))" @change="setScope(scope.name, ($event.target as HTMLInputElement).checked)" /> {{ scope.label }}</label>
            </div>
          </fieldset>
          <div class="agents-grid2">
            <label><span :id="domID('agent-self-config-approval-label')">Ask me to approve</span><FormSelect :model-value="selfConfig.approval" :options="SELF_CONFIG_APPROVAL_OPTIONS" :disabled="saveState.selfConfiguration.status === 'pending'" :labelledby="domID('agent-self-config-approval-label')" :describedby="domID('agent-self-config-approval-hint')" @update:model-value="setApproval($event)" /><span :id="domID('agent-self-config-approval-hint')" class="agents-hint">Schedules, triggers and delegated tasks run with nobody watching, and a trigger’s task may carry text from outside. Changes take effect from the agent’s next turn.</span></label>
          </div>
        </template>
        <p v-if="selfConfigured?.status === 'True'" class="agents-hint" data-self-configured>Last change: {{ selfConfigured.message }}</p>
        <ConfigSaveFeedback :id="domID('agent-self-config-save-feedback')" action="self configuration" :status="saveState.selfConfiguration.status" :error="saveState.selfConfiguration.error" />
      </div>
    </ResourceSectionCard>

    <details v-else class="agents-setting-disclosure" data-self-configuration>
      <summary>
        <h3>
          <span>Self-configuration</span>
          <span class="agents-setting-disclosure__value">{{ saveState.selfConfiguration.status === 'pending' ? 'Saving…' : selfConfig.enabled ? 'Enabled' : 'Disabled' }}</span>
          <ChevronRight :size="16" aria-hidden="true" />
        </h3>
      </summary>
      <div class="agents-setting-disclosure__body">
        <p class="agents-setting-disclosure__description">Let this agent change its own setup as it learns what you need. It can never change its tools, runtime, autonomy, limits, channels, delegates, or these settings.</p>
        <p v-if="harnessStored" class="agents-hint" data-self-config-harness>
          The coding harness reaches these tools as an MCP server named <code>agent</code>: this add-on’s endpoint, through kcp, with the agent’s own token. The harness asks you before it calls one.
        </p>
        <label class="agents-check k-checkbox-hit"><input class="k-checkbox" type="checkbox" :checked="selfConfig.enabled" :disabled="saveState.selfConfiguration.status === 'pending'" @change="setSelfConfig({ enabled: ($event.target as HTMLInputElement).checked })" /> Let this agent configure itself</label>
        <template v-if="selfConfig.enabled">
          <fieldset class="agents-permission-group">
            <legend>It may change</legend>
            <div class="agents-checkrow">
              <label v-for="scope in SELF_CONFIG_SCOPES" :key="scope.name" class="agents-check k-checkbox-hit"><input class="k-checkbox" type="checkbox" :checked="selfConfig.scopes.includes(scope.name)" :disabled="saveState.selfConfiguration.status === 'pending' || (selfConfig.scopes.length === 1 && selfConfig.scopes.includes(scope.name))" @change="setScope(scope.name, ($event.target as HTMLInputElement).checked)" /> {{ scope.label }}</label>
            </div>
          </fieldset>
          <div class="agents-grid2">
            <label><span :id="domID('agent-self-config-approval-label')">Ask me to approve</span><FormSelect :model-value="selfConfig.approval" :options="SELF_CONFIG_APPROVAL_OPTIONS" :disabled="saveState.selfConfiguration.status === 'pending'" :labelledby="domID('agent-self-config-approval-label')" :describedby="domID('agent-self-config-approval-hint')" @update:model-value="setApproval($event)" /><span :id="domID('agent-self-config-approval-hint')" class="agents-hint">Schedules, triggers and delegated tasks run with nobody watching, and a trigger’s task may carry text from outside. Changes take effect from the agent’s next turn.</span></label>
          </div>
        </template>
        <p v-if="selfConfigured?.status === 'True'" class="agents-hint" data-self-configured>Last change: {{ selfConfigured.message }}</p>
        <ConfigSaveFeedback :id="domID('agent-self-config-save-feedback')" action="self configuration" :status="saveState.selfConfiguration.status" :error="saveState.selfConfiguration.error" />
      </div>
    </details>
  </template>
</template>
