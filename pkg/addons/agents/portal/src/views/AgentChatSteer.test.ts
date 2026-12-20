import { computed, ref } from 'vue'
import { describe, expect, it } from 'vitest'
import { isHarnessProviderType } from '../agent-config'
import type { InputCapabilities, Model, ModelProvider } from '../types'

const fsSpec = ['node', 'fs'].join(':')
const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }

const agentChatSource = readFileSync(new URL('./AgentChat.vue', import.meta.url), 'utf8')

function buildSteerState(opts: {
  harnessBacked: boolean
  activeRun: boolean
  selectedModelID?: string
  agentDefaultModelName?: string
  models?: Model[]
  providers?: ModelProvider[]
  inputCapabilities?: InputCapabilities
  skillInputCapabilities?: InputCapabilities
}) {
  const harnessBacked = ref(opts.harnessBacked)
  const composerHasActiveRun = ref(opts.activeRun)
  const selectedModelID = ref(opts.selectedModelID ?? '')
  const agentDefaultModelName = ref(opts.agentDefaultModelName ?? '')
  const modelSlice = ref({ data: opts.models ?? [] })
  const modelProviderSlice = ref({ data: opts.providers ?? [] })
  const inputCapabilities = ref(opts.inputCapabilities)
  const skillInputCapabilities = ref(opts.skillInputCapabilities)

  const match = agentChatSource.match(
    /const harnessProviderType = computed\([\s\S]*?const steerUnsupported = computed\([^\n]+\)/,
  )
  if (!match) throw new Error('Could not find steerUnsupported block in AgentChat.vue')
  const fn = new Function(
    'computed',
    'isHarnessProviderType',
    'harnessBacked',
    'composerHasActiveRun',
    'selectedModelID',
    'agentDefaultModelName',
    'modelSlice',
    'modelProviderSlice',
    'inputCapabilities',
    'skillInputCapabilities',
    `${match[0]}; return { harnessProviderType, steerSupported, steerUnsupported }`,
  )
  return fn(
    computed,
    isHarnessProviderType,
    harnessBacked,
    composerHasActiveRun,
    selectedModelID,
    agentDefaultModelName,
    modelSlice,
    modelProviderSlice,
    inputCapabilities,
    skillInputCapabilities,
  ) as {
    harnessProviderType: { value: string }
    steerSupported: { value: boolean }
    steerUnsupported: { value: boolean }
  }
}

const model = (name: string, provider: string): Model => ({
  apiVersion: 'ai.railgrid.ai/v1alpha1',
  kind: 'Model',
  metadata: { name },
  spec: { providerRef: { name: provider }, model: name },
})

const provider = (name: string, type: string): ModelProvider => ({
  apiVersion: 'ai.railgrid.ai/v1alpha1',
  kind: 'ModelProvider',
  metadata: { name },
  spec: { type },
})

describe('AgentChat capability-gated steering', () => {
  it('enables steering for model agents and all ACP harness agents', () => {
    const modelState = buildSteerState({ harnessBacked: false, activeRun: true })
    expect(modelState.steerSupported.value).toBe(true)
    expect(modelState.steerUnsupported.value).toBe(false)

    for (const type of ['antigravity', 'claude-code', 'codex']) {
      const state = buildSteerState({
        harnessBacked: true,
        activeRun: true,
        selectedModelID: 'm',
        models: [model('m', 'p')],
        providers: [provider('p', type)],
      })
      expect(state.harnessProviderType.value).toBe(type)
      expect(state.steerSupported.value).toBe(true)
      expect(state.steerUnsupported.value).toBe(false)
    }
  })

  it('disables steering for unknown harness provider types', () => {
    const state = buildSteerState({
      harnessBacked: true,
      activeRun: true,
      selectedModelID: 'm',
      models: [model('m', 'p')],
      providers: [provider('p', 'custom-unknown')],
    })
    expect(state.steerSupported.value).toBe(false)
    expect(state.steerUnsupported.value).toBe(true)
  })

  it('falls back to server inputCapabilities.steer when provider slices are not loaded and fails closed', () => {
    const withCap = buildSteerState({
      harnessBacked: true,
      activeRun: true,
      inputCapabilities: { attachments: false, skills: false, resources: true, steer: true },
    })
    expect(withCap.steerSupported.value).toBe(true)
    expect(withCap.steerUnsupported.value).toBe(false)

    const withoutCap = buildSteerState({
      harnessBacked: true,
      activeRun: true,
    })
    expect(withoutCap.steerSupported.value).toBe(false)
    expect(withoutCap.steerUnsupported.value).toBe(true)

    const serverDisabled = buildSteerState({
      harnessBacked: true,
      activeRun: true,
      selectedModelID: 'm',
      models: [model('m', 'p')],
      providers: [provider('p', 'codex')],
      inputCapabilities: { attachments: false, skills: false, resources: true, steer: false },
    })
    expect(serverDisabled.steerSupported.value).toBe(false)
    expect(serverDisabled.steerUnsupported.value).toBe(true)
  })

  it('guards steer() draft persistence against session/agent switches in flight', () => {
    const steerMatch = agentChatSource.match(/async function steer\(content: string\): Promise<void> \{[\s\S]*?\n\}/)
    expect(steerMatch).not.toBeNull()
    const body = steerMatch![0]
    expect(body).toContain('const name = props.name')
    expect(body).toContain('authority.api.steer(name,')
    expect(body).toContain('writeChatDraft(draftAtSend, { content: \'\', contentParts: [] })')
    expect(body).toContain('props.name !== name || sessionID.value !== session')
    expect(body).toContain('authorityIsCurrent(authority) && props.name === name && sessionID.value === session && currentDraftKey.value === draftAtSend')
    expect(body).toContain('sendingDraftKey = draftAtSend')
    expect(agentChatSource).not.toContain('creatingSession')
    expect(agentChatSource).toContain('skipNextDraftKeyLoad = true\n      sessionID.value = session\n      sendingDraftKey = currentDraftKey.value')
    expect(agentChatSource).toContain('if (stillHere && sessionID.value)')
    expect(agentChatSource).toContain('if (draftLoading || (sending.value && currentDraftKey.value === sendingDraftKey)) return')
  })
})
