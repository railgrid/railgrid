import { computed, ref } from 'vue'
import { describe, expect, it } from 'vitest'
import { providerTypeForHarness } from '@portal/agentkit/modelBrand'
import { isHarnessProviderType } from '../agent-config'
import type { InputCapabilities } from '../types'

const fsSpec = ['node', 'fs'].join(':')
const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }

const agentChatSource = readFileSync(new URL('./AgentChat.vue', import.meta.url), 'utf8')

function buildSteerState(opts: {
  harnessBacked: boolean
  activeRun: boolean
  harnessName?: string
  inputCapabilities?: InputCapabilities
  skillInputCapabilities?: InputCapabilities
}) {
  const harnessBacked = ref(opts.harnessBacked)
  const composerHasActiveRun = ref(opts.activeRun)
  const agent = ref({
    spec: {
      runtime: opts.harnessBacked
        ? { type: 'Harness', harness: opts.harnessName ? { edgeRef: { kind: 'LinuxServer', name: 'box' }, harness: opts.harnessName } : undefined }
        : { type: 'Model' },
    },
  })
  const inputCapabilities = ref(opts.inputCapabilities)
  const skillInputCapabilities = ref(opts.skillInputCapabilities)

  const match = agentChatSource.match(
    /const harnessProviderType = computed\([\s\S]*?const steerUnsupported = computed\([^\n]+\)/,
  )
  if (!match) throw new Error('Could not find steerUnsupported block in AgentChat.vue')
  const fn = new Function(
    'computed',
    'providerTypeForHarness',
    'isHarnessProviderType',
    'harnessBacked',
    'composerHasActiveRun',
    'agent',
    'inputCapabilities',
    'skillInputCapabilities',
    `${match[0]}; return { harnessProviderType, steerSupported, steerUnsupported }`,
  )
  return fn(
    computed,
    providerTypeForHarness,
    isHarnessProviderType,
    harnessBacked,
    composerHasActiveRun,
    agent,
    inputCapabilities,
    skillInputCapabilities,
  ) as {
    harnessProviderType: { value: string }
    steerSupported: { value: boolean }
    steerUnsupported: { value: boolean }
  }
}

describe('AgentChat capability-gated steering', () => {
  it('enables steering for model agents and all ACP harness agents directly from harness name', () => {
    const modelState = buildSteerState({ harnessBacked: false, activeRun: true })
    expect(modelState.steerSupported.value).toBe(true)
    expect(modelState.steerUnsupported.value).toBe(false)

    for (const [harnessName, expectedType] of [
      ['antigravity', 'antigravity'],
      ['claude', 'claude-code'],
      ['codex', 'codex'],
    ] as const) {
      const state = buildSteerState({
        harnessBacked: true,
        activeRun: true,
        harnessName,
      })
      expect(state.harnessProviderType.value).toBe(expectedType)
      expect(state.steerSupported.value).toBe(true)
      expect(state.steerUnsupported.value).toBe(false)
    }
  })

  it('disables steering for unknown harness names', () => {
    const state = buildSteerState({
      harnessBacked: true,
      activeRun: true,
      harnessName: 'custom-unknown',
    })
    expect(state.steerSupported.value).toBe(false)
    expect(state.steerUnsupported.value).toBe(true)
  })

  it('falls back to server inputCapabilities.steer when harness name is unset and fails closed', () => {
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
      harnessName: 'codex',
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
    expect(agentChatSource).toContain('skipNextDraftKeyLoad = true\n      sessionID.value = session\n      activeAnnScope = annotationScope.value\n      sendingDraftKey = isDirect ? \'\' : currentDraftKey.value')
    expect(agentChatSource).toContain('if (stillHere && sessionID.value)')
    expect(agentChatSource).toContain('if (draftLoading || (sending.value && currentDraftKey.value === sendingDraftKey)) return')
  })

  it('exits steer mode for interactive waiting questions, routes Run questions to Respond, and keeps approval gated', () => {
    expect(agentChatSource).toContain('const waitingOnInteractiveQuestion = computed(() => waitingOnQuestion.value && !turn.value?.trigger)')
    expect(agentChatSource).toContain('const waitingOnRunQuestion = computed(() => waitingOnQuestion.value && Boolean(turn.value?.trigger))')
    expect(agentChatSource).toContain('const waitingOnApproval = computed(() => turn.value?.status === \'waiting\' && activeRequestKind.value === \'approval\')')
    expect(agentChatSource).toContain('const composerSteerMode = computed(() => composerHasActiveRun.value && !waitingOnInteractiveQuestion.value)')
    expect(agentChatSource).toContain('const effectiveSteerUnsupported = computed(() => steerUnsupported.value && composerSteerMode.value && !waitingOnRunQuestion.value)')
    expect(agentChatSource).toContain('Enter to send · replaces the open question above')
    expect(agentChatSource).toContain('Enter to send · answers the question and resumes this run')
    expect(agentChatSource).toContain('Approve or deny above first — messages sent here apply once resumed.')
    expect(agentChatSource).toContain('await resolveApproval(dockedQuestion.value.inboxID, \'answer\', content)')
    expect(agentChatSource).toContain(':active-run="composerSteerMode"')
    expect(agentChatSource).toContain(':selection-disabled="sending || composerSteerMode"')
    expect(agentChatSource).toContain('v-if="composerHasActiveRun && !composerHasContent"')
  })
})
