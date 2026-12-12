// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

export {
  AgentChatError,
  createAgentChatClient,
  formatStructuredValue,
  parseSSEFrame,
  projectAgentTurns,
  type AgentChatClient,
} from '../agentClient'

export {
  attachCodeCopy,
  renderAssistantMarkdown,
  renderAssistantReply,
  sanitizedMarkdown,
} from '../markdown'

export { formatToolDetails, toolCallToActivityRow, type FormattedToolDetails } from './activity'

export {
  STOP_REASON_TOOL_LIMIT,
  TOOL_LIMIT_NOTICE,
  defaultSessionTitle,
  firstLineTitlePreview,
  sessionDisplayTitle,
  stoppedAtToolLimit,
} from './view'

export {
  useAgentThread,
  type AgentThreadController,
  type ThreadRespondVerdict,
  type UseAgentThreadOptions,
} from './useAgentThread'
export {
  useWorkspaceAgents,
  type UseWorkspaceAgentsOptions,
  type WorkspaceAgentInfo,
  type WorkspaceAgentsController,
} from './useWorkspaceAgents'

export {
  pendingIsQuestion,
  type AgentQuestion,
  type ChatMessage,
  type Item,
  type PendingApproval,
  type QuestionAnswers,
  type QuestionReply,
  type Request,
  type Session,
  type SessionEvent,
  type SessionSnapshot,
  type ToolCall,
  type ToolUI,
  type Turn,
} from './types'
