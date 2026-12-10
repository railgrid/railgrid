import ts from 'typescript'
import { computed, nextTick, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import richComposerSource from '../components/AgentRichComposer.vue?raw'
import chatMessageSource from './ChatMessage.vue?raw'
import chatSource from './AgentChat.vue?raw'
import { draftSkillIDs, sendableContent } from '../chat/view'

const skillsSection = chatSource.match(
  /\/\/ ---- skills \(enabled catalog \+ per-turn \/skill selection\) -------------------[\s\S]*?(?=\nfunction focusComposer)/,
)?.[0] ?? ''

const compiledSkills = ts.transpileModule(
  skillsSection,
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function setupAgentChatSkills(options: {
  runtimeType?: 'Model' | 'Harness'
  catalogSkills?: Array<{ id: string; name: string; description?: string; scope: string; enabled: boolean }>
  supported?: boolean
  reason?: string
} = {}) {
  const props = ref<Record<string, unknown>>({
    name: 'assistant-a',
    compact: false,
    api: {
      skillCatalog: vi.fn(async (name: string) => ({
        skills: options.catalogSkills ?? [
          { id: 'system:build-app', name: 'build-app', description: 'Build web apps.', scope: 'system', enabled: true },
          { id: 'workspace:deploy', name: 'deploy', description: 'Deploy services.', scope: 'workspace', enabled: true },
          { id: 'workspace:disabled', name: 'disabled', description: 'Off.', scope: 'workspace', enabled: false },
        ],
        catalogDigest: `digest-${name}`,
        warnings: [],
        inputCapabilities: {
          attachments: true,
          skills: options.supported !== false,
          resources: false,
          ...(options.supported === false ? { reason: options.reason || 'Harness agents manage their own skills.' } : {}),
        },
      })),
    },
  })
  const agent = ref({
    metadata: { name: 'assistant-a' },
    spec: {
      runtime: { type: options.runtimeType ?? 'Model' },
      skills: [{ name: 'deploy' }],
    },
  })
  const sessionID = ref('')
  const messagesHasSnapshot = ref(true)
  const selectingSessionID = ref('')
  const chat = ref({ sessionID: '' })
  const turn = ref(null)
  const stopping = ref(false)
  const draft = ref('')
  const contentParts = ref<Array<{ type: 'text'; text: string } | { type: 'skill'; skillID: string }>>([])
  const sending = ref(false)
  const agentReady = ref(true)
  const draftLoading = false
  const toasts: Array<{ kind: string; message: string }> = []

  const state = new Function(
    'computed', 'ref', 'watch', 'props', 'agent',
    'sessionID', 'messagesHasSnapshot', 'selectingSessionID', 'chat', 'turn', 'stopping',
    'draft', 'contentParts', 'sending', 'agentReady', 'draftLoading',
    'draftReceipts', 'draftSkillIDs', 'toast', 'captureAuthority', 'authorityIsCurrent',
    `return (() => {
      const propsProxy = new Proxy({}, { get: (_t, k) => props.value[k] });
      ${compiledSkills.replace(/props\./g, 'propsProxy.')}
      return {
        agentSkills, skillCatalog, skillCatalogAgent, skillInputCapabilities, skillsAvailable,
        skillsUnavailableReason, enabledComposerSkills, composerCommands, skillLabels,
        selectedComposerSkills, draftSkills, composerHasContent, harnessBacked, loadSkillCatalog,
      };
    })()`,
  )(
    computed, ref, watch, props, agent,
    sessionID, messagesHasSnapshot, selectingSessionID, chat, turn, stopping,
    draft, contentParts, sending, agentReady, draftLoading,
    () => [], draftSkillIDs, (kind: string, message: string) => toasts.push({ kind, message }),
    () => ({ api: props.value.api }), () => true,
  )

  return { props, agent, draft, contentParts, toasts, ...state }
}

describe('AgentChat /skill command palette integration', () => {
  it('populates enabled skills, single /skill command, and labels from skillCatalog', async () => {
    const s = setupAgentChatSkills()
    await nextTick()
    await Promise.resolve()

    expect(s.skillsAvailable.value).toBe(true)
    expect(s.composerCommands.value).toEqual([
      { id: 'skill', label: 'Skill', description: 'Attach an enabled skill to this turn' },
    ])
    expect(s.enabledComposerSkills.value.map((sk: { id: string }) => sk.id)).toEqual([
      'system:build-app',
      'workspace:deploy',
    ])
    s.contentParts.value = [{ type: 'skill', skillID: 'workspace:deploy' }]
    expect(s.selectedComposerSkills.value[0]?.name).toBe('deploy')
    expect(s.composerHasContent.value).toBe(true)
    expect(sendableContent('', [], s.selectedComposerSkills.value.map((sk: { name: string }) => sk.name))).toBe('Use skill: deploy')
  })

  it('prunes unconfigured skills after agent switch and notifies with info toast', async () => {
    const s = setupAgentChatSkills()
    await nextTick()
    await Promise.resolve()

    s.contentParts.value = [
      { type: 'text', text: 'run deploy' },
      { type: 'skill', skillID: 'workspace:deploy' },
      { type: 'skill', skillID: 'workspace:only-a' },
    ]
    await nextTick()

    expect(s.contentParts.value).toEqual([
      { type: 'text', text: 'run deploy' },
      { type: 'skill', skillID: 'workspace:deploy' },
    ])
    expect(s.toasts).toContainEqual({
      kind: 'info',
      message: 'Removed skill not enabled for assistant-a: only-a',
    })
  })

  it('disables /skill commands and strips selected skills for Harness agents', async () => {
    const s = setupAgentChatSkills({
      runtimeType: 'Harness',
      supported: false,
      reason: 'Harness agents manage skills on the runner.',
    })
    s.contentParts.value = [{ type: 'skill', skillID: 'workspace:deploy' }]
    await nextTick()
    await Promise.resolve()

    expect(s.skillsAvailable.value).toBe(false)
    expect(s.skillsUnavailableReason.value).toBe('Harness agents manage skills on the runner.')
    expect(s.composerCommands.value).toEqual([])
    expect(s.contentParts.value).toEqual([])
    expect(s.toasts[0]?.kind).toBe('info')
  })

  it('wires AgentRichComposer, Manage skills action, ChatMessage skill chips, and removes read-only skills footer', () => {
    expect(richComposerSource).toContain(':skills="skills"')
    expect(richComposerSource).toContain(':commands="commands"')
    expect(richComposerSource).toContain('@manage-skills="emit(\'manageSkills\')"')

    expect(chatSource).not.toContain('Skills it can load:')
    expect(chatSource).toContain('@manage-skills="emit(\'open-skills\')"')
    expect(chatSource).toContain(':skill-labels="skillLabels"')

    expect(chatMessageSource).toContain('agents-message-skills')
    expect(chatMessageSource).toContain('agents-message-skill-chip')
  })
})
