import ts from 'typescript'
import { computed, nextTick, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import richComposerSource from '../components/AgentRichComposer.vue?raw'
import overlaySource from './AgentOverlay.vue?raw'
import chatMessageSource from './ChatMessage.vue?raw'
import chatSource from './AgentChat.vue?raw'
import { draftCommandIDs, draftSkillIDs, inlineMessageParts, sendableContent, sendableInlineContent } from '../chat/view'
import { splitPageContext } from '@portal/addons/pageContext'

const userInlineSlice = chatMessageSource.match(
  /\/\/ A message sent from the console's Agents overlay[\s\S]*?(?=\nconst root = ref)/,
)?.[0] ?? ''
const compiledUserInline = ts.transpileModule(userInlineSlice, { compilerOptions: { target: ts.ScriptTarget.ES2020 } }).outputText

function evalChatMessageInline(message: Record<string, unknown>, skillLabels: Record<string, string> = {}) {
  const props = { message, skillLabels }
  return new Function(
    'computed', 'props', 'splitPageContext',
    `${compiledUserInline}
    return { userText: userText.value, userInlineParts: userInlineParts.value, userHasBubbleContent: userHasBubbleContent.value }`,
  )(computed, props, splitPageContext) as {
    userText: string
    userInlineParts: Array<{ type: 'text'; text: string } | { type: 'skill'; skillID: string }>
    userHasBubbleContent: boolean
  }
}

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
  const attachmentsUnavailable = ref('')
  const sending = ref(false)
  const agentReady = ref(true)
  const sessionPlanMode = ref(false)
  const draftLoading = false
  const toasts: Array<{ kind: string; message: string }> = []

  const state = new Function(
    'computed', 'ref', 'watch', 'props', 'agent',
    'sessionID', 'messagesHasSnapshot', 'selectingSessionID', 'chat', 'chatVersion', 'availableCommandsOf', 'turn', 'stopping',
    'draft', 'contentParts', 'attachmentsUnavailable', 'sending', 'agentReady', 'sessionPlanMode', 'acpPlanBinding', 'acpPlanActive', 'draftLoading',
    'draftReceipts', 'draftSkillIDs', 'draftCommandIDs', 'toast', 'captureAuthority', 'authorityIsCurrent',
    'getCachedSkillCatalog', 'loadOrDedupeSkillCatalog',
    `return (() => {
      const propsProxy = new Proxy({}, { get: (_t, k) => props.value[k] });
      ${compiledSkills.replace(/props\./g, 'propsProxy.')}
      return {
        agentSkills, skillCatalog, skillCatalogAgent, skillInputCapabilities, skillsAvailable,
        skillsUnavailableReason, composerAttachmentsUnavailableLabel, composerAttachmentsUnavailableReason,
        enabledComposerSkills, composerCommands, skillLabels,
        selectedComposerSkills, draftSkills, composerHasContent, harnessBacked, loadSkillCatalog,
      };
    })()`,
  )(
    computed, ref, watch, props, agent,
    sessionID, messagesHasSnapshot, selectingSessionID, chat, ref(0), () => [], turn, stopping,
    draft, contentParts, attachmentsUnavailable, sending, agentReady, sessionPlanMode, ref(null), ref(false), draftLoading,
    () => [], draftSkillIDs, draftCommandIDs, (kind: string, message: string) => toasts.push({ kind, message }),
    () => ({ api: props.value.api }), () => true,
    () => undefined, (_c: string, _a: string, _k: string, load: () => Promise<unknown>) => load(),
  )

  return { props, agent, draft, contentParts, attachmentsUnavailable, toasts, ...state }
}

