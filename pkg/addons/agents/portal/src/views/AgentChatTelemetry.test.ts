import { describe, expect, it } from 'vitest'

const fsSpec = ['node', 'fs'].join(':')
const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }

const agentChatSource = readFileSync(new URL('./AgentChat.vue', import.meta.url), 'utf8')

describe('AgentChat telemetry wiring', () => {
  it('emits chat_message_sent after turn succeeds and chat_send_failed on failure', () => {
    const submitMatch = agentChatSource.match(/async function submitMessage[\s\S]*?(?=\nfunction send)/)?.[0] ?? ''
    expect(submitMatch).toBeTruthy()

    const turnCallIdx = submitMatch.indexOf('const started = await authority.api.turn(')
    const trackCall = "authority.api.ctx?.track?.('chat_message_sent', { surface: props.compact ? 'overlay' : 'chat' })"
    const trackIdx = submitMatch.indexOf(trackCall)

    expect(turnCallIdx).toBeGreaterThan(-1)
    expect(trackIdx).toBeGreaterThan(turnCallIdx)

    const catchIdx = submitMatch.indexOf('} catch (error) {')
    expect(catchIdx).toBeGreaterThan(trackIdx)
    expect(submitMatch.slice(catchIdx)).toContain("trackAddon(authority.api.ctx, 'chat_send_failed'")
    expect(submitMatch.slice(catchIdx)).toContain("reason: 'not_ready'")
    expect(submitMatch.slice(catchIdx)).toContain('reason: failureReason(error)')
  })

  it('emits run_finished only for locally started terminal turns and approval_resolved after respond succeeds', () => {
    expect(agentChatSource).toContain("if (locallyStartedTurnIDs.has(t.id))")
    expect(agentChatSource).toContain("trackAddon(props.api.ctx, 'run_finished', { status: t.status, surface: props.compact ? 'overlay' : 'chat' })")
    const respondIdx = agentChatSource.indexOf('const request = await authority.api.respond(props.name, input)')
    const approvalTrackIdx = agentChatSource.indexOf("trackAddon(authority.api.ctx, 'approval_resolved'")
    expect(respondIdx).toBeGreaterThan(-1)
    expect(approvalTrackIdx).toBeGreaterThan(respondIdx)
  })
})
