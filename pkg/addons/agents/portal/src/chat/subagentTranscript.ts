import type { AITurnProgressStatus } from '@portal/agentkit/conversation'
import type {
  ChatMessage,
  ChatTraceBlock,
  SubagentCall,
  SubagentStatus,
  SubagentStep,
  SubagentTurn,
  ToolCall,
} from '../types'

export function progressStatusFor(status: SubagentStatus): AITurnProgressStatus {
  switch (status) {
    case 'running':
      return 'running'
    case 'failed':
      return 'failed'
    case 'cancelled':
      return 'interrupted'
    default:
      return 'completed'
  }
}

export function stepToToolCall(step: SubagentStep, turnRunning: boolean): ToolCall {
  const pending = step.status === 'in_progress' || (!step.status && turnRunning)
  const failed = Boolean(step.failed) || step.status === 'failed' || step.status === 'error'
  return {
    id: step.id,
    name: step.name || 'tool',
    args: step.args,
    result: pending ? undefined : (step.result ?? ''),
    error: failed ? (step.result || true) : undefined,
    exitCode: step.exitCode,
    durationMS: step.durationMS,
    pending,
  }
}

export function projectSubagentTranscriptMessages(
  turns: readonly SubagentTurn[],
  childSubagents: readonly SubagentCall[] = [],
): ChatMessage[] {
  const turnIDToIndex = new Map<string, number>()
  turns.forEach((turn, idx) => {
    if (turn.turnID) turnIDToIndex.set(turn.turnID, idx)
  })
  const childrenByTurn = turns.map(() => [] as SubagentCall[])
  if (turns.length > 0) {
    for (const child of childSubagents) {
      const targetIdx = child.turnID && turnIDToIndex.has(child.turnID)
        ? turnIDToIndex.get(child.turnID)!
        : turns.length - 1
      childrenByTurn[targetIdx].push(child)
    }
  }
  const out: ChatMessage[] = []

  turns.forEach((turn, idx) => {
    if (turn.prompt?.trim()) {
      out.push({
        id: `${turn.itemID}-prompt`,
        role: 'user',
        content: turn.prompt,
        createdAt: turn.createdAt,
        turnID: turn.turnID,
        tools: [],
      })
    }

    const trace: ChatTraceBlock[] = []
    const tools: ToolCall[] = []
    const turnRunning = turn.status === 'running'
    const finalTrimmed = turn.final?.trim() ?? ''
    let lastToolIdx = -1
    for (let i = turn.steps.length - 1; i >= 0; i--) {
      if (turn.steps[i].kind === 'tool') {
        lastToolIdx = i
        break
      }
    }

    turn.steps.forEach((step, stepIdx) => {
      if (step.kind === 'message') {
        const text = (step.text ?? '').trim()
        if (!text) return
        if (finalTrimmed && stepIdx > lastToolIdx && text === finalTrimmed) return
        trace.push({
          id: step.id,
          kind: 'commentary',
          content: step.text ?? text,
          createdAt: turn.updatedAt || turn.createdAt,
        })
        return
      }
      const tool = stepToToolCall(step, turnRunning)
      tools.push(tool)
      trace.push({
        id: step.id,
        kind: 'tool',
        tool,
        createdAt: turn.updatedAt || turn.createdAt,
      })
    })

    for (const child of childrenByTurn[idx] ?? []) {
      trace.push({
        id: child.itemID || child.id,
        kind: 'subagent',
        subagent: child,
        createdAt: child.createdAt,
      })
    }

    const hasAssistantBody = turnRunning
      || Boolean(finalTrimmed)
      || turn.status === 'failed'
      || turn.status === 'cancelled'
      || trace.length > 0

    if (!hasAssistantBody) return

    out.push({
      id: `${turn.itemID}-reply`,
      role: 'assistant',
      content: turn.final ?? '',
      createdAt: turn.updatedAt || turn.createdAt,
      turnID: turn.turnID,
      tools,
      streaming: turnRunning,
      ...(turn.status === 'failed' ? { error: turn.error || 'Subagent execution failed.' } : {}),
      progress: {
        status: progressStatusFor(turn.status),
        startedAt: turn.createdAt,
        ...(turn.durationMS !== undefined && turn.durationMS > 0 ? { durationMS: turn.durationMS } : {}),
        trace,
      },
    })
  })

  return out
}