describe('AgentChat /skill command palette integration', () => {
  it('populates enabled skills, single /skill command, and labels from skillCatalog', async () => {
    const s = setupAgentChatSkills()
    await nextTick()
    await Promise.resolve()

    expect(s.skillsAvailable.value).toBe(true)
    expect(s.composerCommands.value).toEqual([
      {
        id: 'plan',
        label: 'plan',
        description: 'Enter read-only plan mode to design before making changes.',
        action: true,
        inline: true,
        active: false,
        icon: 'plan',
      },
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

  it('disables /skill commands and strips selected skills when inputCapabilities.skills is false', async () => {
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

  it('enables /skill commands for Harness agents when inputCapabilities.skills is true', async () => {
    const s = setupAgentChatSkills({
      runtimeType: 'Harness',
      supported: true,
    })
    s.contentParts.value = [{ type: 'skill', skillID: 'workspace:deploy' }]
    await nextTick()
    await Promise.resolve()

    expect(s.skillsAvailable.value).toBe(true)
    expect(s.composerCommands.value).toEqual([
      { id: 'skill', label: 'Skill', description: 'Attach an enabled skill to this turn' },
    ])
    expect(s.composerAttachmentsUnavailableLabel.value).toBe('Files')
    expect(s.contentParts.value).toEqual([{ type: 'skill', skillID: 'workspace:deploy' }])
    expect(s.toasts).toEqual([])
  })

  it('wires AgentRichComposer, Manage skills action, ChatMessage inline skill tokens, and removes #before skill pills', () => {
    expect(richComposerSource).toContain(':skills="skills"')
    expect(richComposerSource).toContain(':commands="commands"')
    expect(richComposerSource).toContain('@manage-skills="emit(\'manageSkills\')"')

    expect(chatSource).not.toContain('Skills it can load:')
    expect(chatSource).toContain('@manage-skills="emit(\'open-skills\')"')
    expect(chatSource).toContain('@open-skill="emit(\'open-skills\', $event)"')
    expect(chatSource).toContain(':can-open-skill="true"')
    expect(chatSource).toContain(':skill-labels="skillLabels"')
    expect(chatSource).toContain(':skill-catalog="skillCatalog?.skills"')
    expect(chatSource).toContain('sendableInlineContent(')

    expect(richComposerSource).toContain(':can-open-skill="canOpenSkill"')
    expect(richComposerSource).toContain('@open-skill="emit(\'openSkill\', $event)"')

    expect(chatMessageSource).not.toContain('agents-message-skills')
    expect(chatMessageSource).not.toContain('agents-message-skill-chip')
    expect(chatMessageSource).not.toContain('class="agents-page-context"')
    expect(chatMessageSource).toContain('agents-inline-skill')
    expect(chatMessageSource).toContain('data-testid="message-inline-skill"')
    expect(chatMessageSource).toContain('triggerInlineSkillClick')
    expect(chatMessageSource).toContain('handleInlineSkillKeydown')
    expect(chatMessageSource).toContain("'is-clickable': canOpenSkill")
    expect(chatMessageSource).toContain('<AIHoverDetailCard')
    expect(chatMessageSource).toContain('test-id="skill-hover-card"')
    expect(overlaySource).toContain("@open-skills=\"onNavigate({ kind: 'agent', name: agent, tab: 'skills', ...($event ? { skillID: $event } : {}) })\"")
    expect(chatMessageSource).toContain('<AISkillIcon')
    expect(chatMessageSource).toContain('data-testid="message-context-btn"')
    expect(chatMessageSource).toContain('data-testid="message-context-popover"')
    expect(chatMessageSource).toContain('@click.stop="toggleContextPopover"')
    expect(chatMessageSource).not.toContain('openContextHover')
    expect(chatMessageSource).not.toContain('closeContextHover')
    expect(chatMessageSource).not.toContain('agents-turn-usage"')
    expect(chatMessageSource).toContain('data-testid="message-usage-btn"')
    expect(chatMessageSource).toContain('data-testid="message-usage-popover"')
    expect(chatMessageSource).toContain('<Info')
    expect(chatMessageSource).toContain('<Teleport to="body">')
    expect(chatMessageSource).toContain('downloadableFileReceipts')
    expect(chatMessageSource).toMatch(/assistantAttachmentContentTypeKind\(receipt\.contentType,\s*receipt\.sizeBytes\)\s*!==\s*'image'/)
    expect(chatMessageSource).toContain('v-if="downloadableFileReceipts.length && loadAttachment"')
  })

  it('projects inline skill tokens inside sent user bubbles and falls back cleanly for legacy skill arrays', () => {
    const inline = evalChatMessageInline({
      id: 'm1',
      role: 'user',
      content: 'how does grill-me work?',
      skills: ['system:grill-me'],
      contentParts: [
        { type: 'text', text: 'how does ' },
        { type: 'skill', skillID: 'system:grill-me' },
        { type: 'text', text: ' work?' },
      ],
    }, { 'system:grill-me': 'grill-me' })
    expect(inline.userHasBubbleContent).toBe(true)
    expect(inline.userInlineParts).toEqual([
      { type: 'text', text: 'how does ' },
      { type: 'skill', skillID: 'system:grill-me' },
      { type: 'text', text: ' work?' },
    ])

    const legacySkillOnly = evalChatMessageInline({
      id: 'm2',
      role: 'user',
      content: 'Use skill: deploy',
      skills: ['workspace:deploy'],
    }, { 'workspace:deploy': 'deploy' })
    expect(legacySkillOnly.userHasBubbleContent).toBe(true)
    expect(legacySkillOnly.userInlineParts).toEqual([
      { type: 'skill', skillID: 'workspace:deploy' },
    ])

    const legacyWithText = evalChatMessageInline({
      id: 'm3',
      role: 'user',
      content: 'ship staging',
      skills: ['workspace:deploy'],
    }, { 'workspace:deploy': 'deploy' })
    expect(legacyWithText.userInlineParts).toEqual([
      { type: 'skill', skillID: 'workspace:deploy' },
      { type: 'text', text: ' ship staging' },
    ])

    const handoffParts = [
      { type: 'text' as const, text: 'how does ' },
      { type: 'skill' as const, skillID: 'system:grill-me' },
      { type: 'text' as const, text: ' work?' },
    ]
    expect(inlineMessageParts(handoffParts)).toEqual(handoffParts)
    expect(sendableInlineContent(handoffParts, 'how does  work?', [], id => id.replace(/^[^:]+:/, ''))).toBe('how does grill-me work?')
  })

  it('merges distinct attachment and skill unavailable reasons without duplicating shared harness copy', async () => {
    const sharedReason = 'A harness agent cannot receive files or skill packages yet.'
    const s = setupAgentChatSkills({
      runtimeType: 'Harness',
      supported: false,
      reason: sharedReason,
    })
    s.attachmentsUnavailable.value = sharedReason
    await nextTick()
    await Promise.resolve()

    expect(s.composerAttachmentsUnavailableLabel.value).toBe('Files & skills')
    expect(s.composerAttachmentsUnavailableReason.value).toBe(sharedReason)

    // When attachment storage returns 501 on a harness agent, keep both reasons visible.
    const storageReason = 'File attachments are not available: the agents add-on has no attachment storage configured.'
    s.attachmentsUnavailable.value = storageReason
    await nextTick()
    expect(s.composerAttachmentsUnavailableReason.value).toBe(`${storageReason} ${sharedReason}`)

    // Model agent without attachment storage keeps the 'Files' label and storage reason only.
    const modelState = setupAgentChatSkills({ runtimeType: 'Model', supported: true })
    modelState.attachmentsUnavailable.value = storageReason
    await nextTick()
    await Promise.resolve()
    expect(modelState.composerAttachmentsUnavailableLabel.value).toBe('Files')
    expect(modelState.composerAttachmentsUnavailableReason.value).toBe(storageReason)
  })

  it('surfaces unavailable attachment reason inside Add Context menu and drop toast instead of a composer footer strip', () => {
    expect(chatSource).not.toContain('agents-composer-note')
    expect(chatSource).toContain(':attachments-unavailable-reason="composerAttachmentsUnavailableReason"')
    expect(chatSource).toContain(':attachments-unavailable-label="composerAttachmentsUnavailableLabel"')
    expect(chatSource).toContain('@attachment-unavailable="toast(\'info\', $event)"')
    expect(richComposerSource).toContain('attachmentsUnavailableReason')
    expect(richComposerSource).toContain('attachmentsUnavailableLabel')
    expect(richComposerSource).toContain("@attachment-unavailable=\"emit('attachmentUnavailable', $event)\"")
  })

  it('wires handed-off sessionID and attachments from Home into pendingSessionID, optimistic message, and submitMessage', () => {
    expect(chatSource).toContain('pendingSessionID.value = handoffPayload.sessionID')
    expect(chatSource).toContain('const files = (isDirect || isHandoff) ? (handoff?.attachments ?? []) : draftAttachments.value')
    expect(chatSource).toContain('attachments: handedAttachments.map(receipt => receipt.id)')
  })

  it('uses inline /plan chip without toolbar plan pill or mode dropdown widgets', async () => {
    expect(chatSource).not.toContain('agents-plan-pill')
    expect(chatSource).toContain('isModeOrPlanOption(opt, planID)')
    expect(chatSource).toContain('acpToolbarOptions')
    expect(chatSource).toContain('inline: true')

    const s = setupAgentChatSkills({ runtimeType: 'Model', supported: true })
    await nextTick()
    await Promise.resolve()
    const planCmd = s.composerCommands.value.find((c: { id: string }) => c.id === 'plan')
    expect(planCmd?.inline).toBe(true)

    s.contentParts.value = [{ type: 'command', commandID: 'plan', label: 'plan' }]
    expect(s.composerHasContent.value).toBe(true)
  })
})
