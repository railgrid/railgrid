import ts from 'typescript'
import { computed, nextTick, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import richComposerSource from '../components/AgentRichComposer.vue?raw'
import overlaySource from './AgentOverlay.vue?raw'
import chatMessageSource from './ChatMessage.vue?raw'
import chatSource from './AgentChat.vue?raw'
import { draftCommandIDs, draftSkillIDs, inlineMessageParts, sendableContent, sendableInlineContent } from '../chat/view'
import { isHarnessSlashCommand, isPlanCommandID, normalizeAgentKitCommandID, parseAgentKitActionCommand } from '@portal/agentkit/composer'
import { splitPageContext } from '@portal/addons/pageContext'

const userInlineSlice = chatMessageSource.match(
  /\/\/ A message sent from the console's Agents overlay[\s\S]*?(?=\nconst root = ref)/,
)?.[0] ?? ''
const compiledUserInline = ts.transpileModule(userInlineSlice, { compilerOptions: { target: ts.ScriptTarget.ES2020 } }).outputText

function evalChatMessageInline(message: Record<string, unknown>, skillLabels: Record<string, string> = {}) {
  const props = { message, skillLabels }
  return new Function(
    'computed', 'props', 'splitPageContext', 'isPlanCommandID', 'normalizeAgentKitCommandID',
    `${compiledUserInline}
    return { userText: userText.value, userInlineParts: userInlineParts.value, userHasBubbleContent: userHasBubbleContent.value }`,
  )(computed, props, splitPageContext, isPlanCommandID, normalizeAgentKitCommandID) as {
    userText: string
    userInlineParts: Array<
      | { type: 'text'; text: string }
      | { type: 'skill'; skillID: string }
      | { type: 'command'; commandID: string; label?: string }
    >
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
  harness?: string
  catalogSkills?: Array<{ id: string; name: string; description?: string; scope: string; enabled: boolean }>
  supported?: boolean
  reason?: string
  liveCommands?: Array<{ name: string; description?: string }>
  previewCommands?: Array<{ name: string; description?: string }>
  previewHarness?: string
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
      runtime: {
        type: options.runtimeType ?? 'Model',
        ...(options.runtimeType === 'Harness' ? { harness: { harness: options.harness ?? 'antigravity' } } : {}),
      },
      skills: [{ name: 'deploy' }],
    },
  })
  const sessionID = ref('')
  const messagesHasSnapshot = ref(true)
  const selectingSessionID = ref('')
  const chat = ref({ sessionID: '' })
  const liveCommandsRef = ref(options.liveCommands ?? [])
  const previewSessionMeta = ref(
    options.previewCommands
      ? { harness: options.previewHarness ?? options.harness, configOptions: [], availableCommands: options.previewCommands }
      : null,
  )
  const previewSessionMetaAgent = ref(options.previewCommands ? 'assistant-a' : '')
  const previewSessionMetaSessionID = ref('')
  const harnessLabelForName = (name?: string) => {
    const k = (name || '').toLowerCase()
    if (k === 'antigravity') return 'Antigravity'
    if (k === 'claude' || k === 'claude-code') return 'Claude Code'
    if (k === 'codex') return 'Codex'
    return ''
  }
  const harnessDisplayLabel = computed(() => (
    agent.value.spec.runtime.type === 'Harness'
      ? (harnessLabelForName((agent.value.spec.runtime as { harness?: { harness?: string } }).harness?.harness) || 'Harness')
      : ''
  ))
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
    'draftReceipts', 'draftSkillIDs', 'draftCommandIDs', 'normalizeAgentKitCommandID', 'toast', 'captureAuthority', 'authorityIsCurrent',
    'getCachedSkillCatalog', 'loadOrDedupeSkillCatalog',
    'previewSessionMeta', 'previewSessionMetaAgent', 'previewSessionMetaSessionID', 'harnessDisplayLabel', 'harnessLabelForName',
    `return (() => {
      const propsProxy = new Proxy({}, { get: (_t, k) => props.value[k] });
      ${compiledSkills.replace(/props\./g, 'propsProxy.')}
      return {
        agentSkills, skillCatalog, skillCatalogAgent, skillInputCapabilities, skillsAvailable,
        skillsUnavailableReason, composerAttachmentsUnavailableLabel, composerAttachmentsUnavailableReason,
        enabledComposerSkills, harnessCommands, composerCommands, skillLabels,
        selectedComposerSkills, draftSkills, composerHasContent, harnessBacked, loadSkillCatalog,
      };
    })()`,
  )(
    computed, ref, watch, props, agent,
    sessionID, messagesHasSnapshot, selectingSessionID, chat, ref(0), () => liveCommandsRef.value, turn, stopping,
    draft, contentParts, attachmentsUnavailable, sending, agentReady, sessionPlanMode, ref(null), ref(false), draftLoading,
    () => [], draftSkillIDs, draftCommandIDs, normalizeAgentKitCommandID, (kind: string, message: string) => toasts.push({ kind, message }),
    () => ({ api: props.value.api }), () => true,
    () => undefined, (_c: string, _a: string, _k: string, load: () => Promise<unknown>) => load(),
    previewSessionMeta, previewSessionMetaAgent, previewSessionMetaSessionID, harnessDisplayLabel, harnessLabelForName,
  )

  return { props, agent, draft, contentParts, attachmentsUnavailable, toasts, liveCommandsRef, previewSessionMeta, previewSessionMetaSessionID, ...state }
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
        source: 'railgrid',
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
    expect(chatMessageSource).toContain('agents-inline-command')
    expect(chatMessageSource).toContain('data-testid="message-inline-command"')
    expect(chatMessageSource).toContain('resolveCommandLabel')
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
    expect(chatMessageSource).toContain('<AIAttachmentReceipts')
    expect(chatMessageSource).toContain('@open-text="openTextAttachment"')
    expect(chatMessageSource).toContain('<AITextAttachmentReader')
    expect(chatMessageSource).toContain('<ModalDialog')
    expect(chatMessageSource).not.toContain('downloadableFileReceipts')
    expect(chatMessageSource).not.toContain('agents-message-attachment-download')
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

    // Non-plan inline command chips render as inline command tokens alongside text and skills, while /plan and invalid IDs are ignored.
    const withCommand = evalChatMessageInline({
      id: 'm4',
      role: 'user',
      content: '/grill-me design auth',
      contentParts: [
        { type: 'command', commandID: '/plan', label: 'plan' },
        { type: 'command', commandID: '///', label: '///' },
        { type: 'command', commandID: 'bad cmd', label: 'bad cmd' },
        { type: 'command', commandID: '/grill-me', label: 'grill-me' },
        { type: 'text', text: ' design auth' },
      ],
    })
    expect(withCommand.userHasBubbleContent).toBe(true)
    expect(withCommand.userInlineParts).toEqual([
      { type: 'command', commandID: 'grill-me', label: 'grill-me' },
      { type: 'text', text: ' design auth' },
    ])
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
    expect(chatSource).toContain('toolbarConfigOptions(acpComposerOptions.value, planID)')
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

  it('surfaces preview harness commands on turn 0 as inline harness commands with source/group metadata, preferring live commands once active', async () => {
    const s = setupAgentChatSkills({
      runtimeType: 'Harness',
      harness: 'antigravity',
      supported: true,
      catalogSkills: [
        { id: 'system:grill-me', name: 'grill-me', description: 'Built-in interview.', scope: 'system', enabled: true },
        { id: 'workspace:deploy', name: 'deploy', description: 'Deploy services.', scope: 'workspace', enabled: true },
      ],
      previewCommands: [{ name: 'grill-me', description: 'Interview me to align on a plan.' }],
    })
    await nextTick()
    await Promise.resolve()

    // Collision: both the Railgrid platform skill and the Antigravity harness command remain present.
    expect(s.enabledComposerSkills.value.some((sk: { id: string }) => sk.id === 'system:grill-me')).toBe(true)
    const previewCmd = s.composerCommands.value.find((c: { id: string }) => c.id === 'grill-me')
    expect(previewCmd).toEqual({
      id: 'grill-me',
      label: 'grill-me',
      description: 'Interview me to align on a plan.',
      action: true,
      inline: true,
      icon: 'harness',
      source: 'harness',
      group: 'Antigravity',
      badge: 'Antigravity',
    })

    // A bare harness command chip counts as sendable composer content.
    s.contentParts.value = [{ type: 'command', commandID: 'grill-me', label: 'grill-me' }]
    expect(s.composerHasContent.value).toBe(true)

    // Once live availableCommands arrive, they take precedence over preview commands.
    s.liveCommandsRef.value = [{ name: 'live-only', description: 'From live session' }]
    await nextTick()
    expect(s.composerCommands.value.some((c: { id: string }) => c.id === 'live-only')).toBe(true)
    expect(s.composerCommands.value.some((c: { id: string }) => c.id === 'grill-me')).toBe(false)
    const liveCmd = s.composerCommands.value.find((c: { id: string }) => c.id === 'live-only')
    expect(liveCmd?.inline).toBe(true)
    expect(liveCmd?.icon).toBe('harness')
    expect(liveCmd?.source).toBe('harness')
    expect(liveCmd?.group).toBe('Antigravity')
    expect(liveCmd?.badge).toBe('Antigravity')

    // Preview commands scoped to a different session must not leak into this session.
    s.liveCommandsRef.value = []
    s.previewSessionMetaSessionID.value = 'other-session'
    await nextTick()
    expect(s.composerCommands.value.some((c: { id: string }) => c.id === 'grill-me')).toBe(false)
    s.previewSessionMetaSessionID.value = ''
    await nextTick()
    expect(s.composerCommands.value.some((c: { id: string }) => c.id === 'grill-me')).toBe(true)

    // Ensure AgentChat strips only /plan (preserving harness command chips) and uses sendableInlineContent for handoff optimistic text.
    expect(chatSource).toContain("part.type !== 'command' || !isPlanCommandID(part.commandID)")
    expect(chatSource).toContain('parseAgentKitActionCommand(text, composerCommands.value, { includeInline: true })')
    expect(chatSource).toContain('getAgentEdgeSessionMeta')
    expect(chatSource).toContain('activePreviewFolderID')
  })

  it('blocks harness command chips and typed harness commands while a turn is active without steering', async () => {
    const submitMatch = chatSource.match(/async function submitMessage\(handoff\?: PendingHandoff,[\s\S]*?\n\}/)
    expect(submitMatch).not.toBeNull()
    const compiledSubmit = ts.transpileModule(submitMatch![0], {
      compilerOptions: { target: ts.ScriptTarget.ES2020 },
    }).outputText

    function buildActiveRunSubmit(opts: { draftText: string; parts: Array<Record<string, unknown>> }) {
      const toasts: Array<{ kind: string; message: string }> = []
      const steer = vi.fn(async () => {})
      const draft = ref(opts.draftText)
      const contentParts = ref(opts.parts)
      const composerCommands = ref([
        { id: 'plan', label: 'plan', description: 'Toggle plan mode', action: true, inline: true, icon: 'plan', source: 'railgrid' },
        { id: 'btw', label: 'btw', description: 'Side question', action: true, icon: 'side-question', source: 'railgrid' },
        { id: 'skill', label: 'Skill', description: 'Attach skill' },
        { id: 'compact', label: 'compact', description: 'Compact context', action: true, inline: true, icon: 'harness', source: 'harness', group: 'Antigravity', badge: 'Antigravity' },
        { id: 'grill-me', label: 'grill-me', description: 'Interview', action: true, inline: true, icon: 'harness', source: 'harness', group: 'Antigravity', badge: 'Antigravity' },
      ])
      const submitMessage = new Function(
        'props', 'draft', 'draftAttachments', 'draftSkills', 'contentParts',
        'isPlanCommandID', 'normalizeAgentKitCommandID', 'isHarnessSlashCommand',
        'inlineMessageParts', 'skillLabels', 'annotationScope', 'emptyAnnotations',
        'pendingAnnotations', 'sendableInlineContent', 'sendableContent', 'ANNOTATION_FALLBACK_PROMPT',
        'sending', 'attachmentsPending', 'sessionInputReady', 'agentReady',
        'composerHasActiveRun', 'composerSteerMode', 'waitingOnRunQuestion', 'dockedQuestion', 'resolveApproval', 'toast', 'harnessBacked', 'acpPlanBinding',
        'currentDraftKey', 'sessionPlanMode', 'setPlanMode', 'writeChatDraft',
        'capturesPending', 'parseAgentKitActionCommand', 'composerCommands',
        'sessionID', 'handleComposerInvokeCommand', 'emit', 'steerUnsupported', 'effectiveSteerUnsupported', 'steer', 'typingController',
        `${compiledSubmit}\nreturn submitMessage`,
      )(
        { sideQuestion: null, allowBtw: true, name: 'agy-coder' },
        draft,
        ref([]),
        ref([]),
        contentParts,
        isPlanCommandID,
        normalizeAgentKitCommandID,
        isHarnessSlashCommand,
        inlineMessageParts,
        ref({}),
        ref(''),
        () => ({ drafts: [] }),
        ref({ drafts: [] }),
        sendableInlineContent,
        sendableContent,
        'Review comments',
        ref(false),
        ref(false),
        ref(true),
        ref(true),
        ref(true),
        ref(true),
        ref(false),
        ref(undefined),
        vi.fn(async () => {}),
        (kind: string, message: string) => toasts.push({ kind, message }),
        ref(true),
        ref(null),
        ref('draft-k'),
        ref(false),
        vi.fn(async () => true),
        vi.fn(),
        () => false,
        parseAgentKitActionCommand,
        composerCommands,
        ref('sess-1'),
        vi.fn(async () => true),
        vi.fn(),
        ref(false),
        ref(false),
        steer,
        { clearNow: vi.fn() },
      ) as () => Promise<boolean>
      return { submitMessage, steer, toasts }
    }

    // 1. Harness command chip while active run -> blocked with toast, never calls steer.
    const chipRun = buildActiveRunSubmit({
      draftText: '',
      parts: [{ type: 'command', commandID: 'compact', label: 'compact' }],
    })
    expect(await chipRun.submitMessage()).toBe(false)
    expect(chipRun.steer).not.toHaveBeenCalled()
    expect(chipRun.toasts).toEqual([{
      kind: 'info',
      message: 'Commands cannot be run while steering an active turn. Wait for the agent to finish, or stop it, then send.',
    }])

    // 2. Typed bare /compact while active run -> blocked with toast, never calls steer.
    const typedBare = buildActiveRunSubmit({
      draftText: '/compact',
      parts: [{ type: 'text', text: '/compact' }],
    })
    expect(await typedBare.submitMessage()).toBe(false)
    expect(typedBare.steer).not.toHaveBeenCalled()
    expect(typedBare.toasts).toHaveLength(1)

    // 3. Typed /grill-me with arguments while active run -> blocked with toast, never calls steer.
    const typedWithArgs = buildActiveRunSubmit({
      draftText: '/grill-me design auth',
      parts: [{ type: 'text', text: '/grill-me design auth' }],
    })
    expect(await typedWithArgs.submitMessage()).toBe(false)
    expect(typedWithArgs.steer).not.toHaveBeenCalled()
    expect(typedWithArgs.toasts).toHaveLength(1)

    // 4. Plain steer message while active run -> still steers normally.
    const plainSteer = buildActiveRunSubmit({
      draftText: 'also check edge cases',
      parts: [{ type: 'text', text: 'also check edge cases' }],
    })
    expect(await plainSteer.submitMessage()).toBe(true)
    expect(plainSteer.steer).toHaveBeenCalledWith('also check edge cases')
    expect(plainSteer.toasts).toEqual([])
  })
})
