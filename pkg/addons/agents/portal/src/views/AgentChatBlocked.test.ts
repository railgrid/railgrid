import { describe, expect, it } from 'vitest'
import chatSource from './AgentChat.vue?raw'

describe('AgentChat blocked recovery wiring', () => {
  it('renders AgentBlockedState on empty blocked threads and suppresses duplicate composer warning bar', () => {
    expect(chatSource).toContain('<AgentBlockedState')
    expect(chatSource).toContain('v-if="showBlockedCard && blockedRecovery"')
    expect(chatSource).toContain('v-if="agent && !agentReady && !showBlockedCard && readiness.state === \'blocked\' && blockedRecovery"')
    expect(chatSource).toContain('v-else-if="agent && !agentReady && !showBlockedCard && !modelCatalogPending && (readiness.state === \'blocked\' || !handoffOptimistic)"')
  })

  it('includes silent guarded auto-heal for workspace-assistant without auto-sending drafts', () => {
    expect(chatSource).toContain('autoHealTarget = computed(')
    expect(chatSource).toContain('shouldAutoHealWorkspaceAssistant')
    expect(chatSource).toContain('attemptedAutoHealKey')
    expect(chatSource).toContain('modelSwitchSerial')
    expect(chatSource).toContain("switchAgentModel(target, { silent: true })")
    expect(chatSource).toContain('pendingPrimedFocus.value = true')
  })

  it('guards AI links and branches banner copy when a provider already exists', () => {
    expect(chatSource).toContain('blockedRecovery.hasProvider')
    expect(chatSource).toContain("v-if=\"aiPageHref(api.ctx, blockedRecovery.setup.path)\"")
    expect(chatSource).toContain("v-if=\"modelsHref\"")
    expect(chatSource).toContain("v-if=\"aiPageHref(api.ctx, blockedRecovery.settingsPath)\"")
    expect(chatSource).toContain('blockedHeaderBadge')
    expect(chatSource).toContain('data-agent-header-badge')
    expect(chatSource).toContain('data-agent-draft-cue')
    expect(chatSource).toContain('v-if="showBlockedCard && composerHasContent"')
    expect(chatSource).toContain('modelCatalogPending')
    expect(chatSource).toContain('Checking workspace models…')
    expect(chatSource).toContain('if (props.compact) props.api.ctx.overlay?.close()')
    expect(chatSource).toContain('<span v-else>{{ blockedRecovery.detail }}</span>')
    expect(chatSource).toMatch(/watch\(\[\(\)\s*=>\s*readiness\.value\.state,\s*pendingAutoSend\],\s*\(\[state\]\)\s*=>\s*\{[\s\S]*pendingAutoSend\.value\s*=\s*false[\s\S]*\},\s*\{\s*immediate:\s*true\s*\}\)/)
  })
})
