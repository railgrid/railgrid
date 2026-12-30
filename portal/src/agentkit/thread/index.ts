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
export {
  attachRichMarkdown,
  createRichMarkdownHydrator,
  type RichMarkdownHydrator,
  type RichMarkdownSyncOptions,
} from '../richMarkdown'

export { formatToolDetails, toolCallToActivityRow, toolCallToExecutionView, type FormattedToolDetails } from './activity'

export {
  defaultSessionTitle,
  firstLineTitlePreview,
  sessionDisplayTitle,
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
  formatPullRequestNumber,
  openPullRequestExternal,
  parsePullRequestURL,
  pullRequestStateLabel,
  type PullRequestProvider,
  type PullRequestState,
  type TrackedPullRequest,
} from './pullRequests'

export {
  compareSessionFreshness,
  compareTimestamps,
  compareTimestampsDesc,
  isTimestampNewer,
  mergeSessionMonotonic,
  newerTimestamp,
  pickFresherSession,
  type MergeSessionMonotonicOptions,
} from './sessionFreshness'

export {
  activeRequestKindForTurn,
  isWaitingOnQuestion,
  pendingIsQuestion,
  type AgentQuestion,
  type ChatMessage,
  type Item,
  type PendingApproval,
  type PermissionOptionView,
  type PlanReviewCard,
  type QuestionAnswers,
  type QuestionReply,
  type Request,
  type RequestKind,
  type Session,
  type SessionEvent,
  type SessionSnapshot,
  type ToolCall,
  type ToolUI,
  type Turn,
} from './types'
