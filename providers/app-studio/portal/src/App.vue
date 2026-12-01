<script setup lang="ts">
import LoadingSkeleton from './portalkit/LoadingSkeleton.vue'
import { portalHref } from './portalkit/navigation'
import MarkdownIt from 'markdown-it'
import { computed, defineAsyncComponent, h, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, watch, type Component } from 'vue'
import {
  AppWindow,
  ArrowLeft,
  ArrowRight,
  ArrowUp,
  BarChart3,
  Braces,
  Check,
  ClipboardList,
  FileCode,
  ChevronRight,
  ExternalLink,
  Folder,
  GitBranch,
  Globe,
  GripVertical,
  History,
  LayoutTemplate,
  Link2,
  Loader2,
  Lock,
  MessageSquare,
  PanelLeft,
  PanelRight,
  Plus,
  Search,
  RefreshCw,
  Settings,
  Settings2,
  Plug,
  TriangleAlert,
  Trash2,
  Users,
  Wrench,
  X,
} from 'lucide-vue-next'
import { api, isProjectAPIInitializingError, isProjectAPINotFoundError, ProjectAPIRequestError, type ProjectAssistantThreadItemPage } from './api'
import { failureReason, oncePerKey, track as reportTelemetry } from './telemetry'
import ConfirmDialog from './portalkit/ConfirmDialog.vue'
import ToastHost from './portalkit/ToastHost.vue'
import { createAdaptiveRefreshTimer, createLatestRefreshController, FAST_REFRESH_MS, STABLE_REFRESH_MS } from './portalkit/refresh'
import InlineNotification from './portalkit/InlineNotification.vue'
import ModelActivationFeedback from './ModelActivationFeedback.vue'
import FirstRunGuide from './portalkit/FirstRunGuide.vue'
import Tabs from './portalkit/Tabs.vue'
import AIConversationTurn from './agentkit/AIConversationTurn.vue'
import AIConversationStatus from './agentkit/AIConversationStatus.vue'
import AITurnProgress from './agentkit/AITurnProgress.vue'
import AITimestamp from './agentkit/AITimestamp.vue'
import AIComposer from './agentkit/AIComposer.vue'
import AIPrimaryAction from './agentkit/AIPrimaryAction.vue'
import AIConversationIdentity from './agentkit/AIConversationIdentity.vue'
import AIConversationLayout from './agentkit/AIConversationLayout.vue'
import AITranscript from './agentkit/AITranscript.vue'
import AIWorkbenchTabs from './agentkit/AIWorkbenchTabs.vue'
import AIPaneDivider from './agentkit/AIPaneDivider.vue'
import LayoutSelector from './portalkit/LayoutSelector.vue'
import ResourceBackLink from './portalkit/ResourceBackLink.vue'
import ResourceTable from './portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from './portalkit/ResourceTableDeleteButton.vue'
import ResourceDeleteFailure from './portalkit/ResourceDeleteFailure.vue'
import { confirmDialog, confirmState, resolveConfirm } from './portalkit/confirm'
import { readLayoutPreference, writeLayoutPreference, type LayoutMode } from './portalkit/layoutPreference'
import { toast } from './portalkit/toast'
import {
  accessMutationToast,
  previewAccessUpdateToast,
  productionAccessUpdateToast,
  type AccessMutation,
} from './toastPolicy'
import {
  canSubmitCreatePrompt,
  createSetupItems,
  gitConnectionReady,
  type ProjectCreateReadiness,
} from './createReadiness'
import { parseAssistantActionFeed } from './assistantActionFeed'
import { shouldShowAssistantSpendCapChangesNotice } from './assistantSpendCapNotice'
import {
  parseAssistantInterrupt,
  type ProjectAssistantInterruptView,
} from './assistantInterrupt'
import {
  hasLLMModelFormErrors,
  validateLLMModelForm,
  type LLMCredentialMode,
} from './llmSettingsValidation'
import AssistantActionLog from './AssistantActionLog.vue'
import ReviewRequest from './ReviewRequest.vue'
import {
  parseAssistantPlan,
  type AssistantPlan,
} from './assistantPlan'
import {
  formatAssistantWorkedDuration,
  parseAssistantProgress,
  type AssistantProgress,
} from './assistantProgress'
import { buildAssistantTrace, type AssistantTraceBlock } from './assistantTrace'
import {
  appendAssistantCommentaryToMessage,
  assistantContentPartsFromThreadItem,
  assistantContextResourcesFromThreadItem,
  assistantSkillsFromThreadItem,
  assistantThreadItemToRun,
  assistantThreadMessageCoordinates,
  assistantThreadItemsToMessages,
  assistantThreadItemsToRuns,
  hideCommentaryRepresentedInTrace,
  mergeLiveAssistantThreadMessages,
  maxAssistantThreadSequence,
  projectAssistantSkills,
  projectAssistantContextResources,
  upsertAssistantActionFeed,
} from './assistantThreadProjection'
import { restoreAssistantHistoryFocus } from './assistantHistoryFocus'
import {
  assistantThreadFocusStorageKey,
  persistAssistantThreadFocus,
  restoreAssistantThreadFocus,
} from './assistantThreadFocus'
import {
  markAssistantThreadRead,
  markAssistantThreadUnread,
  removeAssistantThreadReadState,
  reconcileAssistantThreadReadState,
} from './assistantThreadReadState'
import {
  readAssistantThreadPins,
  removeAssistantThreadPin,
  toggleAssistantThreadPin,
} from './assistantThreadPinState'
import {
  assistantComposerDraftStorageKey,
  clearAssistantComposerDraft,
  readAssistantComposerDraft,
  purgeAssistantComposerDraftsForIdentity,
  setAssistantComposerDraftActiveIdentity,
  type AssistantComposerDraftIdentity,
  transferAssistantComposerDraftToThread,
  writeAssistantComposerDraft,
  type AssistantComposerDraft,
  type AssistantComposerDraftScope,
} from './assistantComposerDraft'
import {
  assistantComposerDraftMatches,
  shouldHydrateAssistantComposerDraftForThread,
} from './assistantComposerDraftPolicy'
import { isValidTimestamp } from './agentkit/timestamp'
import { useTurnWorkDuration } from './agentkit/turn-work-duration'
import type { AIWorkbenchLauncherItemView, AIWorkbenchTabView } from './agentkit/ai'
import { useUserLabels } from './portalkit/useUserLabels'
import { formatAIMessageAuthor, optimisticAIMessageActor, type AITurnProgressStatus } from './agentkit/conversation'
import SkillsWorkbench from './SkillsWorkbench.vue'
import AIConversationRail from './agentkit/AIConversationRail.vue'
import AIConversationRenameDialog from './agentkit/AIConversationRenameDialog.vue'
import ProjectShareDialog from './ProjectShareDialog.vue'
import ApprovalModePicker from './ApprovalModePicker.vue'
import type { AssistantResponseMode } from './assistantResponseMode'
import AIModelReasoningPicker from './agentkit/AIModelReasoningPicker.vue'
import AssistantPreProjectComposer from './AssistantPreProjectComposer.vue'
import AssistantMessageQueue from './AssistantMessageQueue.vue'
import AssistantMessageAnnotations from './AssistantMessageAnnotations.vue'
import AssistantMessageAttachments from './AssistantMessageAttachments.vue'
import DevelopmentPreviewToolbar from './DevelopmentPreviewToolbar.vue'
import {
  ASSISTANT_MESSAGE_QUEUE_MAX_ITEMS,
  assistantMessageQueueStorageKey,
  readAssistantQueueingEnabled,
  readAssistantMessageQueue,
  writeAssistantQueueingEnabled,
  writeAssistantMessageQueue,
  type AssistantMessageQueueScope,
  type QueuedAssistantMessage,
} from './assistantMessageQueue'
import {
  MAX_ASSISTANT_COMPOSER_PARTS,
  projectAssistantComposerParts,
  removeAssistantComposerAnnotation,
  updateAssistantComposerAnnotation,
  type AssistantComposerState,
} from './assistantCommandPalette'
import {
  assistantAttachmentPart,
  assistantAttachmentErrorMessage,
  assistantAttachmentReceiptsMatch,
  isAssistantAttachmentReceiptUnavailableError,
  projectAssistantAttachmentReceipt,
  staleAssistantAttachmentClientIDs,
  type AssistantStagedAttachment,
} from './assistantAttachments'
import { assistantResourceSelectionKey } from './assistantResources'
import AIResourceReferences from './agentkit/AIResourceReferences.vue'
import { useNavigableResources } from './agentkit/useNavigableResources'
import {
  annotateResourceReferences,
  type NavigableResourceEntry,
  type TurnResourceHint,
} from './agentkit/resourceReferences'
import {
  publishingAccessSelection,
  shouldPollPublishing,
} from './publishingState'
import {
  createProjectDeletionController,
  sameProjectIdentity,
  type ProjectDeletionContext,
  type ProjectDeletionIdentity,
} from './projectDeletion'
import {
  hydrateProjectThumbnailGallery,
  selectProjectThumbnailRetryTargets,
} from './projectThumbnailViews'
import { withRequestTimeout } from './requestTimeout'
import NewProjectWizard from './NewProjectWizard.vue'
// Repository settings are optional; keep their form out of the initial page bundle.
const GitConnectionSettings = defineAsyncComponent({
  loader: () => import('./GitConnectionSettings.vue'),
  delay: 0,
  loadingComponent: { render: () => h(LoadingSkeleton, { label: 'Loading repository settings…', compact: true }) },
  errorComponent: { render: () => h('div', { role: 'alert' }, 'Could not load repository settings. Reload this page to retry.') },
})
const ProjectAuthentication = defineAsyncComponent({
  loader: () => import('./ProjectAuthentication.vue'),
  delay: 0,
  loadingComponent: { render: () => h(LoadingSkeleton, { label: 'Loading authentication settings…', compact: true }) },
  errorComponent: { render: () => h('div', { role: 'alert', class: 'text-[12px] text-danger' }, 'Could not load authentication settings. Reload this page to retry.') },
})
import { useProjectCreationSubmit } from './useProjectCreationSubmit'
import ProjectIntegrations from './ProjectIntegrations.vue'
import AIWorkbenchPane from './agentkit/AIWorkbenchPane.vue'
import AIWorkbenchSection from './agentkit/AIWorkbenchSection.vue'
import {
  ConversationRunController,
  abortedConversationSnapshot,
  acceptScopedConversationSnapshot,
  assistantRunStartFingerprint,
  assistantRunExpectedServerContent,
  assistantRunMatchesStartRequest,
  assistantRunCanImplementPlan,
  assistantComposerStopControlState,
  assistantComposerWrapperDisabled,
  assistantRunRequiresLiveControls,
  assistantRunTerminal,
  firstProjectStartPlan,
  firstProjectSubmissionAccepted,
  firstProjectSubmissionCanRetryFromCreateRoute,
  firstProjectSubmissionIsCurrent,
  firstProjectSubmissionMatches,
  firstProjectSubmissionWithClientRequestID,
  firstProjectSubmissionWithProject,
  firstProjectSubmissionWithThread,
  mergeConversationSnapshot,
  newFirstProjectSubmission,
  normalizeAssistantRunStatus,
  shouldRotateFirstProjectRequestID,
  normalizeSnapshotMessage,
  orderConversationMessages,
  projectCreationPrompt,
  replaceOptimisticUserMessage,
  reconcileAssistantRunInterrupt,
  reconcileAssistantRunTerminal,
  type ConversationConnectionState,
  type AssistantRun,
} from './conversationResilience'
import StatusBadge from './portalkit/StatusBadge.vue'
import ReleasePipeline from './ReleasePipeline.vue'
import ProjectHistory from './ProjectHistory.vue'
const AIWorkbenchLauncher = defineAsyncComponent(() => import('./agentkit/AIWorkbenchLauncher.vue'))
// The rich composer is used only when an existing project conversation opens.
const AssistantRichComposer = defineAsyncComponent({
  loader: () => import('./AssistantRichComposer.vue'),
  delay: 0,
  loadingComponent: { render: () => h(LoadingSkeleton, { label: 'Loading composer…', compact: true }) },
  errorComponent: { render: () => h('div', { class: 'flex min-h-[132px] items-center px-4 text-[12px] text-danger', role: 'alert' }, 'Could not load the composer. Reload this page to retry.') },
})
// The Code tab loads on first open; its upload/preview tooling stays off the page path.
const CodeExplorer = defineAsyncComponent({
  loader: () => import('./CodeExplorer.vue'),
  delay: 0,
  loadingComponent: { render: () => h(LoadingSkeleton, { label: 'Loading workspace files…', compact: true }) },
  errorComponent: { render: () => h('div', { role: 'alert', class: 'px-4 py-3 text-[13px] text-danger' }, 'Could not load the code explorer. Reload this page to retry.') },
})
const ModelsSettings = defineAsyncComponent({
  loader: () => import('./ModelsSettings.vue'),
  delay: 0,
  loadingComponent: { render: () => h(LoadingSkeleton, { label: 'Loading model settings…' }) },
  errorComponent: { render: () => h('div', { role: 'alert' }, 'Could not load model settings. Reload this page to retry.') },
})
import ProductionForm from './ProductionForm.vue'
import ProductionSettingsLoadingShell from './ProductionSettingsLoadingShell.vue'
import { productionFormValuesFromSchema, type ProductionFormValues } from './productionForm'
import { productionConfigurationSummary, shortReleaseSHA } from './productionPane'
import { useEscapeKey } from '@/composables/useEscapeKey'
import {
  activateWorkbenchTab,
  closeWorkbenchTab,
  createDefaultWorkbenchState,
  isWorkbenchProviderShortcut,
  openWorkbenchBuiltInTab,
  openWorkbenchProviderTool,
  reorderWorkbenchTab,
  selectExistingWorkbenchTabFromLauncher,
  selectWorkbenchLauncherBuiltInTab,
  selectWorkbenchLauncherProviderTool,
  updateWorkbenchProviderToolPath,
  type WorkbenchBuiltInTab,
  type WorkbenchProviderToolRef,
  type WorkbenchTabDropPlacement,
  type WorkbenchTabDescriptor,
} from './workbench'
import {
  reconcileWorkbenchProviderTabs,
  readWorkbenchPersistence,
  removeWorkbenchPersistence,
  resolveWorkbenchProviderTool,
  restoreWorkbenchState,
  workbenchCatalogContextFingerprint,
  workbenchPersistenceContextKey,
  workbenchPersistenceStorageKey,
  readWorkbenchVisibility,
  writeWorkbenchPersistence,
  writeWorkbenchVisibility,
  type WorkbenchPersistenceScope,
} from './workbenchPersistence'
import {
  developmentPreviewDisplayPhase,
	developmentPreviewRecoveryAction,
  developmentPreviewShouldRefreshOnWake,
  developmentPreviewSyncStatus,
} from './previewState'
import { DevelopmentPreviewRefreshController } from './previewRefresh'
import {
  PreviewBridgeController,
  type PreviewBridgeAnnotationPinHover,
  type PreviewBridgeAnnotationPinRenderState,
  type PreviewBridgeAnnotationPinSelection,
  type PreviewBridgeAnnotationSelection,
  type PreviewBridgeConnectionState,
} from './previewBridge'
import {
  advancePromotionPoll,
  beginPromotionPoll,
  promotionAcceptedFeedback,
  promotionPollExhaustedFeedback,
  promotionObservationMatches,
  promotionPollDelay,
  PROMOTION_POLL_MAX_DELAY_MS,
  RELEASE_ARTIFACT_BACKGROUND_POLL_MS,
  releaseArtifactPollDelay,
  releaseArtifactWaitPhase,
  promotionReadyFeedback,
  type PromotionFeedback,
  type PromotionPollState,
} from './promotionState'
import { useProductionSettings } from './useProductionSettings'
import { newestDeployableRelease, releaseHasPromotionEvidence } from './releaseSelection'
import { reconcileHistorySelection, repositoryCommitSelectable, selectedHistoryCommit } from './sourceHistory'
import reasoningCatalog from './generated/reasoning-catalog.json'
import { reasoningDefaultEffortForConnection, reasoningEffortError, reasoningEffortLabel, reasoningEffortsForConnection, reasoningSelectionError, type ReasoningCatalogEntry } from './reasoning'
import { initialReasoningEffortSnapshot, overlayThreadReasoningPreferenceDrafts, reasoningEffortsForDraftScope, supportedReasoningEffortSnapshot, threadReasoningEffort } from './threadReasoning'
import type {
  DevelopmentTemplate,
  ImportRepository,
  RailgridContext,
  Project,
  ProjectAssistantSnapshot,
  ProjectAssistantApprovalMode,
  ProjectAssistantActionFeedItem,
  ProjectAssistantAnnotation,
  ProjectAssistantAnnotationPin,
  ProjectAssistantContextResource,
  ProjectAssistantContentPart,
  ProjectAssistantSkill,
  ProjectAssistantSkillsResponse,
  ProjectAssistantThread,
  ProjectAssistantThreadEvent,
  ProjectAssistantThreadItem,
  ProjectAssistantTurn,
  ProjectAssistantRunStart,
  ProjectAssistantUIComponent,
  ProjectAssistantFollowUpQuestion,
  ProjectAssistantUIInterruptRequest,
  ProjectProviderBinding,
  ProjectLLMDiscoveredModel,
  ProjectLLMSettings,
  ProjectModelProviderConnection,
  ProjectMessage,
  ProjectPromotionReadiness,
  ProjectSourceChange,
  ProjectRelease,
  ProjectPreviewAccess,
  ProjectPublishing,
  ProjectPublishingGrant,
  ProjectPublishingMode,
  ProjectPublishingMember,
  ProviderItem,
} from './types'

const props = defineProps<{
  ctx: RailgridContext | null
  navigate: (path: string, options?: { replace?: boolean; target?: 'self' | 'provider' | 'portal'; provider?: string }) => void
  requestFullBleed?: (fullBleed: boolean) => void
}>()

// Product telemetry (docs/telemetry.md). Labels are fixed strings only: never
// a project, repository, model or template name, a prompt or an error message.
function track(name: string, labels?: Record<string, string>) {
  reportTelemetry(props.ctx, name, labels)
}
function trackRunFinished(status: unknown) {
  track('session_run_finished', { status: normalizeAssistantRunStatus(status) ?? 'unknown' })
}
// In-memory only: stops polled preview observations repeating per project.
const previewTelemetrySeen = new Set<string>()
const WORKBENCH_TAB_LABELS: ReadonlySet<string> = new Set([
  'preview', 'code', 'review', 'providers', 'integrations', 'publishing', 'history', 'settings', 'skills', 'launcher', 'provider',
])
function trackWorkbenchTab(kind: string | undefined) {
  if (kind && WORKBENCH_TAB_LABELS.has(kind)) track('workbench_tab_opened', { tab: kind })
}

interface ProjectRequestGuard {
  serial: number
  contextFingerprint: string
}

interface ProjectThumbnailRequestGuard {
  serial: number
  contextFingerprint: string
  ctx: RailgridContext | null
}

interface LLMModelMutationGuard {
  generation: number
  contextFingerprint: string
  routePath: string
}

function appContextFingerprint(ctx: RailgridContext | null): string {
  return JSON.stringify([
    // Host-managed credential renewal preserves project and conversation
    // snapshots. Legacy hosts still identify authority through their bearer.
    ctx?.fetch ? '' : ctx?.token ?? '',
    ctx?.tenant ?? '',
    ctx?.orgUUID ?? '',
    ctx?.workspaceUUID ?? '',
    ctx?.user?.userId ?? '',
    ctx?.user?.sub ?? '',
    ctx?.user?.email ?? '',
  ])
}

function hasProjectRequestTransport(ctx: RailgridContext | null): boolean {
  return Boolean(ctx?.fetch || ctx?.token)
}

function projectContextFingerprint(ctx: RailgridContext | null): string {
  return JSON.stringify([
    appContextFingerprint(ctx),
    ctx?.subPath ?? '',
  ])
}

function beginProjectRequest(): ProjectRequestGuard {
  return { serial: ++projectLoadSerial, contextFingerprint: projectContextFingerprint(props.ctx) }
}

function currentProjectRequestGuard(): ProjectRequestGuard {
  return { serial: projectLoadSerial, contextFingerprint: projectContextFingerprint(props.ctx) }
}

function projectRequestIsCurrent(guard: ProjectRequestGuard, projectName = ''): boolean {
  return appComponentMounted &&
    guard.serial === projectLoadSerial &&
    guard.contextFingerprint === projectContextFingerprint(props.ctx) &&
    (!projectName || selected.value?.name === projectName)
}

function assistantThreadFocusScope(projectName: string) {
  return {
    tenant: props.ctx?.tenant,
    orgUUID: props.ctx?.orgUUID,
    workspaceUUID: props.ctx?.workspaceUUID,
    userSub: props.ctx?.user?.userId || props.ctx?.user?.sub || props.ctx?.user?.email,
    project: projectName,
  }
}

function sourceChangeProducer(change: ProjectSourceChange): string {
  const threadID = change.threadID?.trim() || ''
  if (threadID) {
    const title = assistantThreads.value.find((thread) => thread.id === threadID)?.title?.trim()
    return title || `Thread ${threadID.slice(0, 8)}`
  }
  const runID = change.runID?.trim() || ''
  return runID ? `Run ${runID.slice(0, 8)}` : 'Recorded source update'
}

function assistantComposerDraftScope(
  projectName = selected.value?.name ?? '',
  threadID = activeAssistantThreadID.value,
  ctx: RailgridContext | null = props.ctx,
  projectUID = selected.value?.name === projectName ? selected.value?.uid ?? '' : '',
): AssistantComposerDraftScope {
  return {
    tenant: ctx?.tenant ?? '',
    orgUUID: ctx?.orgUUID ?? '',
    workspaceUUID: ctx?.workspaceUUID ?? '',
    user: ctx?.user?.userId || ctx?.user?.sub || ctx?.user?.email || '',
    project: projectName,
    projectUID,
    thread: threadID,
    projectCreatedAt: selected.value?.name === projectName && selected.value?.uid === projectUID
      ? selected.value?.createdAt
      : undefined,
  }
}

function assistantComposerDraftIdentity(ctx: RailgridContext | null): AssistantComposerDraftIdentity | null {
  if (!ctx || (!ctx.fetch && !ctx.token)) return null
  const user = ctx.user?.userId || ctx.user?.sub || ctx.user?.email || ''
  if (!user) return null
  return { tenant: ctx.tenant ?? '', orgUUID: ctx.orgUUID ?? '', workspaceUUID: ctx.workspaceUUID ?? '', user }
}

// Credentials may rotate without changing ownership. Clear only the departing
// identity's draft namespace on logout or a user/workspace transition.
watch(() => JSON.stringify(assistantComposerDraftIdentity(props.ctx)), (current, previous) => {
  if (current === previous) return
  if (previous && previous !== 'null') purgeAssistantComposerDraftsForIdentity(JSON.parse(previous) as AssistantComposerDraftIdentity)
  setAssistantComposerDraftActiveIdentity(JSON.parse(current) as AssistantComposerDraftIdentity | null)
}, { immediate: true, flush: 'sync' })

function assistantMessageQueueScope(
  projectName = selected.value?.name ?? '',
  threadID = activeAssistantThreadID.value,
): AssistantMessageQueueScope {
  return {
    tenant: props.ctx?.tenant ?? '',
    orgUUID: props.ctx?.orgUUID ?? '',
    workspaceUUID: props.ctx?.workspaceUUID ?? '',
    user: props.ctx?.user?.userId || props.ctx?.user?.sub || props.ctx?.user?.email || '',
    project: projectName,
    thread: threadID,
  }
}

interface ProviderTool extends WorkbenchProviderToolRef {
  provider: ProviderItem
}

interface WorkbenchLauncherItem {
  id: string
  title: string
  subtitle: string
  icon: Component
  iconURL?: string
  builtInTab?: WorkbenchBuiltInTab
  providerTool?: ProviderTool
  group?: string
}

interface LLMEditorSnapshot {
  name: string
  connectionRef: string
  provider: string
  credentialMode: LLMCredentialMode
  baseURL: string
  model: string
  reasoningEffort: string
}
type ProjectMessageViewStatus = 'interrupted'
type ProjectAssistantComponentValue = ProjectAssistantUIComponent['component']
interface ProjectAssistantSurface {
  rootId: string
  components: Record<string, ProjectAssistantComponentValue>
  dataModel: Record<string, string>
}
interface ProjectAssistantSurfaceCard {
  id: string
  role: string
  body: string
}
type ProjectMessageView = ProjectMessage & {
  viewStatus?: ProjectMessageViewStatus
  plan?: AssistantPlan
  actionFeed?: ProjectAssistantActionFeedItem[]
  progress?: AssistantProgress
  surface?: ProjectAssistantSurface
  interrupt?: ProjectAssistantInterruptView
}
interface PendingApprovalView {
  message: ProjectMessageView
  interrupt: ProjectAssistantInterruptView
}

interface PendingFollowUpView {
  message: ProjectMessageView
  interrupt: ProjectAssistantInterruptView
}

interface ProjectDevelopmentPreviewAuthorization {
  ready: boolean
  previewURL: string
  message: string
  reason: string
  desiredAccess: 'private' | 'public' | ''
  observedAccess: 'private' | 'public' | ''
  accessConverged: boolean
  previewAccessModes: Array<'private' | 'public'>
}

const SPLIT_WIDTH_KEY = 'railgrid:projects:split-width'
const SPLIT_MIN_PERCENT = 32
const SPLIT_MAX_PERCENT = 68
const CONVERSATION_BASE_MIN_WIDTH = 360
const OPENAI_COMPATIBLE_PROVIDER = 'openai-compatible'
const GOOGLE_AI_STUDIO_PROVIDER = 'google-ai-studio'
const OPENAI_DEFAULT_MODEL = 'gpt-6.1-sol'
const GEMINI_DEFAULT_MODEL = 'gemini-3.5-flash'
const GOOGLE_CLOUD_DEFAULT_MODEL = 'google/gemini-3.5-flash'
const GEMINI_BASE_URL = 'https://generativelanguage.googleapis.com'
const CREATE_PROJECT_ROUTE = '~new'
const MODELS_ROUTE = '~models'
const MODEL_PROVIDER_CONNECTIONS_ROUTE = '~models/provider-connections'
const MODEL_USAGE_ROUTE = '~models/usage'
const CREATE_MODEL_ROUTE = 'create/model'
const PROJECT_DELETION_POLL_MS = 2000
const appStudioSectionTabs = [
  { id: 'projects', label: 'Projects', icon: Folder },
  { id: 'setup', label: 'Setup', icon: Settings },
] as const
const MISSING_CODE_CONNECTION_ERROR = 'You need to connect to a Git account before you can continue'
const CODE_CONNECTIONS_URL = portalHref('/ui/providers/code/connections')
const PUBLISHING_DOMAIN_SUFFIX = '.railgrid.app'
const PROJECT_THUMBNAIL_REFRESH_INITIAL_DELAY_MS = 3_000
const PROJECT_THUMBNAIL_REFRESH_MAX_DELAY_MS = 30_000
const PROJECT_THUMBNAIL_REFRESH_MAX_WINDOW_MS = 5 * 60_000
const PROJECT_THUMBNAIL_VIEW_TIMEOUT_MS = 15_000
const PROJECT_THUMBNAIL_BLOB_TIMEOUT_MS = 15_000
const DEVELOPMENT_PREVIEW_AUTH_RETRY_MS = 2000
const DEVELOPMENT_PREVIEW_FRAME_WAIT_MS = 8_000
const PROJECT_TOOL_CATEGORIES = new Set(['developer', 'workloads'])
const assistantMarkdown = new MarkdownIt({
  html: false,
  breaks: true,
  linkify: true,
  typographer: false,
})
const defaultLinkOpenRule = assistantMarkdown.renderer.rules.link_open
assistantMarkdown.renderer.rules.link_open = (tokens, index, options, env, self) => {
  const token = tokens[index]
  token.attrSet('target', '_blank')
  token.attrSet('rel', 'noopener noreferrer')
  return defaultLinkOpenRule ? defaultLinkOpenRule(tokens, index, options, env, self) : self.renderToken(tokens, index, options)
}
const projects = ref<Project[]>([])
const projectDeletion = createProjectDeletionController()
const APP_STUDIO_ICON_URL = '/ui/providers/app-studio/icon.svg'
const PROJECTS_LAYOUT_PREFERENCE_KEY = 'railgrid:portal:app-studio:projects-layout'
const projectLayout = ref<LayoutMode>(readLayoutPreference(PROJECTS_LAYOUT_PREFERENCE_KEY))
watch(projectLayout, mode => writeLayoutPreference(PROJECTS_LAYOUT_PREFERENCE_KEY, mode))
const projectThumbnailURLs = ref<Record<string, string>>({})
const projectThumbnailRevisions = new Map<string, string>()
const projectThumbnailProjectUIDs = new Map<string, string>()
let projectThumbnailRetryNames = new Set<string>()
const projectThumbnailBlobRequests = new Map<string, Promise<Blob>>()
let projectThumbnailRefreshTimer: number | undefined
let projectThumbnailRefreshDelayMs = PROJECT_THUMBNAIL_REFRESH_INITIAL_DELAY_MS
let projectThumbnailRefreshStartedAt = 0
let projectThumbnailLoadSerial = 0
const providers = ref<ProviderItem[]>([])
const {
  resources: navigableResources,
  refresh: refreshNavigableResources,
  reset: resetNavigableResources,
} = useNavigableResources(
  () => providerCatalogMatchesCurrentContext() ? props.ctx : null,
  () => providers.value,
)
watch(() => appContextFingerprint(props.ctx), resetNavigableResources, { flush: 'sync' })
watch(providers, () => { void refreshNavigableResources() })
const selected = ref<Project | null>(null)
const messages = ref<ProjectMessageView[]>([])
const { userLabel } = useUserLabels(() => props.ctx)
let suppressNextConversationAutoScroll = false
const assistantThreads = ref<ProjectAssistantThread[]>([])
const activeAssistantThreadID = ref('')
watch(activeAssistantThreadID, () => { void refreshNavigableResources() })
const activeAssistantThread = computed(() => assistantThreads.value.find((thread) => thread.id === activeAssistantThreadID.value))
const activeAssistantThreadTitle = computed(() => activeAssistantThread.value?.title?.trim() || 'New thread')
const editingAssistantThreadTitle = ref(false)
const editingAssistantThreadID = ref('')
const assistantThreadTitleDraft = ref('')
watch(() => props.ctx?.subPath ?? '', cancelAssistantThreadTitleRename, { flush: 'sync' })
const unreadAssistantThreadIDs = ref<string[]>([])
const pinnedAssistantThreadIDs = ref<string[]>([])
const threadMutationBusy = ref(false)
const threadActioningID = ref('')
const threadError = ref<string | null>(null)
const threadReasoningPreferenceDrafts = ref<Record<string, string>>({})
const threadReasoningPreferenceErrors = ref<Record<string, string>>({})
const threadReasoningPreferencePending = ref<Record<string, boolean>>({})
const assistantReasoningPreferencesHydrating = ref(false)
const assistantReasoningPreferencePreparing = ref(false)
const threadReasoningPreferenceSaves = new Map<string, Promise<boolean>>()
const threadReasoningPreferencePendingCounts = new Map<string, number>()
const assistantThreadEventSequences = new Map<string, number>()
const assistantThreadReasoningEventSequences = new Map<string, number>()
let assistantReasoningPreferenceScopeGeneration = 0
let assistantReasoningPreferencePreparationSerial = 0
const unthreadedReasoningEfforts = ref<Record<string, string>>({})
const landingReasoningEfforts = ref<Record<string, string>>({})
const assistantSkills = ref<ProjectAssistantSkill[]>([])
const assistantSkillsLoading = ref(false)
const assistantSkillsHasSnapshot = ref(false)
const assistantSkillsError = ref<string | null>(null)
const assistantSkillsWarnings = ref<string[]>([])
let assistantSkillsLoadSerial = 0

const conversationMessages = computed(() => projectMessagesForConversation(messages.value))
const assistantConversationRailStorageScope = computed(() => {
  const projectName = selected.value?.name?.trim() || ''
  return projectName ? assistantThreadFocusStorageKey(assistantThreadFocusScope(projectName)) : ''
})
watch(
  () => [
    selected.value?.name ?? '',
    activeAssistantThreadID.value,
    assistantThreads.value.map((thread) => `${thread.id}:${thread.updatedAt}`).join('|'),
  ] as const,
  ([projectName]) => {
    unreadAssistantThreadIDs.value = projectName
      ? reconcileAssistantThreadReadState(
          assistantThreadFocusStorageKey(assistantThreadFocusScope(projectName)),
          assistantThreads.value,
          activeAssistantThreadID.value,
        )
      : []
  },
  { flush: 'sync' },
)
watch(
  () => [
    selected.value?.name ?? '',
    assistantThreads.value.map((thread) => thread.id).join('|'),
  ] as const,
  ([projectName]) => {
    pinnedAssistantThreadIDs.value = projectName
      ? readAssistantThreadPins(
          assistantThreadFocusStorageKey(assistantThreadFocusScope(projectName)),
          assistantThreads.value.map((thread) => thread.id),
        )
      : []
  },
  { flush: 'sync' },
)
function heldReviewPanel(kind: 'approval' | 'follow_up'): PendingApprovalView | PendingFollowUpView | null {
  const hold = reviewPanelHold.value
  const run = activeAssistantRun
  if (!hold || hold.kind !== kind || hold.scopeKey !== assistantActionScopePrefix() || !run || run.id !== hold.runID || !assistantRunRequiresLiveControls(run)) return null
  const message = messages.value.find((candidate) => candidate.id === hold.message.id) ?? hold.message
  const interrupt = message.interrupt && message.interrupt.interruptId === hold.interrupt.interruptId
    ? { ...message.interrupt, status: 'pending' as const }
    : { ...hold.interrupt, status: 'pending' as const }
  return { message, interrupt } as PendingApprovalView | PendingFollowUpView
}

const pendingApproval = computed<PendingApprovalView | null>(() => {
  const currentMessages = messages.value
  if (assistantRunRequiresLiveControls(activeAssistantRun)) {
    for (let i = currentMessages.length - 1; i >= 0; i--) {
      const message = currentMessages[i]
      const interrupt = message.interrupt
      if (interrupt?.status === 'pending' && interrupt.kind !== 'follow_up' && interrupt.action?.runId && interrupt.action.requestId) {
        return { message, interrupt }
      }
    }
  }
  return heldReviewPanel('approval') as PendingApprovalView | null
})
const pendingFollowUp = computed<PendingFollowUpView | null>(() => {
  const currentMessages = messages.value
  if (assistantRunRequiresLiveControls(activeAssistantRun)) {
    for (let i = currentMessages.length - 1; i >= 0; i--) {
      const message = currentMessages[i]
      const interrupt = message.interrupt
      if (interrupt?.status === 'pending' && interrupt.kind === 'follow_up' && interrupt.action?.runId && interrupt.action.requestId) {
        return { message, interrupt }
      }
    }
  }
  return heldReviewPanel('follow_up') as PendingFollowUpView | null
})
const pendingReviewProps = computed(() => {
  const followUp = pendingFollowUp.value?.interrupt
  if (followUp) return {
    interrupt: followUp,
    questions: followUpQuestions(followUp),
    answers: followUpAnswers.value[followUpKey(followUp)],
    busy: followUpBusyState(followUp),
    error: followUpError(followUp),
  }
  const approval = pendingApproval.value?.interrupt
  if (approval) return { interrupt: approval, busy: permissionBusyState(approval), error: permissionError(approval) }
})
// Review presents the blocking request for the active thread, one at a time.
const pendingReviewCount = computed(() => Number(Boolean(pendingReviewProps.value)))
const pendingReviewLabel = computed(() => `${pendingReviewCount.value} pending ${pendingReviewCount.value === 1 ? 'request' : 'requests'}`)
const loading = ref(true)
const projectsLoaded = ref(false)
const projectOpenLoading = ref(false)
const threadHistoryLoading = ref(false)
const selectingThreadID = ref('')
const assistantThreadOlderCursor = ref('')
const assistantThreadOlderLoading = ref(false)
const assistantThreadHistoryOperation = ref<'earlier' | 'latest' | null>(null)
const assistantThreadOlderError = ref<string | null>(null)
const assistantThreadViewingOlderHistory = ref(false)
const assistantThreadLoadEarlierRef = ref<HTMLButtonElement | null>(null)
const assistantThreadReturnLatestRef = ref<HTMLButtonElement | null>(null)
const conversationRefreshing = ref(false)
const providersLoading = ref(false)
const busy = ref(false)
const messageStreaming = ref(false)
const queuedAssistantMessages = ref<QueuedAssistantMessage[]>([])
const queuedAssistantSteeringID = ref('')
const queuedAssistantDeliveryBusy = ref(false)
const assistantQueueingEnabled = ref(true)
const assistantStopRequestedRunID = ref('')
const assistantPendingStartStopRequested = ref(false)
const assistantStopError = ref<string | null>(null)
const initializing = ref(false)
const initializingMessage = ref('App Studio is preparing this workspace...')
const error = ref<string | null>(null)
const toolError = ref<string | null>(null)
const showSettings = ref(false)
const publishingPaneRef = ref<InstanceType<typeof AIWorkbenchPane> | null>(null)
const historyPaneRef = ref<HTMLElement | null>(null)
const projectSettingsName = ref('')
const projectSettingsDescription = ref('')
const projectSettingsSaving = ref(false)
const projectSettingsStatus = ref<string | null>(null)
const projectSettingsError = ref<string | null>(null)
const projectGitSettingsOpen = ref(false)
let projectGitSettingsFocusAnchor: HTMLElement | null = null
const deletingProjectName = ref('')
const deletingProjectUID = ref('')
const projectDeletionError = ref<string | null>(null)
const projectCollectionHeading = ref<HTMLElement | null>(null)
const projectSettingsDeleteButton = ref<HTMLButtonElement | null>(null)
const projectDeletionRetry = ref<(() => void) | null>(null)
const prompt = ref('')
// Files cannot be uploaded until the project has a server identity. Keep the
// browser-owned candidates outside the rich-composer parts so landing/wizard
// unmounts never discard them, then bind each receipt to the created project.
const preProjectAttachments = shallowRef<AssistantStagedAttachment[]>([])
const preProjectAttachmentError = computed(() => assistantAttachmentErrorMessage(preProjectAttachments.value))
let preProjectAttachmentProjectName = ''
const preProjectAttachmentControllers = new Map<string, AbortController>()
const selectedTurnSkills = ref<ProjectAssistantSkill[]>([])
const selectedTurnResources = ref<ProjectAssistantContextResource[]>([])
const assistantComposerParts = ref<ProjectAssistantContentPart[]>([])
const assistantComposerAttachmentsPending = ref(false)
const landingImportOpen = ref(false)
const landingImportPopoverRef = ref<HTMLElement | null>(null)
const landingImportDialogRef = ref<HTMLElement | null>(null)
const landingImportTriggerRef = ref<HTMLButtonElement | null>(null)
interface AssistantAttachmentRecoveryCounts {
  recovered: number
  removed: number
  unresolved: number
}

interface AssistantAttachmentRecoveryResult extends AssistantAttachmentRecoveryCounts {
  candidateCount: number
  stale: boolean
}

const assistantComposerSubmitting = ref(false)
const assistantComposerRef = ref<{
  focus: () => void
  openPalette: () => void
  closePalette: (restoreFocus?: boolean) => void
  recoverUnavailableAttachments?: (receiptIDs: readonly string[]) => Promise<AssistantAttachmentRecoveryCounts>
  commitAttachments?: (receiptIDs: readonly string[], ownerScopeKey: string, ownerProjectName: string) => void
  adoptAttachmentDraftScope?: (fromScopeKey: string, toScopeKey: string, projectName: string, receiptIDs: readonly string[]) => void
} | null>(null)
const threadRailRef = ref<{
  open?: () => void
  openAndFocus?: () => void
  close?: (options?: { restoreFocus?: boolean }) => void
  expanded?: boolean
  layoutWidth?: number
  panelID?: string
  toggle?: (returnFocus?: HTMLElement | null) => void
  focusThread?: (threadID: string) => void
  previewEnter?: () => void
  previewLeave?: () => void
} | null>(null)
const threadRailExpanded = computed(() => threadRailRef.value?.expanded ?? false)
const assistantIntent = ref<AssistantResponseMode>('default')
const approvalMode = ref<ProjectAssistantApprovalMode>('on_request')
const approvalModeLoading = ref(false)
const approvalModeSaving = ref(false)
const approvalModeError = ref<string | null>(null)
const projectQuery = ref('')
const projectSearchInput = ref<HTMLInputElement | null>(null)
function clearProjectSearch(): void {
  projectQuery.value = ''
  nextTick(() => projectSearchInput.value?.focus())
}
const providerQuery = ref('')
const providerSearchInput = ref<HTMLInputElement | null>(null)
const workbenchLauncherQuery = ref('')
const developmentSyncBusy = ref(false)
const developmentSyncStatus = ref<string | null>(null)
const developmentSyncError = ref<string | null>(null)
const developmentPreviewAuthorizing = ref(false)
const developmentPreviewAuthorizationError = ref<string | null>(null)
const developmentPreviewReadinessMessage = ref<string | null>(null)
const developmentPreviewAccessModesFromAuthorization = ref<Array<'private' | 'public'>>([])
const developmentPreviewAuthorizedPolicy = ref<{ mode: 'private' | 'public'; converged: boolean } | null>(null)
const previewAccessUnverified = ref(false)
const developmentPreviewAccessConverged = ref(true)
const developmentPreviewAccessBusy = ref(false)
const developmentPreviewAccessError = ref<string | null>(null)
const developmentPreviewOverrideURL = ref<string | null>(null)
const developmentPreviewAuthorizationKey = ref('')
const developmentPreviewFrameKey = ref(0)
const codeExplorerRefreshRevision = ref(0)
const developmentPreviewFrameRef = ref<HTMLIFrameElement | null>(null)
const developmentPreviewFrameLoaded = ref(false)
const developmentPreviewCanRevealUnverified = ref(false)
const developmentPreviewFrameVisible = ref(false)
const developmentPreviewFrameWaitExceeded = ref(false)
const developmentPreviewFrameRevealedUnverified = ref(false)
const developmentPreviewRecoveryPanel = ref<HTMLElement | null>(null)
const developmentPreviewDocumentState = ref<PreviewBridgeConnectionState>('disabled')
const developmentPreviewRecoveryError = ref<string | null>(null)
const developmentPreviewRecoveryAttempt = ref(0)
const developmentPreviewRecoveryReloadAttempted = ref(false)
const developmentPreviewPendingLoadedStatus = ref<string | null>(null)
const developmentPreviewAnnotationMode = ref(false)
const developmentPreviewAnnotationDraft = ref<{
  annotationID?: string
  documentID: string
  pagePath: string
  viewport: ProjectAssistantAnnotation['viewport']
  target: ProjectAssistantAnnotation['target']
  anchor?: ProjectAssistantAnnotation['anchor']
  anchorRect?: ProjectAssistantAnnotation['target']['rect']
  comment: string
} | null>(null)
const developmentPreviewAnnotationDocumentID = ref('')
const developmentPreviewAnnotationPagePath = ref('')
const developmentPreviewAnnotationPinResolution = ref<Record<string, boolean>>({})
const developmentPreviewAnnotationHover = ref<PreviewBridgeAnnotationPinHover | null>(null)
const developmentPreviewAnnotationInputRef = ref<HTMLInputElement | HTMLTextAreaElement | null>(null)
const shareMode = ref<ProjectPublishingMode>('restricted')
// Preview sharing is the development-side channel of the same dialog. It is
// tracked separately from `publishing` because it applies to a different
// instance and converges on its own schedule.
const previewMode = ref<ProjectPublishingMode>('restricted')
const previewAccess = ref<ProjectPreviewAccess | null>(null)
const publishing = ref<ProjectPublishing | null>(null)
// A member list can be useful even when the publication read failed. Keep
// this separate from the cached publication object so partial loads cannot
// accidentally authorize a publish/access mutation from productionReady.
const publishingStateAvailable = ref(false)
const publishingMembers = ref<ProjectPublishingMember[]>([])
const publishingMembersLoaded = ref(false)
const publishingActionBusy = ref(false)
type PublishingBusyAction = 'save' | 'grant' | 'invite' | 'revoke' | 'disable'
const publishingBusyAction = ref<PublishingBusyAction | null>(null)
const publishingBusyTarget = ref<string | null>(null)
const publishingActionError = ref<string | null>(null)
type PublishingLoadState = 'idle' | 'loading' | 'partial' | 'ready' | 'error'
const publishingLoadState = ref<PublishingLoadState>('idle')
const publishingReadBusy = ref(false)
const publishingLoadError = ref<string | null>(null)
const publishingMembersError = ref<string | null>(null)
const shareDialogOpen = ref(false)
const shareButtonRef = ref<HTMLButtonElement | null>(null)
let shareDialogReturnFocus: HTMLElement | null = null
const productionTechnicalOpen = ref(false)
const productionSettingsOpen = ref(false)
const productionDeployReviewRelease = ref<ProjectRelease | null>(null)
const productionDeployButtonRef = ref<HTMLButtonElement | null>(null)
const productionDeployConfirmRef = ref<HTMLButtonElement | null>(null)

// Promote to Prod (the production surface's deployment action): read build readiness +
// the live production environment, and stand up / redeploy production.
// Readiness snapshots are replaced as a whole. Keep schema values cloneable.
const promotion = shallowRef<ProjectPromotionReadiness | null>(null)
const promotionLoading = ref(false)
const promotionBusy = ref(false)
const publishingRefreshBusy = ref(false)
const promotionError = ref<string | null>(null)
const promotionFeedback = ref<PromotionFeedback | null>(null)
const promotionValues = ref<ProductionFormValues>({})
const promotionValuesDirty = ref(false)
const productionFormValid = ref(true)
const releases = ref<ProjectRelease[]>([])
type ReleaseLoadState = 'idle' | 'loading' | 'ready' | 'error'
const releaseLoadState = ref<ReleaseLoadState>('idle')
const releaseLoadError = ref<string | null>(null)
const releaseRefreshing = ref(false)
const selectedHistoryCommitSHA = ref('')
const historyRefreshing = ref(false)
const historyRestoreBusy = ref(false)
const historyError = ref<string | null>(null)
const historyFeedback = ref<string | null>(null)
let historyLoadSerial = 0
let promotionPollTimer: number | undefined
let promotionPollState: PromotionPollState | null = null
let promotionLastTarget: PromotionPollState | null = null
let promotionLoadSerial = 0
let releaseLoadSerial = 0
let promotionTransitionStartedAt = 0
let releaseArtifactWaitStartedAt = 0
let publishingPollTimer: number | undefined
let publishingLoadSerial = 0
const conversationStatus = ref('')
const permissionBusy = ref<Record<string, 'allow' | 'deny'>>({})
const permissionErrors = ref<Record<string, string>>({})
const followUpAnswers = ref<Record<string, Record<string, string>>>({})
const followUpBusy = ref<Record<string, boolean>>({})
const followUpErrors = ref<Record<string, string>>({})
const toolState = ref<'idle' | 'loading' | 'ready' | 'error'>('idle')
const createReadiness = ref<ProjectCreateReadiness | null>(null)
const createReadinessLoading = ref(false)
const createReadinessError = ref<string | null>(null)
const importRepositories = ref<ImportRepository[]>([])
const importSelectedRepository = ref('')
const importBusy = ref(false)
const importRepositoriesLoading = ref(false)
const importRepositoriesHasSnapshot = ref(false)
const importRepositoriesError = ref<string | null>(null)
const importRepositoriesErrorNotice = ref<HTMLElement | null>(null)
let importRepositoriesLoadSerial = 0
const importError = ref<string | null>(null)
const developmentTemplates = ref<DevelopmentTemplate[]>([])
const developmentTemplatesLoading = ref(false)
const developmentTemplatesError = ref<string | null>(null)
let developmentTemplatesLoadSerial = 0
const developmentTemplateBusy = ref(false)
const developmentTemplateStatus = ref<string | null>(null)
const developmentTemplateError = ref<string | null>(null)
const workbench = ref(createDefaultWorkbenchState())
const workbenchVisible = ref(readWorkbenchVisibility())
const workbenchToggleRef = ref<HTMLButtonElement | null>(null)
const mobileWorkbenchBackRef = ref<HTMLButtonElement | null>(null)
const workbenchPaneRef = ref<HTMLElement | null>(null)
let workbenchHydrationScopeKey: string | null = null
let workbenchHydrationProject = ''
let workbenchHydrated = false
const providerCatalogContextKey = ref<string | null>(null)
const providerCatalogLoaded = ref(false)
const providerCatalogError = ref<string | null>(null)
let providerCatalogLoadSerial = 0
const draggedWorkbenchTabID = ref<string | null>(null)
const dragOverWorkbenchTabID = ref<string | null>(null)
const dragOverWorkbenchTabPlacement = ref<WorkbenchTabDropPlacement>('before')
const llmSettings = ref<ProjectLLMSettings | null>(null)
const llmConnections = ref<ProjectModelProviderConnection[]>([])
const llmConnectionsLoading = ref(false)
const llmConnectionsError = ref<string | null>(null)
const llmConnectionsLoaded = ref(false)
const llmConnectionStatusChecking = ref(false)
const llmConnectionStatusTimedOutFor = ref('')
const llmConnectionStatusPollRequested = ref(false)
let llmConnectionsLoadSerial = 0
let llmConnectionStatusPollSerial = 0
const llmName = ref('')
const llmSuggestedName = ref('')
const llmNameTouched = ref(false)
const llmEditingModelID = ref<string | null>(null)
const llmEditingRevisionID = ref('')
const llmEditingOriginalName = ref('')
const llmBindingConnectionRef = ref('')
const llmBindingConnectionInfo = ref<ProjectModelProviderConnection | null>(null)
const selectedLLMModelID = ref('')
const llmProvider = ref(OPENAI_COMPATIBLE_PROVIDER)
const llmBaseURL = ref('https://api.openai.com/v1')
const llmModel = ref(OPENAI_DEFAULT_MODEL)
const llmReasoningEffort = ref('')
const llmCredentialMode = ref<LLMCredentialMode>('api-key')
const llmSaving = ref(false)
const llmTesting = ref(false)
const llmTestStatus = ref<string | null>(null)
const llmTestError = ref<string | null>(null)
const llmModelTests = ref<Record<string, { state: string; tone: 'success' | 'danger' | 'muted'; error?: string; requestID: number }>>({})
let llmModelTestRequestSerial = 0
const llmTestedFingerprint = ref('')
let llmConnectionTestSerial = 0
const llmActionError = ref<string | null>(null)
const deletingLLMRow = ref<{ kind: 'model' | 'connection'; id: string } | null>(null)
const llmDeleteFailures = ref<Record<string, { kind: 'model' | 'connection'; title: string; message: string }>>({})

function dismissLLMDeleteFailure(key: string) {
  const next = { ...llmDeleteFailures.value }
  delete next[key]
  llmDeleteFailures.value = next
}
const llmEditorOpen = ref(false)
const llmEditorBaseline = ref<LLMEditorSnapshot | null>(null)
const llmValidationAttempted = ref(false)
const llmCreateRouteSession = ref(false)
const llmSettingsLoading = ref(false)
const llmSettingsRetrying = ref(false)
let llmSettingsRetrySerial = 0
const llmSettingsError = ref<string | null>(null)
let llmSettingsLoadSerial = 0
let llmSettingsLoadProject = ''
const llmDiscoveredModels = ref<ProjectLLMDiscoveredModel[]>([])
const llmDiscoveryComplete = ref(false)
const llmDiscoveryLoading = ref(false)
const llmDiscoveryError = ref<string | null>(null)
let llmDiscoverySerial = 0
const llmNameOnlyEdit = computed(() => {
  const saved = llmSettings.value?.models.find(model => model.id === llmEditingModelID.value)
  if (!saved || !llmName.value.trim() || llmName.value.trim() === saved.name) return false
  const sameBinding = (saved.connectionRef ?? '') === llmBindingConnectionRef.value
    && saved.model === llmModel.value.trim()
    && (saved.reasoningEffort ?? '') === llmReasoningEffort.value
  const sameProvider = saved.connectionRef || (
    saved.provider === llmProvider.value.trim()
    && saved.baseURL.trim().replace(/\/+$/, '') === llmBaseURL.value.trim().replace(/\/+$/, '')
    && (saved.credentialMode ?? (isGoogleCloudBaseURL(saved.baseURL) ? 'service-account-json' : 'api-key')) === llmCredentialMode.value
  )
  return Boolean(sameBinding && sameProvider)
})
const wizardOpen = ref(false)
const authCompatibleCreation = ref(false)
const authCompatibleCreationPrompt = ref('')
const authCompatibleCreationError = ref('')
const authCompatibleCreationChecking = ref(false)
let authCompatibleCreationGeneration = 0
const projectCreationSubmit = useProjectCreationSubmit()
const projectCreationPending = projectCreationSubmit.pending
const createModelSetup = ref(false)
const awaitingCreatedModel = ref(false)
const showProjectSetupJourney = ref(false)
const projectSetupSteps = [
  { label: 'Connect a provider' },
  { label: 'Choose a model' },
  { label: 'Describe your project' },
  { label: 'Review project' },
]
const createWithGit = ref(false)
const reviewedGitConnection = ref('')
const createGitError = ref('')
const messagesRef = ref<HTMLDivElement | null>(null)
const promptRef = ref<{ focus: () => void; setSelectionRange: (start: number, end: number) => void } | null>(null)
const workspaceRef = ref<HTMLDivElement | null>(null)
const splitRegionRef = ref<HTMLDivElement | null>(null)
const splitRegionWidth = ref(0)
const splitResizing = ref(false)
const toolHostRef = ref<HTMLDivElement | null>(null)
const mountedToolEl = ref<HTMLElement | null>(null)
const splitWidth = ref(readSplitWidth())
let toolLoadSerial = 0
let projectLoadSerial = 0
const projectListStale = ref(false)
let retryProjectIndexLoad = false
const projectListPoll = createAdaptiveRefreshTimer(refreshProjectIndex, () => {
  const context = appContextFingerprint(props.ctx)
  return projectDeletion.hasPending(context) || projects.value.some(project => projectDeletion.isDeleting(context, project))
    ? PROJECT_DELETION_POLL_MS : STABLE_REFRESH_MS
})
const projectDetailStale = ref(false)
const projectDetailReplaced = ref(false)
const projectReplacementHeading = ref<HTMLElement | null>(null)
const projectDetailPoll = createAdaptiveRefreshTimer(
  () => { void projectDetailRefresh.request('background') },
  () => projectDetailStale.value || selected.value?.deleting || ['Creating', 'Pending'].includes(selected.value?.phase || '')
    ? FAST_REFRESH_MS : STABLE_REFRESH_MS,
)
const projectDetailRefresh = createLatestRefreshController(refreshProjectDetail)
let appComponentMounted = true
let activeProjectContextFingerprint = ''
let initializationRetryTimer: number | undefined
let developmentPreviewAuthorizationSerial = 0
let previewAccessRevision = 0
let developmentPreviewAuthorizationRetryTimer: number | undefined
let developmentPreviewRecoveryTimer: number | undefined
let developmentPreviewComponentMounted = true
let assistantThreadRequestSerial = 0
let createReadinessLoadSerial = 0
let llmModelMutationGeneration = 0
let splitResizePointerID: number | null = null
let splitResizeTarget: HTMLElement | null = null
let splitRegionResizeObserver: ResizeObserver | undefined
const developmentPreviewRefreshController = new DevelopmentPreviewRefreshController<Project>({
  isMounted: () => developmentPreviewComponentMounted,
  selectedProjectName: () => selected.value?.name,
  getProject: (projectName) => api.getProject(props.ctx, projectName),
  setSelectedProject: (project) => { selected.value = project },
})
const previewBridgeController = new PreviewBridgeController({
  getFrame: () => developmentPreviewFrameRef.value,
  onState: handleDevelopmentPreviewBridgeState,
  onAnnotation: handleDevelopmentPreviewAnnotation,
  onAnnotationPinHover: handleDevelopmentPreviewAnnotationPinHover,
  onAnnotationPinSelect: handleDevelopmentPreviewAnnotationPinSelect,
  onAnnotationPinsRendered: handleDevelopmentPreviewAnnotationPinsRendered,
  onAnnotationMode: handleDevelopmentPreviewAnnotationMode,
  onDocument: handleDevelopmentPreviewDocument,
})
let activeAssistantSubscription: AbortController | null = null
let activeAssistantRun: AssistantRun | null = null
interface AssistantRunOwner {
  projectName: string
  projectUID: string
  threadID: string
  context: RailgridContext | null
  contextFingerprint: string
}
const assistantRunOwners = new Map<string, AssistantRunOwner>()
const activeAssistantRunRevision = ref(0)
function setActiveAssistantRun(run: AssistantRun | null) {
  if (activeAssistantRun && activeAssistantRun.id !== run?.id) assistantRunOwners.delete(activeAssistantRun.id)
  if (run && assistantStopRequestedRunID.value && assistantStopRequestedRunID.value !== run.id) {
    assistantStopRequestGeneration += 1
    assistantStopRequestedRunID.value = ''
    assistantStopError.value = null
  }
  activeAssistantRun = run
  activeAssistantRunRevision.value += 1
}
let activeAssistantProject = ''
let activeAssistantThreadSequence = 0
let activeAssistantThreadSequenceScope = ''
let busyOperationSequence = 0
let busyOperationOwner = 0
let assistantQueueOperationGeneration = 0
let assistantStopRequestGeneration = 0

function assistantThreadSequenceScopeKey(projectName: string, threadID: string): string {
  return JSON.stringify([
    appContextFingerprint(props.ctx),
    projectName,
    selected.value?.name === projectName ? selected.value.uid ?? '' : '',
    threadID,
  ])
}

function ensureActiveAssistantThreadSequenceScope(projectName: string, threadID: string): string {
  if (!projectName || !threadID) return ''
  const scope = assistantThreadSequenceScopeKey(projectName, threadID)
  if (scope !== activeAssistantThreadSequenceScope) {
    activeAssistantThreadSequenceScope = scope
    activeAssistantThreadSequence = 0
  }
  return scope
}

function synchronizeActiveAssistantThreadSequence(projectName: string, threadID: string, sequence: number) {
  const scope = ensureActiveAssistantThreadSequenceScope(projectName, threadID)
  if (!scope || !Number.isFinite(sequence)) return
  activeAssistantThreadSequence = Math.max(activeAssistantThreadSequence, sequence)
}

function acceptAssistantThreadEventSequence(projectName: string, threadID: string, sequence: number): boolean {
  const scope = ensureActiveAssistantThreadSequenceScope(projectName, threadID)
  if (!scope || !Number.isFinite(sequence) || sequence <= activeAssistantThreadSequence) return false
  activeAssistantThreadSequence = sequence
  return true
}

function resetActiveAssistantThreadSequence() {
  activeAssistantThreadSequence = 0
  activeAssistantThreadSequenceScope = ''
}

interface PendingAssistantMessageSubmission {
  fingerprint: string
  clientRequestID: string
}

interface AssistantMessageSubmissionOwner {
  generation: number
  busyOwner: number
  projectName: string
  projectUID: string
  threadID: string
  postAccepted: boolean
}

interface PendingAcceptedAssistantOptimisticMessage {
  projectName: string
  projectUID: string
  threadID: string
  clientRequestID: string
  optimisticID: string
  turnID: string
  steering?: boolean
}

interface AssistantQueueOperationOwner {
  generation: number
  projectName: string
  projectUID: string
  contextFingerprint: string
  threadRequestSerial: number
  scopeKey: string
  scope: AssistantMessageQueueScope
}

let pendingMessageSubmission: PendingAssistantMessageSubmission | null = null
let assistantSubmissionGeneration = 0
let activeAssistantSubmissionOwner: AssistantMessageSubmissionOwner | null = null
const pendingAcceptedAssistantOptimisticMessages = new Map<string, PendingAcceptedAssistantOptimisticMessage>()
const pendingAssistantStopRequestIDs: Record<string, string> = {}
let pendingFirstProjectSubmission: ReturnType<typeof newFirstProjectSubmission> | null = null
let projectCreateGeneration = 0
let approvalModeLoadSerial = 0
let approvalModeSaveSerial = 0
let projectSettingsSaveSerial = 0
let projectOpenLatchSerial = 0
let projectOpenLatchOwner = 0
let threadHistoryLatchSerial = 0
let threadHistoryLatchOwner = 0
let conversationRefreshLatchSerial = 0
let conversationRefreshLatchOwner = 0
let threadMutationLatchSerial = 0
let threadMutationLatchOwner = 0

function beginProjectOpenLatch(): number {
  const owner = ++projectOpenLatchSerial
  projectOpenLatchOwner = owner
  projectOpenLoading.value = true
  return owner
}

function releaseProjectOpenLatch(owner: number) {
  if (projectOpenLatchOwner !== owner) return
  projectOpenLatchOwner = 0
  projectOpenLoading.value = false
}

function resetProjectOpenLatch() {
  projectOpenLatchOwner = 0
  projectOpenLoading.value = false
}

function beginThreadHistoryLatch(): number {
  const owner = ++threadHistoryLatchSerial
  threadHistoryLatchOwner = owner
  threadHistoryLoading.value = true
  return owner
}

function releaseThreadHistoryLatch(owner: number, threadID = '') {
  if (threadHistoryLatchOwner !== owner) return
  threadHistoryLatchOwner = 0
  if (!threadID || selectingThreadID.value === threadID) selectingThreadID.value = ''
  threadHistoryLoading.value = false
}

function resetThreadHistoryLatch() {
  threadHistoryLatchOwner = 0
  selectingThreadID.value = ''
  threadHistoryLoading.value = false
}

function beginConversationRefreshLatch(): number {
  const owner = ++conversationRefreshLatchSerial
  conversationRefreshLatchOwner = owner
  conversationRefreshing.value = true
  return owner
}

function releaseConversationRefreshLatch(owner: number) {
  if (conversationRefreshLatchOwner !== owner) return
  conversationRefreshLatchOwner = 0
  conversationRefreshing.value = false
}

function resetConversationRefreshLatch() {
  conversationRefreshLatchOwner = 0
  conversationRefreshing.value = false
}

function beginThreadMutationLatch(threadID = ''): number {
  const owner = ++threadMutationLatchSerial
  threadMutationLatchOwner = owner
  threadActioningID.value = threadID
  threadMutationBusy.value = true
  return owner
}

function releaseThreadMutationLatch(owner: number) {
  if (threadMutationLatchOwner !== owner) return
  threadMutationLatchOwner = 0
  threadActioningID.value = ''
  threadMutationBusy.value = false
}

function resetThreadMutationLatch() {
  threadMutationLatchOwner = 0
  threadActioningID.value = ''
  threadMutationBusy.value = false
}

function clearPendingFirstProjectSubmission() {
  projectCreateGeneration++
  pendingFirstProjectSubmission = null
}

function updatePreProjectAttachment(clientID: string, patch: Partial<AssistantStagedAttachment>, isCurrent?: () => boolean): boolean {
  if (isCurrent && !isCurrent()) return false
  const current = preProjectAttachments.value.find((attachment) => attachment.clientID === clientID)
  if (!current) return false
  preProjectAttachments.value = preProjectAttachments.value.map((attachment) =>
    attachment.clientID === clientID ? { ...attachment, ...patch } : attachment,
  )
  return true
}

function attachmentCleanupIDs(attachment: Pick<AssistantStagedAttachment, 'clientID' | 'receipt'>): string[] {
  return [...new Set([attachment.receipt?.id, attachment.clientID].filter((id): id is string => Boolean(id?.trim())))]
}

/** Best-effort draft cleanup; an absent receipt is already in the desired state. */
async function bestEffortDeletePreProjectAttachment(
  attachment: Pick<AssistantStagedAttachment, 'clientID' | 'receipt'>,
  projectName: string,
): Promise<void> {
  if (!projectName) return
  for (const attachmentID of attachmentCleanupIDs(attachment)) {
    try {
      await api.deleteAssistantAttachment(props.ctx, projectName, attachmentID)
    } catch {
      // Cleanup runs after cancellation or an ambiguous upload response. The
      // retained File remains the recovery source, so cleanup must never turn
      // an uncertain server state into a destructive UI error.
    }
  }
}

function clearPreProjectAttachments(preserveCommitted = false) {
  const candidates = [...preProjectAttachments.value]
  for (const controller of preProjectAttachmentControllers.values()) controller.abort()
  preProjectAttachmentControllers.clear()
  for (const candidate of candidates) {
    const projectName = candidate.projectName || preProjectAttachmentProjectName
    // A successful start promotes these receipts to the turn atomically. Do
    // not delete them when clearing the browser-side draft after that boundary.
    if (projectName && (!preserveCommitted || candidate.status !== 'ready')) {
      void bestEffortDeletePreProjectAttachment(candidate, projectName)
    }
  }
  preProjectAttachments.value = []
  preProjectAttachmentProjectName = ''
}

function stagePreProjectAttachment(attachment: AssistantStagedAttachment) {
  preProjectAttachments.value = [...preProjectAttachments.value, attachment]
}

async function uploadPreProjectAttachment(clientID: string, projectName: string, isCurrent?: () => boolean): Promise<boolean> {
  if (isCurrent && !isCurrent()) return false
  const attachment = preProjectAttachments.value.find((candidate) => candidate.clientID === clientID)
  if (!attachment) return false
  if (attachment.receipt && attachment.projectName === projectName && attachment.status === 'ready') return true
  if (attachment.receipt && attachment.projectName && attachment.projectName !== projectName) {
    updatePreProjectAttachment(clientID, {
      status: 'error',
      error: 'This attachment belongs to another project. Remove it and add it again.',
      retryable: false,
      retryAction: undefined,
    })
    return false
  }
  if (attachment.status === 'error' && !attachment.retryable) return false
  const controller = new AbortController()
  preProjectAttachmentControllers.set(clientID, controller)
  updatePreProjectAttachment(clientID, {
    projectName,
    status: 'uploading',
    error: undefined,
    retryable: false,
    retryAction: undefined,
  })
  try {
    const receipt = projectAssistantAttachmentReceipt(await api.uploadAssistantAttachment(props.ctx, projectName, attachment.file, controller.signal, attachment.clientID))
    if (!receipt) throw new Error('The attachment upload returned an invalid receipt.')
    if (isCurrent && !isCurrent()) {
      void bestEffortDeletePreProjectAttachment({ ...attachment, receipt }, projectName)
      return false
    }
    if (!preProjectAttachments.value.some((candidate) => candidate.clientID === clientID)) {
      void bestEffortDeletePreProjectAttachment({ ...attachment, receipt }, projectName)
      return false
    }
    updatePreProjectAttachment(clientID, {
      receipt,
      projectName,
      status: 'ready',
      error: undefined,
      retryable: false,
      retryAction: undefined,
    })
    return true
  } catch (uploadError) {
    const present = preProjectAttachments.value.some((candidate) => candidate.clientID === clientID)
    const cleanupAttachment = { ...attachment, projectName }
    if (isAbortError(uploadError)) {
      void bestEffortDeletePreProjectAttachment(cleanupAttachment, projectName)
      if (present) {
        updatePreProjectAttachment(clientID, {
          status: 'staged',
          error: undefined,
          retryable: false,
          retryAction: undefined,
        }, isCurrent)
      }
      return false
    }
    // A failed fetch can still have committed a draft before its response was
    // lost. Use both the server receipt (when available) and stable client ID,
    // but keep the File candidate visible for a retry.
    void bestEffortDeletePreProjectAttachment(cleanupAttachment, projectName)
    if (!present || (isCurrent && !isCurrent())) return false
    const detail = uploadError instanceof Error ? uploadError.message : 'Attachment upload failed.'
    updatePreProjectAttachment(clientID, {
      projectName,
      status: 'error',
      error: detail,
      retryable: true,
      retryAction: 'upload',
    }, isCurrent)
    return false
  } finally {
    if (preProjectAttachmentControllers.get(clientID) === controller) preProjectAttachmentControllers.delete(clientID)
  }
}

async function recoverPreProjectAttachmentReceipts(projectName: string, force = false, isCurrent?: () => boolean): Promise<void> {
  if (isCurrent && !isCurrent()) return
  const ready = preProjectAttachments.value.filter((candidate) =>
    candidate.projectName === projectName && candidate.status === 'ready' && candidate.receipt,
  )
  if (!ready.length) return
  let listed: Awaited<ReturnType<typeof api.listAssistantAttachments>>
  try {
    listed = await api.listAssistantAttachments(props.ctx, projectName)
  } catch {
    // A normal list outage is ambiguous, so retain ready receipts. A precise
    // start error opts into a forced re-upload because the server has already
    // told us that the receipt cannot be consumed.
    if (!force) return
    listed = []
  }
  if (isCurrent && !isCurrent()) return
  const staleIDs = force
    ? ready.map((candidate) => candidate.clientID)
    : staleAssistantAttachmentClientIDs(ready, listed)
  for (const clientID of staleIDs) {
    if (isCurrent && !isCurrent()) return
    const candidate = preProjectAttachments.value.find((attachment) => attachment.clientID === clientID)
    if (!candidate) continue
    await bestEffortDeletePreProjectAttachment(candidate, projectName)
    if (isCurrent && !isCurrent()) return
    updatePreProjectAttachment(clientID, {
      receipt: undefined,
      projectName,
      status: 'staged',
      error: undefined,
      retryable: false,
      retryAction: undefined,
    }, isCurrent)
  }
}

async function ensurePreProjectAttachmentsUploaded(projectName: string, isCurrent?: () => boolean): Promise<boolean> {
  if (isCurrent && !isCurrent()) return false
  preProjectAttachmentProjectName = projectName
  await recoverPreProjectAttachmentReceipts(projectName, false, isCurrent)
  if (isCurrent && !isCurrent()) return false
  const candidates = [...preProjectAttachments.value]
  let allReady = true
  for (const candidate of candidates) {
    if (candidate.receipt && candidate.projectName === projectName && candidate.status === 'ready') continue
    if (
      (candidate.status === 'error' && candidate.retryAction === 'delete') ||
      candidate.status === 'deleting' ||
      candidate.status === 'uploading'
    ) {
      allReady = false
      continue
    }
    if (!(await uploadPreProjectAttachment(candidate.clientID, projectName, isCurrent))) allReady = false
    if (isCurrent && !isCurrent()) return false
  }
  return allReady && preProjectAttachments.value.every((candidate) =>
    candidate.projectName === projectName && candidate.status === 'ready' && Boolean(candidate.receipt),
  )
}

async function removePreProjectAttachment(clientID: string) {
  const attachment = preProjectAttachments.value.find((candidate) => candidate.clientID === clientID)
  if (!attachment || attachment.status === 'deleting') return
  const controller = preProjectAttachmentControllers.get(clientID)
  if (controller) {
    controller.abort()
    preProjectAttachmentControllers.delete(clientID)
  }
  const projectName = attachment.projectName || preProjectAttachmentProjectName
  if (controller || attachment.status === 'uploading') {
    void bestEffortDeletePreProjectAttachment(attachment, projectName)
    preProjectAttachments.value = preProjectAttachments.value.filter((candidate) => candidate.clientID !== clientID)
    return
  }
  if (!attachment.receipt || !attachment.projectName) {
    if (projectName) void bestEffortDeletePreProjectAttachment(attachment, projectName)
    preProjectAttachments.value = preProjectAttachments.value.filter((candidate) => candidate.clientID !== clientID)
    return
  }
  updatePreProjectAttachment(clientID, { status: 'deleting', error: undefined, retryable: false, retryAction: undefined })
  try {
    await api.deleteAssistantAttachment(props.ctx, attachment.projectName, attachment.receipt.id)
    preProjectAttachments.value = preProjectAttachments.value.filter((candidate) => candidate.clientID !== clientID)
  } catch (removeError) {
    if (isProjectAPINotFoundError(removeError)) {
      preProjectAttachments.value = preProjectAttachments.value.filter((candidate) => candidate.clientID !== clientID)
      return
    }
    const detail = removeError instanceof Error ? removeError.message : 'Attachment removal failed.'
    updatePreProjectAttachment(clientID, {
      status: 'error',
      error: detail,
      retryable: true,
      retryAction: 'delete',
    })
  }
}

async function retryPreProjectAttachment(clientID: string) {
  const attachment = preProjectAttachments.value.find((candidate) => candidate.clientID === clientID)
  if (!attachment || attachment.status === 'uploading' || attachment.status === 'deleting') return
  if (attachment.retryAction === 'delete') {
    await removePreProjectAttachment(clientID)
    return
  }
  const projectName = preProjectAttachmentProjectName || pendingFirstProjectSubmission?.projectName || ''
  if (!projectName) {
    updatePreProjectAttachment(clientID, { status: 'staged', error: undefined, retryable: false, retryAction: undefined })
    return
  }
  await uploadPreProjectAttachment(clientID, projectName)
}

function invalidateLLMModelMutationState() {
  llmModelMutationGeneration += 1
  deletingLLMRow.value = null
  llmDeleteFailures.value = {}
  llmModelTests.value = {}
  // A route/context transition owns the replacement busy state. The previous
  // request remains in flight, but its finalizer is no longer allowed to
  // touch this value.
  llmSaving.value = false
}

function beginLLMModelMutation(): LLMModelMutationGuard {
  llmModelTests.value = {}
  return {
    generation: ++llmModelMutationGeneration,
    contextFingerprint: appContextFingerprint(props.ctx),
    routePath: routePath.value,
  }
}

function llmModelMutationIsCurrent(guard: LLMModelMutationGuard): boolean {
  return appComponentMounted &&
    guard.generation === llmModelMutationGeneration &&
    guard.contextFingerprint === appContextFingerprint(props.ctx) &&
    guard.routePath === routePath.value
}

function invalidateProjectContextState() {
  projectDetailReplaced.value = false
  invalidateAssistantReasoningPreferenceState(true)
  projectCreationSubmit.invalidate()
  const hasToken = Boolean(props.ctx?.token)
  projectLoadSerial += 1
  assistantSkillsLoadSerial += 1
  promotionLoadSerial += 1
  publishingLoadSerial += 1
  publishingReadBusy.value = false
  importRepositoriesLoadSerial += 1
  developmentTemplatesLoadSerial += 1
  providerCatalogLoadSerial += 1
  invalidateLLMSettingsLoad()
  llmConnectionsLoadSerial += 1
  llmConnections.value = []
  llmConnectionsLoaded.value = false
  llmConnectionsLoading.value = false
  llmConnectionsError.value = null
  clearLLMDiscovery()
  createReadinessLoadSerial += 1
  toolLoadSerial += 1
  developmentPreviewAuthorizationSerial += 1
  beginAssistantThreadRequest()
  approvalModeLoadSerial += 1
  approvalModeSaveSerial += 1
  projectDeletion.invalidate()
  projectSettingsSaveSerial += 1
  releaseLoadSerial += 1
  historyLoadSerial += 1
  invalidateLLMModelMutationState()
  invalidateLLMConnectionTest()
  createWithGit.value = false
  reviewedGitConnection.value = ''
  createGitError.value = ''

  clearInitializationRetry()
  clearProjectThumbnailURLs()
  projectListPoll.cancel()
  clearPromotionPoll()
  clearPublishingPoll()
  clearDevelopmentPreviewAuthorizationRetry()
  clearDevelopmentPreviewRecovery()
  developmentPreviewRefreshController.invalidate()
  void previewBridgeController.disconnect()
  assistantRunController.disconnect()
  activeAssistantSubscription?.abort()
  activeAssistantSubscription = null
  for (const runID of Object.keys(assistantRunRevisions)) delete assistantRunRevisions[runID]
  for (const runID of Object.keys(pendingAssistantStopRequestIDs)) delete pendingAssistantStopRequestIDs[runID]

  activeProjectContextFingerprint = ''
  setActiveAssistantRun(null)
  activeAssistantProject = ''
  activeAssistantThreadID.value = ''
  resetActiveAssistantThreadSequence()
  resetAssistantThreadItemWindow()
  messageStreaming.value = false
  queuedAssistantMessages.value = []
  queuedAssistantSteeringID.value = ''
  queuedAssistantDeliveryBusy.value = false
  assistantQueueingEnabled.value = true
  assistantStopRequestGeneration += 1
  assistantStopRequestedRunID.value = ''
  assistantPendingStartStopRequested.value = false
  assistantStopError.value = null
  conversationConnectionState.value = 'idle'
  resetProjectOpenLatch()
  resetThreadHistoryLatch()
  resetConversationRefreshLatch()
  resetThreadMutationLatch()
  conversationStatus.value = ''
  reviewPanelHold.value = null
  clearSelectedTurnAttachments()
  clearPreProjectAttachments()
  closeLandingImportPopover()
  projectOpenLoading.value = hasToken && Boolean(selectedNameFromPath.value)
  threadHistoryLoading.value = hasToken && Boolean(selectedNameFromPath.value)
  loading.value = hasToken
  projectsLoaded.value = false
  initializing.value = false
  error.value = null
  invalidateBusyOperation()
  threadError.value = null
  editingAssistantThreadTitle.value = false
  editingAssistantThreadID.value = ''
  assistantThreadTitleDraft.value = ''
  prompt.value = ''
  approvalModeLoading.value = false
  approvalModeSaving.value = false
  approvalModeError.value = null
  deletingProjectName.value = ''
  deletingProjectUID.value = ''
  projectDeletionError.value = null
  projectDeletionRetry.value = null
  showSettings.value = false
  shareDialogOpen.value = false
  projectSettingsSaving.value = false
  projectSettingsStatus.value = null
  projectSettingsError.value = null
  promotionLoading.value = false
  promotionBusy.value = false
  publishingRefreshBusy.value = false
  publishingActionBusy.value = false
  publishingBusyAction.value = null
  publishingBusyTarget.value = null
  publishingActionError.value = null
  publishingLoadState.value = 'idle'
  publishingLoadError.value = null
  publishingMembersError.value = null
  importBusy.value = false
  developmentSyncBusy.value = false
  developmentSyncStatus.value = null
  developmentSyncError.value = null
  developmentPreviewAuthorizing.value = false
  developmentPreviewAuthorizationError.value = null
  developmentPreviewReadinessMessage.value = null
  developmentPreviewOverrideURL.value = null
  developmentPreviewAuthorizationKey.value = ''
  resetDevelopmentPreviewDocumentState()
  developmentTemplateBusy.value = false
  developmentTemplateStatus.value = null
  developmentTemplateError.value = null
  llmSaving.value = false
  createModelSetup.value = false
  showProjectSetupJourney.value = false
  awaitingCreatedModel.value = false
  llmEditorOpen.value = false
  llmEditingModelID.value = null
  llmEditorBaseline.value = null
  llmValidationAttempted.value = false
  selectedLLMModelID.value = ''
  providersLoading.value = false
  createReadinessLoading.value = false
  importRepositoriesLoading.value = false
  developmentTemplatesLoading.value = false
  toolState.value = 'idle'
  toolError.value = null
  projectCreateGeneration += 1
  pendingFirstProjectSubmission = null

  projects.value = []
  selected.value = null
  messages.value = []
  assistantThreads.value = []
  resetAssistantSkillsState()
  providers.value = []
  providerCatalogLoaded.value = false
  providerCatalogContextKey.value = null
  providerCatalogError.value = null
  promotion.value = null
  promotionError.value = null
  promotionFeedback.value = null
  promotionPollState = null
  promotionLastTarget = null
  promotionValues.value = {}
  promotionValuesDirty.value = false
  releases.value = []
  releaseLoadState.value = 'idle'
  releaseLoadError.value = null
  releaseRefreshing.value = false
  selectedHistoryCommitSHA.value = ''
  historyRefreshing.value = false
  historyRestoreBusy.value = false
  historyError.value = null
  historyFeedback.value = null
  publishing.value = null
  publishingStateAvailable.value = false
  publishingMembers.value = []
  publishingMembersLoaded.value = false
  shareMode.value = 'restricted'
  importRepositories.value = []
  importRepositoriesHasSnapshot.value = false
  importRepositoriesError.value = null
  importSelectedRepository.value = ''
  developmentTemplates.value = []
  developmentTemplatesError.value = null
  createReadiness.value = null
  createReadinessError.value = null
  llmSettings.value = null
  llmSettingsError.value = null
  llmActionError.value = null
  resetWorkbench()
}

function resetAssistantSkillsState() {
  assistantSkillsLoadSerial++
  assistantSkills.value = []
  assistantSkillsLoading.value = false
  assistantSkillsHasSnapshot.value = false
  assistantSkillsError.value = null
  assistantSkillsWarnings.value = []
}

function applyAssistantSkillsCatalog(skills: ProjectAssistantSkill[]) {
  assistantSkills.value = skills
}

function applyAssistantSkillsCatalogResponse(response: ProjectAssistantSkillsResponse) {
  applyAssistantSkillsCatalog(response.skills)
  assistantSkillsHasSnapshot.value = true
  assistantSkillsError.value = null
  assistantSkillsWarnings.value = response.warnings ?? []
}

async function loadAssistantSkills(projectName: string) {
  if (!projectName || !props.ctx?.token || isCreateRoute.value || isCreateModelRoute.value || selected.value?.name !== projectName || selected.value.phase === 'Creating') return
  const serial = ++assistantSkillsLoadSerial
  assistantSkillsLoading.value = true
  try {
    const catalog = await api.listAssistantSkills(props.ctx, projectName)
    if (
      serial !== assistantSkillsLoadSerial ||
      selected.value?.name !== projectName ||
      isCreateRoute.value ||
      isCreateModelRoute.value
    ) return
    applyAssistantSkillsCatalogResponse(catalog)
  } catch (e) {
    if (serial !== assistantSkillsLoadSerial || selected.value?.name !== projectName || isCreateRoute.value || isCreateModelRoute.value) return
    // Skill discovery is intentionally scoped to the Skills workbench. A
    // stale or unavailable catalog must never make the project composer unusable.
    assistantSkillsError.value = e instanceof Error ? e.message : String(e)
  } finally {
    if (serial === assistantSkillsLoadSerial) assistantSkillsLoading.value = false
  }
}

const assistantRunRevisions: Record<string, AssistantRun> = {}
const conversationConnectionState = ref<ConversationConnectionState>('idle')
const reviewPanelHold = ref<{
  kind: 'approval' | 'follow_up'
  message: ProjectMessageView
  interrupt: ProjectAssistantInterruptView
  runID: string
  key: string
  scopeKey: string
  decision?: 'allow' | 'deny'
} | null>(null)

function hydrateAssistantRuns(items: ProjectAssistantThreadItem[]) {
  const incoming = assistantThreadItemsToRuns(items) as Record<string, AssistantRun>
  for (const [runID, run] of Object.entries(incoming)) {
    const current = assistantRunRevisions[runID]
    // A list response can race the mirror's latest event. Never let an older
    // response move the run back to its pre-steering segment/revision.
    if (!current || run.revision >= current.revision) assistantRunRevisions[runID] = run
  }
}

function projectAssistantThreadItems(
  items: ProjectAssistantThreadItem[],
  projectName: string,
  preserveLiveMessages = false,
): ProjectMessageView[] {
  hydrateAssistantRuns(items)
  const projected = assistantThreadItemsToMessages(items, projectName)
  const messagesToUse = preserveLiveMessages
    ? mergeLiveAssistantThreadMessages(messages.value, projected, explicitLiveAssistantThreadMessageIDs())
    : projected
  return messagesToUse.map(toProjectMessageView)
}

function explicitLiveAssistantThreadMessageIDs(): ReadonlySet<string> {
  const ids = new Set(
    messages.value
      .filter((message) => message.id.startsWith('optimistic-'))
      .map((message) => message.id),
  )
  const run = activeAssistantRun
  if (!run || assistantRunTerminal(run.status)) return ids
  if (run.userMessageID) ids.add(run.userMessageID)
  if (run.activeMessageID) ids.add(run.activeMessageID)
  for (const message of messages.value) {
    if (
      message.metadata?.assistantTurnID === run.id ||
      message.metadata?.assistantMessageID === run.activeMessageID
    ) ids.add(message.id)
  }
  return ids
}

function resetAssistantThreadItemWindow() {
  assistantThreadOlderCursor.value = ''
  assistantThreadOlderLoading.value = false
  assistantThreadHistoryOperation.value = null
  assistantThreadOlderError.value = null
  assistantThreadViewingOlderHistory.value = false
}

function beginBusyOperation(): number {
  const owner = ++busyOperationSequence
  busyOperationOwner = owner
  busy.value = true
  return owner
}

function releaseBusyOperation(owner: number) {
  if (!owner || busyOperationOwner !== owner) return
  busyOperationOwner = 0
  busy.value = false
}

function invalidateBusyOperation() {
  busyOperationSequence += 1
  busyOperationOwner = 0
  busy.value = false
}

function invalidateAssistantQueueOperations() {
  assistantQueueOperationGeneration += 1
  queuedAssistantSteeringID.value = ''
  queuedAssistantDeliveryBusy.value = false
}

function invalidateAssistantMessageSubmission() {
  const owner = activeAssistantSubmissionOwner
  assistantSubmissionGeneration += 1
  activeAssistantSubmissionOwner = null
  pendingMessageSubmission = null
  assistantComposerSubmitting.value = false
  if (owner) {
    releaseBusyOperation(owner.busyOwner)
    messageStreaming.value = false
    assistantPendingStartStopRequested.value = false
  }
}

function beginAssistantThreadRequest(): number {
  // A thread/project operation supersedes any in-flight historical-page load.
  // Clear its UI latch immediately; the stale request is fenced by the serial
  // and must not be allowed to strand the next thread in a loading state.
  invalidateAssistantMessageSubmission()
  invalidateAssistantQueueOperations()
  assistantThreadOlderLoading.value = false
  assistantThreadHistoryOperation.value = null
  return ++assistantThreadRequestSerial
}

function commitAssistantThreadItemPage(page: ProjectAssistantThreadItemPage, viewingOlder = false) {
  assistantThreadOlderCursor.value = page.nextCursor
  assistantThreadOlderLoading.value = false
  assistantThreadHistoryOperation.value = null
  assistantThreadOlderError.value = null
  assistantThreadViewingOlderHistory.value = viewingOlder
}

async function restoreAssistantThreadHistoryControlFocus(
  preferLoadEarlier: boolean,
  requestSerial: number,
  projectName: string,
  threadID: string,
) {
  await nextTick()
  if (
    requestSerial !== assistantThreadRequestSerial ||
    selected.value?.name !== projectName ||
    activeAssistantThreadID.value !== threadID
  ) return
  const preferred = preferLoadEarlier ? assistantThreadLoadEarlierRef.value : assistantThreadReturnLatestRef.value
  const fallback = preferLoadEarlier ? assistantThreadReturnLatestRef.value : assistantThreadLoadEarlierRef.value
  restoreAssistantHistoryFocus({
    loading: assistantThreadOlderLoading.value,
    preferred,
    fallback,
    transcript: messagesRef.value,
  })
}

async function restoreAssistantThreadLatestFocus(
  requestSerial: number,
  projectName: string,
  threadID: string,
) {
  await nextTick()
  if (
    requestSerial !== assistantThreadRequestSerial ||
    selected.value?.name !== projectName ||
    activeAssistantThreadID.value !== threadID
  ) return
  const transcript = messagesRef.value
  if (!transcript) return
  transcript.scrollTop = transcript.scrollHeight
  transcript.focus({ preventScroll: true })
}

async function loadOlderAssistantThreadItems() {
  const projectName = selected.value?.name
  const threadID = activeAssistantThreadID.value
  const beforeSequence = assistantThreadOlderCursor.value
  if (!projectName || !threadID || !beforeSequence || assistantThreadOlderLoading.value || messageStreaming.value) return

  const requestSerial = assistantThreadRequestSerial
  assistantThreadOlderLoading.value = true
  assistantThreadHistoryOperation.value = 'earlier'
  assistantThreadOlderError.value = null
  try {
    const page = await api.listAssistantThreadItemPage(props.ctx, projectName, threadID, beforeSequence)
    if (
      requestSerial !== assistantThreadRequestSerial ||
      selected.value?.name !== projectName ||
      activeAssistantThreadID.value !== threadID
    ) return
    suppressNextConversationAutoScroll = true
    messages.value = projectAssistantThreadItems(page.items, projectName)
    commitAssistantThreadItemPage(page, true)
    await nextTick()
    if (messagesRef.value) messagesRef.value.scrollTop = 0
    await restoreAssistantThreadHistoryControlFocus(Boolean(page.nextCursor), requestSerial, projectName, threadID)
  } catch (e) {
    if (
      requestSerial === assistantThreadRequestSerial &&
      selected.value?.name === projectName &&
      activeAssistantThreadID.value === threadID
    ) assistantThreadOlderError.value = e instanceof Error ? e.message : String(e)
  } finally {
    if (requestSerial === assistantThreadRequestSerial) {
      assistantThreadOlderLoading.value = false
      assistantThreadHistoryOperation.value = null
    }
  }
}

async function returnToLatestAssistantThreadItems() {
  const projectName = selected.value?.name
  const threadID = activeAssistantThreadID.value
  if (!projectName || !threadID || assistantThreadOlderLoading.value) return
  const requestSerial = assistantThreadRequestSerial
  assistantThreadOlderLoading.value = true
  assistantThreadHistoryOperation.value = 'latest'
  assistantThreadOlderError.value = null
  try {
    const page = await api.listAssistantThreadItemPage(props.ctx, projectName, threadID)
    if (
      requestSerial !== assistantThreadRequestSerial ||
      selected.value?.name !== projectName ||
      activeAssistantThreadID.value !== threadID
    ) return
    // Own the scroll/focus sequence for this navigation. The generic message
    // watcher would otherwise scroll after the history control receives focus,
    // leaving keyboard focus above the visible latest transcript.
    suppressNextConversationAutoScroll = true
    messages.value = projectAssistantThreadItems(page.items, projectName)
    commitAssistantThreadItemPage(page)
    await restoreAssistantThreadLatestFocus(requestSerial, projectName, threadID)
  } catch (e) {
    if (requestSerial === assistantThreadRequestSerial) assistantThreadOlderError.value = e instanceof Error ? e.message : String(e)
  } finally {
    if (requestSerial === assistantThreadRequestSerial) {
      assistantThreadOlderLoading.value = false
      assistantThreadHistoryOperation.value = null
    }
  }
}

function latestAssistantThreadRun(items: ProjectAssistantThreadItem[], turnID = ''): AssistantRun | undefined {
  const item = items
    .filter((candidate) => candidate.type === 'agentMessage' && candidate.phase !== 'commentary' && candidate.turnID && (!turnID || candidate.turnID === turnID))
    .reduce<ProjectAssistantThreadItem | undefined>((current, candidate) => {
      if (!current) return candidate
      const candidateRevision = typeof candidate.revision === 'number' && Number.isFinite(candidate.revision) ? candidate.revision : candidate.sequence
      const currentRevision = typeof current.revision === 'number' && Number.isFinite(current.revision) ? current.revision : current.sequence
      return candidateRevision > currentRevision || (candidateRevision === currentRevision && candidate.sequence > current.sequence)
        ? candidate
        : current
    }, undefined)
  return item ? assistantThreadItemToRun(item) as AssistantRun | undefined : undefined
}

function rebindAssistantRunFromThreadItems(items: ProjectAssistantThreadItem[], projectName: string, runID: string): boolean {
  const current = activeAssistantRun
  if (!current || current.id !== runID) return false
  const replacement = latestAssistantThreadRun(items, runID)
  if (!replacement) return false
  const message = messages.value.find((candidate) =>
    candidate.role === 'assistant' && (candidate.id === replacement.activeMessageID || candidate.metadata?.assistantMessageID === replacement.activeMessageID),
  )
  if (!message) return false
  const nextRun: AssistantRun = {
    ...current,
    ...replacement,
    id: runID,
    clientRequestID: current.clientRequestID,
    userMessageID: current.userMessageID,
  }
  const applied = applyAssistantSnapshot({ run: nextRun, message }, projectName, 'stream')
  if (!applied.accepted || !applied.current) return false
  if (assistantRunRequiresLiveControls(applied.current)) startAssistantRunController(applied.current)
  return true
}

const assistantRunController = new ConversationRunController({
  onState: handleAssistantConnectionState,
  connect: async (runID, _afterRevision, setDisconnect) => {
    const owner = assistantRunOwners.get(runID)
    if (!owner || !assistantRunOwnerIsCurrent(owner)) return
    const { projectName, threadID } = owner
    const controller = new AbortController()
    activeAssistantSubscription = controller
    setDisconnect(() => controller.abort())
    if (!threadID) throw new Error('active assistant thread is missing')
    ensureActiveAssistantThreadSequenceScope(projectName, threadID)
    await api.streamAssistantThread(owner.context, projectName, threadID, activeAssistantThreadSequence, (event) => {
      if (
        controller.signal.aborted || activeAssistantThreadID.value !== threadID ||
        !assistantRunOwnerIsCurrent(owner) ||
        event.turnID && event.turnID !== runID
      ) return
      if (!acceptAssistantThreadEventSequence(projectName, threadID, event.sequence)) return
      applyAssistantThreadEvent(event, projectName, runID)
    }, controller.signal)
  },
  abort: async (runID) => {
    const owner = assistantRunOwners.get(runID)
    if (!owner) throw new Error('assistant run owner is unavailable')
    if (appContextFingerprint(props.ctx) !== owner.contextFingerprint) throw new Error('assistant run context changed')
    const clientRequestID = pendingAssistantStopRequestIDs[runID] ?? crypto.randomUUID()
    pendingAssistantStopRequestIDs[runID] = clientRequestID
    if (!owner.threadID) throw new Error('active assistant thread is missing')
    const response = await api.interruptAssistantTurn(owner.context, owner.projectName, owner.threadID, runID, clientRequestID)
    if (!assistantRunOwnerIsCurrent(owner)) return
    if (response.status === 'stopping' && activeAssistantRun?.id === runID) {
      setActiveAssistantRun({ ...activeAssistantRun, status: 'stopping' })
      messageStreaming.value = true
      return
    }
    if ((response.status === 'interrupted' || response.status === 'aborted') && activeAssistantRun?.id === runID) {
      const message = messages.value.find((item) => item.id === activeAssistantRun?.activeMessageID)
      if (message) applyAssistantSnapshot(abortedConversationSnapshot({ run: activeAssistantRun, message }), owner.projectName)
      else {
        setActiveAssistantRun({ ...activeAssistantRun, status: 'interrupted', revision: activeAssistantRun.revision + 1 })
        messageStreaming.value = false
        conversationStatus.value = ''
      }
    }
  },
  recover: async (runID) => {
    const owner = assistantRunOwners.get(runID)
    if (!owner || !assistantRunOwnerIsCurrent(owner)) return true
    await recoverAssistantConversation(owner.projectName)
    if (!assistantRunOwnerIsCurrent(owner)) return true
    return activeAssistantRun?.id !== runID || assistantRunTerminal(activeAssistantRun.status) || !messageStreaming.value
  },
  setTimeout: (fn, delay) => window.setTimeout(fn, delay),
  clearTimeout: (timer) => window.clearTimeout(timer),
})

function startAssistantRunController(run: AssistantRun) {
  const projectName = selected.value?.name ?? ''
  const threadID = activeAssistantThreadID.value
  if (!projectName || !threadID) return
  assistantRunOwners.set(run.id, {
    projectName,
    projectUID: selected.value?.uid ?? '',
    threadID,
    context: props.ctx,
    contextFingerprint: appContextFingerprint(props.ctx),
  })
  assistantRunController.start(run.id, run.revision)
  if (!assistantPendingStartStopRequested.value) return
  // Preserve one continuous disabled Stop control while promoting a click
  // made before start completed into the canonical run-scoped interrupt.
  assistantPendingStartStopRequested.value = false
  cancelMessageStream()
}

function assistantRunOwnerIsCurrent(owner: AssistantRunOwner): boolean {
  return appComponentMounted &&
    appContextFingerprint(props.ctx) === owner.contextFingerprint &&
    selected.value?.name === owner.projectName &&
    (selected.value?.uid ?? '') === owner.projectUID &&
    activeAssistantThreadID.value === owner.threadID
}

function handleAssistantConnectionState(state: ConversationConnectionState) {
  conversationConnectionState.value = state
  if (state === 'reconnecting') {
    conversationStatus.value = 'Reconnecting'
  } else if (state === 'connected' && conversationStatus.value === 'Reconnecting') {
    conversationStatus.value = 'Working'
  } else if (state === 'idle' && conversationStatus.value === 'Reconnecting') {
    conversationStatus.value = ''
  }
}

const routeSegment = computed(() => {
  const raw = (props.ctx?.subPath ?? '').split('/').filter(Boolean)[0] ?? ''
  try {
    return decodeURIComponent(raw)
  } catch {
    return raw
  }
})
const routePath = computed(() => (props.ctx?.subPath ?? '').split('/').filter(Boolean).join('/'))
const isProjectIndexRoute = computed(() => routeSegment.value === '')
const isCreateRoute = computed(() => routeSegment.value === CREATE_PROJECT_ROUTE)
const isProviderConnectionsRoute = computed(() => routePath.value === MODEL_PROVIDER_CONNECTIONS_ROUTE)
const isModelUsageRoute = computed(() => routePath.value === MODEL_USAGE_ROUTE)
const isModelsRoute = computed(() => routeSegment.value === MODELS_ROUTE)
const isCreateModelRoute = computed(() => routePath.value === CREATE_MODEL_ROUTE)
const isModelEditorPage = computed(() => isCreateModelRoute.value || (isModelsRoute.value && !isModelUsageRoute.value && !llmProviderDetourActive.value && llmEditorOpen.value))
const modelCreateHeadingRef = ref<HTMLHeadingElement | null>(null)
const projectIndexRoutePending = computed(() =>
  isProjectIndexRoute.value &&
  projects.value.length === 0 &&
  (loading.value || !projectsLoaded.value),
)
const selectedNameFromPath = computed(() => (isCreateRoute.value || isModelsRoute.value || isCreateModelRoute.value ? '' : routeSegment.value))
const isAppStudioLandingRoute = computed(() => isProjectIndexRoute.value || isCreateRoute.value || isModelsRoute.value || isCreateModelRoute.value)

watch(isCreateRoute, (active) => {
  if (active || !authCompatibleCreation.value) return
  authCompatibleCreationGeneration += 1
  authCompatibleCreation.value = false
  authCompatibleCreationError.value = ''
  authCompatibleCreationChecking.value = false
}, { flush: 'sync' })

watch(() => appContextFingerprint(props.ctx), (current, previous) => {
  if (current === previous || !authCompatibleCreation.value) return
  authCompatibleCreationGeneration += 1
  authCompatibleCreation.value = false
  authCompatibleCreationPrompt.value = ''
  authCompatibleCreationError.value = ''
  authCompatibleCreationChecking.value = false
  wizardOpen.value = false
  projectCreationSubmit.invalidate()
  toast('warning', 'Workspace changed. Start a new compatible project in the selected workspace.')
}, { flush: 'sync' })

// The create flow can have a durable project (or an ambiguous project-create
// response) before its first attachment or assistant turn is accepted. Keep
// that submission while the host is on the create route so navigating back to
// ~new retries the same project/request instead of creating a duplicate.
function shouldKeepProjectBoundFirstSubmission(): boolean {
  return isCreateRoute.value && Boolean(pendingFirstProjectSubmission?.content)
}

const modelsReturnRoute = ref('')
const llmProviderDetourActive = ref(false)
const llmProviderDetourReturnRoute = ref('')
watch(isProviderConnectionsRoute, (active, previous) => {
  if (active || !previous) return
  llmProviderDetourActive.value = false
  llmProviderDetourReturnRoute.value = ''
})
const llmCreateReturnLabel = computed(() => modelsReturnRoute.value === CREATE_PROJECT_ROUTE ? 'Workspace setup' : modelsReturnRoute.value === MODEL_PROVIDER_CONNECTIONS_ROUTE ? 'Provider connections' : 'Models')
const projectRouteLoading = computed(() => Boolean(
  projectOpenLoading.value ||
  (
    selectedNameFromPath.value &&
    selected.value?.name !== selectedNameFromPath.value &&
    !error.value &&
    (loading.value || !projectsLoaded.value)
  ),
))
const projectRouteFailure = computed(() => Boolean(
  selectedNameFromPath.value &&
  selected.value?.name !== selectedNameFromPath.value &&
  !!error.value &&
  !loading.value,
))
const projectRouteShellVisible = computed(() => projectRouteLoading.value || projectRouteFailure.value)
const conversationLoading = computed(() => projectRouteLoading.value || threadHistoryLoading.value || !!selectingThreadID.value)
const conversationInteractionBusy = computed(() => conversationLoading.value || conversationRefreshing.value || projectRouteFailure.value)
const isBuilderVisible = computed(() =>
  !isAppStudioLandingRoute.value || (!isModelsRoute.value && !isCreateModelRoute.value && selected.value !== null),
)
watch(
  isBuilderVisible,
  (visible) => {
    props.requestFullBleed?.(visible)
    if (visible) {
      void nextTick(observeSplitRegion)
    } else {
      stopResize()
      splitRegionResizeObserver?.disconnect()
      splitRegionResizeObserver = undefined
      splitRegionWidth.value = 0
    }
  },
  { immediate: true, flush: 'sync' },
)
const showNewProjectComposer = computed(() => isCreateRoute.value)
const conversationMinimumWidth = computed(() => conversationMinimumWidthForLayout(threadRailRef.value?.layoutWidth ?? 0))
const renderedSplitWidth = computed(() => clampSplitPercentForWidth(
  splitWidth.value,
  splitRegionWidth.value,
  conversationMinimumWidth.value,
))
const splitMinimumPercent = computed(() => splitMinimumPercentForWidth(
  splitRegionWidth.value,
  conversationMinimumWidth.value,
))
const conversationPaneStyle = computed(() => ({
  // A hidden workbench gives the conversation the full desktop canvas while
  // retaining the last split percentage for the next reveal.
  '--conversation-split-basis': workbenchVisible.value ? `${renderedSplitWidth.value}%` : '100%',
  '--conversation-min-width': `${conversationMinimumWidth.value}px`,
}))
watch(
  [conversationMinimumWidth, splitRegionWidth, workbenchVisible],
  () => {
    if (!workbenchVisible.value) return
    const next = clampSplitPercentForWidth(
      splitWidth.value,
      splitRegionWidth.value,
      conversationMinimumWidth.value,
    )
    if (next !== splitWidth.value) {
      splitWidth.value = next
      persistSplitWidth()
    }
  },
  { flush: 'sync' },
)
const assistantResumeBusy = computed(() => {
  const prefix = `${assistantActionScopePrefix()}:`
  return [...Object.keys(permissionBusy.value), ...Object.keys(followUpBusy.value)].some((key) => key.startsWith(prefix))
})
// This latch deliberately does not depend on activeAssistantRun. Durable
// reconciliation may replace or clear that object while an interrupt request
// is still in flight; tying the latch to it makes the primary action briefly
// fall back to Send and then return to Stop.
const assistantStopRequested = computed(() => Boolean(assistantStopRequestedRunID.value) || assistantPendingStartStopRequested.value)

const activeAssistantWorkDuration = useTurnWorkDuration(() => {
  activeAssistantRunRevision.value
  const run = activeAssistantRun
  if (!run) return undefined
  // Steering can replace the active message while the same run keeps working.
  const message = messages.value.find(assistantMessageOwnsActiveRun)
  return { id: run.id, status: assistantTurnProgressStatus(message), measuredMs: message && assistantMeasuredWork(message) }
})

function resetAssistantStopState() {
  assistantStopRequestGeneration += 1
  assistantStopRequestedRunID.value = ''
  assistantPendingStartStopRequested.value = false
  assistantStopError.value = null
  if (conversationStatus.value === 'Stopping') conversationStatus.value = ''
}

function assistantStopContextFingerprint(ctx: RailgridContext | null): string {
  return JSON.stringify([
    ctx?.tenant ?? '', ctx?.orgUUID ?? '', ctx?.workspaceUUID ?? '',
    ctx?.user?.userId ?? '', ctx?.user?.sub ?? '', ctx?.user?.email ?? '',
  ])
}

// Keep the stop latch through same-conversation snapshot recovery, but never
// across project/tenant navigation (including creation and same-name recreation).
// Token refresh and sub-view navigation do not change conversation ownership.
watch(
  [() => assistantStopContextFingerprint(props.ctx), () => selected.value?.uid ?? selected.value?.name ?? ''],
  () => resetAssistantStopState(),
  { flush: 'sync' },
)
const assistantComposerStopControl = computed(() => assistantComposerStopControlState({
  // activeAssistantRun is intentionally kept outside Vue proxying because it
  // is also the controller's mutable durable snapshot. Its revision makes
  // every replacement observable to this UI state boundary.
  activeRunRevision: activeAssistantRunRevision.value,
  stopRequested: assistantStopRequested.value,
  messageStreaming: messageStreaming.value,
  activeRunID: activeAssistantRun?.id,
  activeRunStatus: activeAssistantRun?.status,
  prompt: prompt.value,
}))
const assistantComposerShowsStop = computed(() => assistantComposerStopControl.value.visible)
const assistantComposerStopDisabled = computed(() => assistantComposerStopControl.value.disabled)
const assistantComposerControlsDisabled = computed(() =>
  busy.value || assistantResumeBusy.value || conversationInteractionBusy.value || threadMutationBusy.value || llmSettingsLoading.value || assistantReasoningPreferencesHydrating.value || assistantReasoningPreferencePreparing.value,
)
const assistantComposerSurfaceDisabled = computed(() =>
  assistantComposerWrapperDisabled(assistantComposerControlsDisabled.value, assistantComposerShowsStop.value),
)
const configuredLLMModels = computed(() => (llmSettings.value?.models ?? []).filter((model) => model.configured))
const selectedLLMModel = computed(() => configuredLLMModels.value.find((model) => model.id === selectedLLMModelID.value) ?? configuredLLMModels.value[0])
const llmConfigured = computed(() => configuredLLMModels.value.length > 0)
const reasoningCatalogEntries = reasoningCatalog as ReasoningCatalogEntry[]
const editorReasoningEffortOptions = computed(() => reasoningEffortsForConnection({
  provider: llmProvider.value,
  baseURL: llmBaseURL.value,
  model: normalizeLLMModelInput(llmProvider.value, llmModel.value, llmCredentialMode.value),
}, reasoningCatalogEntries))
const editorReasoningEffortError = computed(() => reasoningEffortError(llmReasoningEffort.value, editorReasoningEffortOptions.value))
const selectedReasoningEffortOptions = computed(() => selectedLLMModel.value
  ? reasoningEffortsForConnection(selectedLLMModel.value, reasoningCatalogEntries)
  : [])
const selectedReasoningEffortChoices = computed(() => selectedReasoningEffortOptions.value.map((effort) => ({
  value: effort,
  label: reasoningEffortLabel(effort),
})))
const selectedModelDefaultEffort = computed(() => selectedLLMModel.value?.reasoningEffort ?? '')
const selectedModelDefaultEffortLabel = computed(() => {
  if (selectedModelDefaultEffort.value) return reasoningEffortLabel(selectedModelDefaultEffort.value)
  if (!selectedLLMModel.value) return ''
  const providerDefault = reasoningDefaultEffortForConnection(selectedLLMModel.value, reasoningCatalogEntries)
  return providerDefault ? reasoningEffortLabel(providerDefault) : ''
})
const selectedModelDefaultEffortUnsupported = computed(() => Boolean(
  selectedModelDefaultEffort.value && reasoningEffortError(selectedModelDefaultEffort.value, selectedReasoningEffortOptions.value),
))
const assistantReasoningPreferenceKey = computed(() => {
  const modelID = selectedLLMModel.value?.id ?? ''
  return activeAssistantThreadID.value && modelID ? threadReasoningPreferenceKey(activeAssistantThreadID.value, modelID) : ''
})
const assistantReasoningEffort = computed(() => {
  const modelID = selectedLLMModel.value?.id ?? ''
  if (!modelID) return ''
  const threadID = activeAssistantThreadID.value
  const key = threadID ? threadReasoningPreferenceKey(threadID, modelID) : ''
  if (key && Object.prototype.hasOwnProperty.call(threadReasoningPreferenceDrafts.value, key)) {
    return threadReasoningPreferenceDrafts.value[key]
  }
  if (threadID) return threadReasoningEffort(activeAssistantThread.value?.reasoningEffortByModel, modelID)
  const projectName = selected.value?.name ?? ''
  return unthreadedReasoningEfforts.value[unthreadedReasoningPreferenceKey(projectName, modelID)] ?? ''
})
const assistantReasoningSelectionError = computed(() => reasoningSelectionError(
  assistantReasoningEffort.value,
  selectedLLMModel.value?.reasoningEffort ?? '',
  selectedReasoningEffortOptions.value,
))
const assistantReasoningEffortResetRequired = computed(() => Boolean(
  reasoningEffortError(assistantReasoningEffort.value, selectedReasoningEffortOptions.value),
))
const assistantReasoningPreferenceSaveError = computed(() => assistantReasoningPreferenceKey.value
    ? threadReasoningPreferenceErrors.value[assistantReasoningPreferenceKey.value] ?? ''
    : '')
const assistantReasoningPreferenceError = computed(() => assistantReasoningSelectionError.value || assistantReasoningPreferenceSaveError.value)
const assistantReasoningPreferenceSaving = computed(() => Boolean(
  assistantReasoningPreferenceKey.value && threadReasoningPreferencePending.value[assistantReasoningPreferenceKey.value],
))
const assistantReasoningBlocksSend = computed(() => Boolean(assistantReasoningPreferenceError.value) && !(
  messageStreaming.value && activeAssistantRun?.status === 'running' && !assistantQueueingEnabled.value
))
const landingReasoningEffort = computed(() => {
  const modelID = selectedLLMModel.value?.id ?? ''
  return modelID ? landingReasoningEfforts.value[JSON.stringify([appContextFingerprint(props.ctx), modelID])] ?? '' : ''
})
const landingReasoningEffortError = computed(() => reasoningSelectionError(
  landingReasoningEffort.value,
  selectedLLMModel.value?.reasoningEffort ?? '',
  selectedReasoningEffortOptions.value,
))
const landingReasoningEffortResetRequired = computed(() => Boolean(
  reasoningEffortError(landingReasoningEffort.value, selectedReasoningEffortOptions.value),
))
const createPromptContent = computed(() => projectCreationPrompt(prompt.value, preProjectAttachments.value.length))
const canStartProjectFromPrompt = computed(() => !createSetupLoading.value && canSubmitCreatePrompt(createPromptContent.value, createReadiness.value) && !landingReasoningEffortError.value)
const assistantComposerHasChipContent = computed(() => assistantComposerParts.value.some((part) => part.type !== 'text'))
const canSendPrompt = computed(() =>
  llmConfigured.value &&
  !assistantStopRequested.value &&
  (prompt.value.trim().length > 0 || (!messageStreaming.value && assistantComposerHasChipContent.value)) &&
  !assistantComposerAttachmentsPending.value &&
  (!messageStreaming.value || activeAssistantRun?.status === 'running') &&
  !assistantResumeBusy.value &&
  !conversationInteractionBusy.value &&
  !threadMutationBusy.value &&
  !assistantReasoningPreferencesHydrating.value &&
  !assistantReasoningPreferencePreparing.value &&
  !assistantReasoningBlocksSend.value &&
  !llmSettingsLoading.value &&
  !approvalModeLoading.value &&
  !approvalModeSaving.value,
)
const threadNavigationDisabled = computed(() => conversationInteractionBusy.value || busy.value || threadMutationBusy.value)
const threadActionsDisabled = computed(() => threadNavigationDisabled.value || messageStreaming.value)
const settingsProject = computed(() => (isAppStudioLandingRoute.value ? null : selected.value))
const settingsTitle = computed(() => (
  isCreateModelRoute.value ? 'New model' : isModelUsageRoute.value ? 'Usage & cost' : isProviderConnectionsRoute.value ? 'Provider connections' : settingsProject.value ? 'Project settings' : 'Models'
))
const settingsDescription = computed(() => {
  if (isCreateModelRoute.value) return 'Configure the model credentials App Studio uses when creating and chatting in projects.'
  if (isProviderConnectionsRoute.value) return 'Save provider credentials once and reuse them across model configurations.'
  if (settingsProject.value) return 'Update this project and manage its development preview access.'
  return 'Configure the model credentials App Studio uses when creating and chatting in projects.'
})
const conversationWorkingLabel = computed(() => {
  if (assistantStopRequested.value || activeAssistantRun?.status === 'stopping') return 'Stopping…'
  if (conversationConnectionState.value === 'reconnecting') return 'Reconnecting'
  if (activeAssistantRun?.status === 'pending_permission') return 'Waiting for approval'
  if (activeAssistantRun?.status === 'pending_input') return 'Waiting for your answer'
  if (conversationStatus.value) {
    const status = conversationStatus.value.trim().toLowerCase()
    if (status === 'running' || status === 'working') return 'Running'
    return conversationStatus.value
  }
  if (!messageStreaming.value) return ''
  return 'Running'
})
const gitConnectionCreateReady = computed(() => gitConnectionReady(createReadiness.value))
const createReadinessChecking = computed(() => createReadinessLoading.value || (hasProjectRequestTransport(props.ctx) && createReadiness.value === null && !createReadinessError.value))
const createSetupItemsForPrompt = computed(() => createSetupItems({
  readiness: createReadiness.value,
  llmConfigured: llmConfigured.value,
  checkingGit: createReadinessChecking.value,
}))
const llmSettingsChecking = computed(() => llmSettingsLoading.value || (hasProjectRequestTransport(props.ctx) && llmSettings.value === null && !llmSettingsError.value))
const createSetupLoading = computed(() => llmSettingsChecking.value)
const createPromptSubmitTitle = computed(() => {
  if (createSetupLoading.value) return 'Checking workspace setup'
  return createPromptContent.value ? 'Review project' : 'Describe what you want to build'
})
function deleteProjectMessage(project: Project): string {
  const projectName = project.displayName || project.name
  if (!project.repository?.ref) return `Delete ${projectName}? This removes the project and its conversation history. There is no Git repository containing an external copy of its source.`
  const repositoryName = project.repository?.name || project.repository?.ref
  const repositoryNote = repositoryName ? ` The associated repository resource (${repositoryName})` : ' The associated repository resource'
  return `Are you sure you want to delete ${projectName}? This removes the App Studio project and its conversation history.${repositoryNote} will be orphaned and will not be deleted.`
}
const productionProjectName = computed(() => selected.value?.displayName || selected.value?.name || '')
const productionProjectSlug = computed(() => projectToSlug(productionProjectName.value || 'app-studio-project'))
const productionDefaultDomain = computed(() => `${productionProjectSlug.value}${PUBLISHING_DOMAIN_SUFFIX}`)
const productionPreviewSummary = computed(() => developmentPreviewRawURL.value || developmentPreviewURL.value || '')
const productionSummaryTarget = computed(() => {
  const previewURL = productionPreviewSummary.value
  return previewURL || 'Project has no deployable preview URL yet.'
})
const llmModelHint = computed(() =>
  llmCredentialMode.value === 'service-account-json'
    ? 'Use the exact Vertex AI model identifier, including its publisher prefix.'
    : '',
)
const llmFormValidation = computed(() => validateLLMModelForm({
  name: llmName.value.trim() || llmSuggestedName.value || llmModel.value.trim().split('/').pop() || '',
  // Provider credentials and endpoints are managed on the selected reusable
  // connection. Validate only model-binding fields in this surface.
  provider: OPENAI_COMPATIBLE_PROVIDER,
  credentialMode: 'api-key',
  baseURL: 'https://api.openai.com/v1',
  model: llmModel.value,
  credential: '',
  credentialRequired: false,
  editingModelID: llmEditingModelID.value,
  existingModels: llmSettings.value?.models ?? [],
}))
const llmNameError = computed(() => llmValidationAttempted.value ? llmFormValidation.value.name : '')
const llmModelError = computed(() => llmValidationAttempted.value ? llmFormValidation.value.model : '')
const llmEditorDirty = computed(() => {
  const baseline = llmEditorBaseline.value
  return baseline !== null && JSON.stringify(currentLLMEditorSnapshot()) !== JSON.stringify(baseline)
})
interface LandingStarterPrompt {
  id: string
  label: string
  prompt: string
  description: string
  icon: Component
}

const landingStarterPrompts: LandingStarterPrompt[] = [
  {
    id: 'feedback-tracker',
    label: 'Feedback tracker',
    prompt: 'Create a feedback tracker that collects requests, tags themes, and surfaces top priorities',
    description: 'Collect requests, tag themes, and surface what matters most.',
    icon: ClipboardList,
  },
  {
    id: 'saas-kpi-dashboard',
    label: 'SaaS KPI dashboard',
    prompt: 'Create a SaaS KPI dashboard with revenue trends, churn risk, and filters',
    description: 'Track revenue trends, churn risk, and the metrics behind growth.',
    icon: BarChart3,
  },
  {
    id: 'purchase-approval-workflow',
    label: 'Purchase approval workflow',
    prompt: 'Build a purchase approval workflow with roles and audit history',
    description: 'Guide purchase requests through roles, approvals, and audit history.',
    icon: GitBranch,
  },
  {
    id: 'partner-api-console',
    label: 'Partner API console',
    prompt: 'Create a partner API console with keys, usage charts, and request logs',
    description: 'Give partners keys, usage visibility, and request-level logs.',
    icon: Braces,
  },
]

const starterPrompts = [
  'Summarize this project and suggest the next best step.',
  'Identify the biggest risk or missing piece in this project.',
  'Draft three concrete tasks that would move this project forward this week.',
]

const filteredProjects = computed(() => {
  const q = projectQuery.value.trim().toLowerCase()
  if (!q) return projects.value
  return projects.value.filter((project) =>
    `${project.displayName} ${project.description ?? ''} ${project.name} ${project.phase ?? ''}`.toLowerCase().includes(q),
  )
})

const projectTableColumns = [
  { key: 'name', label: 'Project', primary: true, fullValue: (row: Record<string, unknown>) => String(row.displayName || row.name) },
  { key: 'phase', label: 'Phase' },
  { key: 'updated', label: 'Updated' },
  { key: 'actions', label: 'Actions', ariaLabel: 'Actions' },
]

function projectDeletionContext(): ProjectDeletionContext {
  return {
    fingerprint: appContextFingerprint(props.ctx),
    routePath: routePath.value,
  }
}

function projectIdentity(project: ProjectDeletionIdentity): ProjectDeletionIdentity {
  return { name: project.name, uid: project.uid }
}

function visibleProjectNamed(name: string): Project | null {
  return projects.value.find((project) => project.name === name) ??
    (selected.value?.name === name ? selected.value : null)
}

function isProjectDeleting(project: Project | string): boolean {
  const visible = typeof project === 'string' ? visibleProjectNamed(project) : project
  const target: ProjectDeletionIdentity = visible
    ? projectIdentity(visible)
    : { name: typeof project === 'string' ? project : project.name }
  const localOperationMatches = deletingProjectName.value === target.name &&
    (!deletingProjectUID.value || !target.uid || deletingProjectUID.value === target.uid)
  return Boolean(
    visible?.deleting ||
    localOperationMatches ||
    projectDeletion.isDeleting(appContextFingerprint(props.ctx), target),
  )
}

const projectTableRows = computed<Array<Record<string, unknown>>>(() => filteredProjects.value.map(project => ({
  name: project.name,
  uid: project.uid ?? '',
  rowKey: `${project.name}:${project.uid ?? ''}`,
  displayName: project.displayName,
  description: project.description || project.name,
  phase: isProjectDeleting(project) ? 'Deleting…' : project.phase || 'Pending',
  updated: projectTimestamp(project),
  deleting: isProjectDeleting(project),
  actions: '',
  _project: project,
})))

function projectFromTableRow(row: Record<string, unknown>): Project | null {
  const project = row._project
  if (!project || typeof project !== 'object') return null
  const candidate = project as Partial<Project>
  if (typeof candidate.name !== 'string' || typeof candidate.displayName !== 'string' || typeof candidate.createdAt !== 'string') return null
  return project as Project
}

function enterProjectTableRow(row: Record<string, unknown>) {
  const project = projectFromTableRow(row)
  if (project && !isProjectDeleting(project)) enterProject(project)
}

function projectHref(name: string): string {
  const base = props.ctx?.navigationBasePath || portalHref('/ui/providers/app-studio', props.ctx)
  return `${base.replace(/\/$/, '')}/${encodeURIComponent(name)}`
}

function followProjectLink(event: MouseEvent, project: Project | null): void {
  if (!project || isProjectDeleting(project)) { event.preventDefault(); return }
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  enterProject(project)
}

function requestDeleteProjectTableRow(row: Record<string, unknown>) {
  const project = projectFromTableRow(row)
  if (project) void requestDeleteProject(project)
}

function clearProjectThumbnailRefreshTimer() {
  if (projectThumbnailRefreshTimer === undefined) return
  window.clearTimeout(projectThumbnailRefreshTimer)
  projectThumbnailRefreshTimer = undefined
}

function resetProjectThumbnailRefreshWindow() {
  clearProjectThumbnailRefreshTimer()
  projectThumbnailRefreshDelayMs = PROJECT_THUMBNAIL_REFRESH_INITIAL_DELAY_MS
  projectThumbnailRefreshStartedAt = 0
}

function scheduleProjectThumbnailRefresh(guard: ProjectThumbnailRequestGuard) {
  if (!projectThumbnailRequestIsCurrent(guard) || projectThumbnailRefreshTimer !== undefined) return
  if (!projectThumbnailRefreshStartedAt) projectThumbnailRefreshStartedAt = Date.now()
  if (Date.now() - projectThumbnailRefreshStartedAt >= PROJECT_THUMBNAIL_REFRESH_MAX_WINDOW_MS) {
    resetProjectThumbnailRefreshWindow()
    return
  }
  const delay = projectThumbnailRefreshDelayMs
  projectThumbnailRefreshTimer = window.setTimeout(() => {
    projectThumbnailRefreshTimer = undefined
    projectThumbnailRefreshDelayMs = Math.min(
      projectThumbnailRefreshDelayMs * 2,
      PROJECT_THUMBNAIL_REFRESH_MAX_DELAY_MS,
    )
    void refreshProjectGalleryThumbnails()
  }, delay)
}

function updateProjectThumbnailRefresh(guard: ProjectThumbnailRequestGuard, shouldRetry: boolean) {
  if (shouldRetry) {
    scheduleProjectThumbnailRefresh(guard)
    return
  }
  resetProjectThumbnailRefreshWindow()
}

function scheduleProjectListRefresh() {
  if (appComponentMounted && hasProjectRequestTransport(props.ctx) && isProjectIndexRoute.value) projectListPoll.schedule()
}

function scheduleProjectDetailRefresh() {
  if (appComponentMounted && !projectDetailReplaced.value && hasProjectRequestTransport(props.ctx) &&
      selectedNameFromPath.value && selected.value?.name === selectedNameFromPath.value) {
    projectDetailPoll.schedule()
  }
}

async function refreshProjectDetail(requestID: number) {
  const project = selected.value
  if (!project || projectDetailReplaced.value || selectedNameFromPath.value !== project.name) return
  if (busy.value || loading.value || projectOpenLoading.value || conversationRefreshing.value || projectSettingsSaving.value) {
    scheduleProjectDetailRefresh()
    return
  }
  const guard = currentProjectRequestGuard()
  const isCurrent = () => projectDetailRefresh.isCurrent(requestID) && projectRequestIsCurrent(guard, project.name)
  try {
    const latest = await api.getProject(props.ctx, project.name)
    if (!isCurrent() || selected.value !== project || busy.value || projectSettingsSaving.value) return
    // A new UID needs a full workspace open so it cannot inherit this
    // project's transcript and settings.
    if (!sameProjectIdentity(project, latest)) {
      requireProjectReopen()
      return
    }
    selected.value = latest
    projectDetailStale.value = false
  } catch {
    if (isCurrent() && selected.value === project) projectDetailStale.value = true
  } finally {
    if (projectDetailRefresh.isCurrent(requestID)) scheduleProjectDetailRefresh()
  }
}

function requireProjectReopen() {
  const hadWorkspaceFocus = workspaceRef.value?.contains(document.activeElement) || shareDialogOpen.value
  projectDetailReplaced.value = true
  showSettings.value = false
  shareDialogOpen.value = false
  shareDialogReturnFocus = null
  cancelAssistantThreadTitleRename()
  projectDeletion.invalidate()
  resolveConfirm(false)
  clearPromotionPoll()
  clearPublishingPoll()
  beginProjectRequest()
  beginAssistantThreadRequest()
  projectSettingsSaveSerial += 1
  projectSettingsSaving.value = false
  assistantRunController.disconnect()
  activeAssistantSubscription?.abort()
  activeAssistantSubscription = null
  setActiveAssistantRun(null)
  activeAssistantProject = ''
  messageStreaming.value = false
  if (hadWorkspaceFocus) void nextTick(() => {
    if (document.activeElement === document.body) projectReplacementHeading.value?.focus({ preventScroll: true })
  })
}

async function refreshProjectIndex() {
  if (!appComponentMounted || !hasProjectRequestTransport(props.ctx) || !isProjectIndexRoute.value) return
  if (loading.value || deletingProjectName.value) {
    scheduleProjectListRefresh()
    return
  }
  if (retryProjectIndexLoad) {
    await load()
    return
  }
  const request = currentProjectRequestGuard()
  const thumbnail = beginProjectThumbnailRequest()
  try {
    const list = await api.listProjects(props.ctx)
    if (!projectRequestIsCurrent(request) || !projectThumbnailRequestIsCurrent(thumbnail)) return
    const visible = applyProjectList(list)
    void hydrateProjectThumbnails(visible, thumbnail)
  } catch {
    if (projectRequestIsCurrent(request) && projectThumbnailRequestIsCurrent(thumbnail)) projectListStale.value = true
  } finally {
    if (projectRequestIsCurrent(request)) scheduleProjectListRefresh()
  }
}

function clearProjectThumbnailURLs() {
  projectThumbnailLoadSerial += 1
  resetProjectThumbnailRefreshWindow()
  for (const url of Object.values(projectThumbnailURLs.value)) URL.revokeObjectURL(url)
  projectThumbnailURLs.value = {}
  projectThumbnailRevisions.clear()
  projectThumbnailProjectUIDs.clear()
  projectThumbnailRetryNames = new Set()
}

function removeProjectThumbnail(projectName: string) {
  const url = projectThumbnailURLs.value[projectName]
  if (url) URL.revokeObjectURL(url)
  const nextURLs = { ...projectThumbnailURLs.value }
  delete nextURLs[projectName]
  projectThumbnailURLs.value = nextURLs
  projectThumbnailRevisions.delete(projectName)
  projectThumbnailProjectUIDs.delete(projectName)
}

function invalidateProjectListRequests() {
  // A delete is a local list mutation. Fence any list or thumbnail response
  // that was already in flight so it cannot re-introduce the deleted project
  // after the optimistic local removal.
  projectLoadSerial += 1
  projectThumbnailLoadSerial += 1
  clearProjectThumbnailRefreshTimer()
  projectListPoll.cancel()
}

function applyProjectList(projectList: Project[]): Project[] {
  const visibleProjectList = projectDeletion.reconcile(appContextFingerprint(props.ctx), projectList)
  projectListStale.value = false
  projects.value = visibleProjectList
  scheduleProjectListRefresh()
  return visibleProjectList
}

function removeProjectFromLocalList(target: ProjectDeletionIdentity) {
  // This is an optimistic local mutation, not an authoritative list read.
  // Keep the controller tombstone alive so the next route-triggered list read
  // cannot reintroduce the accepted project from a stale server projection.
  projects.value = projects.value.filter((item) => !sameProjectIdentity(target, item))
  scheduleProjectListRefresh()
}

function beginProjectThumbnailRequest(): ProjectThumbnailRequestGuard {
  return {
    serial: ++projectThumbnailLoadSerial,
    contextFingerprint: appContextFingerprint(props.ctx),
    ctx: props.ctx,
  }
}

function projectThumbnailRequestIsCurrent(guard: ProjectThumbnailRequestGuard): boolean {
  return guard.serial === projectThumbnailLoadSerial &&
    guard.contextFingerprint === appContextFingerprint(props.ctx) &&
    !deletingProjectName.value &&
    isProjectIndexRoute.value
}

async function hydrateProjectThumbnails(
  projectList: Project[],
  guard = beginProjectThumbnailRequest(),
  retryOnly = false,
) {
  if (!projectThumbnailRequestIsCurrent(guard)) return
  const { targetNames, deletedNames, replacedNames } = selectProjectThumbnailRetryTargets(
    projectList,
    projectThumbnailRetryNames,
    projectThumbnailProjectUIDs,
    retryOnly,
  )
  const liveNames = new Set(projectList.map((project) => project.name))
  for (const name of deletedNames) projectThumbnailRetryNames.delete(name)
  // Keep every selected project retryable while this batch is in flight. A
  // newer gallery pass may supersede it after the UID cache has been updated
  // but before this pass can commit its resolved retry names.
  for (const name of targetNames) projectThumbnailRetryNames.add(name)
  const cachedNames = new Set([
    ...Object.keys(projectThumbnailURLs.value),
    ...projectThumbnailProjectUIDs.keys(),
  ])
  for (const name of cachedNames) {
    if (liveNames.has(name)) continue
    removeProjectThumbnail(name)
  }
  for (const name of replacedNames) removeProjectThumbnail(name)
  for (const project of projectList) {
    projectThumbnailProjectUIDs.set(project.name, project.uid ?? '')
  }
  const targetProjects = retryOnly
    ? projectList.filter((project) => targetNames.has(project.name))
    : projectList

  const { retryNames } = await hydrateProjectThumbnailGallery(
    targetProjects,
    {
      getProjectView: (name) => api.getProject(guard.ctx, name, {
        timeoutMS: PROJECT_THUMBNAIL_VIEW_TIMEOUT_MS,
        timeoutMessage: 'project view timed out',
      }),
      isCurrent: () => projectThumbnailRequestIsCurrent(guard),
      shouldLoad: (project, revision) =>
        projectThumbnailRevisions.get(project.name) !== revision || !projectThumbnailURLs.value[project.name],
      getThumbnail: (project, revision) => projectThumbnailBlobRequest(project, revision, guard),
      onPublish: (currentProject, publishedRevision, blob) => {
        if (!projectThumbnailRequestIsCurrent(guard)) return
        const uid = currentProject.uid ?? ''
        const listedProject = projects.value.find((candidate) => candidate.name === currentProject.name)
        if (!listedProject || (uid && listedProject.uid && uid !== listedProject.uid)) return
        if (projectThumbnailProjectUIDs.get(currentProject.name) !== uid) return
        if (projectThumbnailRevisions.get(currentProject.name) === publishedRevision && projectThumbnailURLs.value[currentProject.name]) return

        const url = URL.createObjectURL(blob)
        if (!projectThumbnailRequestIsCurrent(guard)) {
          URL.revokeObjectURL(url)
          return
        }
        const previousURL = projectThumbnailURLs.value[currentProject.name]
        projectThumbnailURLs.value = { ...projectThumbnailURLs.value, [currentProject.name]: url }
        projectThumbnailRevisions.set(currentProject.name, publishedRevision)
        projectThumbnailProjectUIDs.set(currentProject.name, uid)
        if (previousURL && previousURL !== url) URL.revokeObjectURL(previousURL)
      },
    },
  )
  if (!projectThumbnailRequestIsCurrent(guard)) return

  projectThumbnailRetryNames = new Set(retryNames)
  updateProjectThumbnailRefresh(guard, retryNames.length > 0)
}

function projectThumbnailBlobRequest(
  project: Project,
  revision: string,
  guard: ProjectThumbnailRequestGuard,
): Promise<Blob> {
  const uid = project.uid ?? ''
  const requestKey = JSON.stringify([guard.contextFingerprint, project.name, uid, revision])
  let blobRequest = projectThumbnailBlobRequests.get(requestKey)
  if (!blobRequest) {
    blobRequest = withRequestTimeout(
      PROJECT_THUMBNAIL_BLOB_TIMEOUT_MS,
      (signal) => api.getProjectThumbnail(guard.ctx, project.name, revision, signal),
    )
    projectThumbnailBlobRequests.set(requestKey, blobRequest)
    void blobRequest.then(
      () => { if (projectThumbnailBlobRequests.get(requestKey) === blobRequest) projectThumbnailBlobRequests.delete(requestKey) },
      () => { if (projectThumbnailBlobRequests.get(requestKey) === blobRequest) projectThumbnailBlobRequests.delete(requestKey) },
    )
  }
  return blobRequest
}

async function refreshProjectGalleryThumbnails() {
  projectThumbnailRefreshTimer = undefined
  if (!hasProjectRequestTransport(props.ctx) || !isProjectIndexRoute.value) return
  const guard = beginProjectThumbnailRequest()
  try {
    const projectList = await api.listProjects(guard.ctx)
    if (!projectThumbnailRequestIsCurrent(guard)) return
    const visibleProjectList = applyProjectList(projectList)
    await hydrateProjectThumbnails(visibleProjectList, guard, true)
  } catch {
    // Normal page refresh/error handling remains authoritative. Thumbnail
    // reconciliation is deliberately silent and retries on the next load.
  }
}

const providerTools = computed<ProviderTool[]>(() => {
  // The provider array can outlive an org/workspace/user transition while a
  // replacement catalog request is in flight. Never expose that old catalog
  // to the workbench or let it resolve a restored provider placeholder.
  if (!providerCatalogMatchesCurrentContext()) return []
  const out: ProviderTool[] = []
  for (const provider of providers.value) {
    // serving.ui present IS "this provider has a portal UI"; its children are
    // the sub-pages the workbench can open as tools.
    if (!provider.ready || !provider.serving?.ui || provider.name === 'app-studio') continue
    for (const child of provider.serving.ui.children ?? []) {
      if (!isProjectToolProviderView(provider, child)) continue
      out.push({
        id: `${provider.name}/${child.builtinRoute}`,
        provider,
        providerName: provider.name,
        title: child.displayName,
        subtitle: provider.displayName || provider.name,
        path: child.builtinRoute,
        iconURL: provider.iconURL,
      })
    }
  }
  return out.sort((a, b) => a.title.localeCompare(b.title))
})

const activeWorkbenchTab = computed<WorkbenchTabDescriptor | null>(() => {
  return workbench.value.tabs.find((tab) => tab.id === workbench.value.activeTabID) ?? workbench.value.tabs[0] ?? null
})

const workbenchTabItems = computed<AIWorkbenchTabView[]>(() => workbench.value.tabs.map((tab) => ({
  id: tab.id,
  controlId: workbenchTabControlID(tab),
  dataTabId: tab.id,
  title: tab.title,
  selected: workbench.value.activeTabID === tab.id,
  active: workbench.value.activeTabID === tab.id,
  dragged: draggedWorkbenchTabID.value === tab.id,
  dragOver: dragOverWorkbenchTabID.value === tab.id,
  dropPlacement: dragOverWorkbenchTabID.value === tab.id ? dragOverWorkbenchTabPlacement.value : undefined,
  draggable: true,
  controls: workbenchTabPanelID(tab),
  tabindex: workbench.value.activeTabID === tab.id ? 0 : -1,
  closeable: tab.closeable,
})))

// Keep the complete catalog for the Providers tab and for tabs opened from it.
// Only the direct launcher/landing promotion layer omits provider resource
// views that App Studio previously elevated itself.
const providerShortcutTools = computed(() => providerTools.value.filter(isWorkbenchProviderShortcut))
const settingsInWorkbench = computed(() => !!settingsProject.value && activeWorkbenchTab.value?.kind === 'settings')
const publishingInWorkbench = computed(() => activeWorkbenchTab.value?.kind === 'publishing')
const historyInWorkbench = computed(() => activeWorkbenchTab.value?.kind === 'history')
const projectControlSurfaceInWorkbench = computed(() => settingsInWorkbench.value || publishingInWorkbench.value || historyInWorkbench.value)
const settingsSurfaceInline = computed(() => createModelSetup.value || projectControlSurfaceInWorkbench.value || isModelsRoute.value || isCreateModelRoute.value)
const projectControlSurfaceTarget = computed(() => {
  if (createModelSetup.value) return '#app-studio-create-model-host'
  if (publishingInWorkbench.value) return '#app-studio-publishing-host'
  if (historyInWorkbench.value) return '#app-studio-history-host'
  if (settingsInWorkbench.value) return '#app-studio-project-settings-host'
  if (isModelsRoute.value || isCreateModelRoute.value) return '#app-studio-models-host'
  return 'body'
})
const productionSurfaceActive = computed(() => publishingInWorkbench.value || shareDialogOpen.value)

const activeProviderToolRef = computed(() => {
  const tab = activeWorkbenchTab.value
  return tab?.kind === 'provider' ? tab.providerTool ?? null : null
})

const activeProviderTool = computed<ProviderTool | null>(() => {
  return resolveWorkbenchProviderTool(
    activeProviderToolRef.value,
    providerTools.value,
    providerCatalogMatchesCurrentContext(),
  )
})

const workbenchLauncherQueryNormalized = computed(() => workbenchLauncherQuery.value.trim().toLowerCase())

const launcherExistingTabs = computed<AIWorkbenchLauncherItemView[]>(() => {
  const q = workbenchLauncherQueryNormalized.value
  return workbench.value.tabs
    .filter((tab) => {
      if (tab.id === workbench.value.activeTabID) return false
      if (!q) return true
      return `${tab.title} ${tab.subtitle ?? ''}`.toLowerCase().includes(q)
    })
    .map((tab) => ({
      id: tab.id,
      title: tab.title,
      subtitle: tab.kind === 'review' && pendingReviewCount.value ? pendingReviewLabel.value : tab.subtitle || (tab.kind === 'preview' ? 'Preview your app' : 'Open tab'),
      icon: workbenchTabIcon(tab),
      ...(tab.kind === 'provider' && tab.providerTool?.iconURL ? { iconURL: tab.providerTool.iconURL } : {}),
    }))
})

const launcherBuiltInItems = computed<WorkbenchLauncherItem[]>(() => [
  {
    id: 'builtin:preview',
    title: 'Preview',
    subtitle: 'Preview your app',
    icon: AppWindow,
    builtInTab: 'preview',
  },
  {
    id: 'builtin:code',
    title: 'Code',
    subtitle: 'Browse the live development workspace files',
    icon: FileCode,
    builtInTab: 'code',
  },
  {
    id: 'builtin:review',
    title: 'Review requests',
    subtitle: pendingReviewCount.value ? pendingReviewLabel.value : 'Respond to assistant approvals and questions',
    icon: ClipboardList,
    builtInTab: 'review',
  },
  {
    id: 'builtin:publishing',
    title: 'Publishing',
    subtitle: 'Deploy and share this app',
    icon: Globe,
    builtInTab: 'publishing',
  },
  {
    id: 'builtin:history',
    title: 'History',
    subtitle: 'Restore project files from an earlier Git commit',
    icon: GitBranch,
    builtInTab: 'history',
  },
  {
    id: 'builtin:providers',
    title: 'Providers',
    subtitle: 'Open workspace tools in the workbench',
    icon: PanelRight,
    builtInTab: 'providers',
  },
  {
    id: 'builtin:integrations',
    title: 'Integrations',
    subtitle: 'Manage this project’s resource access',
    icon: Link2,
    builtInTab: 'integrations',
  },
  {
    id: 'builtin:settings',
    title: 'Project Settings',
    subtitle: 'Manage project details and preview access',
    icon: Settings2,
    builtInTab: 'settings',
  },
  {
    id: 'builtin:skills',
    title: 'Skills',
    subtitle: 'Browse, inspect, and manage assistant skills for this project',
    icon: Plug,
    builtInTab: 'skills',
  },
])

const launcherProviderItems = computed<WorkbenchLauncherItem[]>(() => providerShortcutTools.value.map((tool) => ({
  id: `provider:${tool.id}`,
  title: tool.title,
  subtitle: tool.subtitle,
  icon: Wrench,
  iconURL: tool.iconURL,
  providerTool: tool,
})))

const launcherSuggestedItems = computed(() => {
  const q = workbenchLauncherQueryNormalized.value
  const items = [...launcherBuiltInItems.value, ...launcherProviderItems.value]
  const groups: Partial<Record<WorkbenchBuiltInTab, string>> = {
    preview: 'Build and review', code: 'Build and review', review: 'Build and review',
    publishing: 'Deploy and recover', history: 'Deploy and recover',
    providers: 'Configure project', integrations: 'Configure project', settings: 'Configure project', skills: 'Configure project',
  }
  return items
    .filter((item) => !workbench.value.tabs.some((tab) => item.builtInTab
      ? tab.kind === item.builtInTab
      : tab.kind === 'provider' && tab.providerTool?.id === item.providerTool?.id))
    .map((item) => ({ ...item, group: item.builtInTab ? groups[item.builtInTab] : 'Provider tools' }))
    .filter((item) => !q || `${item.title} ${item.subtitle} ${item.group || ''}`.toLowerCase().includes(q))
})

function isProjectToolProviderView(provider: ProviderItem, child: { displayName?: string; builtinRoute?: string }): boolean {
  if (!child.builtinRoute) return false
  const category = provider.category?.trim().toLowerCase()
  return !!category && PROJECT_TOOL_CATEGORIES.has(category)
}

const filteredProviderTools = computed(() => {
  const q = providerQuery.value.trim().toLowerCase()
  if (!q) return providerTools.value
  return providerTools.value.filter((tool) =>
    `${tool.title} ${tool.subtitle} ${tool.providerName}`.toLowerCase().includes(q),
  )
})

function clearProviderSearch() {
  providerQuery.value = ''
  providerSearchInput.value?.focus()
}

const developmentEnvironment = computed(() => {
  const envs = selected.value?.environments ?? []
  return (
    envs.find((env) => env.name === 'development') ??
    envs.find((env) => env.mode === 'live') ??
    null
  )
})

const developmentBinding = computed(() => {
  const bindings = developmentEnvironment.value?.bindings ?? []
  return (
    bindings.find((binding) => binding.name === 'dev' && binding.provider === 'app-studio') ??
    bindings.find((binding) => binding.provider === 'app-studio') ??
    bindings[0] ??
    null
  )
})

const developmentPreviewRawURL = computed(() => {
  return projectBindingPreviewURL(developmentBinding.value)
})

const developmentPreviewNeedsAuthorization = computed(() => {
  return !!developmentBinding.value && developmentBinding.value.provider === 'app-studio'
})

const developmentPreviewURL = computed(() => {
  if (developmentPreviewOverrideURL.value) return developmentPreviewOverrideURL.value
  return ''
})

const developmentPreviewPhase = computed(() => {
  return developmentPreviewDisplayPhase({
    previewURL: developmentPreviewURL.value,
    authorizationError: developmentPreviewAuthorizationError.value || '',
	documentState: developmentPreviewDocumentState.value,
	frameVisible: developmentPreviewFrameVisible.value,
	recoveryExhausted: !!developmentPreviewRecoveryError.value || developmentPreviewFrameWaitExceeded.value,
	starting: developmentPreviewAuthorizing.value || !!developmentPreviewReadinessMessage.value,
  })
})

const developmentPreviewCanOpenInBrowser = computed(() => {
  return !!developmentBinding.value &&
    !developmentPreviewAuthorizing.value &&
    !!developmentPreviewOverrideURL.value &&
    !developmentPreviewAuthorizationError.value
})
const developmentPreviewCanAnnotate = computed(() => developmentPreviewDocumentState.value === 'connected')
const developmentPreviewAnnotationEditorStyle = computed(() => {
  const draft = developmentPreviewAnnotationDraft.value
  const rect = draft?.anchorRect ?? draft?.target.rect
  if (!draft || !rect) return { left: '12px', top: '12px', width: 'min(480px, calc(100% - 24px))' }
  const width = Math.min(480, Math.max(1, draft.viewport.width - 24))
  const left = Math.max(12, Math.min(rect.x + rect.width - 24, draft.viewport.width - width - 12))
  // Add and edit share the same multiline card, so position both using the
  // same estimated footprint instead of letting the initial card overlap its
  // target when it expands from the former one-line treatment.
  const editorHeight = 164
  const below = rect.y + rect.height + editorHeight + 10 <= draft.viewport.height
  const top = below ? rect.y + rect.height + 10 : Math.max(12, rect.y - editorHeight - 10)
  return { left: `${left}px`, top: `${top}px`, width: `${width}px` }
})
const developmentPreviewAnnotationEditing = computed(() => Boolean(developmentPreviewAnnotationDraft.value?.annotationID))
const developmentPreviewAnnotations = computed(() => assistantComposerParts.value
  .filter((part): part is Extract<ProjectAssistantContentPart, { type: 'annotation' }> => part.type === 'annotation')
  .map((part, index) => ({
    ...part.annotation,
    number: index + 1,
    stale: part.annotation.pagePath === developmentPreviewAnnotationPagePath.value &&
      developmentPreviewAnnotationPinResolution.value[part.annotation.id] === false,
  })))
const developmentPreviewUnresolvedAnnotationIDs = computed(() => developmentPreviewAnnotations.value
  .filter((annotation) => annotation.stale)
  .map((annotation) => annotation.id))
const developmentPreviewAnnotationHoverAnnotation = computed(() => {
  const hover = developmentPreviewAnnotationHover.value
  const pagePath = developmentPreviewAnnotationPagePath.value
  if (!hover || developmentPreviewDocumentState.value !== 'connected' || !pagePath || hover.pagePath !== pagePath) return null
  return developmentPreviewAnnotations.value.find((annotation) => (
    annotation.id === hover.id && !annotation.stale && annotation.pagePath === pagePath
  )) ?? null
})
const developmentPreviewAnnotationHoverStyle = computed(() => {
  const hover = developmentPreviewAnnotationHover.value
  const annotation = developmentPreviewAnnotationHoverAnnotation.value
  if (!hover || !annotation) return {}

  // Pin rects are viewport coordinates from the authenticated preview bridge.
  // Clamp both the anchor and the tooltip box to the current document viewport
  // before positioning the parent-owned overlay, so malformed-but-bounded
  // coordinates cannot place the comment outside the preview surface.
  const viewportWidth = Math.max(1, annotation.viewport.width)
  const viewportHeight = Math.max(1, annotation.viewport.height)
  const x = Math.max(0, Math.min(viewportWidth, hover.rect.x))
  const y = Math.max(0, Math.min(viewportHeight, hover.rect.y))
  const right = Math.max(x, Math.min(viewportWidth, hover.rect.x + hover.rect.width))
  const bottom = Math.max(y, Math.min(viewportHeight, hover.rect.y + hover.rect.height))
  const tooltipWidth = Math.max(1, Math.min(320, viewportWidth - 24))
  const tooltipHeight = 56
  const maxLeft = Math.max(0, viewportWidth - tooltipWidth)
  const left = Math.max(0, Math.min(maxLeft, right + 10))
  const preferredTop = bottom + tooltipHeight + 10 <= viewportHeight ? bottom + 10 : y - tooltipHeight - 10
  const maxTop = Math.max(0, viewportHeight - tooltipHeight)
  const top = Math.max(0, Math.min(maxTop, preferredTop))
  return { left: `${left}px`, top: `${top}px`, width: `${tooltipWidth}px` }
})

const developmentPreviewAnnotationPinSignature = computed(() => assistantComposerParts.value
  .filter((part): part is Extract<ProjectAssistantContentPart, { type: 'annotation' }> => part.type === 'annotation')
  .map((part) => JSON.stringify({
    id: part.annotation.id,
    documentID: part.annotation.documentID,
    pagePath: part.annotation.pagePath,
    target: part.annotation.target,
    anchor: part.annotation.anchor,
  }))
  .join('|'))

watch(
  [
    developmentPreviewAnnotationDocumentID,
    developmentPreviewAnnotationPagePath,
    developmentPreviewAnnotationPinSignature,
  ],
  syncDevelopmentPreviewAnnotationPins,
  { flush: 'post' },
)

const developmentPreviewOpenButtonLabel = computed(() => {
  return 'Open in browser'
})
const developmentPreviewDesiredAccess = computed<'private' | 'public'>(() => (
  previewAccess.value?.supported
    ? previewAccess.value.mode === 'public' ? 'public' : 'private'
    : developmentPreviewAuthorizedPolicy.value?.mode ?? (selected.value?.sharing?.preview?.mode === 'public' ? 'public' : 'private')
))
const developmentPreviewSettingsSummary = computed(() => {
  const access = previewAccess.value?.supported ? previewAccess.value : null
  if (previewAccessUnverified.value || (developmentPreviewAuthorizationError.value && !access?.converged)) return 'Could not confirm access'
  const saved = access ?? developmentPreviewAuthorizedPolicy.value
  if (developmentPreviewAccessBusy.value || saved?.converged === false) return 'Updating access…'
  if (!saved) return developmentPreviewAuthorizing.value ? 'Checking access…' : 'Could not confirm access'
  return developmentPreviewDesiredAccess.value === 'public' ? 'Anyone with link' : 'Restricted'
})
const selectedDevelopmentTemplate = computed(() => (
  developmentTemplates.value.find((template) => template.name === selected.value?.template) ?? null
))
const developmentPreviewAccessModes = computed(() => (
  selectedDevelopmentTemplate.value?.previewAccessModes?.length
    ? selectedDevelopmentTemplate.value.previewAccessModes
    : developmentPreviewAccessModesFromAuthorization.value
))
const developmentPreviewAccessConfigurable = computed(() => (
  developmentPreviewAccessModes.value.includes('private') && developmentPreviewAccessModes.value.includes('public')
))
const developmentPreviewUnavailableTitle = computed(() => (
  developmentPreviewAuthorizing.value || developmentPreviewReadinessMessage.value
    ? 'Preview is getting ready'
    : 'Preview unavailable'
))
const developmentPreviewUnavailableMessage = computed(() => {
  if (developmentPreviewAuthorizing.value) return 'Checking the development runtime.'
  return developmentPreviewReadinessMessage.value || 'Development instance is not ready.'
})

function handleCreateSetupWake() {
  if (!isCreateRoute.value || createSetupLoading.value) return
  void Promise.all([loadCreateReadiness(), loadLLMSettings(awaitingCreatedModel.value)])
}

onMounted(() => {
  appComponentMounted = true
  void nextTick(observeSplitRegion)
  void load()
  void loadProviders()
  void loadCreateReadiness()
  void loadLLMSettings()
  void loadModelProviderConnections()
  void loadImportRepositories()
  void loadDevelopmentTemplates()
  window.addEventListener('focus', handleDevelopmentPreviewAuthorizationWake)
  window.addEventListener('online', handleDevelopmentPreviewAuthorizationWake)
  window.addEventListener('pageshow', handleDevelopmentPreviewAuthorizationWake)
  window.addEventListener('focus', reloadActiveAssistantConversation)
  window.addEventListener('online', reloadActiveAssistantConversation)
  window.addEventListener('pageshow', reloadActiveAssistantConversation)
  window.addEventListener('focus', handleCreateSetupWake)
  window.addEventListener('online', handleCreateSetupWake)
  window.addEventListener('pageshow', handleCreateSetupWake)
  document.addEventListener('pointerdown', handleLandingImportOutside)
  document.addEventListener('keydown', handleLandingImportEscape)
  document.addEventListener('visibilitychange', handleDevelopmentPreviewVisibilityChange)
  window.addEventListener('resize', handleSplitViewportResize)
})

watch(
  () => props.ctx?.subPath ?? '',
  () => {
    projectDetailReplaced.value = false
    projectCreationSubmit.invalidate()
    resetProjectThumbnailRefreshWindow()
    // A route transition changes the visible workspace. Let an in-flight
    // deletion finish on the server, but fence its response from the new
    // route and release the old route's local lock immediately.
    projectDeletion.invalidate()
    projectListPoll.cancel()
    if (deletingProjectName.value) {
      deletingProjectName.value = ''
      deletingProjectUID.value = ''
      invalidateBusyOperation()
    }
    projectDeletionError.value = null
    projectDeletionRetry.value = null
    closeLandingImportPopover()
    invalidateLLMModelMutationState()
    // A route change can leave the previous project's stream mounted until
    // the replacement project has hydrated. Detach that stream immediately,
    // while keeping the split-pane shell visible for the replacement load.
    if (selected.value?.name && selected.value.name !== selectedNameFromPath.value) {
      beginAssistantThreadRequest()
      assistantRunController.disconnect()
      activeAssistantSubscription?.abort()
      activeAssistantSubscription = null
      setActiveAssistantRun(null)
      activeAssistantProject = ''
      activeAssistantThreadID.value = ''
      activeProjectContextFingerprint = ''
      resetActiveAssistantThreadSequence()
      messageStreaming.value = false
      conversationStatus.value = ''
      reviewPanelHold.value = null
      resetProjectOpenLatch()
      resetThreadHistoryLatch()
      resetConversationRefreshLatch()
      resetThreadMutationLatch()
      selectingThreadID.value = ''
      selected.value = null
      messages.value = []
      assistantThreads.value = []
      resetWorkbench()
    }
    void load()
  },
  { flush: 'sync' },
)

watch(
  () => appContextFingerprint(props.ctx),
  () => {
    // A tenant/user transition must invalidate the old layout before any
    // asynchronous project/catalog response can arrive. Otherwise a pending
    // default or old project's tabs could be written under the new scope.
    invalidateProjectContextState()
    if (isCreateModelRoute.value) openLLMEditor()
    void load()
    void loadProviders()
    void loadCreateReadiness()
    void loadLLMSettings()
    void loadModelProviderConnections()
    void loadImportRepositories()
    void loadDevelopmentTemplates()
  },
  { flush: 'sync' },
)

watch(
  () => `${selected.value?.name ?? ''}\u0000${selected.value?.uid ?? ''}`,
  (current, previous) => {
    if (current !== previous) {
      invalidateAssistantMessageSubmission()
      invalidateAssistantQueueOperations()
      projectGitSettingsOpen.value = false
      previewAccessRevision += 1
      previewMode.value = 'restricted'
      previewAccess.value = null
      previewAccessUnverified.value = false
      developmentPreviewAuthorizedPolicy.value = null
      developmentPreviewAccessConverged.value = true
      developmentPreviewAccessBusy.value = false
      developmentPreviewAccessError.value = null
    }
  },
  { flush: 'sync' },
)

watch(
  activeAssistantThreadID,
  (current) => {
    const owner = activeAssistantSubmissionOwner
    if (owner && current !== owner.threadID) invalidateAssistantMessageSubmission()
  },
  { flush: 'sync' },
)

watch(
  () => selected.value?.name,
  () => {
    invalidateAssistantReasoningPreferenceState(false)
    // A project transition invalidates any in-flight settings write even if
    // navigation later returns to the same route before the old response
    // arrives.
    projectSettingsSaveSerial += 1
    const shareWasOpen = shareDialogOpen.value
    promotionLoadSerial += 1
    promotion.value = null
    promotionLoading.value = false
    promotionFeedback.value = null
    promotionError.value = null
    promotionPollState = null
    promotionLastTarget = null
    promotionValues.value = {}
    promotionValuesDirty.value = false
    productionFormValid.value = true
    clearPromotionPoll()
    releaseLoadSerial += 1
    releases.value = []
    releaseLoadState.value = 'idle'
    releaseLoadError.value = null
    releaseRefreshing.value = false
    historyLoadSerial += 1
    selectedHistoryCommitSHA.value = ''
    historyRefreshing.value = false
    historyRestoreBusy.value = false
    historyError.value = null
    historyFeedback.value = null
    publishingLoadSerial += 1
    publishingReadBusy.value = false
    publishing.value = null
    publishingStateAvailable.value = false
    publishingMembers.value = []
    publishingMembersLoaded.value = false
    publishingLoadState.value = 'idle'
    publishingLoadError.value = null
    publishingMembersError.value = null
    shareMode.value = 'restricted'
    projectSettingsSaving.value = false
    publishingActionError.value = null
    publishingBusyAction.value = null
    publishingBusyTarget.value = null
    shareDialogOpen.value = false
    productionTechnicalOpen.value = false
    productionSettingsOpen.value = false
    productionDeployReviewRelease.value = null
    clearPublishingPoll()
    if (shareWasOpen) restoreShareDialogFocus()
    developmentPreviewRefreshController.invalidate()
    developmentPreviewAuthorizationSerial += 1
    void previewBridgeController.disconnect()
    developmentSyncStatus.value = null
    developmentSyncError.value = null
    developmentTemplateStatus.value = null
    developmentTemplateError.value = null
    developmentPreviewAccessModesFromAuthorization.value = []
    developmentPreviewAuthorizationError.value = null
    developmentPreviewReadinessMessage.value = null
    developmentPreviewOverrideURL.value = null
    developmentPreviewAuthorizationKey.value = ''
    clearDevelopmentPreviewAuthorizationRetry()
		resetDevelopmentPreviewDocumentState()
		reloadDevelopmentPreviewFrame()
    reviewPanelHold.value = null
  },
)

watch(
  () => [selected.value?.name ?? '', props.ctx?.token ?? '', isCreateRoute.value, isCreateModelRoute.value] as const,
  ([projectName, _token, createRoute, createModelRoute]) => {
    resetAssistantSkillsState()
    if (projectName && !createRoute && !createModelRoute && selected.value?.phase !== 'Creating') {
      void loadAssistantSkills(projectName)
    }
  },
)

watch(
  () => activeWorkbenchTab.value?.kind,
  (kind) => {
    if (kind === 'preview') return
	clearDevelopmentPreviewAnnotationHover()
    void previewBridgeController.disconnect()
  },
)

watch(developmentPreviewFrameRef, (frame, _previous, onCleanup) => {
  if (!frame) {
    resetDevelopmentPreviewFramePresentation()
    return
  }
  const timer = window.setTimeout(() => {
    if (developmentPreviewFrameRef.value === frame && !developmentPreviewFrameVisible.value) {
      developmentPreviewFrameWaitExceeded.value = true
    }
  }, DEVELOPMENT_PREVIEW_FRAME_WAIT_MS)
  onCleanup(() => window.clearTimeout(timer))
})

watch(
  [selectedNameFromPath, () => selected.value?.name, () => selected.value?.uid, () => appContextFingerprint(props.ctx)],
  () => {
    projectDetailPoll.cancel()
    projectDetailRefresh.invalidate()
    projectDetailStale.value = false
    scheduleProjectDetailRefresh()
  },
)

watch(selectedNameFromPath, (projectName) => {
  if (projectName) void loadLLMSettings()
  else if (llmSettingsLoadProject) invalidateLLMSettingsLoad()
  if (
    pendingFirstProjectSubmission &&
    projectName !== pendingFirstProjectSubmission.projectName &&
    !shouldKeepProjectBoundFirstSubmission()
  ) clearPendingFirstProjectSubmission()
})

watch(
  () => [
    selected.value?.name,
    developmentBinding.value?.provider,
    developmentPreviewRawURL.value,
    props.ctx?.token,
    props.ctx?.tenant,
    props.ctx?.subPath,
  ],
  () => {
    void authorizeDevelopmentPreview()
  },
)

watch(
  () => activeProviderToolRef.value?.id ?? '',
  async (toolID) => {
    toolLoadSerial += 1
    if (!toolID) {
      toolState.value = 'idle'
      toolError.value = null
      detachMountedTool()
      return
    }
    await nextTick()
    await mountActiveProviderTool()
  },
)

watch(
  workbench,
  (state) => {
    if (!workbenchHydrated || !selected.value?.name) return
    const scope = workbenchPersistenceScope(selected.value.name)
    if (!scope) return
    const scopeKey = workbenchPersistenceStorageKey(scope)
    if (!scopeKey || scopeKey !== workbenchHydrationScopeKey) return
    writeWorkbenchPersistence(scope, state)
  },
  { deep: true },
)

watch(
  () => [
    activeProviderToolRef.value?.path,
    props.ctx?.token,
    props.ctx?.user,
    props.ctx?.tenant,
    props.ctx?.theme,
    props.ctx?.subPath,
  ],
  () => {
    void nextTick(pushToolContext)
  },
)

watch(llmProvider, () => {
  llmBaseURL.value = normalizeLLMBaseURLInput(llmProvider.value, llmBaseURL.value, llmCredentialMode.value)
  llmModel.value = normalizeLLMModelForEditor(llmProvider.value, llmModel.value, llmCredentialMode.value)
})

watch(llmCredentialMode, () => {
  llmBaseURL.value = normalizeLLMBaseURLInput(llmProvider.value, llmBaseURL.value, llmCredentialMode.value)
  llmModel.value = normalizeLLMModelForEditor(llmProvider.value, llmModel.value, llmCredentialMode.value)
})

watch(settingsProject, (project, previousProject) => {
  // Project Settings is rendered inside the active project's workbench. When
  // navigation leaves that project for the App Studio landing page, close the
  // project-scoped surface before Teleport can move it to body and reinterpret
  // it as the workspace-level LLM settings modal.
  if (!project && previousProject) {
    showSettings.value = false
    return
  }
  if (!project) return
  const sameProject = previousProject?.name === project.name &&
    (!previousProject.uid || previousProject.uid === project.uid)
  if (!sameProject) {
    projectSettingsSaveSerial += 1
    projectSettingsSaving.value = false
    if (showSettings.value) syncProjectSettingsForm()
    return
  }
  // A local save acknowledges its submitted fields separately. Background
  // refreshes update only fields that still match the previous saved record.
  if (!showSettings.value || projectSettingsSaving.value) return
  if (projectSettingsName.value === previousProject.displayName) projectSettingsName.value = project.displayName
  if (projectSettingsDescription.value === (previousProject.description ?? '')) {
    projectSettingsDescription.value = project.description ?? ''
  }
}, { flush: 'sync' })

watch([messages, conversationLoading], async () => {
  if (suppressNextConversationAutoScroll) {
    suppressNextConversationAutoScroll = false
    return
  }
  await nextTick()
  if (!conversationLoading.value && messagesRef.value) {
    messagesRef.value.scrollTop = messagesRef.value.scrollHeight
  }
})

useEscapeKey(() => {
  if (!showSettings.value || confirmState.open) return
  closeSettings()
})

onBeforeUnmount(() => {
  appComponentMounted = false
  invalidateLLMSettingsLoad()
  clearLLMDiscovery()
  projectCreationSubmit.invalidate()
  developmentPreviewComponentMounted = false
  developmentPreviewRefreshController.dispose()
  developmentPreviewAuthorizationSerial += 1
  previewBridgeController.destroy()
  clearInitializationRetry()
  clearDevelopmentPreviewAuthorizationRetry()
	clearDevelopmentPreviewRecovery()
  clearProjectThumbnailURLs()
  projectListPoll.stop()
  projectDetailPoll.stop()
  projectDetailRefresh.stop()
  projectDeletion.clear()
  assistantRunController.disconnect()
  activeAssistantSubscription?.abort()
  detachMountedTool()
  window.removeEventListener('focus', handleDevelopmentPreviewAuthorizationWake)
  window.removeEventListener('online', handleDevelopmentPreviewAuthorizationWake)
  window.removeEventListener('pageshow', handleDevelopmentPreviewAuthorizationWake)
  window.removeEventListener('focus', reloadActiveAssistantConversation)
  window.removeEventListener('online', reloadActiveAssistantConversation)
  window.removeEventListener('pageshow', reloadActiveAssistantConversation)
  window.removeEventListener('focus', handleCreateSetupWake)
  window.removeEventListener('online', handleCreateSetupWake)
  window.removeEventListener('pageshow', handleCreateSetupWake)
  document.removeEventListener('pointerdown', handleLandingImportOutside)
  document.removeEventListener('keydown', handleLandingImportEscape)
  document.removeEventListener('visibilitychange', handleDevelopmentPreviewVisibilityChange)
  stopResize()
  splitRegionResizeObserver?.disconnect()
  splitRegionResizeObserver = undefined
  window.removeEventListener('resize', handleSplitViewportResize)
})

async function load() {
  projectListPoll.cancel()
  retryProjectIndexLoad = false
  projectListStale.value = false
  if (isProjectIndexRoute.value) resetProjectThumbnailRefreshWindow()
  const requestGuard = beginProjectRequest()
  // Invalidate every assistant-thread operation before resetting its visible
  // latches. The request/context guards keep late responses harmless while a
  // replacement load establishes the new project/thread state.
  beginAssistantThreadRequest()
  // A new route/context load intentionally cancels any pending thread UI
  // latches. In-flight requests remain harmlessly stale via their serial and
  // context guards, while the replacement load owns any new latch state.
  resetProjectOpenLatch()
  resetThreadHistoryLatch()
  resetConversationRefreshLatch()
  resetThreadMutationLatch()
  if (!hasProjectRequestTransport(props.ctx)) {
    clearInitializationRetry()
    initializing.value = false
    loading.value = false
    projectsLoaded.value = false
    assistantRunController.disconnect()
    activeAssistantSubscription?.abort()
    activeAssistantSubscription = null
    setActiveAssistantRun(null)
    activeAssistantProject = ''
    activeAssistantThreadID.value = ''
    resetActiveAssistantThreadSequence()
    messageStreaming.value = false
    conversationStatus.value = ''
    reviewPanelHold.value = null
    activeProjectContextFingerprint = ''
    projects.value = []
    selected.value = null
    messages.value = []
    assistantThreads.value = []
    return
  }
  if (
    !projectDetailReplaced.value &&
    messageStreaming.value &&
    selected.value &&
    selectedNameFromPath.value === selected.value.name &&
    activeProjectContextFingerprint === appContextFingerprint(props.ctx) &&
    projectRequestIsCurrent(requestGuard, selected.value.name)
  ) {
    loading.value = false
    projectsLoaded.value = true
    resetProjectOpenLatch()
    resetThreadHistoryLatch()
    return
  }
  clearInitializationRetry()
  loading.value = true
  projectsLoaded.value = false
  error.value = null
  try {
    const projectList = await api.listProjects(props.ctx)
    if (!projectRequestIsCurrent(requestGuard)) return
    const visibleProjectList = applyProjectList(projectList)
    void hydrateProjectThumbnails(visibleProjectList)
    projectsLoaded.value = true
    initializing.value = false
    if (isCreateRoute.value || isModelsRoute.value || isCreateModelRoute.value) {
      // A project can exist even when its first attachment upload or turn
      // start failed. Keep that submission bound to the project so returning
      // to ~new can retry uploads without creating a second project.
      if (!shouldKeepProjectBoundFirstSubmission()) clearPendingFirstProjectSubmission()
      activeProjectContextFingerprint = ''
      resetProjectOpenLatch()
      resetThreadHistoryLatch()
      assistantRunController.disconnect()
      activeAssistantSubscription?.abort()
      setActiveAssistantRun(null)
      messageStreaming.value = false
      selected.value = null
      messages.value = []
      resetWorkbench()
      return
    }
    if (visibleProjectList.length === 0) {
      // Use the creation route for an empty index or a stale project URL.
      activeProjectContextFingerprint = ''
      resetProjectOpenLatch()
      resetThreadHistoryLatch()
      assistantRunController.disconnect()
      activeAssistantSubscription?.abort()
      setActiveAssistantRun(null)
      messageStreaming.value = false
      selected.value = null
      messages.value = []
      resetWorkbench()
      props.navigate(CREATE_PROJECT_ROUTE, { replace: true })
      return
    }
    const pathName = selectedNameFromPath.value
    if (pathName) {
      if (
        pendingFirstProjectSubmission &&
        pathName !== pendingFirstProjectSubmission.projectName &&
        !shouldKeepProjectBoundFirstSubmission()
      ) clearPendingFirstProjectSubmission()
      await openProject(pathName, false, requestGuard)
    } else {
      if (!shouldKeepProjectBoundFirstSubmission()) clearPendingFirstProjectSubmission()
      activeProjectContextFingerprint = ''
      resetProjectOpenLatch()
      resetThreadHistoryLatch()
      assistantRunController.disconnect()
      activeAssistantSubscription?.abort()
      setActiveAssistantRun(null)
      messageStreaming.value = false
      selected.value = null
      messages.value = []
      resetWorkbench()
    }
  } catch (e) {
    if (!projectRequestIsCurrent(requestGuard)) return
    if (handleProjectAPIInitializing(e)) return
    clearInitializationRetry()
    initializing.value = false
    initializingMessage.value = 'App Studio is preparing this workspace...'
    error.value = e instanceof Error ? e.message : String(e)
    // A terminal list failure must leave the landing surface in a settled
    // state. Keep any cached projects visible and expose the error/retry
    // affordance instead of leaving the skeleton branch mounted forever.
    projectsLoaded.value = true
    retryProjectIndexLoad = isProjectIndexRoute.value
  } finally {
    if (projectRequestIsCurrent(requestGuard)) {
      loading.value = false
      if (retryProjectIndexLoad) scheduleProjectListRefresh()
      resetProjectOpenLatch()
      resetThreadHistoryLatch()
    }
  }
}

function handleProjectAPIInitializing(err: unknown): boolean {
  if (!isProjectAPIInitializingError(err)) return false
  initializing.value = true
  initializingMessage.value = err.message || 'App Studio is preparing this workspace...'
  error.value = null
  clearInitializationRetry()
  initializationRetryTimer = window.setTimeout(() => {
    initializationRetryTimer = undefined
    void load()
    void loadCreateReadiness()
    void loadLLMSettings()
  }, 2000)
  return true
}

function clearInitializationRetry() {
  if (initializationRetryTimer === undefined) return
  window.clearTimeout(initializationRetryTimer)
  initializationRetryTimer = undefined
}

function clearDevelopmentPreviewAuthorizationRetry() {
  if (developmentPreviewAuthorizationRetryTimer === undefined) return
  window.clearTimeout(developmentPreviewAuthorizationRetryTimer)
  developmentPreviewAuthorizationRetryTimer = undefined
}

function clearDevelopmentPreviewRecovery() {
	if (developmentPreviewRecoveryTimer !== undefined) {
		window.clearTimeout(developmentPreviewRecoveryTimer)
		developmentPreviewRecoveryTimer = undefined
	}
}

function reloadDevelopmentPreviewFrame() {
	const restoreFocus = developmentPreviewRecoveryPanel.value?.contains(document.activeElement)
	clearDevelopmentPreviewRecovery()
	resetDevelopmentPreviewFramePresentation()
	developmentPreviewFrameKey.value += 1
	if (restoreFocus) {
		void nextTick(() => {
			const tab = activeWorkbenchTab.value
			if (tab?.kind === 'preview' && document.activeElement === document.body) {
				document.getElementById(workbenchTabControlID(tab))?.focus()
			}
		})
	}
}

function resetDevelopmentPreviewFramePresentation() {
  developmentPreviewFrameLoaded.value = false
  developmentPreviewCanRevealUnverified.value = false
  developmentPreviewFrameVisible.value = false
  developmentPreviewFrameWaitExceeded.value = false
  developmentPreviewFrameRevealedUnverified.value = false
}

function resetDevelopmentPreviewDocumentState() {
  clearDevelopmentPreviewRecovery()
  clearDevelopmentPreviewAnnotationHover()
  developmentPreviewDocumentState.value = 'disabled'
  developmentPreviewAnnotationMode.value = false
  developmentPreviewAnnotationDraft.value = null
  developmentPreviewAnnotationDocumentID.value = ''
  developmentPreviewAnnotationPagePath.value = ''
  developmentPreviewAnnotationPinResolution.value = {}
  developmentPreviewRecoveryError.value = null
  developmentPreviewRecoveryAttempt.value = 0
	developmentPreviewRecoveryReloadAttempted.value = false
  developmentPreviewPendingLoadedStatus.value = null
}

async function loadProviders() {
  const serial = ++providerCatalogLoadSerial
  const requestContextKey = props.ctx?.token
    ? workbenchCatalogContextFingerprint(workbenchPersistenceContext())
    : null
  const hasCurrentCatalog = Boolean(
    requestContextKey &&
    providerCatalogLoaded.value &&
    providerCatalogContextKey.value === requestContextKey,
  )
  if (!hasCurrentCatalog) {
    providerCatalogLoaded.value = false
    providerCatalogContextKey.value = null
    providers.value = []
  }
  providerCatalogError.value = null
  if (!hasProjectRequestTransport(props.ctx)) {
    // Invalidate the prior catalog even when logout means there is no request
    // to start. An older in-flight response must fail the serial check above.
    providers.value = []
    providersLoading.value = false
    return
  }
  providersLoading.value = true
  try {
    const catalog = await api.listProviders(props.ctx)
    if (serial !== providerCatalogLoadSerial) return
    if (requestContextKey !== workbenchCatalogContextFingerprint(workbenchPersistenceContext())) return
    providers.value = catalog
    providerCatalogLoaded.value = true
    providerCatalogContextKey.value = requestContextKey
    providerCatalogError.value = null
    reconcileCurrentWorkbenchProviders()
  } catch (e) {
    if (serial !== providerCatalogLoadSerial) return
    providerCatalogError.value = e instanceof Error ? e.message : String(e)
  } finally {
    if (serial === providerCatalogLoadSerial) providersLoading.value = false
  }
}

async function loadCreateReadiness() {
  const serial = ++createReadinessLoadSerial
  if (!hasProjectRequestTransport(props.ctx)) {
    createReadinessLoading.value = false
    createReadiness.value = null
    createReadinessError.value = null
    return
  }
  createReadinessLoading.value = true
  createReadinessError.value = null
  try {
    const readiness = await api.getProjectCreateReadiness(props.ctx)
    if (serial !== createReadinessLoadSerial) return
    createReadiness.value = readiness
  } catch (e) {
    if (serial !== createReadinessLoadSerial) return
    createReadiness.value = null
    createReadinessError.value = e instanceof Error ? e.message : String(e)
  } finally {
    if (serial === createReadinessLoadSerial) createReadinessLoading.value = false
  }
}

async function loadModelProviderConnections() {
  const serial = ++llmConnectionsLoadSerial
  const contextFingerprint = appContextFingerprint(props.ctx)
  if (!hasProjectRequestTransport(props.ctx)) {
    llmConnections.value = []
    llmConnectionsLoading.value = false
    llmConnectionsError.value = null
    llmConnectionsLoaded.value = false
    return
  }
  llmConnectionsLoading.value = true
  try {
    const connections = await api.listModelProviderConnections(props.ctx)
    if (serial !== llmConnectionsLoadSerial || contextFingerprint !== appContextFingerprint(props.ctx)) return
    llmConnections.value = connections.map(connection => {
      const previous = llmConnections.value.find(item => item.name === connection.name && item.uid === connection.uid)
      if (!previous || previous.secretName !== connection.secretName || previous.generatedSecretID !== connection.generatedSecretID) return connection
      return { ...previous, ...connection }
    })
    syncSelectedLLMProviderConnection()
    llmConnectionsLoaded.value = true
    llmConnectionsError.value = null
  } catch (error) {
    if (serial !== llmConnectionsLoadSerial || contextFingerprint !== appContextFingerprint(props.ctx)) return
    llmConnectionsError.value = error instanceof Error ? error.message : String(error)
  } finally {
    if (serial === llmConnectionsLoadSerial && contextFingerprint === appContextFingerprint(props.ctx)) llmConnectionsLoading.value = false
  }
}

function isLLMConnectionSnapshotReady(connection: ProjectModelProviderConnection | undefined): boolean {
  return Boolean(connection?.uid && !connection.activationPending && connection.secretName && connection.secretUID && connection.secretResourceVersion
    && connection.connectionFingerprint && connection.generation !== undefined
    && connection.observedGeneration === connection.generation)
}

function syncSelectedLLMProviderConnection() {
  const selectedConnection = llmConnections.value.find(connection => connection.name === llmBindingConnectionRef.value)
  if (selectedConnection && isLLMConnectionSnapshotReady(selectedConnection)) {
    llmBindingConnectionInfo.value = selectedConnection
  }
}

function llmConnectionStatusPollIsCurrent(
  name: string,
  route: string,
  context: string,
  serial: number,
): boolean {
  return serial === llmConnectionStatusPollSerial
    && name === llmBindingConnectionRef.value
    && route === routePath.value
    && context === appContextFingerprint(props.ctx)
    && (llmEditorOpen.value || isCreateModelRoute.value)
}

async function pollLLMConnectionStatus(name: string, route: string, context: string, serial: number): Promise<void> {
  const attempts = 15
  llmConnectionStatusChecking.value = true
  llmConnectionStatusTimedOutFor.value = ''
  for (let attempt = 0; attempt < attempts; attempt += 1) {
    if (!llmConnectionStatusPollIsCurrent(name, route, context, serial)) return
    await loadModelProviderConnections()
    if (!llmConnectionStatusPollIsCurrent(name, route, context, serial)) return
    if (isLLMConnectionSnapshotReady(llmConnections.value.find(connection => connection.name === name))) {
      llmConnectionStatusChecking.value = false
      llmConnectionStatusTimedOutFor.value = ''
      return
    }
    if (attempt < attempts - 1) await new Promise(resolve => setTimeout(resolve, 1000))
  }
  if (!llmConnectionStatusPollIsCurrent(name, route, context, serial)) return
  llmConnectionStatusTimedOutFor.value = name
  llmConnectionStatusChecking.value = false
}

function retryLLMConnectionStatus(name: string) {
  if (!name || name !== llmBindingConnectionRef.value || isLLMConnectionSnapshotReady(llmConnections.value.find(connection => connection.name === name))) return
  llmConnectionStatusPollRequested.value = true
  llmConnectionStatusPollSerial += 1
  void pollLLMConnectionStatus(name, routePath.value, appContextFingerprint(props.ctx), llmConnectionStatusPollSerial)
}

watch(
  () => {
    const active = llmEditorOpen.value || isCreateModelRoute.value
    const shouldRefresh = !llmEditingModelID.value || llmConnectionStatusPollRequested.value
    const name = active && shouldRefresh && !llmNameOnlyEdit.value ? llmBindingConnectionRef.value : ''
    const connection = llmConnections.value.find(item => item.name === name)
    return [
      name,
      routePath.value,
      appContextFingerprint(props.ctx),
      isLLMConnectionSnapshotReady(connection),
      connection?.uid,
      connection?.generation,
      connection?.observedGeneration,
      connection?.secretName,
      connection?.secretUID,
      connection?.secretResourceVersion,
      connection?.connectionFingerprint,
    ] as const
  },
  (current, previous) => {
    if (previous && current.every((value, index) => value === previous[index])) return
    const [name, route, context, ready] = current
    llmConnectionStatusPollSerial += 1
    llmConnectionStatusChecking.value = false
    llmConnectionStatusTimedOutFor.value = ''
    if (!name || ready) return
    void pollLLMConnectionStatus(name, route, context, llmConnectionStatusPollSerial)
  },
  { immediate: true },
)

function invalidateLLMSettingsLoad() {
  llmSettingsLoadSerial += 1
  llmSettingsRetrySerial += 1
  llmSettingsRetrying.value = false
  llmSettingsLoadProject = ''
  llmSettingsLoading.value = false
}

async function loadLLMSettings(waitForConfiguredModel = false) {
  const serial = ++llmSettingsLoadSerial
  const projectName = llmSettingsLoadProject = selectedNameFromPath.value
  const isCurrent = () => serial === llmSettingsLoadSerial && (!projectName || selectedNameFromPath.value === projectName)
  if (!hasProjectRequestTransport(props.ctx)) {
    llmSettingsLoading.value = false
    llmSettings.value = null
    llmSettingsError.value = null
    return
  }
  llmSettingsLoading.value = !projectName || !llmConfigured.value
  llmActionError.value = null
  try {
    for (let attempt = 0; ; attempt += 1) {
      const settings = await api.getLLMSettings(props.ctx)
      if (!isCurrent()) return
      llmSettingsError.value = null
      applyLLMSettings(settings)
      // A newly saved binding can precede the Studio controller's status.
      // Give project chat a bounded chance to see the ready model.
      const waitingForNewModel = waitForConfiguredModel && !llmConfigured.value
      const waitingForProjectModels = projectName && settings.models.some(model => !model.configured)
      if ((!waitingForNewModel && !waitingForProjectModels) || attempt >= 6) return
      llmSettingsLoading.value = !llmConfigured.value
      await new Promise(resolve => setTimeout(resolve, 500))
      if (!isCurrent()) return
    }
  } catch (e) {
    if (!isCurrent()) return
    if (handleProjectAPIInitializing(e)) return
    llmSettingsError.value = e instanceof Error ? e.message : String(e)
  } finally {
    if (serial === llmSettingsLoadSerial) {
      llmSettingsLoadProject = ''
      llmSettingsLoading.value = false
    }
  }
}

async function retryLLMSettings(waitForConfiguredModel = false) {
  if (llmSettingsRetrying.value) return
  const serial = ++llmSettingsRetrySerial
  llmSettingsRetrying.value = true
  try { await loadLLMSettings(waitForConfiguredModel) } finally {
    if (serial === llmSettingsRetrySerial) llmSettingsRetrying.value = false
  }
}

async function loadImportRepositories() {
  if (importRepositoriesLoading.value) return
  const serial = ++importRepositoriesLoadSerial
  if (!props.ctx?.token) {
    importRepositoriesLoading.value = false
    importRepositories.value = []
    importRepositoriesHasSnapshot.value = false
    importRepositoriesError.value = null
    return
  }
  importRepositoriesLoading.value = true
  try {
    const repositories = await api.listImportRepositories(props.ctx)
    if (serial !== importRepositoriesLoadSerial) return
    const restoreFocus = importRepositoriesErrorNotice.value?.contains(document.activeElement)
    importRepositories.value = repositories
    importRepositoriesHasSnapshot.value = true
    importRepositoriesError.value = null
    if (!repositories.some(repository => repository.ref === importSelectedRepository.value)) {
      importSelectedRepository.value = ''
    }
    if (restoreFocus) {
      importRepositoriesLoading.value = false
      await nextTick()
      if (serial === importRepositoriesLoadSerial && landingImportOpen.value &&
        (!document.activeElement || document.activeElement === document.body || !document.activeElement.isConnected)) {
        const target = landingImportDialogRef.value?.querySelector<HTMLElement>('#landing-import-repository, [data-import-refresh]')
        ;(target || landingImportDialogRef.value)?.focus({ preventScroll: true })
      }
    }
  } catch (e) {
    if (serial !== importRepositoriesLoadSerial) return
    importRepositoriesError.value = e instanceof Error ? e.message : String(e)
  } finally {
    if (serial === importRepositoriesLoadSerial) importRepositoriesLoading.value = false
  }
}

async function loadDevelopmentTemplates() {
  const serial = ++developmentTemplatesLoadSerial
  if (!props.ctx?.token) {
    developmentTemplatesLoading.value = false
    developmentTemplates.value = []
    developmentTemplatesError.value = null
    return
  }
  developmentTemplatesLoading.value = true
  developmentTemplatesError.value = null
  try {
    const templates = await api.listDevelopmentTemplates(props.ctx)
    if (serial !== developmentTemplatesLoadSerial) return
    developmentTemplates.value = templates
  } catch (e) {
    if (serial !== developmentTemplatesLoadSerial) return
    if (handleProjectAPIInitializing(e)) return
    developmentTemplatesError.value = e instanceof Error ? e.message : String(e)
  } finally {
    if (serial === developmentTemplatesLoadSerial) developmentTemplatesLoading.value = false
  }
}

function closeLandingImportPopover(restoreFocus = false) {
  landingImportOpen.value = false
  if (restoreFocus) {
    void nextTick(() => landingImportTriggerRef.value?.focus())
  }
}

function handleLandingImportOutside(event: PointerEvent) {
  const root = landingImportPopoverRef.value
  const target = event.target
  if (!root || !(target instanceof Node) || root.contains(target)) return
  closeLandingImportPopover()
}

function handleLandingImportEscape(event: KeyboardEvent) {
  if (!landingImportOpen.value || event.key !== 'Escape') return
  event.preventDefault()
  event.stopPropagation()
  closeLandingImportPopover(true)
}

function toggleLandingImport() {
  if (landingImportOpen.value) {
    closeLandingImportPopover(true)
    return
  }
  landingImportOpen.value = true
  if (!importRepositoriesLoading.value && importRepositories.value.length === 0 && !importRepositoriesError.value) {
    void loadImportRepositories()
  }
  void nextTick(() => {
    const dialog = landingImportDialogRef.value
    if (!dialog) return
    const firstControl = dialog.querySelector<HTMLElement>('button:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])')
    ;(firstControl || dialog).focus({ preventScroll: true })
  })
}

// importRepositoryProject creates a project on top of an existing Code
// repository: the backend adopts the repository and hydrates the workspace
// from its default branch.
async function importRepositoryProject() {
  const repositoryRef = importSelectedRepository.value
  if (!repositoryRef || importBusy.value) return
  importBusy.value = true
  importError.value = null
  try {
    const project = await api.createProject(props.ctx, { existingRepositoryRef: repositoryRef })
    track('project_created', { source: 'import' })
    importSelectedRepository.value = ''
    selected.value = project
    resetWorkbench()
    initializeWorkbenchForNewProject(project.name)
    props.navigate(encodeURIComponent(project.name))
    closeLandingImportPopover()
    void load()
    void loadImportRepositories()
  } catch (e) {
    track('project_create_failed', { source: 'import', reason: failureReason(e) })
    importError.value = e instanceof Error ? e.message : String(e)
  } finally {
    importBusy.value = false
  }
}

// applyDevelopmentTemplate binds (or switches) the project's development
// environment onto the selected template; the backend re-provisions in
// development mode and re-syncs the workspace.
async function applyDevelopmentTemplate(template: string) {
  const projectName = selected.value?.name
  if (!projectName || !template || messageStreaming.value || developmentTemplateBusy.value) return
  // Switching templates re-provisions the development environment; the
  // workspace and git repository survive, but the running instance does not.
  if (!(await confirmDialog({ title: `Switch to the "${template}" template?`, message: 'The current development instance will be replaced (your code stays in the workspace and git).', confirmLabel: 'Switch' }))) return
  if (selected.value?.name !== projectName) return
  developmentTemplateBusy.value = true
  developmentTemplateError.value = null
  developmentTemplateStatus.value = null
  developmentSyncError.value = null
  developmentSyncStatus.value = null
  try {
    const result = await api.setProjectTemplate(props.ctx, projectName, template)
    // Re-fetch the project: applying a template creates or replaces the
    // development environment/binding, and the preview/logs/sync UI keys off
    // developmentBinding — a local template patch would leave it stale.
    try {
      const project = await api.getProject(props.ctx, projectName)
      if (selected.value?.name === projectName) selected.value = project
    } catch {
      if (selected.value?.name === projectName) {
        selected.value = { ...selected.value, template: result.template }
      }
    }
    const status = `Development environment is switching to the ${result.template} template.`
    developmentTemplateStatus.value = status
    developmentSyncStatus.value = status
  } catch (e) {
    const message = e instanceof Error ? e.message : String(e)
    developmentTemplateError.value = message
    developmentSyncError.value = message
  } finally {
    developmentTemplateBusy.value = false
  }
}

async function changeDevelopmentTemplate(event: Event) {
  const select = event.target as HTMLSelectElement
  const template = select.value
  // The persisted project remains authoritative while confirmation and the
  // replacement request are pending. This also restores the visible value if
  // the user cancels the confirmation.
  select.value = selected.value?.template ?? ''
  await applyDevelopmentTemplate(template)
}

const releaseTakingLonger = ref(false)
const releaseArtifactNeedsAttention = ref(false)
const {
  releasePipeline,
  productionBinding,
  productionDeployment,
  productionAccess,
  productionURL,
  productionDescription,
  productionPublicationStatus,
  productionOverview,
  productionOverviewDescription,
  productionViewerCount,
} = useProductionSettings({
  promotion,
  publishing,
  promotionLoading,
  promotionBusy,
  promotionError,
  releaseArtifactNeedsAttention,
  productionFormValid,
  selectedProjectName: productionProjectName,
})

const latestDeployableRelease = computed(() => newestDeployableRelease(releases.value))
const currentProductionRelease = computed(() => releases.value.find((release) => release.live && releaseHasPromotionEvidence(release)) ?? null)
const productionReleaseReadyForDeploy = computed(() => {
  const release = latestDeployableRelease.value
  return Boolean(release && (!productionBinding.value || !release.live))
})
const productionReleaseSHA = computed(() => shortReleaseSHA(latestDeployableRelease.value?.commitSHA || releasePipeline.value.commitSHA))
const productionDeployReviewSHA = computed(() => shortReleaseSHA(productionDeployReviewRelease.value?.commitSHA))
const savedProductionSettingsSummary = computed(() => {
  const readiness = promotion.value
  if (!readiness) return 'Configuration unavailable'
  const values = readiness.productionSchema ? productionValuesFromReadiness(readiness) : readiness.productionValues
  return values ? productionConfigurationSummary(values) : 'Configuration unavailable'
})
// A release update uses the saved configuration. Only the first deployment
// applies the values currently in the form.
const productionSettingsSummary = computed(() => productionBinding.value || !promotion.value?.productionSchema
  ? savedProductionSettingsSummary.value
  : productionConfigurationSummary(promotionValues.value))
const productionConfigurationDisclosureSummary = computed(() => promotionValuesDirty.value
  ? `${savedProductionSettingsSummary.value} · unsaved changes`
  : savedProductionSettingsSummary.value)
const productionRolloutFailed = computed(() => releasePipeline.value.steps.some(step => step.key === 'deploy' && step.state === 'error'))
const productionRolloutSummary = computed(() => {
  if (promotionError.value) return 'Rollout status unavailable'
  const { requestedRevision, observedRevision } = releasePipeline.value
  if (productionRolloutFailed.value) return 'Production rollout failed'
  if (requestedRevision && requestedRevision !== observedRevision) return 'Rollout requested · awaiting observation'
  return observedRevision ? `Observed rollout ${observedRevision}` : 'No rollout observed'
})
function canPromoteRelease(release: ProjectRelease | null): boolean {
  return Boolean(
    releaseHasPromotionEvidence(release) &&
    promotion.value &&
    !promotionError.value &&
    !promotionBusy.value &&
    (productionBinding.value || productionFormValid.value),
  )
}
const canPromoteLatestRelease = computed(() => canPromoteRelease(latestDeployableRelease.value))
watch(productionFormValid, (valid) => {
  if (!valid) productionSettingsOpen.value = true
})

function openProductionDeployReview(release: ProjectRelease | null) {
  if (!release || !canPromoteRelease(release)) return
  productionDeployReviewRelease.value = release
  void nextTick(() => productionDeployConfirmRef.value?.focus())
}

function closeProductionDeployReview() {
  productionDeployReviewRelease.value = null
  void nextTick(() => productionDeployButtonRef.value?.focus())
}

async function confirmProductionDeploy() {
  const release = productionDeployReviewRelease.value
  if (!release || !canPromoteRelease(release)) return
  productionDeployReviewRelease.value = null
  await promoteToProd(false, release)
}
const currentBuildActionDisabledReason = computed(() => {
  if (promotionBusy.value) return 'A production deployment is already in progress.'
  if (promotionError.value) return 'Production status is unavailable. Check again before deploying.'
  if (!latestDeployableRelease.value) {
    if (releaseLoadState.value === 'loading' && releases.value.length === 0) return 'Loading releases before enabling deployment.'
    if (releaseLoadError.value) return 'Build evidence is unavailable. Refresh publishing status to retry.'
    return 'No complete image is available for every component yet.'
  }
  if (!promotion.value) {
    return promotionLoading.value
      ? 'Loading production status before enabling deployment.'
      : 'Production status is unavailable. Refresh to retry.'
  }
  if (!productionBinding.value && !productionFormValid.value) return 'Fix the highlighted production settings before deploying.'
  return ''
})
const canRedeployCurrentProduction = computed(() => Boolean(
  productionBinding.value &&
  currentProductionRelease.value &&
  promotion.value &&
  !promotionError.value &&
  !promotionBusy.value &&
  productionFormValid.value,
))
const productionSettingsActionDisabledReason = computed(() => {
  if (!productionBinding.value) return 'Deploy to production before saving deployment configuration.'
  if (promotionError.value) return 'Production status is unavailable. Check again before redeploying.'
  if (!currentProductionRelease.value) return 'The current production release is unavailable. Refresh Publishing to retry.'
  if (!productionFormValid.value) return 'Fix the highlighted deployment configuration before redeploying.'
  return ''
})

const historyCommits = computed(() => selected.value?.repository?.commits ?? [])
const selectedHistoryEntry = computed(() => selectedHistoryCommit(historyCommits.value, selectedHistoryCommitSHA.value))
const historyRestoreDisabledReason = computed(() => {
  if (historyRestoreBusy.value) return 'Project files are being restored.'
  if (historyRefreshing.value) return 'Wait for Git history to finish refreshing before restoring project files.'
  if (messageStreaming.value) return 'Wait for or stop the active assistant run before restoring project files.'
  if (!selected.value?.repository?.ref) return 'Connect a Git repository before restoring project files.'
  if (!selected.value?.sourceRevision) return 'Refresh History before restoring project files.'
  if (!selectedHistoryEntry.value || !repositoryCommitSelectable(selectedHistoryEntry.value)) return 'Select a successful commit to restore.'
  return ''
})

watch(
  historyCommits,
  (commits) => {
    selectedHistoryCommitSHA.value = reconcileHistorySelection(selectedHistoryCommitSHA.value, commits)
  },
  { immediate: true },
)

function clearPromotionPoll() {
  if (promotionPollTimer !== undefined) {
    window.clearTimeout(promotionPollTimer)
    promotionPollTimer = undefined
  }
}

function resetReleaseTransitionTracking() {
  promotionTransitionStartedAt = 0
  releaseArtifactWaitStartedAt = 0
  releaseTakingLonger.value = false
  releaseArtifactNeedsAttention.value = false
}

function promotionObservation(readiness: ProjectPromotionReadiness) {
  return {
    instance: readiness.instance,
    phase: readiness.production?.phase,
    rolloutRevision: readiness.observedRolloutRevision,
  }
}

function productionValuesFromReadiness(readiness: ProjectPromotionReadiness): ProductionFormValues {
  const imageInputs = (readiness.build.components ?? []).map((component) => component.imageInput).filter(Boolean)
  return productionFormValuesFromSchema(readiness.productionSchema, readiness.productionValues, imageInputs)
}

function syncProductionForm(readiness: ProjectPromotionReadiness) {
  // Keep a locally edited form stable while status polling refreshes the
  // deployment. Once the server has accepted a promotion, the next clean
  // refresh hydrates from the persisted binding values again.
  if (promotionValuesDirty.value) return
  promotionValues.value = productionValuesFromReadiness(readiness)
}

function updateProductionForm(values: ProductionFormValues) {
  promotionValues.value = values
  promotionValuesDirty.value = true
}

async function pollPromotionAndReleases() {
  // Promotion readiness and immutable release evidence are separate API
  // observations, but they jointly own whether Deploy is enabled. Refresh
  // both in one poll cycle so a newly-indexed image becomes actionable
  // without requiring a manual Publishing refresh.
  const projectName = selected.value?.name
  await Promise.allSettled([loadPromotionStatus(false), loadReleases()])
  // Wait for release evidence before scheduling the next cycle. Otherwise a
  // slow registry lookup can be superseded by every subsequent request and
  // never become the serial that updates deployment eligibility.
  if (projectName && selected.value?.name === projectName) schedulePromotionPoll()
}

function schedulePromotionPoll() {
  clearPromotionPoll()
  if (!productionSurfaceActive.value) return
  if (promotionPollState && promotionPollState.attempts < promotionPollState.maxAttempts) {
    promotionPollTimer = window.setTimeout(() => { void pollPromotionAndReleases() }, promotionPollDelay(promotionPollState.attempts))
    return
  }
  // A failed refresh must replace any stale spinner with an honest unavailable
  // state. Retry quietly so the pane can recover without user intervention.
  if (promotionError.value && promotion.value) {
    promotionTransitionStartedAt = 0
    releaseTakingLonger.value = false
    releaseArtifactNeedsAttention.value = false
    promotionPollTimer = window.setTimeout(() => { void pollPromotionAndReleases() }, RELEASE_ARTIFACT_BACKGROUND_POLL_MS)
    return
  }
  // CI completion and exact-commit package verification are separate facts.
  // Keep checking registry evidence, but turn the spinner into a stable
  // attention state after the bounded grace period.
  if (releasePipeline.value.artifactLag) {
    promotionTransitionStartedAt = 0
    if (!releaseArtifactWaitStartedAt) releaseArtifactWaitStartedAt = Date.now()
    const phase = releaseArtifactWaitPhase(Date.now() - releaseArtifactWaitStartedAt)
    releaseTakingLonger.value = phase !== 'waiting'
    releaseArtifactNeedsAttention.value = phase === 'attention'
    promotionPollTimer = window.setTimeout(() => { void pollPromotionAndReleases() }, releaseArtifactPollDelay(phase))
    return
  }
  releaseArtifactWaitStartedAt = 0
  releaseArtifactNeedsAttention.value = false
  // Other build and deploy transitions are durable server observations. Keep
  // them fresh while Publishing/Share is visible and back off after two minutes.
  if (releasePipeline.value.transitional) {
    if (!promotionTransitionStartedAt) promotionTransitionStartedAt = Date.now()
    const elapsed = Date.now() - promotionTransitionStartedAt
    releaseTakingLonger.value = elapsed >= 2 * 60 * 1000
    promotionPollTimer = window.setTimeout(() => { void pollPromotionAndReleases() }, releaseTakingLonger.value ? PROMOTION_POLL_MAX_DELAY_MS : promotionPollDelay(0))
  } else {
    resetReleaseTransitionTracking()
  }
}

function clearPublishingPoll() {
  if (publishingPollTimer !== undefined) {
    window.clearTimeout(publishingPollTimer)
    publishingPollTimer = undefined
  }
}

function schedulePublishingPoll() {
  clearPublishingPoll()
  if (productionSurfaceActive.value && shouldPollPublishing(publishing.value)) {
    publishingPollTimer = window.setTimeout(loadPublishing, 4000)
  }
}

async function loadPromotionStatus(scheduleNext: boolean) {
  const name = selected.value?.name
  if (!name) {
    promotion.value = null
    promotionLoading.value = false
    promotionFeedback.value = null
    promotionPollState = null
    promotionLastTarget = null
    promotionLoadSerial += 1
    clearPromotionPoll()
    return
  }
  const requestSerial = ++promotionLoadSerial
  const pollAtStart = promotionPollState
  const firstHydration = promotion.value === null
  if (firstHydration) {
    promotionLoading.value = true
    promotionError.value = null
  }
  try {
    const readiness = await api.getPromotion(props.ctx, name)
    if (requestSerial !== promotionLoadSerial || selected.value?.name !== name) return
    promotion.value = readiness
    syncProductionForm(readiness)
    const observation = promotionObservation(readiness)
    if (productionRolloutFailed.value) {
      // Only the poll that follows a deploy from this page reports the failure.
      if (pollAtStart && promotionPollState === pollAtStart) track('publish_deploy_failed', { stage: 'rollout', reason: 'error' })
      promotionFeedback.value = null
      promotionPollState = null
    } else if (pollAtStart && promotionPollState === pollAtStart) {
      const progress = advancePromotionPoll(pollAtStart, observation)
      promotionLastTarget = progress.state
      if (progress.matched) {
        track('publish_deploy_ready')
        promotionFeedback.value = promotionReadyFeedback(progress.state, observation)
      } else if (progress.done) {
        promotionFeedback.value = promotionPollExhaustedFeedback(progress.state, observation)
      }
      promotionPollState = progress.done ? null : progress.state
    } else if (promotionLastTarget) {
      // The bounded post-action window may expire while the provider is still
      // converging. Keep a later ordinary status poll honest if it eventually
      // reports the target revision.
      if (promotionObservationMatches(promotionLastTarget, observation)) {
        promotionFeedback.value = promotionReadyFeedback(promotionLastTarget, observation)
      } else if (promotionFeedback.value?.tone === 'success') {
        promotionFeedback.value = null
      }
    }
    promotionError.value = null
  } catch (err) {
    if (requestSerial !== promotionLoadSerial || selected.value?.name !== name) return
    // A successful acknowledgement must not survive an error for the same
    // project: it would make a failed refresh look like a completed rollout.
    promotionFeedback.value = null
    const detail = err instanceof Error ? err.message.trim() : String(err).trim()
    if (isProjectAPIInitializingError(err)) {
      promotionError.value = detail || 'App Studio is still preparing this workspace. Retry production status in a moment.'
    } else {
      promotionError.value = detail || 'Production status is unavailable. Refresh to retry.'
    }
    if (pollAtStart && promotionPollState === pollAtStart) {
      const progress = advancePromotionPoll(pollAtStart, null)
      promotionLastTarget = progress.state
      promotionPollState = progress.done ? null : progress.state
    }
  }
  if (requestSerial !== promotionLoadSerial || selected.value?.name !== name) return
  if (requestSerial === promotionLoadSerial) promotionLoading.value = false
  if (scheduleNext) schedulePromotionPoll()
}

// Keep the UI/event handler parameterless. Vue passes PointerEvent to direct
// click handlers, while scheduling policy is an internal polling concern.
async function loadPromotion() {
  await loadPromotionStatus(true)
}

async function loadReleases() {
  const name = selected.value?.name
  if (!name) {
    releaseLoadSerial += 1
    releases.value = []
    releaseLoadState.value = 'idle'
    releaseLoadError.value = null
    releaseRefreshing.value = false
    return
  }

  const requestSerial = ++releaseLoadSerial
  const hasLoadedContent = releaseLoadState.value === 'ready' || releases.value.length > 0
  if (!hasLoadedContent) releaseLoadState.value = 'loading'
  releaseRefreshing.value = true
  releaseLoadError.value = null
  try {
    const nextReleases = await api.listReleases(props.ctx, name)
    if (requestSerial !== releaseLoadSerial || selected.value?.name !== name) return
    releases.value = nextReleases
    releaseLoadState.value = 'ready'
  } catch (err) {
    if (requestSerial !== releaseLoadSerial || selected.value?.name !== name) return
    const detail = err instanceof Error ? err.message.trim() : String(err).trim()
    releaseLoadError.value = detail || 'Release history is unavailable. Refresh to retry.'
    // Keep the last successful list rendered during a background refresh. A
    // first-load failure has no content to preserve and gets the full error
    // state instead.
    releaseLoadState.value = hasLoadedContent ? 'ready' : 'error'
  } finally {
    if (requestSerial === releaseLoadSerial) releaseRefreshing.value = false
  }
}

async function loadPublishing() {
  const name = selected.value?.name
  if (!name) {
    publishingLoadSerial += 1
    publishingReadBusy.value = false
    publishing.value = null
    publishingStateAvailable.value = false
    publishingMembers.value = []
    publishingMembersLoaded.value = false
    publishingLoadState.value = 'idle'
    publishingLoadError.value = null
    publishingMembersError.value = null
    publishingActionError.value = null
    clearPublishingPoll()
    return
  }
  const requestSerial = ++publishingLoadSerial
  const accessRevision = previewAccessRevision
  const authorizationAtStart = developmentPreviewAuthorizedPolicy.value
  const stateWasLoaded = publishingStateAvailable.value
  const membersWereLoaded = publishingMembersLoaded.value
  const hasReadError = Boolean(publishingLoadError.value || publishingMembersError.value)
  if (!stateWasLoaded && !membersWereLoaded && !hasReadError) publishingLoadState.value = 'loading'
  publishingReadBusy.value = true

  try {
    // Preview access rides the same poll — it is the second half of one dialog.
    // Settled with the rest so a preview failure cannot blank publishing, and
    // vice versa.
    const [stateResult, membersResult, previewResult] = await Promise.allSettled([
      api.getPublishing(props.ctx, name),
      api.listPublishingMembers(props.ctx, name),
      api.getPreviewAccess(props.ctx, name),
    ])
    if (requestSerial !== publishingLoadSerial || selected.value?.name !== name) return

    const stateSucceeded = stateResult.status === 'fulfilled'
    const membersSucceeded = membersResult.status === 'fulfilled'
    if (stateSucceeded) {
      publishing.value = stateResult.value
      publishingStateAvailable.value = true
      publishingLoadError.value = null
      if (!shareDialogOpen.value) {
        shareMode.value = publishingAccessSelection(stateResult.value) === 'public' ? 'public' : 'restricted'
      }
    } else if (!isProjectAPIInitializingError(stateResult.reason)) {
      publishingLoadError.value = stateResult.reason instanceof Error ? stateResult.reason.message : String(stateResult.reason)
    }
    if (membersSucceeded) {
      publishingMembers.value = membersResult.value
      publishingMembersLoaded.value = true
      publishingMembersError.value = null
    } else if (!isProjectAPIInitializingError(membersResult.reason)) {
      publishingMembersError.value = membersResult.reason instanceof Error ? membersResult.reason.message : String(membersResult.reason)
    }
    // Preview visibility is advisory for this surface: it drives one toggle, so a
    // failure leaves the previous value rather than degrading the whole dialog.
    if (previewResult.status === 'fulfilled' && accessRevision === previewAccessRevision) {
      const state = previewResult.value
      const authorization = developmentPreviewAuthorizedPolicy.value
      applyPreviewAccessState(state)
      // The two verbs may read the runtime in a different order than they started.
      if (state.supported && authorization && authorization !== authorizationAtStart &&
        (authorization.mode !== developmentPreviewDesiredAccess.value || authorization.converged !== state.converged)) {
        previewAccessUnverified.value = true
        scheduleDevelopmentPreviewAuthorizationRetry(name, developmentPreviewAuthorizationKey.value, true)
      }
    }

    const stateAvailable = publishingStateAvailable.value
    const membersAvailable = publishingMembersLoaded.value
    publishingLoadState.value = stateSucceeded && membersSucceeded
      ? 'ready'
      : stateAvailable || membersAvailable
        ? 'partial'
        : 'error'
  } finally {
    if (requestSerial === publishingLoadSerial && selected.value?.name === name) {
      publishingReadBusy.value = false
      schedulePublishingPoll()
    }
  }
}

function retryPublishing() {
  if (publishingActionBusy.value || publishingReadBusy.value) return
  void loadPublishing()
}

function beginPublishingAction(action: PublishingBusyAction, target: string | null = null) {
  publishingActionBusy.value = true
  publishingBusyAction.value = action
  publishingBusyTarget.value = target
}

function finishPublishingAction() {
  publishingActionBusy.value = false
  publishingBusyAction.value = null
  publishingBusyTarget.value = null
}

async function refreshProduction() {
  if (publishingRefreshBusy.value || promotionBusy.value) return
  publishingRefreshBusy.value = true
  try {
    await Promise.allSettled([loadPromotion(), loadPublishing(), loadReleases()])
  } finally {
    publishingRefreshBusy.value = false
  }
}

async function publishCurrentProject() {
  const name = selected.value?.name
  if (!name || !publishingStateAvailable.value || publishingActionBusy.value) return
  const mode = shareMode.value
  beginPublishingAction('save', mode)
  publishingActionError.value = null
  try {
    const state = await api.publishProject(props.ctx, name, mode)
    track('share_access_changed', { target: 'production', action: 'save', mode: mode === 'public' ? 'public' : 'restricted' })
    if (selected.value?.name !== name) return
    publishing.value = state
    // Share stays open after a successful save. Reflect the acknowledged
    // publication immediately; the background refresh intentionally does not
    // overwrite a live Share draft while the dialog is open.
    shareMode.value = state.publication?.mode === 'public' ? 'public' : mode
    const notice = productionAccessUpdateToast()
    toast(notice.kind, notice.message)
    await loadPublishing()
  } catch (err) {
    track('share_access_failed', { target: 'production', action: 'save', reason: failureReason(err) })
    if (selected.value?.name === name) {
      publishingActionError.value = err instanceof Error ? err.message : String(err)
    }
  } finally {
    finishPublishingAction()
  }
}

function applyPreviewAccessState(state: ProjectPreviewAccess) {
  // An open Share dialog may have a local draft. Clean forms follow the
  // saved mode, including when the first read finishes after Share opens.
  if (!shareDialogOpen.value || previewMode.value === (previewAccess.value?.mode ?? 'restricted')) {
    previewMode.value = state.mode
  }
  previewAccess.value = state
  if (state.supported) previewAccessUnverified.value = false
  developmentPreviewAccessConverged.value = !state.supported || state.converged
}

function reconcilePreviewAccessAfterFailure(): number {
  // The server may save the mode before a later step fails. Invalidate older
  // reads and keep the policy unconfirmed until there is fresh evidence.
  const revision = ++previewAccessRevision
  previewAccessUnverified.value = true
  void authorizeDevelopmentPreview({ force: true })
  return revision
}

// savePreviewAccess writes the preview policy. The platform applies it to the
// running preview asynchronously, so the response's `converged` flag is what
// the dialog shows as pending — not this call returning.
async function savePreviewAccess() {
  const name = selected.value?.name
  if (!name || publishingActionBusy.value || developmentPreviewAccessBusy.value) return
  let accessRevision = previewAccessRevision
  developmentPreviewAccessBusy.value = true
  developmentPreviewAccessError.value = null
  publishingActionError.value = null
  try {
    const state = await api.setPreviewAccess(props.ctx, name, previewMode.value)
    track('share_access_changed', { target: 'preview', action: 'save', mode: previewMode.value === 'public' ? 'public' : 'restricted' })
    if (selected.value?.name !== name || accessRevision !== previewAccessRevision) return
    accessRevision = ++previewAccessRevision
    applyPreviewAccessState(state)
    previewMode.value = state.mode
    const notice = previewAccessUpdateToast(state.converged)
    toast(notice.kind, notice.message)
    void authorizeDevelopmentPreview({ force: true })
  } catch (err) {
    track('share_access_failed', { target: 'preview', action: 'save', reason: failureReason(err) })
    if (accessRevision === previewAccessRevision) {
      publishingActionError.value = err instanceof Error ? err.message : String(err)
      accessRevision = reconcilePreviewAccessAfterFailure()
    }
  } finally {
    if (accessRevision === previewAccessRevision) developmentPreviewAccessBusy.value = false
  }
}

// Preview grants reuse the production handlers' shape. They target a different
// instance, so the two grant lists are independent — revoking preview access
// leaves production access untouched.
async function grantCurrentProjectPreviewAccess(user: string) {
  await mutatePreviewGrants({
    mutation: 'grant',
    subject: user,
    run: (name) => api.createPreviewGrant(props.ctx, name, user, false),
  })
}

async function inviteCurrentProjectPreviewAccess(email: string) {
  await mutatePreviewGrants({
    mutation: 'invite',
    subject: email,
    run: (name) => api.createPreviewGrant(props.ctx, name, email, true),
  })
}

async function revokeCurrentProjectPreviewAccess(grant: string) {
  await mutatePreviewGrants({
    mutation: 'revoke',
    run: (name) => api.revokePreviewGrant(props.ctx, name, grant),
  })
}

interface PreviewGrantMutation {
  mutation: AccessMutation
  subject?: string
  run: (name: string) => Promise<ProjectPublishingGrant[]>
}

async function mutatePreviewGrants(operation: PreviewGrantMutation) {
  const name = selected.value?.name
  if (!name || publishingActionBusy.value) return
  publishingActionBusy.value = true
  publishingActionError.value = null
  try {
    const grants = await operation.run(name)
    track('share_access_changed', { target: 'preview', action: operation.mutation === 'invite' ? 'invite' : operation.mutation === 'revoke' ? 'revoke' : 'grant' })
    if (selected.value?.name !== name) return
    // Keep the visibility fields and swap only the grant list, so the toggle's
    // converged/pending state is not reset by a grant mutation.
    previewAccess.value = previewAccess.value
      ? { ...previewAccess.value, grants }
      : previewAccess.value
    const notice = accessMutationToast('preview', operation.mutation, operation.subject)
    toast(notice.kind, notice.message)
  } catch (err) {
    track('share_access_failed', { target: 'preview', action: operation.mutation === 'invite' ? 'invite' : operation.mutation === 'revoke' ? 'revoke' : 'grant', reason: failureReason(err) })
    if (selected.value?.name === name) {
      publishingActionError.value = err instanceof Error ? err.message : String(err)
    }
  } finally {
    publishingActionBusy.value = false
  }
}

async function unpublishCurrentProject() {
  const name = selected.value?.name
  if (!name || !publishingStateAvailable.value || publishingActionBusy.value) return
  const disableAccessTrigger = document.activeElement instanceof HTMLElement ? document.activeElement : null
  const confirmed = await confirmDialog({
    title: 'Disable external access?',
    message: 'Nobody will be able to access the production URL. The production deployment will keep running.',
    confirmLabel: 'Disable access',
    danger: true,
  })
  if (!confirmed) {
    await nextTick()
    if (disableAccessTrigger?.isConnected) disableAccessTrigger.focus()
    return
  }
  if (selected.value?.name !== name) return
  beginPublishingAction('disable', name)
  publishingActionError.value = null
  let disableSucceeded = false
  try {
    const state = await api.unpublishProject(props.ctx, name)
    track('share_access_changed', { target: 'production', action: 'disable' })
    if (selected.value?.name !== name) return
    publishing.value = state
    toast('ok', 'Production access disabled.')
    await loadPublishing()
    disableSucceeded = true
  } catch (err) {
    track('share_access_failed', { target: 'production', action: 'disable', reason: failureReason(err) })
    if (selected.value?.name === name) {
      publishingActionError.value = err instanceof Error ? err.message : String(err)
    }
  } finally {
    publishingActionBusy.value = false
    publishingBusyAction.value = null
    publishingBusyTarget.value = null
    if (disableSucceeded) closeShareDialog()
  }
}

async function grantCurrentProjectAccess(user: string) {
  await grantOrInviteProjectAccess(user, false)
}

// Invite-by-email: the platform pre-provisions the account and org
// membership; the grant applies the moment the invitee first signs in.
async function inviteCurrentProjectAccess(email: string) {
  await grantOrInviteProjectAccess(email, true)
}

async function grantOrInviteProjectAccess(user: string, invite: boolean) {
  const name = selected.value?.name
  const selectedUser = user.trim()
  if (!name || !publishingStateAvailable.value || !selectedUser || publishingActionBusy.value) return
  beginPublishingAction(invite ? 'invite' : 'grant', selectedUser)
  publishingActionError.value = null
  try {
    await api.grantPublishingAccess(props.ctx, name, selectedUser, invite)
    track('share_access_changed', { target: 'production', action: invite ? 'invite' : 'grant' })
    if (selected.value?.name !== name) return
    const notice = accessMutationToast('production', invite ? 'invite' : 'grant', selectedUser)
    toast(notice.kind, notice.message)
    await loadPublishing()
  } catch (err) {
    track('share_access_failed', { target: 'production', action: invite ? 'invite' : 'grant', reason: failureReason(err) })
    if (selected.value?.name === name) {
      publishingActionError.value = err instanceof Error ? err.message : String(err)
    }
  } finally {
    finishPublishingAction()
  }
}

async function revokeCurrentProjectAccess(grant: string) {
  const name = selected.value?.name
  if (!name || !publishingStateAvailable.value || publishingActionBusy.value) return
  beginPublishingAction('revoke', grant)
  publishingActionError.value = null
  try {
    await api.revokePublishingAccess(props.ctx, name, grant)
    track('share_access_changed', { target: 'production', action: 'revoke' })
    if (selected.value?.name !== name) return
    const notice = accessMutationToast('production', 'revoke')
    toast(notice.kind, notice.message)
    await loadPublishing()
  } catch (err) {
    track('share_access_failed', { target: 'production', action: 'revoke', reason: failureReason(err) })
    if (selected.value?.name === name) {
      publishingActionError.value = err instanceof Error ? err.message : String(err)
    }
  } finally {
    finishPublishingAction()
  }
}

async function promoteToProd(applyProductionValues = false, requestedRelease: ProjectRelease | null = null) {
  const name = selected.value?.name
  const release = requestedRelease ?? latestDeployableRelease.value
  if (!name || !releaseHasPromotionEvidence(release) || !canPromoteRelease(release)) return
  const commitSHA = release.commitSHA.trim()
  const releaseID = release.releaseID?.trim() ?? ''
  if (!commitSHA || !releaseID) return
  promotionFeedback.value = null
  promotionError.value = null
  promotionPollState = null
  promotionLastTarget = null
  clearPromotionPoll()
  // Invalidate a status request that may have started before this action. Its
  // old Ready response must not consume the new rollout's poll budget.
  promotionLoadSerial += 1
  // Release selection is intentionally independent from settings edits. An
  // existing deployment keeps its persisted production values unless the user
  // explicitly chooses the settings action below. The first deployment still
  // needs the form values to create its production binding.
  const includeProductionValues = applyProductionValues || !productionBinding.value
  const values = includeProductionValues && Object.keys(promotionValues.value).length > 0
    ? promotionValues.value
    : undefined
  promotionBusy.value = true
  const deployKind = !productionBinding.value ? 'first' : applyProductionValues ? 'config' : 'update'
  try {
    const result = await api.promoteProject(props.ctx, name, values, commitSHA, releaseID)
    track('publish_deploy_accepted', { kind: deployKind })
    if (selected.value?.name !== name) return
    if (promotion.value && result.rolloutRevision) {
      promotion.value = {
        ...promotion.value,
        requestedRolloutRevision: result.rolloutRevision,
      }
    }
    if (includeProductionValues) promotionValuesDirty.value = false
    promotionLastTarget = beginPromotionPoll(result)
    promotionPollState = promotionLastTarget
    promotionFeedback.value = promotionAcceptedFeedback(result)
    await Promise.allSettled([loadPromotion(), loadReleases()])
  } catch (err) {
    track('publish_deploy_failed', { stage: 'request', kind: deployKind, reason: failureReason(err) })
    if (selected.value?.name === name) {
      promotionFeedback.value = null
      promotionError.value = err instanceof Error ? err.message : String(err)
    }
  } finally {
    promotionBusy.value = false
  }
}

function redeployCurrentProduction() {
  if (!promotionValuesDirty.value || !canRedeployCurrentProduction.value) return
  void promoteToProd(true, currentProductionRelease.value)
}

// Load production/access status when the production surface opens or the
// project changes. Opening Share while Publishing is already active keeps the
// same surface alive and must not duplicate either request.
watch(
  () => [productionSurfaceActive.value, selected.value?.name, activeWorkbenchTab.value?.kind] as const,
  ([surfaceActive, projectName, kind], previous) => {
    const [previousSurfaceActive, previousProjectName] = previous ?? [false, undefined]
    const surfaceOrProjectChanged = surfaceActive && (!previousSurfaceActive || projectName !== previousProjectName)
    if (surfaceOrProjectChanged) {
      resetReleaseTransitionTracking()
      void loadPromotion()
      void loadReleases()
      void loadPublishing()
    } else if (!surfaceActive) {
      resetReleaseTransitionTracking()
      clearPromotionPoll()
      clearPublishingPoll()
    }
    if (kind === 'settings' && settingsProject.value) {
      if (!showSettings.value) syncProjectSettingsForm()
      showSettings.value = true
    } else if (settingsProject.value) {
      showSettings.value = false
    }
  },
)

onBeforeUnmount(() => {
  clearPromotionPoll()
  clearPublishingPoll()
})

async function refreshProjectHistory() {
  const projectName = selected.value?.name
  if (!projectName || historyRefreshing.value || historyRestoreBusy.value) return
  const requestSerial = ++historyLoadSerial
  historyRefreshing.value = true
  historyError.value = null
  try {
    const project = await api.getProject(props.ctx, projectName)
    if (requestSerial !== historyLoadSerial || selected.value?.name !== projectName) return
    selected.value = project
  } catch (err) {
    if (requestSerial === historyLoadSerial && selected.value?.name === projectName) {
      historyError.value = err instanceof Error ? err.message : String(err)
    }
  } finally {
    if (requestSerial === historyLoadSerial) historyRefreshing.value = false
  }
}

async function restoreProjectHistory() {
  const projectName = selected.value?.name
  const commit = selectedHistoryEntry.value
  const commitSHA = commit?.commitSHA?.trim() ?? ''
  const expectedSourceRevision = selected.value?.sourceRevision ?? 0
  if (!projectName || !repositoryCommitSelectable(commit) || !commitSHA || !expectedSourceRevision || historyRestoreDisabledReason.value) return
  const confirmed = await confirmDialog({
    title: 'Restore project files?',
    message: `This replaces the current project files with commit ${commitSHA.slice(0, 7)}. Files added since that commit and uncommitted workspace changes will be removed. Git history and production are unchanged.`,
    confirmLabel: 'Restore files',
    danger: true,
  })
  if (!confirmed || selected.value?.name !== projectName) return

  const requestSerial = ++historyLoadSerial
  historyRestoreBusy.value = true
  historyError.value = null
  historyFeedback.value = null
  try {
    const result = await api.restoreWorkspace(props.ctx, projectName, commitSHA, expectedSourceRevision)
    if (requestSerial !== historyLoadSerial || selected.value?.name !== projectName) return
    const written = result.written?.length ?? 0
    const deleted = result.deleted?.length ?? 0
    const restoredSHA = result.commitSHA?.trim() || commitSHA
    historyFeedback.value = `Restored project files to ${restoredSHA.slice(0, 7)}: ${written} written, ${deleted} removed. Development sync is queued.`
    developmentSyncStatus.value = `Restored the development workspace to Git commit ${restoredSHA.slice(0, 7)}.`
    if (selected.value && result.sourceRevision) selected.value.sourceRevision = result.sourceRevision
  } catch (err) {
    if (requestSerial === historyLoadSerial && selected.value?.name === projectName) {
      historyError.value = err instanceof Error ? err.message : String(err)
    }
  } finally {
    if (requestSerial === historyLoadSerial) historyRestoreBusy.value = false
  }
}

function applyLLMSettings(settings: ProjectLLMSettings) {
  llmSettings.value = settings
  const available = settings.models.filter((model) => model.configured)
  if (!available.some((model) => model.id === selectedLLMModelID.value)) {
    selectedLLMModelID.value = available.find((model) => model.id === settings.defaultModelID)?.id ?? available[0]?.id ?? ''
  }
}

function inferLLMProvider(provider: string, baseURL: string): string {
  const normalizedProvider = provider.trim().toLowerCase()
  if ((normalizedProvider === '' || normalizedProvider === OPENAI_COMPATIBLE_PROVIDER) && isGoogleBaseURL(baseURL)) {
    return GOOGLE_AI_STUDIO_PROVIDER
  }
  return provider
}

function isGoogleBaseURL(baseURL: string): boolean {
  const normalizedBaseURL = baseURL.trim().toLowerCase().replace(/\/+$/, '')
  return normalizedBaseURL === GEMINI_BASE_URL || normalizedBaseURL.startsWith(`${GEMINI_BASE_URL}/`) || isGoogleCloudBaseURL(baseURL)
}

function isGoogleCloudBaseURL(baseURL: string): boolean {
  return baseURL.trim().toLowerCase().replace(/\/+$/, '').startsWith('https://aiplatform.googleapis.com/')
}

function currentLLMEditorSnapshot(): LLMEditorSnapshot {
  return {
    name: llmName.value,
    connectionRef: llmBindingConnectionRef.value,
    provider: llmProvider.value,
    credentialMode: llmCredentialMode.value,
    baseURL: llmBaseURL.value,
    model: llmModel.value,
    reasoningEffort: llmReasoningEffort.value,
  }
}

function clearLLMDiscovery() {
  llmDiscoverySerial += 1
  llmDiscoveryLoading.value = false
  llmDiscoveredModels.value = []
  llmDiscoveryComplete.value = false
  llmDiscoveryError.value = null
}

const llmDiscoveryConnection = computed(() => {
  if ((!isModelEditorPage.value && !createModelSetup.value) || !hasProjectRequestTransport(props.ctx)) return
  const connection = llmConnections.value.find(item => item.name === llmBindingConnectionRef.value)
  if (connection?.connectionFingerprint && !connection.deleting && connection.credentialMode !== 'service-account-json'
    && connection.observedGeneration === connection.generation) return connection
})

watch(
  [routePath, llmEditorBaseline, () => llmDiscoveryConnection.value?.connectionFingerprint],
  () => {
    clearLLMDiscovery()
    // Discovery uses the confirmed key independently of binding activation.
    const connection = llmDiscoveryConnection.value
    if (connection && !connection.models?.length) void discoverLLMModels()
  },
)

function openLLMEditor(
  modelID?: string,
  connectionRef?: string,
  connectionInfo?: ProjectModelProviderConnection,
) {
  invalidateLLMModelMutationState()
  invalidateLLMConnectionTest()
  llmActionError.value = null
  const saved = llmSettings.value?.models.find((model) => model.id === modelID)
  llmConnectionStatusPollRequested.value = !saved
  llmEditingModelID.value = saved?.id ?? null
  llmEditingRevisionID.value = saved?.revisionID ?? ''
  llmEditingOriginalName.value = saved?.name ?? ''
  llmName.value = saved?.name ?? ''
  llmSuggestedName.value = saved?.name ?? ''
  llmNameTouched.value = Boolean(saved)
  llmBindingConnectionRef.value = connectionRef ?? saved?.connectionRef ?? ''
  const snapshot = saved?.connectionSnapshot
  const snapshotConnection: ProjectModelProviderConnection | null = snapshot ? {
    name: snapshot.connectionRef,
    uid: snapshot.connectionUID,
    displayName: saved?.connectionName,
    provider: snapshot.provider,
    baseURL: snapshot.baseURL,
    anthropicWorkspaceID: snapshot.anthropicWorkspaceID,
    connectionFingerprint: snapshot.connectionFingerprint,
    secretUID: snapshot.secretUID,
    secretResourceVersion: snapshot.secretResourceVersion,
    secretName: snapshot.secretRef.name,
    secretKey: snapshot.secretKey,
    generatedSecretID: snapshot.generatedSecretID,
    models: [],
    conditions: [],
  } : null
  const linkedConnection = connectionInfo
    ?? llmConnections.value.find(connection => connection.name === llmBindingConnectionRef.value)
    ?? snapshotConnection
    ?? null
  llmBindingConnectionInfo.value = linkedConnection
  const provider = inferLLMProvider(saved?.provider ?? linkedConnection?.provider ?? OPENAI_COMPATIBLE_PROVIDER, saved?.baseURL ?? linkedConnection?.baseURL ?? 'https://api.openai.com/v1')
  llmProvider.value = provider
  llmCredentialMode.value = saved?.credentialMode ?? linkedConnection?.credentialMode
    ?? (isGoogleCloudBaseURL(saved?.baseURL ?? linkedConnection?.baseURL ?? '') ? 'service-account-json' : 'api-key')
  llmBaseURL.value = normalizeLLMBaseURLInput(provider, saved?.baseURL ?? linkedConnection?.baseURL ?? '', llmCredentialMode.value)
  llmModel.value = saved ? normalizeLLMModelInput(provider, saved.model ?? '', llmCredentialMode.value) : ''
  llmReasoningEffort.value = saved?.reasoningEffort ?? ''
  llmValidationAttempted.value = false
  clearLLMDiscovery()
  llmEditorOpen.value = true
  llmEditorBaseline.value = currentLLMEditorSnapshot()
}

async function discoverLLMModels() {
  const connection = llmDiscoveryConnection.value
  if (!connection || llmDiscoveryLoading.value) return
  const serial = ++llmDiscoverySerial
  const requestRoute = routePath.value
  const requestFingerprint = connection.connectionFingerprint
  const requestContext = appContextFingerprint(props.ctx)
  const isCurrent = () => serial === llmDiscoverySerial && requestRoute === routePath.value
    && requestContext === appContextFingerprint(props.ctx)
    && requestFingerprint === llmDiscoveryConnection.value?.connectionFingerprint
  llmDiscoveryLoading.value = true
  llmDiscoveryError.value = null
  try {
    const result = await api.discoverModelProviderConnection(props.ctx, connection.name)
    if (!isCurrent()) return
    llmDiscoveredModels.value = result.models
    llmDiscoveryComplete.value = true
  } catch (e) {
    if (!isCurrent()) return
    llmDiscoveryError.value = e instanceof Error ? e.message : String(e)
  } finally {
    if (serial === llmDiscoverySerial) llmDiscoveryLoading.value = false
  }
}

function selectDiscoveredLLMModel(model: ProjectLLMDiscoveredModel) {
  llmModel.value = model.id
  llmConnectionStatusPollRequested.value = true
  updateSuggestedLLMName(model.name || model.id)
}

function updateSuggestedLLMName(suggestion: string) {
  const next = suggestion.trim()
  if (!next) return
  if (!llmNameTouched.value || !llmName.value.trim() || llmName.value === llmSuggestedName.value) llmName.value = next
  llmSuggestedName.value = next
}

function updateLLMModel(value: string) {
  llmModel.value = value
  if (llmEditingModelID.value) llmConnectionStatusPollRequested.value = true
  updateSuggestedLLMName(value.trim().split('/').pop() || value)
}

function updateLLMReasoningEffort(value: string) {
  llmReasoningEffort.value = value
  if (llmEditingModelID.value) llmConnectionStatusPollRequested.value = true
}

function updateLLMName(value: string) {
  llmNameTouched.value = true
  llmName.value = value
}

function openNewLLMModelEditor() {
  // Keep the project-creation handoff while it is active. A model opened
  // directly from the Models section has no stored handoff and returns there.
  if (!modelsReturnRoute.value && isCreateRoute.value) modelsReturnRoute.value = CREATE_PROJECT_ROUTE
  else if (!modelsReturnRoute.value && isProviderConnectionsRoute.value) modelsReturnRoute.value = MODEL_PROVIDER_CONNECTIONS_ROUTE
  openLLMEditor()
  props.navigate(CREATE_MODEL_ROUTE)
}

function openModelEditor(
  modelID?: string,
  connectionRef?: string,
  connectionInfo?: ProjectModelProviderConnection,
) {
  if (modelID !== undefined) {
    openLLMEditor(modelID, connectionRef, connectionInfo)
    return
  }
  if (!modelsReturnRoute.value && isProviderConnectionsRoute.value) modelsReturnRoute.value = MODEL_PROVIDER_CONNECTIONS_ROUTE
  else if (!modelsReturnRoute.value && isCreateRoute.value) modelsReturnRoute.value = CREATE_PROJECT_ROUTE
  openLLMEditor(undefined, connectionRef, connectionInfo)
  props.navigate(CREATE_MODEL_ROUTE)
}

function navigateModelSettings(route: string) {
  props.navigate(route)
}

function beginLLMProviderDetour() {
  llmProviderDetourActive.value = true
  llmProviderDetourReturnRoute.value = isCreateModelRoute.value ? CREATE_MODEL_ROUTE : MODELS_ROUTE
  if (!modelsReturnRoute.value && isCreateModelRoute.value) modelsReturnRoute.value = MODELS_ROUTE
  props.navigate(MODEL_PROVIDER_CONNECTIONS_ROUTE)
}

function finishLLMProviderDetour(returnRoute: string) {
  llmProviderDetourActive.value = false
  llmProviderDetourReturnRoute.value = ''
  if (returnRoute) props.navigate(returnRoute, { replace: true })
}

function cancelLLMProviderDetour() {
  if (!llmProviderDetourActive.value) return
  finishLLMProviderDetour(llmProviderDetourReturnRoute.value)
}

function continueModelWithProvider(connection: ProjectModelProviderConnection) {
  if ((!llmProviderDetourActive.value && !createModelSetup.value) || !connection.name) return
  llmBindingConnectionRef.value = connection.name
  llmBindingConnectionInfo.value = connection
  llmProvider.value = connection.provider
  llmCredentialMode.value = connection.credentialMode
    ?? (isGoogleCloudBaseURL(connection.baseURL) ? 'service-account-json' : 'api-key')
  llmBaseURL.value = normalizeLLMBaseURLInput(connection.provider, connection.baseURL, llmCredentialMode.value)
  invalidateLLMConnectionTest()
  clearLLMDiscovery()
  llmConnectionStatusPollRequested.value = true
  if (createModelSetup.value) {
    llmDiscoveredModels.value = connection.models ?? []
    llmDiscoveryComplete.value = llmDiscoveredModels.value.length > 0
    return
  }
  handleModelConnectionsChanged(connection)
  finishLLMProviderDetour(llmProviderDetourReturnRoute.value)
}

function selectLLMModelConnection(connectionRef: string) {
  const connection = llmConnections.value.find(item => item.name === connectionRef) ?? null
  llmConnectionStatusPollRequested.value = true
  llmBindingConnectionRef.value = connectionRef
  llmBindingConnectionInfo.value = connection
  llmTestError.value = null
  llmTestStatus.value = null
  llmTestedFingerprint.value = ''
  clearLLMDiscovery()
  if (connection) {
    llmProvider.value = connection.provider
    llmCredentialMode.value = connection.credentialMode
      ?? (isGoogleCloudBaseURL(connection.baseURL) ? 'service-account-json' : 'api-key')
    llmBaseURL.value = normalizeLLMBaseURLInput(connection.provider, connection.baseURL, llmCredentialMode.value)
    if (!llmEditingModelID.value) {
      llmModel.value = ''
      llmReasoningEffort.value = ''
      llmName.value = ''
      llmSuggestedName.value = ''
      llmNameTouched.value = false
    }
  }
}

function handleModelConnectionsChanged(connection?: ProjectModelProviderConnection) {
  if (connection) {
    const index = llmConnections.value.findIndex(item => item.name === connection.name)
    if (index < 0) llmConnections.value = [...llmConnections.value, connection]
    else llmConnections.value = llmConnections.value.map(item => item.name === connection.name ? connection : item)
    llmBindingConnectionInfo.value = connection
  }
  void loadModelProviderConnections()
}

async function deleteModelProviderConnection(connection: ProjectModelProviderConnection) {
  if (!connection || llmSaving.value || connection.deleting) return
  const label = connection.displayName || connection.name
  const key = 'connection:' + connection.name
  const confirmationGuard: LLMModelMutationGuard = {
    generation: llmModelMutationGeneration,
    contextFingerprint: appContextFingerprint(props.ctx),
    routePath: routePath.value,
  }
  if (!(await confirmDialog({
    title: `Delete ${connection.displayName || connection.name}?`,
    message: 'This removes the saved provider connection and its generated key versions after retained model revisions no longer need them.',
    danger: true,
    confirmLabel: 'Delete connection',
  }))) return
  const current = llmConnections.value.find(item => item.name === connection.name)
  if (!llmModelMutationIsCurrent(confirmationGuard) || llmSaving.value || !current || current.deleting ||
      (connection.uid ? connection.uid !== current.uid : connection !== current)) return
  const guard = beginLLMModelMutation()
  deletingLLMRow.value = { kind: 'connection', id: connection.name }
  llmSaving.value = true
  llmActionError.value = null
  try {
    await api.deleteModelProviderConnection(props.ctx, current.name, current.uid)
    if (!llmModelMutationIsCurrent(guard)) return
    llmConnections.value = llmConnections.value.map(item => {
      const sameConnection = current.uid ? item.uid === current.uid : item === current
      return sameConnection ? { ...item, deleting: true } : item
    })
    dismissLLMDeleteFailure(key)
    toast('info', 'Provider connection deletion requested.')
    await loadModelProviderConnections()
  } catch (error) {
    if (!llmModelMutationIsCurrent(guard)) return
    llmDeleteFailures.value = { ...llmDeleteFailures.value, [key]: {
      kind: 'connection',
      title: `Could not delete provider connection ${label}`,
      message: error instanceof ProjectAPIRequestError && error.status === 409
        ? 'A model may still reference this connection. Refresh the models and review their provider connections.'
        : 'The request failed.',
    } }
  } finally {
    if (llmModelMutationIsCurrent(guard)) {
      deletingLLMRow.value = null
      llmSaving.value = false
    }
  }
}

async function editSelectedModelReasoningSettings() {
  const modelID = selectedLLMModel.value?.id
  if (!modelID) return
  openModelsSection()
  await nextTick()
  openLLMEditor(modelID)
}

async function cancelLLMEditor() {
  if (llmSaving.value) return
  if (llmEditorDirty.value && !(await confirmDialog({
    title: 'Discard model changes?',
    message: 'Your unsaved model configuration changes will be lost.',
    confirmLabel: 'Discard changes',
    danger: true,
  }))) return
  const routeOwnedCreation = isCreateModelRoute.value
  const returnRoute = routeOwnedCreation
    ? (modelsReturnRoute.value === CREATE_PROJECT_ROUTE ? CREATE_PROJECT_ROUTE : modelsReturnRoute.value === MODEL_PROVIDER_CONNECTIONS_ROUTE ? MODEL_PROVIDER_CONNECTIONS_ROUTE : MODELS_ROUTE)
    : null
  invalidateLLMModelMutationState()
  llmActionError.value = null
  llmEditorOpen.value = false
  llmEditingModelID.value = null
  llmEditorBaseline.value = null
  llmValidationAttempted.value = false
  if (returnRoute) {
    modelsReturnRoute.value = ''
    props.navigate(returnRoute, { replace: true })
  }
}

watch(
  isCreateModelRoute,
  (active, previous) => {
    if (active) {
      llmCreateRouteSession.value = true
      // A direct link or a browser revisit must always start a fresh model,
      // even if a contextual edit or a previous draft was open before the
      // route changed.
      if (!llmEditorOpen.value) openLLMEditor()
      return
    }
    if (previous && llmCreateRouteSession.value) {
      llmCreateRouteSession.value = false
      if (!llmEditingModelID.value && !llmProviderDetourActive.value) {
        llmEditorOpen.value = false
        llmEditorBaseline.value = null
        llmValidationAttempted.value = false
      }
    }
  },
  { immediate: true, flush: 'sync' },
)

watch(
  isModelEditorPage,
  (active) => {
    if (active) void nextTick(() => modelCreateHeadingRef.value?.focus({ preventScroll: true }))
  },
  { immediate: true, flush: 'post' },
)

async function applyStarterPrompt(value: string) {
  replaceAssistantComposerText(value)
  await nextTick()
  assistantComposerRef.value?.focus()
}

async function applyLandingStarterPrompt(starter: LandingStarterPrompt) {
  const nextPrompt = starter.prompt.trim()
  if (!nextPrompt) return
  prompt.value = nextPrompt
  await nextTick()
  promptRef.value?.focus()
  promptRef.value?.setSelectionRange(prompt.value.length, prompt.value.length)
}

watch(promptRef, (composer) => {
  if (isCreateRoute.value && !wizardOpen.value && !createModelSetup.value) composer?.focus()
}, { flush: 'post' })

function openNewProjectComposer() {
  authCompatibleCreationGeneration += 1
  authCompatibleCreation.value = false
  authCompatibleCreationError.value = ''
  authCompatibleCreationChecking.value = false
  prompt.value = ''
  error.value = null
  closeLandingImportPopover()
  wizardOpen.value = false
  props.navigate(CREATE_PROJECT_ROUTE)
}

function projectToSlug(value: string): string {
  const base = value
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .replace(/-{2,}/g, '-')
  return base || 'app-studio-project'
}

function normalizeLLMBaseURLInput(provider: string, baseURL: string, credentialMode: LLMCredentialMode): string {
  const normalizedProvider = provider.trim().toLowerCase()
  const normalizedBaseURL = baseURL.trim().replace(/\/+$/, '')
  if (normalizedProvider === GOOGLE_AI_STUDIO_PROVIDER && credentialMode === 'service-account-json' && !normalizedBaseURL) {
    return ''
  }
  if (
    normalizedProvider === GOOGLE_AI_STUDIO_PROVIDER &&
    credentialMode === 'service-account-json' &&
    (normalizedBaseURL === 'https://api.openai.com/v1' || normalizedBaseURL === GEMINI_BASE_URL)
  ) {
    return ''
  }
  if (normalizedProvider === GOOGLE_AI_STUDIO_PROVIDER && !normalizedBaseURL) {
    return GEMINI_BASE_URL
  }
  if (normalizedProvider === GOOGLE_AI_STUDIO_PROVIDER && normalizedBaseURL === 'https://api.openai.com/v1') {
    return GEMINI_BASE_URL
  }
  return normalizedBaseURL || 'https://api.openai.com/v1'
}

function normalizeLLMModelInput(provider: string, model: string, credentialMode: LLMCredentialMode): string {
  const normalizedProvider = provider.trim().toLowerCase()
  const normalizedModel = model.trim()
  if (normalizedProvider !== GOOGLE_AI_STUDIO_PROVIDER) return normalizedModel || OPENAI_DEFAULT_MODEL
  if (
    normalizedModel &&
    normalizedModel !== OPENAI_DEFAULT_MODEL &&
    normalizedModel !== GEMINI_DEFAULT_MODEL &&
    normalizedModel !== GOOGLE_CLOUD_DEFAULT_MODEL
  ) {
    return normalizedModel
  }
  return credentialMode === 'service-account-json' ? GOOGLE_CLOUD_DEFAULT_MODEL : GEMINI_DEFAULT_MODEL
}

function normalizeLLMModelForEditor(provider: string, model: string, credentialMode: LLMCredentialMode): string {
  // A new OpenAI-compatible/custom connection starts with an honest empty
  // model so the shared form asks the user to choose one. Google keeps its
  // provider-specific default because the credential mode determines the
  // Vertex/Gemini model namespace.
  if (!llmEditingModelID.value && !model.trim() && provider.trim().toLowerCase() !== GOOGLE_AI_STUDIO_PROVIDER) return ''
  return normalizeLLMModelInput(provider, model, credentialMode)
}

const llmConnectionFingerprint = computed(() => JSON.stringify([
  llmEditingModelID.value, llmBindingConnectionRef.value, llmBindingConnectionInfo.value?.connectionFingerprint || '', llmProvider.value.trim(), llmCredentialMode.value, llmBaseURL.value.trim(), llmModel.value.trim(), llmReasoningEffort.value,
]))
const llmConnectionTested = computed(() => Boolean(llmTestedFingerprint.value) && llmTestedFingerprint.value === llmConnectionFingerprint.value)
const llmConnectionTestRequired = computed(() => (llmEditorOpen.value || isCreateModelRoute.value) && !llmNameOnlyEdit.value)

function invalidateLLMConnectionTest() {
  llmConnectionTestSerial += 1
  llmTesting.value = false
  llmTestStatus.value = null
  llmTestError.value = null
  llmTestedFingerprint.value = ''
}

watch(llmConnectionFingerprint, () => {
  if (!llmTestedFingerprint.value || llmConnectionTested.value) return
  llmTestStatus.value = null
  llmTestError.value = null
  llmTestedFingerprint.value = ''
})

async function saveLLMSettings() {
  llmActionError.value = null
  llmValidationAttempted.value = true
  if (hasLLMModelFormErrors(llmFormValidation.value)) return
  if (editorReasoningEffortError.value) return
  if (!llmBindingConnectionRef.value && !llmNameOnlyEdit.value) {
    llmActionError.value = 'Select a saved provider connection to migrate this model.'
    return
  }
  if (llmConnectionTestRequired.value && !llmConnectionTested.value) {
    llmTestError.value = 'Test this connection before saving it for the workspace.'
    return
  }
  const routeOwnedCreation = isCreateModelRoute.value && !llmEditingModelID.value
  const editingID = llmEditingModelID.value
  if (!editingID) track('model_connect_submit', { flow: createModelSetup.value ? 'project_create' : 'settings' })
  const displayNameOnly = Boolean(editingID && llmNameOnlyEdit.value)
  const returnRoute = routeOwnedCreation
    ? (modelsReturnRoute.value === CREATE_PROJECT_ROUTE ? CREATE_PROJECT_ROUTE : modelsReturnRoute.value === MODEL_PROVIDER_CONNECTIONS_ROUTE ? MODEL_PROVIDER_CONNECTIONS_ROUTE : MODELS_ROUTE)
    : null
  const guard = beginLLMModelMutation()
  const mutationContext = props.ctx
  llmSaving.value = true
  try {
    const body: { name: string; expectedName?: string; expectedRevisionID?: string; connectionRef?: string; connectionInfo?: ProjectModelProviderConnection; model: string; reasoningEffort?: string } = {
      name: llmName.value.trim() || llmSuggestedName.value || llmModel.value.trim().split('/').pop() || 'Model',
      model: normalizeLLMModelInput(llmProvider.value, llmModel.value, llmCredentialMode.value),
    }
    if (llmBindingConnectionRef.value) {
      body.connectionRef = llmBindingConnectionRef.value
      if (llmBindingConnectionInfo.value) body.connectionInfo = llmBindingConnectionInfo.value
    }
    if (editingID) {
      body.reasoningEffort = llmReasoningEffort.value
      body.expectedRevisionID = llmEditingRevisionID.value
      body.expectedName = llmEditingOriginalName.value
    }
    else if (llmReasoningEffort.value) body.reasoningEffort = llmReasoningEffort.value
    const settings = editingID
      ? await api.patchLLMModel(mutationContext, editingID, body)
      : await api.createLLMModel(mutationContext, body)
    if (!llmModelMutationIsCurrent(guard)) return
    let projectedSettings = settings
    const beforeRename = llmSettings.value
    if (displayNameOnly && beforeRename) {
      const previousByID = new Map(beforeRename.models.map(model => [model.id, model]))
      projectedSettings = {
        ...settings,
        models: settings.models.map(model => {
          const previous = previousByID.get(model.id)
          if (!previous) return model
          return {
            ...model,
            connectionName: model.connectionName ?? previous.connectionName,
            connectionFingerprint: model.connectionFingerprint ?? previous.connectionFingerprint,
            credentialMode: model.credentialMode ?? previous.credentialMode,
          }
        }).sort((left, right) => Number(right.default ?? false) - Number(left.default ?? false)
          || left.name.toLowerCase().localeCompare(right.name.toLowerCase())),
      }
    }
    applyLLMSettings(projectedSettings)
    if (!editingID) track('model_connected', { flow: createModelSetup.value ? 'project_create' : 'settings' })
    toast('ok', editingID ? 'Model updated.' : 'Model connected.')
    llmEditorOpen.value = false
    llmEditingModelID.value = null
    llmEditingRevisionID.value = ''
    llmEditingOriginalName.value = ''
    llmBindingConnectionRef.value = ''
    llmBindingConnectionInfo.value = null
    llmConnectionStatusPollRequested.value = false
    llmEditorBaseline.value = null
    llmValidationAttempted.value = false
    if (createModelSetup.value) {
      awaitingCreatedModel.value = !llmConfigured.value
      createModelSetup.value = false
      if (awaitingCreatedModel.value) void loadLLMSettings(true)
    } else if (returnRoute) {
      modelsReturnRoute.value = ''
      props.navigate(returnRoute, { replace: true })
    }
  } catch (e) {
    if (!llmModelMutationIsCurrent(guard)) return
    if (!editingID) track('model_connect_failed', { stage: 'save', reason: failureReason(e) })
    llmActionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    if (llmModelMutationIsCurrent(guard)) llmSaving.value = false
  }
}

async function testLLMConnection(): Promise<boolean> {
  llmTestStatus.value = null
  llmTestError.value = null
  if (!llmBindingConnectionRef.value) {
    llmTestError.value = 'Select a saved provider connection before verifying this model.'
    return false
  }
  if (!llmModel.value.trim()) {
    llmTestError.value = 'Enter a model ID before testing the connection.'
    return false
  }
  const serial = ++llmConnectionTestSerial
  const contextFingerprint = appContextFingerprint(props.ctx)
  const requestRoute = routePath.value
  const inputFingerprint = JSON.stringify([
    llmBindingConnectionRef.value,
    llmProvider.value.trim(),
    llmBaseURL.value.trim(),
    llmCredentialMode.value,
    llmModel.value.trim(),
    llmReasoningEffort.value,
  ])
  let verificationFingerprint = llmConnectionFingerprint.value
  llmTesting.value = true
  try {
    let connectionInfo = llmBindingConnectionInfo.value
    if (llmBindingConnectionRef.value) {
      // Read only the selected public connection metadata immediately before
      // verification. The server-issued fingerprint fences the draft probe
      // against a key rotation between this read and the request. Name-only
      // edits skip this function entirely and need no connection permission.
      let confirmed: ProjectModelProviderConnection | null = null
      for (let attempt = 0; attempt < 6; attempt += 1) {
        if (serial !== llmConnectionTestSerial || contextFingerprint !== appContextFingerprint(props.ctx)
          || requestRoute !== routePath.value || inputFingerprint !== JSON.stringify([
            llmBindingConnectionRef.value,
            llmProvider.value.trim(),
            llmBaseURL.value.trim(),
            llmCredentialMode.value,
            llmModel.value.trim(),
            llmReasoningEffort.value,
          ])) return false
        confirmed = await api.getModelProviderConnection(props.ctx, llmBindingConnectionRef.value)
        if (serial !== llmConnectionTestSerial || contextFingerprint !== appContextFingerprint(props.ctx)
          || requestRoute !== routePath.value || inputFingerprint !== JSON.stringify([
            llmBindingConnectionRef.value,
            llmProvider.value.trim(),
            llmBaseURL.value.trim(),
            llmCredentialMode.value,
            llmModel.value.trim(),
            llmReasoningEffort.value,
          ])) return false
        if (isLLMConnectionSnapshotReady(confirmed)) break
        confirmed = null
        if (attempt < 5) await new Promise(resolve => setTimeout(resolve, 250))
      }
      if (!confirmed) throw new Error('The provider connection is still confirming its saved key version. Refresh status and try again.')
      connectionInfo = confirmed
      llmBindingConnectionInfo.value = confirmed
      llmProvider.value = confirmed.provider
      llmCredentialMode.value = confirmed.credentialMode
        ?? (isGoogleCloudBaseURL(confirmed.baseURL) ? 'service-account-json' : 'api-key')
      llmBaseURL.value = normalizeLLMBaseURLInput(confirmed.provider, confirmed.baseURL, llmCredentialMode.value)
      llmConnections.value = llmConnections.value.map(connection => connection.name === confirmed?.name
        ? { ...connection, ...confirmed }
        : connection)
    }
    if (serial !== llmConnectionTestSerial || contextFingerprint !== appContextFingerprint(props.ctx)
      || requestRoute !== routePath.value) return false
    const fingerprint = llmConnectionFingerprint.value
    verificationFingerprint = fingerprint
    const result = await api.testLLMConnection(props.ctx, {
      provider: connectionInfo?.provider ?? (llmProvider.value.trim() || OPENAI_COMPATIBLE_PROVIDER),
      baseURL: connectionInfo?.baseURL ?? normalizeLLMBaseURLInput(llmProvider.value, llmBaseURL.value, llmCredentialMode.value),
      ...(connectionInfo?.anthropicWorkspaceID ? { anthropicWorkspaceID: connectionInfo.anthropicWorkspaceID } : {}),
      credentialMode: connectionInfo?.credentialMode ?? llmCredentialMode.value,
      existingConnectionID: connectionInfo?.name ?? llmBindingConnectionRef.value,
      connectionFingerprint: connectionInfo?.connectionFingerprint,
      model: normalizeLLMModelInput(llmProvider.value, llmModel.value, llmCredentialMode.value),
      reasoningEffort: llmReasoningEffort.value,
    })
    if (serial !== llmConnectionTestSerial || contextFingerprint !== appContextFingerprint(props.ctx)
      || requestRoute !== routePath.value || fingerprint !== llmConnectionFingerprint.value) return false
    if (!result.ok) throw new Error('The provider did not confirm this connection.')
    llmTestedFingerprint.value = fingerprint
    llmTestStatus.value = 'Connection verified. The model responded successfully.'
    return true
  } catch (e) {
    if (serial !== llmConnectionTestSerial || verificationFingerprint !== llmConnectionFingerprint.value) return false
    track('model_connect_failed', { stage: 'verify', reason: failureReason(e) })
    llmTestError.value = e instanceof Error ? e.message : String(e)
    return false
  } finally {
    if (serial === llmConnectionTestSerial) llmTesting.value = false
  }
}

async function verifyAndSaveLLMSettings() {
  if (llmConnectionTestRequired.value && !llmConnectionTested.value) {
    if (!await testLLMConnection()) return
  }
  await saveLLMSettings()
}

async function testSavedLLMModel(modelID: string) {
  const saved = llmSettings.value?.models.find(model => model.id === modelID)
  if (!saved?.configured || llmSaving.value || llmModelTests.value[modelID]?.state === 'Testing…') return
  const guard: LLMModelMutationGuard = { generation: llmModelMutationGeneration, contextFingerprint: appContextFingerprint(props.ctx), routePath: routePath.value }
  const requestID = ++llmModelTestRequestSerial
  const token = { state: 'Testing…', tone: 'muted' as const, requestID }
  llmModelTests.value = { ...llmModelTests.value, [modelID]: token }
  try {
    const result = saved.connectionRef
      ? await api.testModelProviderConnection(props.ctx, saved.connectionRef, { model: saved.model, reasoningEffort: saved.reasoningEffort ?? '' })
      : await api.testLLMConnection(props.ctx, { provider: saved.provider, baseURL: saved.baseURL, model: saved.model, reasoningEffort: saved.reasoningEffort ?? '', apiKey: '', existingModelID: modelID })
    if (!llmModelMutationIsCurrent(guard) || llmModelTests.value[modelID]?.requestID !== requestID) return
    if (!result.ok) throw new Error('The provider did not confirm this connection.')
    llmModelTests.value = { ...llmModelTests.value, [modelID]: { state: 'Test passed', tone: 'success', requestID } }
  } catch (error) {
    if (!llmModelMutationIsCurrent(guard) || llmModelTests.value[modelID]?.requestID !== requestID) return
    llmModelTests.value = { ...llmModelTests.value, [modelID]: { state: 'Test failed', tone: 'danger', error: error instanceof Error ? error.message : String(error), requestID } }
  }
}
watch([() => appContextFingerprint(props.ctx), routePath, llmSettings], () => { llmModelTests.value = {} })

async function deleteLLMModel(modelID: string) {
  if (llmSaving.value) return
  const key = 'model:' + modelID
  const confirmationGuard: LLMModelMutationGuard = {
    generation: llmModelMutationGeneration,
    contextFingerprint: appContextFingerprint(props.ctx),
    routePath: routePath.value,
  }
  const saved = llmSettings.value?.models.find((model) => model.id === modelID)
  if (!saved) return
  const fallbackDefault = saved.default
    ? llmSettings.value?.models.find((model) => model.id !== modelID && model.configured)
    : null
  const deleteMessage = saved.default
    ? fallbackDefault
      ? `Existing runs keep their audit history. ${fallbackDefault.name} will become the default for new projects and turns.`
      : 'Existing runs keep their audit history. No model will remain available for new projects or turns.'
    : 'Existing runs keep their audit history, but this model will no longer be available for new turns.'
  if (!(await confirmDialog({
    title: `Delete ${saved.name}?`,
    message: deleteMessage,
    danger: true,
    confirmLabel: 'Delete model',
  }))) return
  if (!llmModelMutationIsCurrent(confirmationGuard) || llmSaving.value ||
      llmSettings.value?.models.find(model => model.id === modelID) !== saved) return
  const guard = beginLLMModelMutation()
  deletingLLMRow.value = { kind: 'model', id: modelID }
  const mutationContext = props.ctx
  llmSaving.value = true
  llmActionError.value = null
  try {
    const settings = await api.deleteLLMModel(mutationContext, modelID, saved.revisionID || undefined)
    if (!llmModelMutationIsCurrent(guard)) return
    applyLLMSettings(settings)
    dismissLLMDeleteFailure(key)
    toast('ok', 'Model deleted.')
    if (llmEditingModelID.value === modelID) {
      llmEditorOpen.value = false
      llmEditingModelID.value = null
  llmEditingRevisionID.value = ''
  llmEditingOriginalName.value = ''
    }
  } catch {
    if (!llmModelMutationIsCurrent(guard)) return
    llmDeleteFailures.value = { ...llmDeleteFailures.value, [key]: {
      kind: 'model', title: `Could not delete model ${saved.name}`, message: 'The request failed.',
    } }
  } finally {
    if (llmModelMutationIsCurrent(guard)) {
      deletingLLMRow.value = null
      llmSaving.value = false
    }
  }
}

async function setDefaultLLMModel(modelID: string) {
  const guard = beginLLMModelMutation()
  const mutationContext = props.ctx
  llmSaving.value = true
  llmActionError.value = null
  try {
    const settings = await api.setDefaultLLMModel(mutationContext, modelID)
    if (!llmModelMutationIsCurrent(guard)) return
    applyLLMSettings(settings)
    toast('ok', 'Default model updated.')
  } catch (e) {
    if (!llmModelMutationIsCurrent(guard)) return
    llmActionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    if (llmModelMutationIsCurrent(guard)) llmSaving.value = false
  }
}

function beginCreateModelSetup() {
  if (createModelSetup.value) return
  if (!llmConnectionsLoaded.value && !llmConnectionsLoading.value && !llmConnectionsError.value) {
    void loadModelProviderConnections()
  }
  openLLMEditor()
  showProjectSetupJourney.value = true
  createModelSetup.value = true
  track('project_create_step', { step: 'model_setup' })
}

function clearCreateModelSetup() {
  createModelSetup.value = false
  llmEditorOpen.value = false
  llmEditorBaseline.value = null
  invalidateLLMConnectionTest()
}

function cancelCreateModelSetup() {
  if (projects.value.length) backToProjectList()
  else openModelsSection()
}

function backToProjectList() {
  props.navigate('')
}

watch(
  [isCreateRoute, llmSettingsChecking, llmConfigured, llmSettingsError, awaitingCreatedModel, wizardOpen],
  ([active, checking, configured, settingsError, awaitingModel, reviewing]) => {
    if (!active) {
      if (createModelSetup.value) clearCreateModelSetup()
      showProjectSetupJourney.value = false
      awaitingCreatedModel.value = false
      return
    }
    if (configured) awaitingCreatedModel.value = false
    if (!reviewing && !awaitingModel && !checking && !configured && !settingsError && llmSettings.value) {
      beginCreateModelSetup()
    }
  },
  { immediate: true },
)

function createProjectFromPrompt() {
  const content = createPromptContent.value
  if (!content || !canStartProjectFromPrompt.value || !llmConfigured.value || createModelSetup.value || busy.value) return
  // Keep the derived planning input visible in the wizard. It is deliberately
  // neutral: the only claim made is that attachments were supplied as context.
  if (!prompt.value.trim()) prompt.value = content
  // Submitting the landing idea hands off to one stable project-details
  // surface. The actual create still runs from onWizardCreate, which re-checks
  // setup before using the durable project/thread path below.
  createWithGit.value = gitConnectionCreateReady.value
  reviewedGitConnection.value = createReadiness.value?.gitConnection.connectionRef || ''
  createGitError.value = ''
  wizardOpen.value = true
  track('project_create_step', { step: 'review' })
}

// The creation surface is continuous from the landing composer: preparation
// resolves in place without losing or re-rendering the submitted idea.

async function onWizardCancel() {
  projectCreationSubmit.invalidate()
  track('project_create_canceled')
  if (authCompatibleCreation.value) {
    authCompatibleCreationGeneration += 1
    authCompatibleCreation.value = false
    authCompatibleCreationError.value = ''
    authCompatibleCreationChecking.value = false
  }
  // Keep prompt.value intact so editing/back returns to the landing composer
  // with the exact idea that was submitted. NewProjectWizard invalidates its
  // pending plan request before emitting cancel.
  wizardOpen.value = false
  await nextTick()
  promptRef.value?.focus()
  promptRef.value?.setSelectionRange(prompt.value.length, prompt.value.length)
}

async function onWizardCreate(payload: { prompt: string; templateName?: string; displayName?: string }) {
  const authMode = authCompatibleCreation.value
  const authGeneration = authCompatibleCreationGeneration
  const contextFingerprint = appContextFingerprint(props.ctx)
  const authModeIsCurrent = () => !authMode || (
    authCompatibleCreation.value &&
    authCompatibleCreationGeneration === authGeneration &&
    isCreateRoute.value &&
    appContextFingerprint(props.ctx) === contextFingerprint
  )

  authCompatibleCreationError.value = ''
  track('project_create_submit', {
    git: createWithGit.value ? 'yes' : 'no',
    template: payload.templateName ? 'selected' : 'inferred',
    auth: authMode ? 'yes' : 'no',
  })
  await projectCreationSubmit.run(async () => {
    if (!authModeIsCurrent()) return false
    return ensureCreateSetupReady()
  }, async () => {
    if (!authModeIsCurrent()) return
    if (authMode) {
      authCompatibleCreationChecking.value = true
      try {
        const templates = await api.listDevelopmentTemplates(props.ctx)
        if (!authModeIsCurrent()) return
        const selectedTemplate = templates.find((template) => template.name === payload.templateName)
        if (!payload.templateName || selectedTemplate?.railgridAuthSupported !== true || selectedTemplate.railgridAuthReason !== 'supported') {
          authCompatibleCreationError.value = 'This template is no longer available for Railgrid Auth. Choose a compatible template and review the project again.'
          return
        }
      } catch (e) {
        if (!authModeIsCurrent()) return
        authCompatibleCreationError.value = e instanceof Error
          ? `Could not recheck template support: ${e.message}`
          : 'Could not recheck template support. Try again before creating the project.'
        return
      } finally {
        if (authCompatibleCreation.value && authCompatibleCreationGeneration === authGeneration) {
          authCompatibleCreationChecking.value = false
        }
      }
      if (!authModeIsCurrent()) return
    }
    prompt.value = payload.prompt
    wizardOpen.value = false
    await createProjectAndStartConversation(payload.prompt, {
      templateName: payload.templateName,
      displayName: payload.displayName,
    }, { forceNewProject: authMode })
  })
}

function openAuthCompatibleProjectCreation() {
  if (projectSettingsSaving.value || llmSaving.value) {
    toast('warning', 'Wait for settings to finish saving, then try again.')
    return
  }
  const project = selected.value
  if (!project || settingsProject.value?.name !== project.name || settingsProject.value?.uid !== project.uid) return
  persistCurrentAssistantComposerDraft()
  authCompatibleCreationGeneration += 1
  authCompatibleCreation.value = true
  authCompatibleCreationPrompt.value = 'Create a new app with Railgrid sign-in and protected access to each user’s private data.'
  authCompatibleCreationError.value = ''
  authCompatibleCreationChecking.value = false
  wizardOpen.value = true
  closeSettings()
  props.navigate(CREATE_PROJECT_ROUTE)
}

async function setupAuthInCurrentProjectDraft() {
  if (projectSettingsSaving.value || llmSaving.value) {
    toast('warning', 'Wait for settings to finish saving, then try again.')
    return
  }
  const project = selected.value
  const projectName = project?.name ?? ''
  const projectUID = project?.uid ?? ''
  const threadID = activeAssistantThreadID.value
  const contextFingerprint = appContextFingerprint(props.ctx)
  if (!projectName || settingsProject.value?.name !== projectName || settingsProject.value?.uid !== projectUID) return
  if (messageStreaming.value || assistantComposerSubmitting.value || queuedAssistantSteeringID.value || selectingThreadID.value || threadHistoryLoading.value) {
    toast('warning', 'Wait for the current response or conversation change to finish before adding the Railgrid Auth request.')
    return
  }
  const request = 'Add Railgrid sign-in to this app. Protect its private pages and backend routes, and ensure each signed-in user can access only their own data. Keep app access separate from workspace membership.'
  const isCurrent = () => appComponentMounted &&
    appContextFingerprint(props.ctx) === contextFingerprint &&
    selected.value?.name === projectName &&
    (selected.value?.uid ?? '') === projectUID &&
    selectedNameFromPath.value === projectName &&
    activeAssistantThreadID.value === threadID &&
    !selectingThreadID.value &&
    !threadHistoryLoading.value

  closeSettings()
  await nextTick()
  if (!isCurrent()) return
  if (messageStreaming.value || assistantComposerSubmitting.value || queuedAssistantSteeringID.value) {
    toast('warning', 'Finish the current response before adding the Railgrid Auth request to this draft.')
    return
  }
  const existing = prompt.value.trim()
  if (existing.includes(request)) {
    persistCurrentAssistantComposerDraft()
    assistantComposerRef.value?.focus()
    return
  }
  const nextPrompt = existing ? `${existing}\n\n${request}` : request
  const nextParts = [...assistantComposerParts.value]
  const lastPart = nextParts[nextParts.length - 1]
  const addition = existing ? `\n\n${request}` : request
  if (lastPart?.type === 'text') nextParts[nextParts.length - 1] = { ...lastPart, text: `${lastPart.text}${addition}` }
  else nextParts.push({ type: 'text', text: addition })
  prompt.value = nextPrompt
  assistantComposerParts.value = nextParts
  persistCurrentAssistantComposerDraft(nextParts)
  await nextTick()
  if (isCurrent()) assistantComposerRef.value?.focus()
}

function onWizardSetupAction(action: 'setup-llm') {
  if (action === 'setup-llm') beginCreateModelSetup()
}

async function onWizardSetupRetry() {
  await Promise.all([loadCreateReadiness(), loadLLMSettings()])
  if (!createWithGit.value) reviewedGitConnection.value = createReadiness.value?.gitConnection.connectionRef || ''
}

async function ensureCreateSetupReady(): Promise<boolean> {
  await loadLLMSettings()
  if (createWithGit.value) {
    await loadCreateReadiness()
    if (!gitConnectionCreateReady.value || createReadiness.value?.gitConnection.connectionRef !== reviewedGitConnection.value) {
      createGitError.value = createReadinessError.value || 'The selected Git connection is no longer ready. Retry, or continue without Git.'
      return false
    }
  }
  if (llmConfigured.value) return true
  error.value = null
  return false
}

function preProjectStartContentParts(projectName: string, content: string): ProjectAssistantContentPart[] {
  const attachmentParts = preProjectAttachments.value
    .filter((attachment) => attachment.projectName === projectName && attachment.status === 'ready' && attachment.receipt)
    .map((attachment) => assistantAttachmentPart(attachment.receipt!))
  return attachmentParts.length
    ? [{ type: 'text' as const, text: content }, ...attachmentParts]
    : []
}

/** Start once, then recover expired receipts and replay the same request once. */
async function startPreProjectAssistantTurn(
  projectName: string,
  submission: ReturnType<typeof newFirstProjectSubmission>,
  threadID: string,
  isCurrent?: () => boolean,
): Promise<Awaited<ReturnType<typeof api.startAssistantTurn>>> {
  const startPlan = firstProjectStartPlan(submission)
  const start = () => {
    const contentParts = preProjectStartContentParts(projectName, startPlan.content)
    return api.startAssistantTurn(props.ctx, projectName, threadID, {
      content: startPlan.content,
      clientUserMessageID: startPlan.clientRequestID,
      modelID: startPlan.modelID,
      reasoningEffort: startPlan.reasoningEffort,
      collaborationMode: 'default',
      ...(contentParts.length ? { contentParts } : {}),
    })
  }
  try {
    return await start()
  } catch (error) {
    if (!isAssistantAttachmentReceiptUnavailableError(error)) throw error
    await recoverPreProjectAttachmentReceipts(projectName, true, isCurrent)
    if (isCurrent && !isCurrent()) throw error
    if (!await ensurePreProjectAttachmentsUploaded(projectName, isCurrent)) throw error
    if (isCurrent && !isCurrent()) throw error
    return start()
  }
}

async function createProjectAndStartConversation(
  content: string,
  createOverrides?: { templateName?: string; displayName?: string },
  options: { forceNewProject?: boolean } = {},
) {
  if (landingReasoningEffortError.value) {
    error.value = landingReasoningEffortError.value
    return
  }
  const pendingForContent = !options.forceNewProject && pendingFirstProjectSubmission?.content === content
    ? pendingFirstProjectSubmission
    : null
  const pendingProjectName = pendingForContent?.projectName ?? ''
  const requestedModelID = selectedLLMModel.value?.id ?? selectedLLMModelID.value
  const requestedReasoningEffort = landingReasoningEffort.value
  const retry = Boolean(pendingForContent && pendingForContent.modelID === requestedModelID && pendingForContent.reasoningEffort === requestedReasoningEffort)
  const provisionalReasoningEfforts = reasoningEffortsForDraftScope(
    landingReasoningEfforts.value,
    [appContextFingerprint(props.ctx)],
  )
  let submission = retry
    ? pendingForContent!
    : firstProjectSubmissionWithProject(
        newFirstProjectSubmission(
          content,
          crypto.randomUUID(),
          requestedModelID,
          requestedReasoningEffort,
          supportedThreadReasoningEffortSnapshot(
            initialReasoningEffortSnapshot(provisionalReasoningEfforts, requestedModelID, requestedReasoningEffort),
          ),
        ),
        pendingProjectName,
      )
  pendingFirstProjectSubmission = submission
  const generation = ++projectCreateGeneration
  const now = new Date().toISOString()
  const draftName = `draft-${Date.now()}`
  const description = landingStarterPrompts.find((starter) => starter.prompt === content.trim())?.description ?? ''
  let acceptedRun = false
	let startPostAttempted = false
	let startPostAccepted = false
	let projectName = submission.projectName
  const busyOwner = beginBusyOperation()
  messageStreaming.value = true
  conversationStatus.value = 'Starting'
  error.value = null
  if (!submission.projectName) {
    prompt.value = ''
    resetWorkbench()
    selected.value = { name: draftName, displayName: 'New project', description, phase: 'Creating', createdAt: now }
    messages.value = [{ id: `temp-${Date.now()}-user`, projectID: draftName, role: 'user', actorID: optimisticAIMessageActor(props.ctx?.user), content, createdAt: now }]
  }

  const current = () => appComponentMounted && pendingFirstProjectSubmission === submission && (
    firstProjectSubmissionIsCurrent(
      submission,
      generation,
      projectCreateGeneration,
      selected.value?.name ?? '',
      selectedNameFromPath.value,
      draftName,
    ) || firstProjectSubmissionCanRetryFromCreateRoute(
      submission,
      generation,
      projectCreateGeneration,
      selected.value?.name ?? '',
      selectedNameFromPath.value,
    ) || (
      generation === projectCreateGeneration &&
      submission.projectName !== '' &&
      !selected.value &&
      isCreateRoute.value
    )
  )

  try {
    await nextTick()
    // Project creation remains request-bound through readiness, repository and
    // naming setup. Once the Project exists, the first turn uses the same
    // server-owned start/subscribe contract as every later message.
    if (firstProjectStartPlan(submission).createProject) {
      // Stream creation so each step is visible — including "Attaching
      // scaffold to <template>", the moment the project opens on its starter
      // code. A wizard-confirmed template pins the choice; otherwise infer.
      const created = await api.createProjectStream(props.ctx, {
        description: description || undefined,
        prompt: content,
        repositoryMode: createWithGit.value ? 'create' : 'none',
        connectionRef: createWithGit.value ? reviewedGitConnection.value : undefined,
        templateName: createOverrides?.templateName,
        displayName: createOverrides?.displayName,
      }, (message) => {
        if (current()) conversationStatus.value = message
      })
      track('project_created', { source: 'prompt', git: createWithGit.value ? 'yes' : 'no' })
      if (!current()) return
      projectName = created.name
      submission = firstProjectSubmissionWithProject(submission, projectName)
      pendingFirstProjectSubmission = submission
      preProjectAttachmentProjectName = projectName
      selected.value = created
      activeProjectContextFingerprint = appContextFingerprint(props.ctx)
      initializeWorkbenchForNewProject(projectName)
      messages.value = messages.value.map((message) => ({ ...message, projectID: projectName }))
      props.navigate(encodeURIComponent(projectName))
    }

    if (submission.projectName && (!selected.value || selected.value.name !== projectName)) {
      const existing = projects.value.find((project) => project.name === projectName) ?? await api.getProject(props.ctx, projectName)
      if (!current()) return
      selected.value = existing
      activeProjectContextFingerprint = appContextFingerprint(props.ctx)
    }

    if (!(await ensurePreProjectAttachmentsUploaded(projectName, current))) {
      if (!current()) return
      prompt.value = content
      // Keep the failed candidates visible on the shared pre-project surface;
      // the pending submission still names this project, so retry skips create.
      props.navigate(CREATE_PROJECT_ROUTE)
      return
    }
    const startPlan = firstProjectStartPlan(submission)
    // Bind a stable thread identity before the POST. If the response is lost,
    // the next attempt can address the same server thread without creating a
    // second one; the backend accepts an explicit thread ID on creation.
    let thread = submission.threadID
      ? assistantThreads.value.find((candidate) => candidate.id === submission.threadID)
      : undefined
    if (!thread) {
      // A retained ID is only a request identity until the server returns the
      // row. Reissue the idempotent create on retry instead of fabricating a
      // local thread that the subsequent start request cannot find.
      const requestedThreadID = submission.threadID || `thread-${crypto.randomUUID()}`
      submission = firstProjectSubmissionWithThread(submission, requestedThreadID)
      pendingFirstProjectSubmission = submission
      const createdThread = await api.createAssistantThread(
        props.ctx,
        projectName,
        undefined,
        requestedThreadID,
        supportedThreadReasoningEffortSnapshot(startPlan.reasoningEffortByModel),
      )
      if (!current()) return
      thread = createdThread
    }
    // The explicit ID is a request identity, not a promise that the server
    // will keep it. Persist the response's thread immediately so a later
    // start/replay addresses the server-owned row even if it canonicalizes
    // or aliases the requested ID.
    if (submission.threadID !== thread.id) {
      submission = firstProjectSubmissionWithThread(submission, thread.id)
      pendingFirstProjectSubmission = submission
    }
    if (!current()) return
    assistantThreads.value = [thread, ...assistantThreads.value.filter((candidate) => candidate.id !== thread?.id)]
    activeAssistantThreadID.value = thread.id
    persistAssistantThreadFocus(assistantThreadFocusScope(projectName), thread.id)
    startPostAttempted = true
    const canonical = await startPreProjectAssistantTurn(projectName, submission, thread.id, current)
    // A resolved start response is the durable acceptance boundary. Any
    // projection/history failure after this point must replay this same
    // client request rather than manufacture a new turn.
    startPostAccepted = true
    track('session_prompt_sent', { kind: 'first' })
    if (!current()) return
    // The POST response is the durable acceptance boundary. A later history
    // projection failure must not make these receipts look sendable again.
    clearPreProjectAttachments(true)
    const canonicalThreadID = canonical.thread.id.trim() || thread.id
    submission = firstProjectSubmissionWithThread(submission, canonicalThreadID)
    pendingFirstProjectSubmission = submission
    if (canonicalThreadID !== thread.id) {
      assistantThreads.value = [
        canonical.thread,
        ...assistantThreads.value.filter((candidate) => candidate.id !== canonicalThreadID && candidate.id !== thread?.id),
      ]
    } else {
      replaceAssistantThread(canonical.thread)
    }
    activeAssistantThreadID.value = canonicalThreadID
    persistAssistantThreadFocus(assistantThreadFocusScope(projectName), canonicalThreadID)
    const threadPage = await api.listAssistantThreadItemPage(props.ctx, projectName, canonicalThreadID)
    if (!current()) return
    const items = threadPage.items
    commitAssistantThreadItemPage(threadPage)
    synchronizeActiveAssistantThreadSequence(projectName, canonicalThreadID, maxAssistantThreadSequence(items))
    const projected = assistantThreadItemsToMessages(items, projectName)
    const user = projected.find((message) => message.role === 'user' && message.id === items.find((item) => item.turnID === canonical.turn.id && item.type === 'userMessage')?.id)
    const assistant = projected.find((message) => message.role === 'assistant' && message.id === items.find((item) => item.turnID === canonical.turn.id && item.type === 'agentMessage')?.id)
    if (!user || !assistant) throw new Error('assistant turn message projection is incomplete')
    const started: ProjectAssistantRunStart = {
      run: {
        id: canonical.turn.id,
        mode: canonical.turn.mode,
        approvalMode: canonical.turn.approvalMode,
        status: 'running',
        revision: 1,
        clientRequestID: startPlan.clientRequestID,
        userMessageID: user.id,
        activeMessageID: assistant.id,
        createdAt: canonical.turn.createdAt,
        updatedAt: canonical.turn.updatedAt,
      },
      user,
      assistant,
    }
    if (!current()) return
    const applied = applyAssistantSnapshot({ run: started.run, message: started.assistant }, projectName, 'start')
    if (applied.accepted && applied.current) {
      messages.value = replaceOptimisticUserMessage(messages.value, messages.value[0]?.id ?? '', started.user ?? messages.value[0]).map(toProjectMessageView)
      if (!assistantRunTerminal(applied.current.status)) startAssistantRunController(applied.current)
      acceptedRun = true
      if (firstProjectSubmissionAccepted(submission, started.user)) pendingFirstProjectSubmission = null
    }
  } catch (e) {
    if (!current()) return
    if (e instanceof ProjectAPIRequestError && startPostAttempted && shouldRotateFirstProjectRequestID(e, startPostAccepted)) {
      submission = firstProjectSubmissionWithClientRequestID(submission, crypto.randomUUID())
      pendingFirstProjectSubmission = submission
    }
    if (isAbortError(e)) {
      if (!acceptedRun && preProjectAttachments.value.length) {
        prompt.value = content
        props.navigate(CREATE_PROJECT_ROUTE)
        return
      }
      if (projectName) {
        // The request that created the Project has ended; a route change only
        // detaches this view. The durable run is recovered on project entry.
        void recoverAssistantConversation(projectName)
      } else {
        selected.value = null
        messages.value = []
        props.navigate(CREATE_PROJECT_ROUTE)
      }
      return
    }
    if (handleProjectAPIInitializing(e)) {
      if (!projectName) track('project_create_failed', { source: 'prompt', reason: 'initializing' })
      if (preProjectAttachments.value.length) {
        prompt.value = content
        props.navigate(CREATE_PROJECT_ROUTE)
        return
      }
      selected.value = null
      messages.value = []
      prompt.value = content
      props.navigate(CREATE_PROJECT_ROUTE)
      return
    }
    if (!projectName) track('project_create_failed', { source: 'prompt', reason: failureReason(e) })
    else if (!startPostAccepted) track('session_prompt_failed', { kind: 'first', reason: failureReason(e) })
    error.value = e instanceof Error ? e.message : String(e)
    prompt.value = content
    if (!acceptedRun && preProjectAttachments.value.length) {
      props.navigate(CREATE_PROJECT_ROUTE)
    } else if (!projectName) {
      selected.value = null
      messages.value = []
      props.navigate(CREATE_PROJECT_ROUTE)
    }
  } finally {
    if (current() && !acceptedRun) {
      conversationStatus.value = ''
      messageStreaming.value = false
    }
    if (generation === projectCreateGeneration) releaseBusyOperation(busyOwner)
  }
}

async function openSettings() {
  if (settingsProject.value) {
    if (!showSettings.value) syncProjectSettingsForm()
    openBuiltInWorkbenchTab('settings')
    await nextTick()
  } else {
    if (!llmSettings.value?.configured) {
      modelsReturnRoute.value = isCreateRoute.value ? CREATE_PROJECT_ROUTE : ''
      openNewLLMModelEditor()
      return
    }
    openModelsSection()
    return
  }
  showSettings.value = true
}

function gitSettingsDisclosure(pane: HTMLElement) {
  return pane.querySelector('#app-studio-git-settings-heading')?.closest('summary')
}

function onGitSettingsReady() {
  const anchor = projectGitSettingsFocusAnchor
  projectGitSettingsFocusAnchor = null
  if (anchor && document.activeElement === anchor && projectGitSettingsOpen.value && workbenchVisible.value && settingsInWorkbench.value) {
    gitSettingsDisclosure(anchor)?.focus()
  }
}

async function openGitSettings() {
  const project = settingsProject.value
  if (!project) return
  const context = projectContextFingerprint(props.ctx)
  if (settingsInWorkbench.value) revealWorkbenchPane()
  else await openSettings()

  const current = settingsProject.value
  if (!settingsInWorkbench.value || current?.name !== project.name || current.uid !== project.uid ||
    context !== projectContextFingerprint(props.ctx)) return
  projectGitSettingsOpen.value = true
  await nextTick()
  if (!workbenchVisible.value || !settingsInWorkbench.value || !projectGitSettingsOpen.value) return
  const pane = workbenchPaneRef.value?.querySelector<HTMLElement>('#project-settings-pane-project')
  if (!pane) return
  const disclosure = gitSettingsDisclosure(pane)
  if (disclosure) disclosure.focus()
  else {
    // Keep keyboard focus in Settings until its lazy Git section is ready.
    projectGitSettingsFocusAnchor = pane
    pane.focus()
  }
}

function openProjectsSection() {
  const returnRoute = modelsReturnRoute.value
  modelsReturnRoute.value = ''
  props.navigate(returnRoute)
}

function openModelsSection() {
  if (isCreateRoute.value) modelsReturnRoute.value = CREATE_PROJECT_ROUTE
  else if (!isCreateModelRoute.value) modelsReturnRoute.value = ''
  props.navigate(MODELS_ROUTE)
}

function selectAppStudioSection(id: string) {
  if (id === 'setup') {
    track('studio_section_opened', { section: 'models' })
    openModelsSection()
  } else if (id === 'projects') {
    track('studio_section_opened', { section: 'projects' })
    openProjectsSection()
  }
}

function closeSettings() {
  if (projectSettingsSaving.value || llmSaving.value) return
  showSettings.value = false
  if (settingsProject.value && workbench.value.tabs.some((tab) => tab.id === 'settings')) {
    // Closing the inline surface also closes its workbench tab. The shared
    // workbench transition chooses and persists the nearest valid fallback,
    // so Escape/backdrop cannot leave an empty active settings host behind.
    closeWorkbenchTabByID('settings')
  }
}

function onProjectGitConnected(project: Project) {
  track('project_git_connected')
  if (selected.value?.name !== project.name) return
  selected.value = project
  projects.value = projects.value.map((item) => item.name === project.name ? project : item)
}

function syncProjectSettingsForm() {
  const project = settingsProject.value
  projectSettingsName.value = project?.displayName ?? ''
  projectSettingsDescription.value = project?.description ?? ''
  projectSettingsStatus.value = null
  projectSettingsError.value = null
}

async function saveProjectSettings() {
  const project = settingsProject.value
  if (!project?.uid || projectDetailReplaced.value || projectSettingsSaving.value) return
  const draftName = projectSettingsName.value
  const draftDescription = projectSettingsDescription.value
  const displayName = draftName.trim()
  const description = draftDescription.trim()
  projectSettingsStatus.value = null
  projectSettingsError.value = null
  if (!displayName) {
    projectSettingsError.value = 'Name is required.'
    return
  }

  const saveSerial = ++projectSettingsSaveSerial
  const projectName = project.name
  const contextFingerprint = projectContextFingerprint(props.ctx)
  const isCurrentSave = () => saveSerial === projectSettingsSaveSerial &&
    contextFingerprint === projectContextFingerprint(props.ctx) &&
    selected.value?.name === projectName &&
    (!project.uid || selected.value?.uid === project.uid)
  projectSettingsSaving.value = true
  try {
    const updated = await api.updateProjectDetails(props.ctx, projectName, { displayName, description }, project.uid)
    if (!isCurrentSave()) return
    if (updated.uid !== project.uid) {
      requireProjectReopen()
      return
    }
    selected.value = updated
    const idx = projects.value.findIndex((item) => item.name === updated.name)
    if (idx >= 0) {
      projects.value[idx] = updated
      projects.value = [...projects.value]
    }
    if (projectSettingsName.value === draftName) projectSettingsName.value = updated.displayName
    if (projectSettingsDescription.value === draftDescription) projectSettingsDescription.value = updated.description ?? ''
    projectSettingsStatus.value = 'Project details saved.'
  } catch (e) {
    if (!isCurrentSave()) return
    if (handleProjectAPIInitializing(e)) return
    projectSettingsError.value = e instanceof Error ? e.message : String(e)
  } finally {
    if (isCurrentSave()) projectSettingsSaving.value = false
  }
}

function enterProject(project: Project) {
  if (isProjectDeleting(project.name)) return
  // The project card already has enough durable metadata to render the normal
  // workspace frame. Seed it before navigation so the gallery is replaced by
  // the split pane in the same render cycle as the click; route hydration then
  // fills the conversation and active workbench without a blank interstitial.
  selected.value = project
  beginProjectOpenLatch()
  beginThreadHistoryLatch()
  error.value = null
  props.navigate(encodeURIComponent(project.name))
}

async function openProject(name: string, updateURL = true, requestGuardOverride?: ProjectRequestGuard) {
  if (!name) return
  const requestGuard = requestGuardOverride ?? beginProjectRequest()
  const assistantThreadLoadSerial = beginAssistantThreadRequest()
  const approvalRequestSerial = ++approvalModeLoadSerial
  approvalModeSaveSerial += 1
  approvalModeLoading.value = true
  approvalModeSaving.value = false
  approvalModeError.value = null
  threadError.value = null
  const projectOpenLatchOwner = beginProjectOpenLatch()
  const threadHistoryLatchOwner = beginThreadHistoryLatch()
  selectingThreadID.value = ''
  if (projectDetailReplaced.value || selected.value?.name !== name) {
    assistantRunController.disconnect()
    activeAssistantSubscription?.abort()
    setActiveAssistantRun(null)
    activeAssistantProject = ''
    messageStreaming.value = false
    selected.value = null
    messages.value = []
    assistantThreads.value = []
    activeAssistantThreadID.value = ''
    resetAssistantThreadItemWindow()
    activeProjectContextFingerprint = ''
    reviewPanelHold.value = null
    resetWorkbench()
  }
  error.value = null
  try {
    const [project, threads, preference] = await Promise.all([
      api.getProject(props.ctx, name),
      api.listAssistantThreads(props.ctx, name),
      api.getAssistantApprovalMode(props.ctx, name).catch((preferenceError: unknown) => {
        if (approvalRequestSerial === approvalModeLoadSerial && projectRequestIsCurrent(requestGuard)) {
          approvalModeError.value = preferenceError instanceof Error ? preferenceError.message : String(preferenceError)
        }
        return null
      }),
    ])
    if (
      !projectRequestIsCurrent(requestGuard) ||
      approvalRequestSerial !== approvalModeLoadSerial ||
      assistantThreadLoadSerial !== assistantThreadRequestSerial
    ) return
    selected.value = project
    projectDetailReplaced.value = false
    projectDetailStale.value = false
    activeProjectContextFingerprint = appContextFingerprint(props.ctx)
    hydrateWorkbenchForProject(name)
    assistantThreads.value = threads
    activeAssistantThreadID.value = restoreAssistantThreadFocus(assistantThreadFocusScope(name), threads)
    const threadPage = activeAssistantThreadID.value
      ? await api.listAssistantThreadItemPage(props.ctx, name, activeAssistantThreadID.value)
      : { items: [], nextCursor: '' }
    if (
      !projectRequestIsCurrent(requestGuard, name) ||
      assistantThreadLoadSerial !== assistantThreadRequestSerial
    ) return
    commitAssistantThreadItemPage(threadPage)
    synchronizeActiveAssistantThreadSequence(name, activeAssistantThreadID.value, maxAssistantThreadSequence(threadPage.items))
    messages.value = projectAssistantThreadItems(threadPage.items, name)
    approvalMode.value = preference?.mode ?? 'on_request'
    await recoverAssistantConversation(name, requestGuard)
    if (!projectRequestIsCurrent(requestGuard, name)) return
    if (updateURL) props.navigate(encodeURIComponent(name))
  } catch (e) {
    if (!projectRequestIsCurrent(requestGuard)) return
    if (handleProjectAPIInitializing(e)) return
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    releaseProjectOpenLatch(projectOpenLatchOwner)
    releaseThreadHistoryLatch(threadHistoryLatchOwner)
    if (projectRequestIsCurrent(requestGuard) && approvalRequestSerial === approvalModeLoadSerial) approvalModeLoading.value = false
  }
}

async function selectApprovalMode(mode: ProjectAssistantApprovalMode) {
  const projectName = selected.value?.name
  if (!projectName || mode === approvalMode.value || messageStreaming.value || approvalModeSaving.value) return
  const saveSerial = ++approvalModeSaveSerial
  approvalModeSaving.value = true
  approvalModeError.value = null
  try {
    const preference = await api.patchAssistantApprovalMode(props.ctx, projectName, mode)
    if (saveSerial === approvalModeSaveSerial && selected.value?.name === projectName) approvalMode.value = preference.mode
  } catch (e) {
    if (saveSerial === approvalModeSaveSerial && selected.value?.name === projectName) {
      approvalModeError.value = e instanceof Error ? e.message : String(e)
    }
  } finally {
    if (saveSerial === approvalModeSaveSerial) approvalModeSaving.value = false
  }
}

async function refreshSelectedProjectConversation(projectName: string) {
  if (!projectName || selected.value?.name !== projectName) return
  const requestGuard = beginProjectRequest()
  const assistantThreadLoadSerial = beginAssistantThreadRequest()
  selectingThreadID.value = ''
  const conversationRefreshLatchOwner = beginConversationRefreshLatch()
  try {
    const [project, threads, projectList] = await Promise.all([
      api.getProject(props.ctx, projectName),
      api.listAssistantThreads(props.ctx, projectName),
      api.listProjects(props.ctx),
    ])
    if (
      !projectRequestIsCurrent(requestGuard, projectName) ||
      assistantThreadLoadSerial !== assistantThreadRequestSerial
    ) return
    selected.value = project
    activeProjectContextFingerprint = appContextFingerprint(props.ctx)
    assistantThreads.value = threads
    threadError.value = null
    const previousThreadID = activeAssistantThreadID.value
    const currentThreadID = threads.some((thread) => thread.id === previousThreadID)
      ? activeAssistantThreadID.value
      : restoreAssistantThreadFocus(assistantThreadFocusScope(projectName), threads)
    activeAssistantThreadID.value = currentThreadID
    persistAssistantThreadFocus(assistantThreadFocusScope(projectName), currentThreadID)
    const threadPage = activeAssistantThreadID.value
      ? await api.listAssistantThreadItemPage(props.ctx, projectName, activeAssistantThreadID.value)
      : { items: [], nextCursor: '' }
    if (
      !projectRequestIsCurrent(requestGuard, projectName) ||
      assistantThreadLoadSerial !== assistantThreadRequestSerial
    ) return
    const keepOlderWindow = currentThreadID === previousThreadID && assistantThreadViewingOlderHistory.value
    if (!keepOlderWindow) commitAssistantThreadItemPage(threadPage)
    synchronizeActiveAssistantThreadSequence(projectName, currentThreadID, maxAssistantThreadSequence(threadPage.items))
    // A refresh can race the live stream. Merge the durable list into the live
    // projection while this project/run is still active so a newer delta or
    // commentary item is never rolled back to the request's earlier snapshot.
    if (!keepOlderWindow) {
      messages.value = projectAssistantThreadItems(
        threadPage.items,
        projectName,
        currentThreadID === previousThreadID && messages.value.length > 0,
      )
    }
    applyProjectList(projectList)
    await recoverAssistantConversation(projectName, requestGuard)
  } finally {
    releaseConversationRefreshLatch(conversationRefreshLatchOwner)
  }
}

function selectLandingReasoningEffort(effort: string) {
  const modelID = selectedLLMModel.value?.id ?? ''
  if (!modelID) return
  const key = JSON.stringify([appContextFingerprint(props.ctx), modelID])
  const next = { ...landingReasoningEfforts.value }
  if (effort === '') delete next[key]
  else next[key] = effort
  landingReasoningEfforts.value = next
}

function threadReasoningPreferenceKey(threadID: string, modelID: string): string {
  return JSON.stringify([appContextFingerprint(props.ctx), selected.value?.name ?? '', threadID, modelID])
}

function threadReasoningPreferenceScopeKey(threadID: string, projectName = selected.value?.name ?? ''): string {
  return JSON.stringify([appContextFingerprint(props.ctx), projectName, threadID])
}

function unthreadedReasoningPreferenceKey(projectName: string, modelID: string): string {
  return JSON.stringify([appContextFingerprint(props.ctx), projectName, modelID])
}

function supportedThreadReasoningEffortSnapshot(
  preferences: Record<string, string> | undefined,
): Record<string, string> | undefined {
  const supportedEffortsByModel: Record<string, readonly string[]> = Object.fromEntries(configuredLLMModels.value.map((model) => [
    model.id,
    reasoningEffortsForConnection(model, reasoningCatalogEntries),
  ]))
  return supportedReasoningEffortSnapshot(preferences, supportedEffortsByModel)
}

function invalidateAssistantReasoningPreferenceState(clearWorkspace: boolean) {
  assistantReasoningPreferenceScopeGeneration += 1
  assistantReasoningPreferencePreparationSerial += 1
  threadReasoningPreferenceDrafts.value = {}
  threadReasoningPreferenceErrors.value = {}
  threadReasoningPreferencePending.value = {}
  threadReasoningPreferenceSaves.clear()
  threadReasoningPreferencePendingCounts.clear()
  assistantThreadEventSequences.clear()
  assistantThreadReasoningEventSequences.clear()
  assistantReasoningPreferencesHydrating.value = false
  assistantReasoningPreferencePreparing.value = false
  if (clearWorkspace) {
    unthreadedReasoningEfforts.value = {}
    landingReasoningEfforts.value = {}
  }
}

function persistThreadReasoningEffort(threadID: string, modelID: string, effort: string): Promise<boolean> {
  const projectName = selected.value?.name ?? ''
  if (!projectName || !threadID || !modelID) return Promise.resolve(false)
  const key = threadReasoningPreferenceKey(threadID, modelID)
  const saveScope = threadReasoningPreferenceScopeKey(threadID, projectName)
  const context = props.ctx
  const contextFingerprint = appContextFingerprint(context)
  const scopeGeneration = assistantReasoningPreferenceScopeGeneration
  const projectUID = selected.value?.uid ?? ''
  const previous = threadReasoningPreferenceSaves.get(saveScope) ?? Promise.resolve(true)
  threadReasoningPreferencePendingCounts.set(key, (threadReasoningPreferencePendingCounts.get(key) ?? 0) + 1)
  threadReasoningPreferencePending.value = { ...threadReasoningPreferencePending.value, [key]: true }
  let save: Promise<boolean>
  save = previous.then(async () => {
    const requestThreadEventSequence = assistantThreadEventSequences.get(saveScope) ?? 0
    const requestReasoningEventSequence = assistantThreadReasoningEventSequences.get(saveScope) ?? 0
    const updated = await api.patchAssistantThread(context, projectName, threadID, {
      reasoningEffort: { modelID, effort },
    })
    const sameScope = scopeGeneration === assistantReasoningPreferenceScopeGeneration &&
      contextFingerprint === appContextFingerprint(props.ctx) &&
      selected.value?.name === projectName &&
      (selected.value?.uid ?? '') === projectUID
    if (sameScope) {
      if (threadReasoningPreferenceDrafts.value[key] === effort) {
        const drafts = { ...threadReasoningPreferenceDrafts.value }
        delete drafts[key]
        threadReasoningPreferenceDrafts.value = drafts
      }
      const existing = assistantThreads.value.find((thread) => thread.id === threadID)
      const responseUpdatedAt = Date.parse(updated.updatedAt ?? '')
      const existingUpdatedAt = Date.parse(existing?.updatedAt ?? '')
      const comparableUpdatedAt = Number.isFinite(responseUpdatedAt) && Number.isFinite(existingUpdatedAt)
      const responseIsOlder = comparableUpdatedAt && responseUpdatedAt < existingUpdatedAt
      const eventAdvanced = (assistantThreadEventSequences.get(saveScope) ?? requestThreadEventSequence) > requestThreadEventSequence
      const reasoningEventAdvanced = (assistantThreadReasoningEventSequences.get(saveScope) ?? requestReasoningEventSequence) > requestReasoningEventSequence
      // A newer event sequence only tells us that an event arrived after this
      // request began; it does not order the event against the server-side
      // PATCH. Prefer comparable updatedAt values and use event sequence only
      // when one side has no timestamp to compare.
      const keepExistingProjection = Boolean(existing && (responseIsOlder || (!comparableUpdatedAt && eventAdvanced)))
      const canonicalPreferences = existing && (responseIsOlder || (!comparableUpdatedAt && reasoningEventAdvanced))
        ? existing?.reasoningEffortByModel
        : updated.reasoningEffortByModel
      const reasoningEffortByModel = overlayThreadReasoningPreferenceDrafts(
        canonicalPreferences,
        threadReasoningPreferenceDrafts.value,
        contextFingerprint,
        projectName,
        threadID,
      )
      replaceAssistantThread({
        ...(existing ?? updated),
        ...(!keepExistingProjection ? updated : {}),
        reasoningEffortByModel,
      })
      const errors = { ...threadReasoningPreferenceErrors.value }
      delete errors[key]
      threadReasoningPreferenceErrors.value = errors
    }
    return true
  }).catch((error: unknown) => {
    if (scopeGeneration === assistantReasoningPreferenceScopeGeneration &&
      contextFingerprint === appContextFingerprint(props.ctx) &&
      selected.value?.name === projectName &&
      (selected.value?.uid ?? '') === projectUID &&
      threadReasoningPreferenceDrafts.value[key] === effort) {
      threadReasoningPreferenceErrors.value = {
        ...threadReasoningPreferenceErrors.value,
        [key]: error instanceof Error ? error.message : String(error),
      }
    }
    return false
  }).finally(() => {
    if (scopeGeneration === assistantReasoningPreferenceScopeGeneration) {
      const pendingCount = Math.max(0, (threadReasoningPreferencePendingCounts.get(key) ?? 1) - 1)
      if (pendingCount === 0) {
        threadReasoningPreferencePendingCounts.delete(key)
        const pending = { ...threadReasoningPreferencePending.value }
        delete pending[key]
        threadReasoningPreferencePending.value = pending
      } else {
        threadReasoningPreferencePendingCounts.set(key, pendingCount)
      }
    }
    if (threadReasoningPreferenceSaves.get(saveScope) === save) threadReasoningPreferenceSaves.delete(saveScope)
  })
  threadReasoningPreferenceSaves.set(saveScope, save)
  return save
}

function selectAssistantReasoningEffort(effort: string) {
  const modelID = selectedLLMModel.value?.id ?? ''
  if (!modelID) return
  const threadID = activeAssistantThreadID.value
  if (!threadID) {
    const key = unthreadedReasoningPreferenceKey(selected.value?.name ?? '', modelID)
    const next = { ...unthreadedReasoningEfforts.value }
    if (effort === '') delete next[key]
    else next[key] = effort
    unthreadedReasoningEfforts.value = next
    return
  }

  const key = threadReasoningPreferenceKey(threadID, modelID)
  const current = threadReasoningEffort(activeAssistantThread.value?.reasoningEffortByModel, modelID)
  if (current === effort && !threadReasoningPreferenceSaves.has(threadReasoningPreferenceScopeKey(threadID))) {
    const drafts = { ...threadReasoningPreferenceDrafts.value }
    delete drafts[key]
    threadReasoningPreferenceDrafts.value = drafts
    const errors = { ...threadReasoningPreferenceErrors.value }
    delete errors[key]
    threadReasoningPreferenceErrors.value = errors
    return
  }
  threadReasoningPreferenceDrafts.value = { ...threadReasoningPreferenceDrafts.value, [key]: effort }
  const errors = { ...threadReasoningPreferenceErrors.value }
  delete errors[key]
  threadReasoningPreferenceErrors.value = errors
  void persistThreadReasoningEffort(threadID, modelID, effort)
}

async function ensureAssistantThreadPreferencesHydrated(projectName: string, threadID: string): Promise<boolean> {
  if (!threadID) return false
  // A locally loaded thread projection already carries the sparse preference
  // map (including the empty-map case). Fetch only when a restored thread ID
  // has no projection in the current project cache.
  if (selected.value?.name === projectName && assistantThreads.value.some((thread) => thread.id === threadID)) return true
  const context = props.ctx
  const contextFingerprint = appContextFingerprint(context)
  const scopeGeneration = assistantReasoningPreferenceScopeGeneration
  const projectUID = selected.value?.uid ?? ''
  const preferenceScope = threadReasoningPreferenceScopeKey(threadID, projectName)
  const requestThreadEventSequence = assistantThreadEventSequences.get(preferenceScope) ?? 0
  const requestReasoningEventSequence = assistantThreadReasoningEventSequences.get(preferenceScope) ?? 0
  try {
    const threads = await api.listAssistantThreads(context, projectName)
    if (
      scopeGeneration !== assistantReasoningPreferenceScopeGeneration ||
      contextFingerprint !== appContextFingerprint(props.ctx) ||
      selected.value?.name !== projectName ||
      (selected.value?.uid ?? '') !== projectUID
    ) return false
    const fetched = threads.find((thread) => thread.id === threadID)
    if (!fetched) return false
    const existing = assistantThreads.value.find((thread) => thread.id === threadID)
    const fetchedUpdatedAt = Date.parse(fetched.updatedAt ?? '')
    const existingUpdatedAt = Date.parse(existing?.updatedAt ?? '')
    const comparableUpdatedAt = Number.isFinite(fetchedUpdatedAt) && Number.isFinite(existingUpdatedAt)
    const responseIsOlder = comparableUpdatedAt && fetchedUpdatedAt < existingUpdatedAt
    const eventAdvanced = (assistantThreadEventSequences.get(preferenceScope) ?? requestThreadEventSequence) > requestThreadEventSequence
    const reasoningEventAdvanced = (assistantThreadReasoningEventSequences.get(preferenceScope) ?? requestReasoningEventSequence) > requestReasoningEventSequence
    const keepExistingProjection = Boolean(existing && (responseIsOlder || (!comparableUpdatedAt && eventAdvanced)))
    const canonicalPreferences = existing && (responseIsOlder || (!comparableUpdatedAt && reasoningEventAdvanced))
      ? existing?.reasoningEffortByModel
      : fetched.reasoningEffortByModel
    const reasoningEffortByModel = overlayThreadReasoningPreferenceDrafts(
      canonicalPreferences,
      threadReasoningPreferenceDrafts.value,
      contextFingerprint,
      projectName,
      threadID,
    )
    const hydrated = {
      ...(existing ?? fetched),
      ...(!keepExistingProjection ? fetched : {}),
      reasoningEffortByModel,
    }
    if (existing) replaceAssistantThread(hydrated)
    else assistantThreads.value = [hydrated, ...assistantThreads.value]
    return true
  } catch (error) {
    if (
      scopeGeneration === assistantReasoningPreferenceScopeGeneration &&
      contextFingerprint === appContextFingerprint(props.ctx) &&
      selected.value?.name === projectName &&
      (selected.value?.uid ?? '') === projectUID
    ) {
      const key = threadReasoningPreferenceKey(threadID, selectedLLMModel.value?.id ?? '')
      threadReasoningPreferenceErrors.value = {
        ...threadReasoningPreferenceErrors.value,
        [key]: error instanceof Error ? error.message : String(error),
      }
    }
    return false
  }
}

async function saveAssistantReasoningEffortBeforeSend(
  projectName: string,
  threadID: string,
  modelID: string,
  effort: string,
): Promise<boolean> {
  if (!threadID) return true
  const contextFingerprint = appContextFingerprint(props.ctx)
  const scopeGeneration = assistantReasoningPreferenceScopeGeneration
  const projectUID = selected.value?.uid ?? ''
  const isCurrentScope = () => scopeGeneration === assistantReasoningPreferenceScopeGeneration &&
    contextFingerprint === appContextFingerprint(props.ctx) &&
    selected.value?.name === projectName &&
    (selected.value?.uid ?? '') === projectUID
  if (!isCurrentScope() || !await ensureAssistantThreadPreferencesHydrated(projectName, threadID) || !isCurrentScope()) return false
  const key = threadReasoningPreferenceKey(threadID, modelID)
  const inFlight = threadReasoningPreferenceSaves.get(threadReasoningPreferenceScopeKey(threadID, projectName))
  if (inFlight) await inFlight
  if (!isCurrentScope()) return false
  const thread = assistantThreads.value.find((candidate) => candidate.id === threadID)
  if (!thread) return false
  if (
    threadReasoningEffort(thread.reasoningEffortByModel, modelID) === effort &&
    !Object.prototype.hasOwnProperty.call(threadReasoningPreferenceDrafts.value, key)
  ) return true
  threadReasoningPreferenceDrafts.value = { ...threadReasoningPreferenceDrafts.value, [key]: effort }
  return persistThreadReasoningEffort(threadID, modelID, effort)
}

function retryAssistantReasoningPreferenceSave() {
  const modelID = selectedLLMModel.value?.id ?? ''
  const threadID = activeAssistantThreadID.value
  if (!threadID || !modelID || assistantReasoningPreferenceError.value && reasoningEffortError(assistantReasoningEffort.value, selectedReasoningEffortOptions.value)) return
  threadReasoningPreferenceDrafts.value = { ...threadReasoningPreferenceDrafts.value, [threadReasoningPreferenceKey(threadID, modelID)]: assistantReasoningEffort.value }
  void persistThreadReasoningEffort(threadID, modelID, assistantReasoningEffort.value)
}

function selectAssistantResponseMode(mode: AssistantResponseMode) {
  assistantIntent.value = mode
  persistCurrentAssistantComposerDraft()
}

function closeAssistantCommandPalette(options: { restoreFocus?: boolean } = {}) {
  assistantComposerRef.value?.closePalette(options.restoreFocus !== false)
}

function updateAssistantComposerParts(parts: ProjectAssistantContentPart[]) {
  assistantComposerParts.value = parts.slice(0, MAX_ASSISTANT_COMPOSER_PARTS)
  persistCurrentAssistantComposerDraft()
}

function updateAssistantComposerAttachmentsPending(pending: boolean) {
  assistantComposerAttachmentsPending.value = pending
}

function updateAssistantComposerSkills(skills: ProjectAssistantSkill[]) {
  selectedTurnSkills.value = skills.slice(0, 8)
  persistCurrentAssistantComposerDraft()
}

function updateAssistantComposerResources(resources: ProjectAssistantContextResource[]) {
  selectedTurnResources.value = resources.slice(0, 8)
  persistCurrentAssistantComposerDraft()
}

function submitAssistantComposer(state?: AssistantComposerState, intent: 'queue' | 'steer' = 'queue') {
  if (state) {
    prompt.value = state.content
    assistantComposerParts.value = state.contentParts as ProjectAssistantContentPart[]
    selectedTurnSkills.value = state.skills.slice(0, 8)
    selectedTurnResources.value = state.contextResources.slice(0, 8)
    assistantComposerAttachmentsPending.value = Boolean(state.attachmentsPending)
  }
  void sendMessage(intent)
}

function assistantActiveRunSubmitIntent(): 'queue' | 'steer' {
  return messageStreaming.value && !assistantQueueingEnabled.value ? 'steer' : 'queue'
}

function clearSelectedTurnAttachments() {
  selectedTurnSkills.value = []
  selectedTurnResources.value = []
  assistantComposerParts.value = []
  assistantComposerAttachmentsPending.value = false
}

function commitAttachments(parts: readonly ProjectAssistantContentPart[], ownerScope: AssistantComposerDraftScope) {
  const receiptIDs = parts.flatMap((part) => part.type === 'attachment' ? [part.attachment.id] : [])
  assistantComposerRef.value?.commitAttachments?.(receiptIDs, assistantComposerDraftStorageKey(ownerScope), ownerScope.project)
}

function currentAssistantComposerDraft(parts: readonly ProjectAssistantContentPart[] = assistantComposerParts.value): AssistantComposerDraft {
  return {
    content: prompt.value,
    contentParts: [...parts],
    skillIDs: selectedTurnSkills.value.map((skill) => skill.id),
    resources: [...selectedTurnResources.value],
    responseMode: assistantIntent.value,
  }
}

function persistCurrentAssistantComposerDraft(parts: readonly ProjectAssistantContentPart[] = assistantComposerParts.value) {
  if (assistantComposerSubmitting.value || queuedAssistantSteeringID.value) return
  writeAssistantComposerDraft(assistantComposerDraftScope(), currentAssistantComposerDraft(parts))
}

function clearStoredAssistantComposerDraft(
  projectName: string,
  threadID: string,
  ctx: RailgridContext | null = props.ctx,
  projectUID = selected.value?.name === projectName ? selected.value?.uid ?? '' : '',
) {
  clearAssistantComposerDraft(assistantComposerDraftScope(projectName, threadID, ctx, projectUID))
}

function hydrateCurrentAssistantComposerDraft() {
  const scope = assistantComposerDraftScope()
  if (!assistantComposerDraftStorageKey(scope)) return
  const draft = readAssistantComposerDraft(scope)
  prompt.value = draft.content
  assistantComposerParts.value = draft.contentParts
  selectedTurnSkills.value = draft.skillIDs.map((id) => assistantSkills.value.find((skill) => skill.id === id) ?? {
    id, name: id, description: '', scope: 'project',
  })
  selectedTurnResources.value = draft.resources
  assistantIntent.value = draft.responseMode
  assistantComposerAttachmentsPending.value = false
  void nextTick(syncDevelopmentPreviewAnnotationPins)
}

function replaceAssistantComposerText(value: string) {
  clearSelectedTurnAttachments()
  prompt.value = value
  assistantComposerParts.value = [{ type: 'text', text: value }]
  persistCurrentAssistantComposerDraft()
}

watch(prompt, () => persistCurrentAssistantComposerDraft())

/**
 * A precise receipt failure means the browser's current structured payload is
 * no longer sendable. The rich composer owns original File objects when the
 * user attached them in this session, so App can refresh those receipts and
 * clear receipt-only candidates while leaving the authored prompt intact.
 * This is a recovery boundary, not an automatic replay: changing content
 * parts after a rejected POST must never create a second accepted turn.
 */
async function recoverUnavailableAssistantAttachmentReceipts(
  projectName: string,
  parts: readonly ProjectAssistantContentPart[],
  isCurrent?: () => boolean,
): Promise<AssistantAttachmentRecoveryResult> {
  const attachmentParts = parts.filter((part): part is Extract<ProjectAssistantContentPart, { type: 'attachment' }> => part.type === 'attachment')
  const empty = (stale = false): AssistantAttachmentRecoveryResult => ({
    recovered: 0,
    removed: 0,
    unresolved: 0,
    candidateCount: 0,
    stale,
  })
  if (!attachmentParts.length) return empty()
  if (isCurrent && !isCurrent()) return empty(true)

  let listed: Awaited<ReturnType<typeof api.listAssistantAttachments>> = []
  try {
    listed = await api.listAssistantAttachments(props.ctx, projectName)
  } catch {
    // The failed start is already precise. If listing is unavailable, treat
    // every receipt in this rejected payload as a recovery candidate; the
    // composer reuses stable client IDs, so a valid draft remains idempotent.
  }
  if (isCurrent && !isCurrent()) return { ...empty(), stale: true }

  const staleParts = attachmentParts.filter((part) => !listed.some((receipt) => assistantAttachmentReceiptsMatch(part.attachment, receipt)))
  if (!staleParts.length) return empty()
  if (isCurrent && !isCurrent()) return { ...empty(), candidateCount: staleParts.length, stale: true }

  const staleIDs = new Set(staleParts.map((part) => part.attachment.id))
  const recover = assistantComposerRef.value?.recoverUnavailableAttachments
  if (recover) {
    let result: AssistantAttachmentRecoveryCounts
    try {
      result = await recover([...staleIDs])
    } catch {
      // Keep the rejected prompt and candidate state visible. The composer
      // owns its retry controls and will expose any upload failure there.
      result = { recovered: 0, removed: 0, unresolved: staleParts.length }
    }
    if (isCurrent && !isCurrent()) return { ...empty(), candidateCount: staleParts.length, stale: true }
    // A host may briefly render a composer that cannot reconcile a hydrated
    // receipt-only chip. Count any unaccounted receipt as unresolved so the
    // caller never silently retries the rejected turn with stale parts.
    const recovered = Math.max(0, result.recovered)
    const removed = Math.max(0, result.removed)
    const unresolved = Math.max(0, result.unresolved, staleParts.length - recovered - removed)
    return { recovered, removed, unresolved, candidateCount: staleParts.length, stale: false }
  } else {
    // Keep a defensive fallback for a host rendering an older composer bundle.
    // It clears only receipts proven stale; no turn replay occurs here.
    const recoveredParts = parts.filter((part) => part.type !== 'attachment' || !staleIDs.has(part.attachment.id))
    assistantComposerParts.value = [...recoveredParts]
    assistantComposerAttachmentsPending.value = false
    persistCurrentAssistantComposerDraft(recoveredParts)
    return { recovered: 0, removed: staleParts.length, unresolved: 0, candidateCount: staleParts.length, stale: false }
  }
}

async function recoverUnavailableAssistantAttachmentSend(
  projectName: string,
  content: string,
  parts: readonly ProjectAssistantContentPart[],
  isCurrent: () => boolean,
): Promise<AssistantAttachmentRecoveryResult> {
  const recovery = await recoverUnavailableAssistantAttachmentReceipts(projectName, parts, isCurrent)
  if (recovery.stale || !isCurrent()) return recovery.stale ? recovery : { ...recovery, stale: true }
  if (recovery.candidateCount === 0) return recovery
  pendingMessageSubmission = null
  prompt.value = content
  if (recovery.recovered > 0 && recovery.removed === 0 && recovery.unresolved === 0) {
    error.value = recovery.recovered === 1
      ? 'The attached file was refreshed. Review it and send again.'
      : 'The attached files were refreshed. Review them and send again.'
  } else if (recovery.recovered > 0) {
    error.value = 'Some attached files were refreshed; reattach unavailable files and send again.'
  } else if (recovery.unresolved > 0 && recovery.removed === 0) {
    error.value = 'Some attached files could not be refreshed. Reattach them and send again.'
  } else {
    error.value = recovery.removed === 1
      ? 'The attached file is no longer available. Reattach it and send again.'
      : 'Some attached files are no longer available. Reattach them and send again.'
  }
  messageStreaming.value = false
  return recovery
}

watch(() => selected.value?.name ?? '', (current, previous) => {
  if (current === previous) return
  closeAssistantCommandPalette({ restoreFocus: false })
})

const activeAssistantComposerDraftScopeKey = computed(() => assistantComposerDraftStorageKey(assistantComposerDraftScope()))

watch(activeAssistantComposerDraftScopeKey, (current, previous) => {
  if (current === previous) return
  if (!shouldHydrateAssistantComposerDraftForThread(
    activeAssistantThreadID.value,
    assistantComposerSubmitting.value,
    activeAssistantSubmissionOwner,
  )) return
  if (current) {
    hydrateCurrentAssistantComposerDraft()
    return
  }
  prompt.value = ''
  clearSelectedTurnAttachments()
  assistantIntent.value = 'default'
}, { flush: 'sync' })

const activeAssistantMessageQueueScopeKey = computed(() => assistantMessageQueueStorageKey(assistantMessageQueueScope()))

function beginAssistantQueueOperation(scope = assistantMessageQueueScope()): AssistantQueueOperationOwner | null {
  const projectName = selected.value?.name ?? ''
  if (!projectName || !activeAssistantThreadID.value) return null
  return {
    generation: ++assistantQueueOperationGeneration,
    projectName,
    projectUID: selected.value?.uid ?? '',
    contextFingerprint: projectContextFingerprint(props.ctx),
    threadRequestSerial: assistantThreadRequestSerial,
    scopeKey: assistantMessageQueueStorageKey(scope),
    scope,
  }
}

function assistantQueueOperationIsCurrent(owner: AssistantQueueOperationOwner): boolean {
  return owner.generation === assistantQueueOperationGeneration &&
    owner.threadRequestSerial === assistantThreadRequestSerial &&
    owner.contextFingerprint === projectContextFingerprint(props.ctx) &&
    selected.value?.name === owner.projectName &&
    (selected.value?.uid ?? '') === owner.projectUID
}

function canRemoveAcceptedQueuedMessage(owner: AssistantQueueOperationOwner): boolean {
  return !(activeAssistantMessageQueueScopeKey.value === owner.scopeKey &&
    owner.contextFingerprint === projectContextFingerprint(props.ctx) &&
    selected.value?.name === owner.projectName &&
    (selected.value?.uid ?? '') !== owner.projectUID)
}

function persistAssistantMessageQueue() {
  writeAssistantMessageQueue(assistantMessageQueueScope(), queuedAssistantMessages.value)
}

function persistAssistantQueueingPreference() {
  writeAssistantQueueingEnabled(assistantMessageQueueScope(), assistantQueueingEnabled.value)
}

function enqueueAssistantMessage(content: string): QueuedAssistantMessage | undefined {
  const normalized = content.trim()
  if (!normalized || !activeAssistantMessageQueueScopeKey.value || queuedAssistantMessages.value.length >= ASSISTANT_MESSAGE_QUEUE_MAX_ITEMS) return undefined
  const message: QueuedAssistantMessage = {
    id: crypto.randomUUID(),
    content: normalized,
    createdAt: new Date().toISOString(),
  }
  queuedAssistantMessages.value = [...queuedAssistantMessages.value, message]
  persistAssistantMessageQueue()
  return message
}

function removeQueuedAssistantMessage(message: QueuedAssistantMessage, scope = assistantMessageQueueScope()) {
  const key = assistantMessageQueueStorageKey(scope)
  const activeScope = key === activeAssistantMessageQueueScopeKey.value
  const current = activeScope ? queuedAssistantMessages.value : readAssistantMessageQueue(scope)
  const next = current.filter((candidate) => candidate.id !== message.id)
  if (activeScope) queuedAssistantMessages.value = next
  writeAssistantMessageQueue(scope, next)
}

function editQueuedAssistantMessage(message: QueuedAssistantMessage, content: string) {
  const normalized = content.trim()
  if (!normalized) return
  queuedAssistantMessages.value = queuedAssistantMessages.value.map((candidate) =>
    candidate.id === message.id ? { ...candidate, content: normalized } : candidate,
  )
  persistAssistantMessageQueue()
}

function toggleAssistantQueueing() {
  assistantQueueingEnabled.value = !assistantQueueingEnabled.value
  persistAssistantQueueingPreference()
}

async function steerQueuedAssistantMessage(message: QueuedAssistantMessage) {
  if (queuedAssistantSteeringID.value || activeAssistantRun?.status !== 'running' || !messageStreaming.value) return
  const scope = assistantMessageQueueScope()
  const owner = beginAssistantQueueOperation(scope)
  if (!owner) return
  const draft = {
    prompt: prompt.value,
    parts: [...assistantComposerParts.value],
    skills: [...selectedTurnSkills.value],
    resources: [...selectedTurnResources.value],
  }
  queuedAssistantSteeringID.value = message.id
  prompt.value = message.content
  clearSelectedTurnAttachments()
  let accepted = false
  try {
    accepted = await sendMessage('steer')
    if (accepted && canRemoveAcceptedQueuedMessage(owner)) removeQueuedAssistantMessage(message, scope)
  } finally {
    if (assistantQueueOperationIsCurrent(owner)) {
      const composerIsEmpty = !prompt.value.trim() && assistantComposerParts.value.length === 0 &&
        selectedTurnSkills.value.length === 0 && selectedTurnResources.value.length === 0
      if (!accepted || composerIsEmpty) {
        prompt.value = draft.prompt
        assistantComposerParts.value = draft.parts
        selectedTurnSkills.value = draft.skills
        selectedTurnResources.value = draft.resources
      }
      queuedAssistantSteeringID.value = ''
    }
  }
}

async function deliverNextQueuedAssistantMessage() {
  if (
    queuedAssistantDeliveryBusy.value ||
    messageStreaming.value ||
    (activeAssistantRun && !assistantRunTerminal(activeAssistantRun.status)) ||
    busy.value ||
    conversationInteractionBusy.value ||
    assistantResumeBusy.value ||
    !selected.value ||
    !activeAssistantThreadID.value ||
    prompt.value.trim() ||
    assistantComposerParts.value.some((part) => part.type !== 'text')
  ) return
  const message = queuedAssistantMessages.value[0]
  if (!message) return
  const scope = assistantMessageQueueScope()
  const owner = beginAssistantQueueOperation(scope)
  if (!owner) return
  queuedAssistantDeliveryBusy.value = true
  prompt.value = message.content
  try {
    const accepted = await sendMessage('queue')
    if (accepted && canRemoveAcceptedQueuedMessage(owner)) removeQueuedAssistantMessage(message, scope)
    else if (assistantQueueOperationIsCurrent(owner)) {
      // A failed automatic delivery is promoted back into the composer. It
      // must no longer remain in the queue or a later retry would send it
      // twice after the user submits the preserved draft.
      if (!prompt.value.trim()) prompt.value = message.content
      removeQueuedAssistantMessage(message, scope)
    }
  } finally {
    if (assistantQueueOperationIsCurrent(owner)) queuedAssistantDeliveryBusy.value = false
  }
}

watch(activeAssistantMessageQueueScopeKey, (current, previous) => {
  if (current === previous) return
  queuedAssistantMessages.value = current ? readAssistantMessageQueue(assistantMessageQueueScope()) : []
  assistantQueueingEnabled.value = current ? readAssistantQueueingEnabled(assistantMessageQueueScope()) : true
}, { immediate: true, flush: 'post' })

watch(
  [messageStreaming, busy, activeAssistantMessageQueueScopeKey, () => queuedAssistantMessages.value.length],
  ([streaming, sending, scopeKey]) => {
    if (!streaming && !sending && scopeKey) void nextTick(deliverNextQueuedAssistantMessage)
  },
  { flush: 'post' },
)

watch(messageStreaming, (streaming) => {
  if (streaming) closeAssistantCommandPalette({ restoreFocus: false })
})

function replaceAssistantThread(thread: ProjectAssistantThread) {
  const index = assistantThreads.value.findIndex((candidate) => candidate.id === thread.id)
  assistantThreads.value = index < 0
    ? [thread, ...assistantThreads.value]
    : assistantThreads.value.map((candidate, candidateIndex) => candidateIndex === index ? thread : candidate)
}

function updateAssistantThreadFromEvent(threadID: string, patch: Partial<ProjectAssistantThread>) {
  if (!threadID) return
  const existing = assistantThreads.value.find((thread) => thread.id === threadID)
  if (!existing) return
  replaceAssistantThread({ ...existing, ...patch })
}

async function selectAssistantThread(threadID: string): Promise<boolean> {
  const projectName = selected.value?.name
  if (!projectName || !threadID || threadNavigationDisabled.value) return false
  if (threadID === activeAssistantThreadID.value) {
    persistAssistantThreadFocus(assistantThreadFocusScope(projectName), threadID)
    setThreadUnread(threadID, false)
    threadRailRef.value?.focusThread?.(threadID)
    return true
  }
  const previousThreadID = activeAssistantThreadID.value
  const requestGuard = beginProjectRequest()
  const assistantThreadLoadSerial = beginAssistantThreadRequest()
  const threadHistoryLatchOwner = beginThreadHistoryLatch()
  selectingThreadID.value = threadID
  threadError.value = null
  try {
    const page = await api.listAssistantThreadItemPage(props.ctx, projectName, threadID)
    if (
      !projectRequestIsCurrent(requestGuard, projectName) ||
      assistantThreadLoadSerial !== assistantThreadRequestSerial ||
      activeAssistantThreadID.value !== previousThreadID
    ) return false
    // Do not strand the UI on a target thread until its history has loaded.
    // Commit the selection only after the request succeeds; a failure keeps
    // the prior thread, conversation, stream, and focus valid.
    resetAssistantStopState()
    assistantRunController.disconnect()
    activeAssistantSubscription?.abort()
    setActiveAssistantRun(null)
    activeAssistantProject = ''
    activeAssistantThreadID.value = threadID
    persistAssistantThreadFocus(assistantThreadFocusScope(projectName), threadID)
    reviewPanelHold.value = null
    commitAssistantThreadItemPage(page)
    synchronizeActiveAssistantThreadSequence(projectName, threadID, maxAssistantThreadSequence(page.items))
    messages.value = projectAssistantThreadItems(page.items, projectName)
    messageStreaming.value = false
    conversationStatus.value = ''
    await recoverAssistantConversation(projectName, requestGuard)
    threadRailRef.value?.focusThread?.(threadID)
    return true
  } catch (e) {
    if (
      projectRequestIsCurrent(requestGuard, projectName) &&
      assistantThreadLoadSerial === assistantThreadRequestSerial &&
      (activeAssistantThreadID.value === threadID || activeAssistantThreadID.value === previousThreadID)
    ) {
      threadError.value = e instanceof Error ? e.message : String(e)
      threadRailRef.value?.focusThread?.(previousThreadID)
    }
    return false
  } finally {
    releaseThreadHistoryLatch(threadHistoryLatchOwner, threadID)
  }
}

async function createAssistantThread() {
  const projectName = selected.value?.name
  if (!projectName || threadNavigationDisabled.value) return
  const assistantThreadLoadSerial = beginAssistantThreadRequest()
  const createIsCurrent = () =>
    appComponentMounted &&
    assistantThreadLoadSerial === assistantThreadRequestSerial &&
    selected.value?.name === projectName
  const threadMutationLatchOwner = beginThreadMutationLatch()
  threadError.value = null
  try {
    const thread = await api.createAssistantThread(props.ctx, projectName)
    if (!createIsCurrent()) return
    resetAssistantStopState()
    assistantRunController.disconnect()
    activeAssistantSubscription?.abort()
    activeAssistantSubscription = null
    messageStreaming.value = false
    conversationStatus.value = ''
    assistantThreads.value = [thread, ...assistantThreads.value]
    activeAssistantThreadID.value = thread.id
    persistAssistantThreadFocus(assistantThreadFocusScope(projectName), thread.id)
    synchronizeActiveAssistantThreadSequence(projectName, thread.id, 1)
    resetAssistantThreadItemWindow()
    messages.value = []
    setActiveAssistantRun(null)
    activeAssistantProject = ''
    assistantRunController.disconnect()
  } catch (e) {
    if (createIsCurrent()) {
      threadError.value = e instanceof Error ? e.message : String(e)
    }
  } finally {
    releaseThreadMutationLatch(threadMutationLatchOwner)
  }
}

function renameAssistantThreadFromRail(threadID: string) {
  beginAssistantThreadTitleRename(threadID)
}

function beginAssistantThreadTitleRename(threadID = activeAssistantThreadID.value) {
  const thread = assistantThreads.value.find((candidate) => candidate.id === threadID)
  if (!thread || threadActionsDisabled.value) return
  editingAssistantThreadID.value = thread.id
  assistantThreadTitleDraft.value = thread.title?.trim() || ''
  threadError.value = null
  editingAssistantThreadTitle.value = true
}

function cancelAssistantThreadTitleRename() {
  editingAssistantThreadTitle.value = false
  editingAssistantThreadID.value = ''
  assistantThreadTitleDraft.value = ''
}

async function renameAssistantThread(threadID: string, title: string) {
  const projectName = selected.value?.name
  const normalizedTitle = title.trim()
  if (!projectName || !threadID || !normalizedTitle || threadActionsDisabled.value) return
  const requestGuard = beginProjectRequest()
  const renameRequestSerial = beginAssistantThreadRequest()
  const renameIsCurrent = () =>
    projectRequestIsCurrent(requestGuard, projectName) &&
    renameRequestSerial === assistantThreadRequestSerial
  const threadMutationLatchOwner = beginThreadMutationLatch()
  threadError.value = null
  try {
    const thread = await api.patchAssistantThread(props.ctx, projectName, threadID, { title: normalizedTitle })
    if (!renameIsCurrent()) return false
    replaceAssistantThread(thread)
    return true
  } catch (e) {
    if (renameIsCurrent()) threadError.value = e instanceof Error ? e.message : String(e)
    return false
  } finally {
    releaseThreadMutationLatch(threadMutationLatchOwner)
  }
}

async function commitAssistantThreadTitleRename(title: string) {
  if (!editingAssistantThreadTitle.value || threadMutationBusy.value) return
  const threadID = editingAssistantThreadID.value
  const thread = assistantThreads.value.find((candidate) => candidate.id === threadID)
  const currentTitle = thread?.title?.trim() || ''
  const normalizedTitle = title.trim()
  if (!thread || !normalizedTitle) return
  if (normalizedTitle === currentTitle) {
    cancelAssistantThreadTitleRename()
    return
  }
  const saved = await renameAssistantThread(threadID, normalizedTitle)
  if (saved && editingAssistantThreadID.value === threadID) cancelAssistantThreadTitleRename()
}

function toggleThreadPin(threadID: string) {
  const projectName = selected.value?.name
  if (!projectName || !assistantThreads.value.some((thread) => thread.id === threadID)) return
  pinnedAssistantThreadIDs.value = toggleAssistantThreadPin(
    assistantThreadFocusStorageKey(assistantThreadFocusScope(projectName)),
    threadID,
    pinnedAssistantThreadIDs.value,
  )
}

function setThreadUnread(threadID: string, unread: boolean) {
  const projectName = selected.value?.name
  const thread = assistantThreads.value.find((candidate) => candidate.id === threadID)
  if (!projectName || !thread) return
  const scopeKey = assistantThreadFocusStorageKey(assistantThreadFocusScope(projectName))
  if (threadID === activeAssistantThreadID.value) {
    markAssistantThreadRead(scopeKey, thread)
    unreadAssistantThreadIDs.value = unreadAssistantThreadIDs.value.filter((candidate) => candidate !== threadID)
    return
  }
  if (unread) {
    markAssistantThreadUnread(scopeKey, thread)
    if (!unreadAssistantThreadIDs.value.includes(threadID)) {
      unreadAssistantThreadIDs.value = [...unreadAssistantThreadIDs.value, threadID]
    }
    return
  }
  markAssistantThreadRead(scopeKey, thread)
  unreadAssistantThreadIDs.value = unreadAssistantThreadIDs.value.filter((candidate) => candidate !== threadID)
}

async function archiveAssistantThread(threadID: string) {
  const projectName = selected.value?.name
  if (!projectName || !threadID || threadActionsDisabled.value || threadActioningID.value) return
  const requestGuard = beginProjectRequest()
  const archiveRequestSerial = beginAssistantThreadRequest()
  const archiveContextFingerprint = requestGuard.contextFingerprint
  const requestIsCurrent = () =>
    projectRequestIsCurrent(requestGuard, projectName) &&
    archiveRequestSerial === assistantThreadRequestSerial
  const contextIsCurrent = () =>
    projectContextFingerprint(props.ctx) === archiveContextFingerprint &&
    selected.value?.name === projectName
  const wasActive = activeAssistantThreadID.value === threadID
  let nextThreadID = ''
  let archiveFailed = false
  const threadMutationLatchOwner = beginThreadMutationLatch(threadID)
  threadError.value = null
  try {
    await api.patchAssistantThread(props.ctx, projectName, threadID, { archived: true })
    if (!requestIsCurrent()) return
    const threadStateScopeKey = assistantThreadFocusStorageKey(assistantThreadFocusScope(projectName))
    // A paginated list is not a snapshot, so the state helpers intentionally
    // retain IDs absent from it. Archive success is the explicit lifecycle
    // event that retires the archived thread's local markers.
    removeAssistantThreadPin(threadStateScopeKey, threadID)
    removeAssistantThreadReadState(threadStateScopeKey, threadID)
    pinnedAssistantThreadIDs.value = pinnedAssistantThreadIDs.value.filter((candidate) => candidate !== threadID)
    unreadAssistantThreadIDs.value = unreadAssistantThreadIDs.value.filter((candidate) => candidate !== threadID)
    const remaining = assistantThreads.value.filter((thread) => thread.id !== threadID)
    assistantThreads.value = remaining
    toast('ok', 'Conversation archived.')
    if (!wasActive) {
      threadRailRef.value?.focusThread?.(activeAssistantThreadID.value)
      return
    }
    nextThreadID = remaining[0]?.id ?? ''
    // Retire the archived conversation before loading or creating its
    // replacement, so a failed replacement cannot leave stale messages under
    // an archived thread ID.
    assistantRunController.disconnect()
    activeAssistantSubscription?.abort()
    activeAssistantSubscription = null
    setActiveAssistantRun(null)
    activeAssistantProject = ''
    activeAssistantThreadID.value = ''
    resetActiveAssistantThreadSequence()
    messageStreaming.value = false
    conversationStatus.value = ''
    reviewPanelHold.value = null
    messages.value = []
  } catch (e) {
    if (requestIsCurrent()) {
      threadError.value = e instanceof Error ? e.message : String(e)
      archiveFailed = true
    }
    return
  } finally {
    releaseThreadMutationLatch(threadMutationLatchOwner)
    if (archiveFailed) threadRailRef.value?.focusThread?.(threadID)
  }
  if (!requestIsCurrent() || !contextIsCurrent()) return
  if (nextThreadID) {
    await selectAssistantThread(nextThreadID)
    if (!contextIsCurrent()) return
    threadRailRef.value?.focusThread?.(nextThreadID)
  } else {
    await createAssistantThread()
    if (contextIsCurrent() && activeAssistantThreadID.value) threadRailRef.value?.focusThread?.(activeAssistantThreadID.value)
  }
}

function assistantRunForMessage(messageID: string): AssistantRun | undefined {
  const message = messages.value.find((candidate) => candidate.id === messageID)
  const assistantMessageID = typeof message?.metadata?.assistantMessageID === 'string'
    ? message.metadata.assistantMessageID
    : ''
  return Object.values(assistantRunRevisions).find((run) =>
    run.activeMessageID === messageID || (!!assistantMessageID && run.activeMessageID === assistantMessageID),
  )
}

function assistantRunErrorForMessage(messageID: string): string {
  return assistantRunForMessage(messageID)?.error?.message?.trim() || ''
}

function assistantSpendCapChangesNoticeForMessage(message: ProjectMessageView): boolean {
  const run = assistantRunForMessage(message.id)
  return shouldShowAssistantSpendCapChangesNotice(run?.error?.errorInfo, message.actionFeed)
}

function canImplementPlan(message: ProjectMessageView): boolean {
  const run = assistantRunForMessage(message.id)
  const lastConversationMessage = conversationMessages.value[conversationMessages.value.length - 1]
  return message.role === 'assistant' &&
    lastConversationMessage?.id === message.id &&
		assistantRunCanImplementPlan(run) &&
    !messageStreaming.value &&
    !busy.value &&
    !assistantResumeBusy.value
}

async function implementPlan(message: ProjectMessageView) {
  if (!canImplementPlan(message)) return
  assistantIntent.value = 'default'
  replaceAssistantComposerText('Implement the plan above.')
  await nextTick()
  await sendMessage()
}

function applyAssistantSnapshot(snapshot: ProjectAssistantSnapshot, projectName = selected.value?.name ?? '', source: 'stream' | 'start' | 'latest' = 'stream', expectedRunID = ''): { accepted: boolean; current: AssistantRun | undefined } {
  const selectedProject = selected.value?.name ?? ''
  const normalized = { ...snapshot, message: normalizeSnapshotMessage(snapshot.message) }
  const previousRun = assistantRunRevisions[normalized.run.id]
  const accepted = acceptScopedConversationSnapshot(selectedProject, activeAssistantProject, activeAssistantRun ?? previousRun, projectName, normalized.run, source, expectedRunID)
  if (!accepted.accepted) return accepted
  const current = mergeConversationSnapshot(
    { messages: messages.value, runs: assistantRunRevisions },
    normalized,
  )
  if (current.messages !== messages.value) messages.value = current.messages.map(toProjectMessageView)
  Object.assign(assistantRunRevisions, current.runs)
  const acceptedTerminal = assistantRunTerminal(normalized.run.status) && (!previousRun || !assistantRunTerminal(previousRun.status) || normalized.run.revision > previousRun.revision)
  const requiresLiveControls = assistantRunRequiresLiveControls(normalized.run)
  setActiveAssistantRun(normalized.run)
  // The canonical turn stream carries no thread.updated event on completion.
  // Keep the rail in sync with the same accepted snapshot as the transcript.
  updateAssistantThreadFromEvent(activeAssistantThreadID.value, {
    status: assistantRunTerminal(normalized.run.status) ? 'idle' : 'active',
  })
  if (!assistantRunTerminal(normalized.run.status) && normalized.run.approvalMode) {
    approvalMode.value = normalized.run.approvalMode
  }
  activeAssistantProject = projectName
  if (requiresLiveControls) assistantRunController.markHealthySnapshot(normalized.run.revision)
  else assistantRunController.disconnect()
  messageStreaming.value = requiresLiveControls
  if (assistantRunTerminal(normalized.run.status) && acceptedTerminal) {
    // Only a run this page saw live counts, so loading history reports nothing.
    if (previousRun && !assistantRunTerminal(previousRun.status)) {
      trackRunFinished(normalized.run.status)
    }
    if (assistantStopRequestedRunID.value === normalized.run.id) assistantStopRequestedRunID.value = ''
    assistantStopError.value = null
    if (reviewPanelHold.value?.runID === normalized.run.id) reviewPanelHold.value = null
    conversationStatus.value = ''
    assistantRunController.disconnect()
    assistantRunOwners.delete(normalized.run.id)
    if (normalized.message.metadata?.previewRefreshNeeded === true) {
      codeExplorerRefreshRevision.value += 1
      void refreshDevelopmentPreviewFrame('Preview refreshed', { refreshProject: true })
    }
  } else if (requiresLiveControls) {
    const status = normalized.message.metadata?.assistantStatus
    conversationStatus.value = typeof status === 'string' ? status : 'Working'
  } else {
    conversationStatus.value = ''
  }
  return accepted
}

function rememberAcceptedAssistantOptimisticMessage(pending: PendingAcceptedAssistantOptimisticMessage) {
  pendingAcceptedAssistantOptimisticMessages.delete(pending.optimisticID)
  pendingAcceptedAssistantOptimisticMessages.set(pending.optimisticID, pending)
  while (pendingAcceptedAssistantOptimisticMessages.size > 32) {
    const oldestID = pendingAcceptedAssistantOptimisticMessages.keys().next().value
    if (!oldestID) break
    pendingAcceptedAssistantOptimisticMessages.delete(oldestID)
  }
}

function clearAcceptedAssistantOptimisticMessage(optimisticID: string) {
  pendingAcceptedAssistantOptimisticMessages.delete(optimisticID)
}

function reconcileAcceptedAssistantOptimisticMessages(
  projectName: string,
  threadID: string,
  items: ProjectAssistantThreadItem[],
  turn: Pick<ProjectAssistantTurn, 'id' | 'clientUserMessageID'> | null | undefined,
) {
  const projectUID = selected.value?.uid ?? ''
  for (const [optimisticID, pending] of pendingAcceptedAssistantOptimisticMessages) {
    if (
      pending.projectName !== projectName ||
      pending.projectUID !== projectUID ||
      pending.threadID !== threadID
    ) continue
    // Steering keeps the original turn ID, so it needs the per-message
    // request receipt. A turn ID alone would match the original user prompt.
    if (pending.steering) {
      if (!items.some((item) =>
        item.type === 'userMessage' &&
        item.turnID === pending.turnID &&
        item.data?.clientUserMessageID === pending.clientRequestID,
      )) continue
      messages.value = messages.value.filter((message) => message.id !== optimisticID)
      pendingAcceptedAssistantOptimisticMessages.delete(optimisticID)
      continue
    }
    // For a normal turn, its server turn ID is exact. If the accepted response
    // omitted it, the active-turn endpoint supplies the request ID that binds
    // the durable user item to this one optimistic row. Never deduplicate by text.
    const matchingTurnID = pending.turnID || (
      turn?.clientUserMessageID === pending.clientRequestID ? turn.id : ''
    )
    if (!matchingTurnID || !items.some((item) => item.type === 'userMessage' && item.turnID === matchingTurnID)) continue
    messages.value = messages.value.filter((message) => message.id !== optimisticID)
    pendingAcceptedAssistantOptimisticMessages.delete(optimisticID)
  }
}

async function recoverAssistantConversation(
  projectName: string,
  requestGuard: ProjectRequestGuard = currentProjectRequestGuard(),
): Promise<{ accepted: boolean; current: AssistantRun | undefined } | undefined> {
  if (!projectRequestIsCurrent(requestGuard, projectName) || !activeAssistantThreadID.value) return undefined
  const threadID = activeAssistantThreadID.value
  const expectedRunID = activeAssistantProject === projectName ? activeAssistantRun?.id ?? '' : ''
  const turn = await api.getActiveAssistantTurn(props.ctx, projectName, threadID)
  if (!projectRequestIsCurrent(requestGuard, projectName) || activeAssistantThreadID.value !== threadID) return undefined
  const page = await api.listAssistantThreadItemPage(props.ctx, projectName, threadID)
  const items = page.items
  if (!projectRequestIsCurrent(requestGuard, projectName) || activeAssistantThreadID.value !== threadID) return undefined
  reconcileAcceptedAssistantOptimisticMessages(projectName, threadID, items, turn)
  synchronizeActiveAssistantThreadSequence(projectName, threadID, maxAssistantThreadSequence(items))
  const viewingOlderHistory = assistantThreadViewingOlderHistory.value
  const keepOlderWindow = viewingOlderHistory && !turn
  const preserveExistingHistory = messages.value.length > 0 && !viewingOlderHistory
  if (!keepOlderWindow) {
    commitAssistantThreadItemPage(page)
    // A run discovered while an older page is mounted moves the conversation
    // back to its live tail. Do not preserve that historical window while
    // materializing the active run or the two disjoint pages become mixed.
    messages.value = projectAssistantThreadItems(items, projectName, (!viewingOlderHistory && Boolean(turn)) || preserveExistingHistory)
  }
  // A 204 means the stream may have missed its terminal event. The durable
  // thread items are authoritative in that case: materialize their terminal
  // owner, then clear every scoped live control so no stale spinner or input
  // panel survives reload/reconnect.
  if (!turn) {
    updateAssistantThreadFromEvent(threadID, { status: 'idle' })
    const materializedRuns = assistantThreadItemsToRuns(items) as Record<string, AssistantRun>
    const priorRunID = activeAssistantRun?.id ?? ''
    const materialized = priorRunID
      ? materializedRuns[priorRunID]
      : Object.values(materializedRuns).sort((left, right) => right.revision - left.revision)[0]
    assistantRunController.disconnect()
    activeAssistantSubscription?.abort()
    activeAssistantSubscription = null
    if (priorRunID) delete pendingAssistantStopRequestIDs[priorRunID]
    if (!priorRunID || assistantStopRequestedRunID.value === priorRunID) assistantStopRequestedRunID.value = ''
    assistantStopError.value = null
    setActiveAssistantRun(null)
    activeAssistantProject = ''
    messageStreaming.value = false
    conversationStatus.value = ''
    reviewPanelHold.value = null
    return { accepted: false, current: materialized }
  }
  const assistantItem = [...items].reverse().find((item) => item.turnID === turn.id && item.type === 'agentMessage' && item.phase !== 'commentary')
  const userItem = [...items].reverse().find((item) => item.turnID === turn.id && item.type === 'userMessage')
  const message = assistantItem
    ? messages.value.find((candidate) => candidate.role === 'assistant' && (
      candidate.id === (assistantItem.assistantMessageID || assistantItem.id) ||
      candidate.metadata?.assistantMessageID === (assistantItem.assistantMessageID || assistantItem.id)
    ))
    : undefined
  if (!assistantItem || !message) return undefined
  const pending = [...items].reverse().find((item) => item.turnID === turn.id && (item.type === 'approval' || item.type === 'input') && item.status === 'in_progress')
  const itemRun = assistantThreadItemToRun(assistantItem)
  const snapshot: ProjectAssistantSnapshot = {
    run: {
      id: turn.id,
      mode: itemRun?.mode ?? turn.mode,
      approvalMode: turn.approvalMode,
      status: pending?.type === 'approval' ? 'pending_permission' : pending?.type === 'input' ? 'pending_input' : itemRun?.status ?? 'running',
      revision: itemRun?.revision ?? Math.max(activeAssistantThreadSequence, 1),
      activeMessageID: itemRun?.activeMessageID ?? assistantItem.id,
      userMessageID: userItem?.id,
      clientRequestID: turn.clientUserMessageID,
      createdAt: turn.createdAt,
      updatedAt: turn.updatedAt,
      error: itemRun?.error ?? (turn.error?.message ? { message: turn.error.message, errorInfo: turn.error.errorInfo } : undefined),
    },
    message,
  }
  const applied = applyAssistantSnapshot(snapshot, projectName, 'latest', expectedRunID)
  if (applied.accepted && assistantRunRequiresLiveControls(applied.current)) {
    startAssistantRunController(applied.current)
  }
  return applied
}

function reloadActiveAssistantConversation() {
  if (projectDetailReplaced.value) return
  const projectName = selected.value?.name
  if (projectName) void recoverAssistantConversation(projectName)
}

function ensureAssistantMessage(projectName: string, assistantMessageID: string, turnID = ''): number {
  const idx = messages.value.findIndex((message) => message.id === assistantMessageID && message.role === 'assistant')
  if (idx !== -1) return idx
  messages.value = [...messages.value, {
    id: assistantMessageID,
    projectID: projectName,
    role: 'assistant',
    content: '',
    metadata: {
      assistantStatus: 'running',
      assistantMessageID,
      ...(turnID ? { assistantTurnID: turnID } : {}),
    },
    createdAt: new Date().toISOString(),
  }]
  return messages.value.length - 1
}

function applyAssistantInterrupt(projectName: string, assistantMessageID: string, interrupt: ProjectAssistantUIInterruptRequest) {
  const idx = ensureAssistantMessage(projectName, assistantMessageID)
  const message = messages.value[idx]
  const next: ProjectMessageView = { ...message }
  if (interrupt.status === 'resolved') {
    if (next.interrupt?.interruptId === interrupt.interruptId) delete next.interrupt
  } else {
    next.interrupt = interrupt
  }
  messages.value[idx] = next
  messages.value = [...messages.value]
}

async function syncDevelopmentPreview() {
	if (messageStreaming.value) return
	const projectName = selected.value?.name
	await syncDevelopmentPreviewForProject(projectName, 'Synced and refreshed preview')
}

async function syncDevelopmentPreviewForProject(projectName: string | undefined, successStatus: string) {
	if (!developmentPreviewComponentMounted || !projectName || developmentSyncBusy.value) return
	developmentSyncBusy.value = true
	developmentSyncStatus.value = null
	developmentSyncError.value = null
	try {
		resetDevelopmentPreviewDocumentState()
		developmentPreviewPendingLoadedStatus.value = successStatus
		await api.syncDevelopment(props.ctx, projectName)
		track('preview_synced')
		const project = await api.getProject(props.ctx, projectName)
		if (!developmentPreviewComponentMounted || selected.value?.name !== projectName) return
		selected.value = project
		if (developmentPreviewNeedsAuthorization.value) {
			await authorizeDevelopmentPreview({ force: true })
		} else {
			await refreshDevelopmentPreviewFrame('')
		}
		developmentSyncStatus.value = developmentPreviewSyncStatus({
			hasPreviewRouteBinding: developmentPreviewNeedsAuthorization.value,
			previewURL: developmentPreviewURL.value,
			readinessMessage: developmentPreviewReadinessMessage.value || '',
			authorizationError: developmentPreviewAuthorizationError.value || '',
			documentState: developmentPreviewDocumentState.value,
		}, successStatus)
	} catch (e) {
		track('preview_sync_failed', { reason: failureReason(e) })
		developmentSyncError.value = e instanceof Error ? e.message : String(e)
	} finally {
		developmentSyncBusy.value = false
	}
}

async function refreshDevelopmentPreviewFrame(status: string, options: { refreshProject?: boolean } = {}) {
  const projectName = selected.value?.name
  if (!developmentPreviewComponentMounted || !projectName) return
  if (options.refreshProject) {
    try {
      if (!await developmentPreviewRefreshController.hydrateProject(projectName)) return
    } catch (e) {
      if (developmentPreviewRefreshController.isCurrent(projectName)) {
        developmentSyncError.value = e instanceof Error ? e.message : String(e)
      }
      return
    }
  }
  if (!developmentPreviewComponentMounted || selected.value?.name !== projectName) return
  if (!developmentBinding.value) {
    await authorizeDevelopmentPreview()
    return
  }
  if (developmentPreviewNeedsAuthorization.value) {
    await authorizeDevelopmentPreview({ force: true })
    if (!developmentPreviewComponentMounted || selected.value?.name !== projectName || developmentPreviewAuthorizationError.value || !developmentPreviewURL.value) return
	} else if (developmentPreviewURL.value) {
		reloadDevelopmentPreviewFrame()
  } else {
    return
  }
  if (status) developmentSyncStatus.value = status
}

async function openDevelopmentPreviewInBrowser() {
  const projectName = selected.value?.name
  if (!projectName || !developmentBinding.value) return
  if (!developmentPreviewNeedsAuthorization.value) return
  track('preview_open_browser')
  await authorizeDevelopmentPreview({ force: true })
  if (
    selected.value?.name !== projectName ||
    developmentPreviewAuthorizationError.value ||
    !developmentPreviewOverrideURL.value
  ) {
    return
  }
  window.open(developmentPreviewOverrideURL.value, '_blank', 'noopener')
}

async function changeDevelopmentPreviewAccess(mode: string) {
  const requested = mode === 'public' ? 'public' : 'private'
  const project = selected.value
  let accessRevision = previewAccessRevision
  if (!project || !developmentPreviewAccessConfigurable.value || requested === developmentPreviewDesiredAccess.value || developmentPreviewAccessBusy.value) return
  if (requested === 'public' && !(await confirmDialog({
    title: 'Make development preview public?',
    message: 'Anyone with the URL will be able to access this mutable app and any data it exposes. This does not grant access to the project or workspace.',
    confirmLabel: 'Make public',
  }))) return
  if (accessRevision !== previewAccessRevision || developmentPreviewAccessBusy.value) return

  developmentPreviewAccessBusy.value = true
  developmentPreviewAccessError.value = null
  developmentPreviewAccessConverged.value = false
  developmentPreviewReadinessMessage.value = 'Updating preview access…'
  try {
    // The preview verb returns the saved policy, and authorization observes
    // when the running preview applies it.
    const state = await api.setPreviewAccess(props.ctx, project.name, requested)
    if (accessRevision !== previewAccessRevision) return
    accessRevision = ++previewAccessRevision
    applyPreviewAccessState(state)
    await authorizeDevelopmentPreview({ force: true })
  } catch (e) {
    if (accessRevision === previewAccessRevision) {
      developmentPreviewAccessConverged.value = true
      developmentPreviewReadinessMessage.value = null
      developmentPreviewAccessError.value = e instanceof Error ? e.message : String(e)
      accessRevision = reconcilePreviewAccessAfterFailure()
    }
  } finally {
    if (accessRevision === previewAccessRevision) developmentPreviewAccessBusy.value = false
  }
}

async function authorizeDevelopmentPreview(options: { force?: boolean; preserveExistingPreview?: boolean } = {}) {
  if (!developmentPreviewComponentMounted) return
  const projectName = selected.value?.name
  const rawURL = developmentPreviewRawURL.value
  if (!projectName || !developmentPreviewNeedsAuthorization.value) {
    developmentPreviewRefreshController.invalidate()
    developmentPreviewAuthorizationSerial += 1
    developmentPreviewAuthorizing.value = false
    developmentPreviewAuthorizationError.value = null
    developmentPreviewReadinessMessage.value = null
    developmentPreviewOverrideURL.value = null
    developmentPreviewAuthorizationKey.value = ''
    developmentPreviewAccessModesFromAuthorization.value = []
    developmentPreviewAccessConverged.value = true
    clearDevelopmentPreviewAuthorizationRetry()
	resetDevelopmentPreviewDocumentState()
    return
  }
  const key = developmentPreviewKey(projectName, rawURL)
	if (!options.force && !options.preserveExistingPreview && developmentPreviewOverrideURL.value && developmentPreviewAuthorizationKey.value === key) return

  await developmentPreviewRefreshController.authorize(
    projectName,
    key,
	() => authorizeDevelopmentPreviewRequest(projectName, key, options.preserveExistingPreview === true),
  )
}

async function authorizeDevelopmentPreviewRequest(projectName: string, key: string, preserveExistingPreview = false) {
  clearDevelopmentPreviewAuthorizationRetry()
  const serial = ++developmentPreviewAuthorizationSerial
  const accessRevision = previewAccessRevision
  const accessAtStart = previewAccess.value
  developmentPreviewAuthorizing.value = true
  developmentPreviewAuthorizationError.value = null
  try {
    const result = await api.authorizeDevelopmentPreview(props.ctx, projectName)
    if (serial !== developmentPreviewAuthorizationSerial || accessRevision !== previewAccessRevision || selected.value?.name !== projectName) return
    if (preserveExistingPreview && developmentPreviewFrameRevealedUnverified.value) return
    const authorization = projectDevelopmentPreviewAuthorization(result)
    developmentPreviewAccessModesFromAuthorization.value = authorization.previewAccessModes
    if (!previewAccess.value?.supported) developmentPreviewAccessConverged.value = authorization.accessConverged
    let accessConflict = false
    if (authorization.desiredAccess && authorization.observedAccess) {
      const mode = authorization.desiredAccess
      const converged = authorization.accessConverged && authorization.observedAccess === mode
      const access = previewAccess.value
      accessConflict = !!access?.supported && access !== accessAtStart &&
        (mode !== developmentPreviewDesiredAccess.value || converged !== access.converged)
      if (accessConflict) {
        previewAccessUnverified.value = true
      } else {
        developmentPreviewAuthorizedPolicy.value = { mode, converged }
        previewAccessUnverified.value = false
        if (access?.supported) applyPreviewAccessState({ ...access, mode: mode === 'public' ? 'public' : 'restricted', converged })
      }
    }
    if (!authorization.ready) {
      if (oncePerKey(previewTelemetrySeen, `waiting:${projectName}`)) track('preview_waiting')
	  if (!preserveExistingPreview) developmentPreviewOverrideURL.value = null
      developmentPreviewAuthorizationKey.value = key
      developmentPreviewReadinessMessage.value = authorization.message || 'Preview is getting ready. The development instance is not serving traffic yet.'
	  developmentPreviewDocumentState.value = 'connecting'
	  scheduleDevelopmentPreviewAuthorizationRetry(projectName, key, preserveExistingPreview)
      return
    }
    const previewURL = authorization.previewURL
    if (!previewURL) throw new Error('development preview authorization returned no preview URL')
    applyDevelopmentPreviewAuthorization(projectName, authorization)
    if (accessConflict) scheduleDevelopmentPreviewAuthorizationRetry(projectName, key, true)
  } catch (e) {
    if (serial !== developmentPreviewAuthorizationSerial || accessRevision !== previewAccessRevision || selected.value?.name !== projectName) return
	if (!preserveExistingPreview) developmentPreviewOverrideURL.value = null
    developmentPreviewAuthorizationKey.value = key
    developmentPreviewReadinessMessage.value = null
    clearDevelopmentPreviewAuthorizationRetry()
    if (oncePerKey(previewTelemetrySeen, `failed:authorize:${projectName}`)) {
      track('preview_failed', { stage: 'authorize', reason: failureReason(e) })
    }
    developmentPreviewAuthorizationError.value = e instanceof Error ? e.message : String(e)
    if (developmentPreviewAuthorizationRetryable(e)) {
	  scheduleDevelopmentPreviewAuthorizationRetry(projectName, key, preserveExistingPreview)
    }
  } finally {
    if (serial === developmentPreviewAuthorizationSerial) developmentPreviewAuthorizing.value = false
  }
}

function applyDevelopmentPreviewAuthorization(projectName: string, authorization: ProjectDevelopmentPreviewAuthorization) {
  const key = developmentPreviewKey(projectName, developmentPreviewRawURL.value)
  developmentPreviewOverrideURL.value = authorization.previewURL
  developmentPreviewAuthorizationKey.value = key
  developmentPreviewReadinessMessage.value = null
  clearDevelopmentPreviewAuthorizationRetry()
	developmentPreviewDocumentState.value = 'connecting'
	developmentPreviewRecoveryError.value = null
	reloadDevelopmentPreviewFrame()
}

function scheduleDevelopmentPreviewAuthorizationRetry(projectName: string, key: string, preserveExistingPreview = false) {
  clearDevelopmentPreviewAuthorizationRetry()
  developmentPreviewAuthorizationRetryTimer = window.setTimeout(() => {
    developmentPreviewAuthorizationRetryTimer = undefined
    if (!developmentPreviewComponentMounted || selected.value?.name !== projectName || developmentPreviewAuthorizationKey.value !== key) return
	void authorizeDevelopmentPreview({ force: preserveExistingPreview, preserveExistingPreview })
  }, DEVELOPMENT_PREVIEW_AUTH_RETRY_MS)
}

function developmentPreviewKey(projectName: string, rawURL: string): string {
  return [projectName, rawURL, props.ctx?.tenant ?? '', props.ctx?.subPath ?? '', props.ctx?.token ? 'token' : '', previewAccessRevision].join('\u001f')
}

function projectDevelopmentPreviewURL(result: unknown): string {
  if (!result || typeof result !== 'object') return ''
  const directPreviewURL = (result as { previewURL?: unknown }).previewURL
  if (typeof directPreviewURL === 'string') return directPreviewURL
  const body = 'result' in result ? (result as { result?: unknown }).result : result
  if (!body || typeof body !== 'object') return ''
  const previewURL = (body as { previewURL?: unknown }).previewURL
  return typeof previewURL === 'string' ? previewURL : ''
}

function projectDevelopmentPreviewAuthorization(result: unknown): ProjectDevelopmentPreviewAuthorization {
  if (!result || typeof result !== 'object') return { ready: false, previewURL: '', message: '', reason: '', desiredAccess: '', observedAccess: '', accessConverged: true, previewAccessModes: [] }
  const previewURL = projectDevelopmentPreviewURL(result)
  const ready = typeof (result as { ready?: unknown }).ready === 'boolean'
    ? Boolean((result as { ready?: unknown }).ready)
    : previewURL !== ''
  return {
    ready,
    previewURL,
    message: projectDevelopmentPreviewString(result, 'message'),
    reason: projectDevelopmentPreviewString(result, 'reason'),
    desiredAccess: projectDevelopmentPreviewAccess(result, 'desiredAccess'),
    observedAccess: projectDevelopmentPreviewAccess(result, 'observedAccess'),
    accessConverged: typeof (result as { accessConverged?: unknown }).accessConverged === 'boolean'
      ? Boolean((result as { accessConverged?: unknown }).accessConverged)
      : true,
    previewAccessModes: projectDevelopmentPreviewAccessModes(result),
  }
}

function projectDevelopmentPreviewAccess(result: unknown, key: 'desiredAccess' | 'observedAccess'): 'private' | 'public' | '' {
  if (!result || typeof result !== 'object') return ''
  const value = (result as Record<string, unknown>)[key]
  return value === 'private' || value === 'public' ? value : ''
}

function projectDevelopmentPreviewAccessModes(result: unknown): Array<'private' | 'public'> {
  if (!result || typeof result !== 'object') return []
  const target = (result as { target?: unknown }).target
  if (!target || typeof target !== 'object') return []
  const modes = (target as { previewAccessModes?: unknown }).previewAccessModes
  if (!Array.isArray(modes)) return []
  return modes.filter((mode): mode is 'private' | 'public' => mode === 'private' || mode === 'public')
}

function projectBindingPreviewURL(binding: ProjectProviderBinding | null | undefined): string {
  if (!binding) return ''
  return binding.previewURL || binding.outputs?.previewURL || binding.url || binding.outputs?.url || ''
}

function projectDevelopmentPreviewString(result: unknown, key: 'message' | 'reason'): string {
  if (!result || typeof result !== 'object') return ''
  const direct = (result as Record<string, unknown>)[key]
  if (typeof direct === 'string') return direct
  const body = 'result' in result ? (result as { result?: unknown }).result : null
  if (!body || typeof body !== 'object') return ''
  const value = (body as Record<string, unknown>)[key]
  return typeof value === 'string' ? value : ''
}

function handleDevelopmentPreviewFrameLoad(event: Event) {
  const projectName = selected.value?.name
	const frame = developmentPreviewFrameRef.value
	if (projectName && frame && event.currentTarget === frame) {
		developmentPreviewFrameLoaded.value = true
		// A cross-origin app can omit the optional bridge. A readable hub
		// interstitial must stay hidden while its automatic sign-in completes.
		const location = frame.contentDocument?.location
		developmentPreviewCanRevealUnverified.value = !location || (
			location.origin === new URL(frame.src).origin &&
			!/^\/(?:ui\/(?:login|auth)|auth\/apps)(?:\/|$)/.test(location.pathname)
		)
		clearDevelopmentPreviewAnnotationHover()
		developmentPreviewDocumentState.value = 'connecting'
		void previewBridgeController.connect(projectName)
	}
}

function revealDevelopmentPreviewFrame() {
  const frame = developmentPreviewFrameRef.value
  if (!frame || !developmentPreviewFrameLoaded.value || developmentPreviewFrameVisible.value) return
  const restoreFocus = developmentPreviewRecoveryPanel.value?.contains(document.activeElement)
  developmentPreviewFrameVisible.value = true
  const readyProject = selected.value?.name
  if (readyProject && oncePerKey(previewTelemetrySeen, `ready:${readyProject}`)) {
    track('preview_ready', { verified: developmentPreviewDocumentState.value === 'connected' ? 'yes' : 'no' })
  }
  if (restoreFocus) {
    void nextTick(() => {
      if (developmentPreviewFrameRef.value === frame && document.activeElement === document.body) frame.focus()
    })
  }
}

function showUnverifiedDevelopmentPreview() {
  // Automatic recovery must leave an interactive sign-in or unverified app open.
  developmentPreviewFrameRevealedUnverified.value = true
  clearDevelopmentPreviewRecovery()
  revealDevelopmentPreviewFrame()
}

// The control that started annotation. Escape in the picker ends it inside
// the preview frame, so focus goes back here rather than staying in the page.
let developmentPreviewAnnotationReturnFocus: HTMLElement | null = null

function handleDevelopmentPreviewAnnotationMode(active: boolean) {
  developmentPreviewAnnotationMode.value = active && developmentPreviewCanAnnotate.value
  if (!active) {
    developmentPreviewAnnotationDraft.value = null
    restoreDevelopmentPreviewAnnotationFocus()
  }
}

function restoreDevelopmentPreviewAnnotationFocus() {
  const trigger = developmentPreviewAnnotationReturnFocus
  developmentPreviewAnnotationReturnFocus = null
  // Only reclaim focus the preview still holds; never take it from elsewhere.
  if (trigger?.isConnected && document.activeElement === developmentPreviewFrameRef.value) trigger.focus()
}

function clearDevelopmentPreviewAnnotationHover(id?: string) {
  if (!id || developmentPreviewAnnotationHover.value?.id === id) {
    developmentPreviewAnnotationHover.value = null
  }
}

function handleDevelopmentPreviewAnnotationPinHover(hover: PreviewBridgeAnnotationPinHover) {
  if (!hover.active) {
    clearDevelopmentPreviewAnnotationHover(hover.id)
    return
  }
  const pagePath = developmentPreviewAnnotationPagePath.value
  if (developmentPreviewDocumentState.value !== 'connected' || !pagePath || hover.pagePath !== pagePath) {
    clearDevelopmentPreviewAnnotationHover()
    return
  }
  const annotation = developmentPreviewAnnotations.value.find((candidate) => (
    candidate.id === hover.id && !candidate.stale && candidate.pagePath === pagePath
  ))
  if (!annotation) {
    clearDevelopmentPreviewAnnotationHover()
    return
  }
  developmentPreviewAnnotationHover.value = hover
}

function toggleDevelopmentPreviewAnnotation() {
  if (!developmentPreviewCanAnnotate.value) return
  if (developmentPreviewAnnotationMode.value) {
    previewBridgeController.stopAnnotationMode()
    return
  }
  const trigger = document.activeElement instanceof HTMLElement ? document.activeElement : null
  if (!previewBridgeController.startAnnotationMode()) return
  developmentPreviewAnnotationReturnFocus = trigger
  // The picker is driven by keys sent to the preview frame. A cross-origin
  // frame cannot reliably take focus itself, so the user's action moves it.
  developmentPreviewFrameRef.value?.focus()
}

function handleDevelopmentPreviewDocument(documentID: string, pagePath: string) {
  const next = documentID.trim()
  const nextPagePath = pagePath.trim()
  if (!next || !nextPagePath) {
    clearDevelopmentPreviewAnnotationHover()
    return
  }
  if (next === developmentPreviewAnnotationDocumentID.value && nextPagePath === developmentPreviewAnnotationPagePath.value) return
  clearDevelopmentPreviewAnnotationHover()
  developmentPreviewAnnotationDocumentID.value = next
  developmentPreviewAnnotationPagePath.value = nextPagePath
  developmentPreviewAnnotationPinResolution.value = {}
  developmentPreviewAnnotationMode.value = false
  developmentPreviewAnnotationDraft.value = null
  // The bridge generation remains immutable for authorization and provenance.
  // Route-bound pins are re-resolved in each authenticated document so normal
  // multi-page preview navigation can hide them off-route and restore them
  // when the user returns.
}

function handleDevelopmentPreviewAnnotationPinsRendered(documentID: string, pagePath: string, states: PreviewBridgeAnnotationPinRenderState[]) {
  if (documentID !== developmentPreviewAnnotationDocumentID.value) return
  if (pagePath !== developmentPreviewAnnotationPagePath.value) {
    developmentPreviewAnnotationPagePath.value = pagePath
  }
  developmentPreviewAnnotationPinResolution.value = Object.fromEntries(states.map((state) => [state.id, state.resolved]))
}

function handleDevelopmentPreviewAnnotation(selection: PreviewBridgeAnnotationSelection) {
  if (!developmentPreviewCanAnnotate.value || !selected.value) return
  if (!selection.documentID || selection.documentID !== developmentPreviewAnnotationDocumentID.value) return
  developmentPreviewAnnotationDraft.value = {
    documentID: selection.documentID,
    pagePath: selection.pagePath,
    viewport: selection.viewport,
    target: selection.target,
    anchor: selection.anchor,
    anchorRect: selection.anchor && selection.target.rect ? {
      x: selection.target.rect.x + selection.target.rect.width * selection.anchor.x,
      y: selection.target.rect.y + selection.target.rect.height * selection.anchor.y,
      width: 0,
      height: 0,
    } : undefined,
    comment: '',
  }
  void nextTick(() => developmentPreviewAnnotationInputRef.value?.focus())
}

function handleDevelopmentPreviewAnnotationPinSelect(selection: PreviewBridgeAnnotationPinSelection) {
  if (!developmentPreviewAnnotationMode.value || !developmentPreviewCanAnnotate.value) return
  if (selection.pagePath !== developmentPreviewAnnotationPagePath.value) return
  const annotation = developmentPreviewAnnotations.value.find((candidate) => (
    candidate.id === selection.id && !candidate.stale && candidate.pagePath === selection.pagePath
  ))
  if (!annotation) return
  clearDevelopmentPreviewAnnotationHover(annotation.id)
  developmentPreviewAnnotationDraft.value = {
    annotationID: annotation.id,
    documentID: annotation.documentID,
    pagePath: annotation.pagePath,
    viewport: selection.viewport,
    target: annotation.target,
    anchor: annotation.anchor,
    anchorRect: selection.rect,
    comment: annotation.comment,
  }
  void nextTick(() => {
    developmentPreviewAnnotationInputRef.value?.focus()
    developmentPreviewAnnotationInputRef.value?.select()
  })
}

function annotationPartID(): string {
  try {
    if (typeof crypto?.randomUUID === 'function') return crypto.randomUUID()
  } catch {}
  return `annotation-${Date.now()}-${Math.random().toString(16).slice(2)}`
}

function syncDevelopmentPreviewAnnotationPins() {
  const documentID = developmentPreviewAnnotationDocumentID.value
  const pins: ProjectAssistantAnnotationPin[] = developmentPreviewAnnotations.value
    .filter((annotation) => annotation.target.rect && documentID)
    .map((annotation) => ({
      id: annotation.id,
      number: annotation.number,
      documentID,
      pagePath: annotation.pagePath,
      boundingRect: annotation.target.rect!,
      target: annotation.target,
      anchor: annotation.anchor,
    }))
  if (developmentPreviewAnnotationHover.value && !pins.some((pin) => pin.id === developmentPreviewAnnotationHover.value?.id)) {
    clearDevelopmentPreviewAnnotationHover()
  }
  previewBridgeController.setAnnotationPins(pins)
}

function commitDevelopmentPreviewAnnotation() {
  const draft = developmentPreviewAnnotationDraft.value
  const comment = draft?.comment.trim() || ''
  if (!draft || !comment || !developmentPreviewCanAnnotate.value) return
  track('preview_annotation_added')
  const annotation: ProjectAssistantAnnotation = {
    id: draft.annotationID || annotationPartID(),
    comment,
    documentID: draft.documentID,
    pagePath: draft.pagePath,
    viewport: draft.viewport,
    target: draft.target,
    ...(draft.anchor ? { anchor: draft.anchor } : {}),
  }
  if (!draft.annotationID && assistantComposerParts.value.length >= MAX_ASSISTANT_COMPOSER_PARTS) return
  const [validatedPart] = projectAssistantComposerParts([{ type: 'annotation', annotation }])
  if (!validatedPart || validatedPart.type !== 'annotation') return
  assistantComposerParts.value = draft.annotationID
    ? updateAssistantComposerAnnotation(assistantComposerParts.value, validatedPart.annotation) as ProjectAssistantContentPart[]
    : [...assistantComposerParts.value, validatedPart]
  persistCurrentAssistantComposerDraft()
  developmentPreviewAnnotationDraft.value = null
  // The controller retains this desired state and replays it if the bridge is
  // reconnecting. Sync directly as well as through the watcher so confirming
  // an annotation cannot leave only the transient selection overlay visible.
  syncDevelopmentPreviewAnnotationPins()
  void nextTick(() => {
    assistantComposerRef.value?.focus()
  })
}

function deleteDevelopmentPreviewAnnotation() {
  const annotationID = developmentPreviewAnnotationDraft.value?.annotationID
  if (!annotationID) return
  assistantComposerParts.value = removeAssistantComposerAnnotation(assistantComposerParts.value, annotationID) as ProjectAssistantContentPart[]
  persistCurrentAssistantComposerDraft()
  clearDevelopmentPreviewAnnotationHover(annotationID)
  developmentPreviewAnnotationDraft.value = null
  syncDevelopmentPreviewAnnotationPins()
  void nextTick(() => assistantComposerRef.value?.focus())
}

function cancelDevelopmentPreviewAnnotation() {
  developmentPreviewAnnotationDraft.value = null
  developmentPreviewAnnotationInputRef.value?.blur()
}

function handleDevelopmentPreviewBridgeState(state: PreviewBridgeConnectionState) {
	if (state === 'connected' && !developmentPreviewFrameLoaded.value) return
	developmentPreviewDocumentState.value = state
	if (state !== 'connected') {
		clearDevelopmentPreviewAnnotationHover()
		developmentPreviewAnnotationMode.value = false
		developmentPreviewAnnotationDraft.value = null
	}
	if (state === 'connected') {
		revealDevelopmentPreviewFrame()
		developmentPreviewFrameRevealedUnverified.value = false
		clearDevelopmentPreviewRecovery()
		developmentPreviewRecoveryAttempt.value = 0
		developmentPreviewRecoveryReloadAttempted.value = false
		developmentPreviewRecoveryError.value = null
		if (developmentPreviewPendingLoadedStatus.value) {
			developmentSyncStatus.value = developmentPreviewPendingLoadedStatus.value
			developmentPreviewPendingLoadedStatus.value = null
		}
		return
	}
	const revealWithoutBridge = state === 'unavailable' && !developmentPreviewFrameVisible.value && developmentPreviewCanRevealUnverified.value
	if (revealWithoutBridge) showUnverifiedDevelopmentPreview()
	if ((state === 'disabled' || revealWithoutBridge) && developmentPreviewPendingLoadedStatus.value) {
		developmentSyncStatus.value = 'Synced project files. Preview loaded; document verification is unavailable.'
		developmentPreviewPendingLoadedStatus.value = null
		return
	}
	if (state === 'unavailable' && !revealWithoutBridge) scheduleDevelopmentPreviewRecovery()
}

function scheduleDevelopmentPreviewRecovery() {
	if (!developmentPreviewComponentMounted || !developmentPreviewNeedsAuthorization.value || !developmentPreviewURL.value || developmentPreviewRecoveryTimer !== undefined || developmentPreviewFrameRevealedUnverified.value) return
	const attempt = developmentPreviewRecoveryAttempt.value
	const projectName = selected.value?.name
	if (!projectName) return
	const action = developmentPreviewRecoveryAction(attempt, developmentPreviewRecoveryReloadAttempted.value)
	if (action.kind === 'reload') {
		developmentPreviewRecoveryReloadAttempted.value = true
		developmentPreviewRecoveryAttempt.value = 0
		void recoverDevelopmentPreviewDocument(projectName)
		return
	}
	if (action.kind === 'background') {
		if (!developmentPreviewFrameLoaded.value && oncePerKey(previewTelemetrySeen, `failed:document:${projectName}`)) {
			track('preview_failed', { stage: 'document', reason: 'error' })
		}
		developmentPreviewRecoveryError.value = developmentPreviewFrameLoaded.value
			? 'Preview loaded, but annotations are reconnecting.'
			: 'The preview document did not finish loading. The development runtime may still be starting.'
	} else {
		developmentPreviewRecoveryAttempt.value = attempt + 1
	}
	developmentPreviewRecoveryTimer = window.setTimeout(() => {
		developmentPreviewRecoveryTimer = undefined
		if (!developmentPreviewComponentMounted || selected.value?.name !== projectName) return
		if (action.kind === 'background') {
			// A browser error document never repairs itself. Re-resolve readiness
			// and replace the iframe after the public edge recovers; merely probing
			// the bridge would leave ERR_CONNECTION_REFUSED mounted forever.
			void recoverDevelopmentPreviewDocument(projectName)
			return
		}
		void previewBridgeController.reconnect()
	}, action.delayMS)
}

async function recoverDevelopmentPreviewDocument(projectName: string) {
	if (!developmentPreviewComponentMounted || selected.value?.name !== projectName) return
	developmentPreviewRecoveryError.value = null
	await authorizeDevelopmentPreview({ force: true, preserveExistingPreview: true })
}

function retryDevelopmentPreview() {
	clearDevelopmentPreviewRecovery()
	developmentPreviewRecoveryAttempt.value = 0
	developmentPreviewRecoveryReloadAttempted.value = true
	developmentPreviewRecoveryError.value = null
	developmentPreviewDocumentState.value = 'connecting'
	const projectName = selected.value?.name
	if (projectName) void recoverDevelopmentPreviewDocument(projectName)
}

function handleDevelopmentPreviewVisibilityChange() {
  if (document.visibilityState === 'visible') handleDevelopmentPreviewAuthorizationWake()
}

function handleDevelopmentPreviewAuthorizationWake() {
  refreshDevelopmentPreviewAuthorizationIfNeeded()
}

function refreshDevelopmentPreviewAuthorizationIfNeeded() {
  const projectName = selected.value?.name
  if (!projectName || developmentPreviewFrameRevealedUnverified.value || !developmentPreviewShouldRefreshOnWake({
    needsAuthorization: developmentPreviewNeedsAuthorization.value,
    authorizing: developmentPreviewAuthorizing.value,
    previewURL: developmentPreviewURL.value,
    authorizationError: developmentPreviewAuthorizationError.value || '',
    documentState: developmentPreviewDocumentState.value,
    recoveryExhausted: !!developmentPreviewRecoveryError.value,
  })) return
  clearDevelopmentPreviewRecovery()
  if (developmentPreviewURL.value && !developmentPreviewAuthorizationError.value) {
    if (developmentPreviewDocumentState.value === 'unavailable' || developmentPreviewRecoveryError.value) {
      void recoverDevelopmentPreviewDocument(projectName)
      return
    }
    void previewBridgeController.reconnect()
    return
  }
  void authorizeDevelopmentPreview({ force: true })
}

function developmentPreviewAuthorizationRetryable(error: unknown): boolean {
  return !(error instanceof ProjectAPIRequestError) || error.status === 408 || error.status === 429 || error.status >= 500
}

function openShareDialog(event?: Event) {
  if (!selected.value?.name) return
  shareDialogReturnFocus = event?.currentTarget instanceof HTMLElement
    ? event.currentTarget
    : document.activeElement instanceof HTMLElement
      ? document.activeElement
      : shareButtonRef.value
  shareDialogOpen.value = true
  track('share_opened')
}

function restoreShareDialogFocus() {
  const target = shareDialogReturnFocus
  shareDialogReturnFocus = null
  void nextTick(() => {
    if (target?.isConnected && !target.hasAttribute('disabled')) target.focus()
    else shareButtonRef.value?.focus()
  })
}

function restoreShareModeFromPublication() {
  shareMode.value = publishing.value?.published && publishing.value.publication?.mode === 'public'
    ? 'public'
    : 'restricted'
}

function closeShareDialog() {
  if (publishingActionBusy.value || developmentPreviewAccessBusy.value) return
  restoreShareModeFromPublication()
  shareDialogOpen.value = false
  restoreShareDialogFocus()
  if (!publishingInWorkbench.value) {
    clearPromotionPoll()
    clearPublishingPoll()
  }
}

function openPublishingFromShare() {
  if (publishingActionBusy.value || developmentPreviewAccessBusy.value) return
  // Publishing is another Share exit path. Treat an edited access
  // mode as a draft here too, so navigating away cannot leak it into the next
  // publish action.
  restoreShareModeFromPublication()
  shareDialogOpen.value = false
  shareDialogReturnFocus = null
  openBuiltInWorkbenchTab('publishing')
  void nextTick(() => publishingPaneRef.value?.$el?.focus())
}

function workbenchPersistenceContext() {
  return {
    tenant: props.ctx?.tenant,
    orgUUID: props.ctx?.orgUUID,
    workspaceUUID: props.ctx?.workspaceUUID,
    userSub: props.ctx?.user?.userId || props.ctx?.user?.sub || props.ctx?.user?.email,
  }
}

function workbenchPersistenceScope(project: string): WorkbenchPersistenceScope {
  return { ...workbenchPersistenceContext(), project }
}

function providerCatalogMatchesCurrentContext(): boolean {
  const currentContextKey = workbenchCatalogContextFingerprint(workbenchPersistenceContext())
  return providerCatalogLoaded.value && providerCatalogContextKey.value === currentContextKey
}

function invalidateWorkbenchHydration() {
  workbenchHydrationScopeKey = null
  workbenchHydrationProject = ''
  workbenchHydrated = false
  workbench.value = createDefaultWorkbenchState()
}

/**
 * Restore a project's stable layout only after the routed project is known.
 * During a catalog outage provider identities remain as inert placeholders;
 * the successful catalog pass below supplies canonical metadata and pruning.
 */
function hydrateWorkbenchForProject(projectName: string) {
  const scope = workbenchPersistenceScope(projectName)
  const scopeKey = workbenchPersistenceStorageKey(scope)
  workbenchHydrated = false
  workbenchHydrationProject = projectName
  workbenchHydrationScopeKey = scopeKey
  const persisted = readWorkbenchPersistence(scope)
  const catalogTools = providerCatalogMatchesCurrentContext() ? providerTools.value : []
  workbench.value = restoreWorkbenchState(persisted, catalogTools)
  workbenchHydrated = true
  if (providerCatalogMatchesCurrentContext()) reconcileCurrentWorkbenchProviders()
}

/** Creation and landing flows intentionally start from the canonical default. */
function initializeWorkbenchForNewProject(projectName: string) {
  workbenchHydrated = false
  workbenchHydrationProject = projectName
  workbenchHydrationScopeKey = workbenchPersistenceStorageKey(workbenchPersistenceScope(projectName))
  workbench.value = createDefaultWorkbenchState()
  workbenchHydrated = true
}

function reconcileCurrentWorkbenchProviders() {
  if (!selected.value?.name || !workbenchHydrated || workbenchHydrationProject !== selected.value.name) return
  if (!providerCatalogMatchesCurrentContext()) return
  workbench.value = reconcileWorkbenchProviderTabs(workbench.value, providerTools.value)
  remountActiveProviderToolAfterReconciliation()
}

function remountActiveProviderToolAfterReconciliation() {
  if (activeWorkbenchTab.value?.kind !== 'provider') return
  toolLoadSerial += 1
  void nextTick(() => {
    if (activeWorkbenchTab.value?.kind === 'provider') void mountActiveProviderTool()
  })
}

function resetWorkbench() {
  invalidateWorkbenchHydration()
}

function revealWorkbenchPane() {
  if (workbenchVisible.value) return
  workbenchVisible.value = true
  writeWorkbenchVisibility(true)
  if (isMobileWorkbenchLayout()) void nextTick(() => mobileWorkbenchBackRef.value?.focus())
}

function isMobileWorkbenchLayout(): boolean {
  return typeof window !== 'undefined' && window.matchMedia('(max-width: 767px)').matches
}

function toggleWorkbenchPane(event?: MouseEvent) {
  const clickedTrigger = event?.currentTarget instanceof HTMLElement
    ? event.currentTarget
    : workbenchToggleRef.value
  const nextVisible = !workbenchVisible.value
  const returnTrigger = clickedTrigger === mobileWorkbenchBackRef.value ? workbenchToggleRef.value : clickedTrigger
  if (!nextVisible) stopResize()
  workbenchVisible.value = nextVisible
  writeWorkbenchVisibility(nextVisible)
  void nextTick(() => {
    const target = nextVisible && isMobileWorkbenchLayout() ? mobileWorkbenchBackRef.value : returnTrigger
    if (target?.isConnected && !target.hasAttribute('disabled')) target.focus()
  })
}

function openBuiltInWorkbenchTab(kind: WorkbenchBuiltInTab) {
  revealWorkbenchPane()
  trackWorkbenchTab(kind)
  workbench.value = openWorkbenchBuiltInTab(workbench.value, kind)
}

function toggleThreadPanel(event?: MouseEvent) {
  const returnFocus = event?.currentTarget instanceof HTMLElement ? event.currentTarget : null
  threadRailRef.value?.toggle?.(returnFocus)
}

function closeThreadPanel() {
  threadRailRef.value?.close?.()
}

function previewThreadPanel() {
  threadRailRef.value?.previewEnter?.()
}

function closeThreadPanelPreview() {
  threadRailRef.value?.previewLeave?.()
}

function openWorkbenchLauncher() {
  workbenchLauncherQuery.value = ''
  openBuiltInWorkbenchTab('launcher')
}

async function openReviewRequests() {
  openBuiltInWorkbenchTab('review')
  await nextTick()
  const tab = workbenchTabByID('review')
  if (tab) document.getElementById(workbenchTabControlID(tab))?.focus()
}

function openWorkbenchLauncherItem(itemOrID: WorkbenchLauncherItem | string) {
  const item = typeof itemOrID === 'string'
    ? launcherSuggestedItems.value.find((candidate) => candidate.id === itemOrID)
    : itemOrID
  if (!item) return
  trackWorkbenchTab(item.providerTool ? 'provider' : item.builtInTab)
  revealWorkbenchPane()
  if (item.providerTool) {
    workbench.value = selectWorkbenchLauncherProviderTool(workbench.value, item.providerTool)
    toolError.value = null
    return
  }
  if (item.builtInTab) {
    workbench.value = selectWorkbenchLauncherBuiltInTab(workbench.value, item.builtInTab)
  }
}

function selectExistingWorkbenchLauncherTab(tabID: string) {
  revealWorkbenchPane()
  workbench.value = selectExistingWorkbenchTabFromLauncher(workbench.value, tabID)
}

function activateWorkbenchTabByID(tabID: string) {
  trackWorkbenchTab(workbenchTabByID(tabID)?.kind)
  revealWorkbenchPane()
  workbench.value = activateWorkbenchTab(workbench.value, tabID)
}

function closeWorkbenchTabByID(tabID: string) {
  if (tabID === 'settings') showSettings.value = false
  workbench.value = closeWorkbenchTab(workbench.value, tabID)
}

function startWorkbenchTabDrag(event: DragEvent, tab: WorkbenchTabDescriptor) {
  draggedWorkbenchTabID.value = tab.id
  dragOverWorkbenchTabID.value = null
  dragOverWorkbenchTabPlacement.value = 'before'
  if (event.dataTransfer) {
    event.dataTransfer.effectAllowed = 'move'
    event.dataTransfer.setData('text/plain', tab.id)
  }
}

function dragOverWorkbenchTab(event: DragEvent, tab: WorkbenchTabDescriptor) {
  const draggedTabID = draggedWorkbenchTabID.value
  if (!draggedTabID || draggedTabID === tab.id) return
  event.preventDefault()
  dragOverWorkbenchTabID.value = tab.id
  dragOverWorkbenchTabPlacement.value = workbenchTabDropPlacement(event)
  if (event.dataTransfer) {
    event.dataTransfer.dropEffect = 'move'
  }
}

function dropWorkbenchTab(event: DragEvent, tab: WorkbenchTabDescriptor) {
  event.preventDefault()
  const draggedTabID = draggedWorkbenchTabID.value || event.dataTransfer?.getData('text/plain') || ''
  if (draggedTabID && draggedTabID !== tab.id) {
    workbench.value = reorderWorkbenchTab(workbench.value, draggedTabID, tab.id, workbenchTabDropPlacement(event))
  }
  clearWorkbenchTabDragState()
}

function startWorkbenchTabDragByID(tabID: string, event: DragEvent) {
  const tab = workbench.value.tabs.find((item) => item.id === tabID)
  if (tab) startWorkbenchTabDrag(event, tab)
}

function dragOverWorkbenchTabByID(tabID: string, event: DragEvent) {
  const tab = workbench.value.tabs.find((item) => item.id === tabID)
  if (tab) dragOverWorkbenchTab(event, tab)
}

function dropWorkbenchTabByID(tabID: string, event: DragEvent) {
  const tab = workbench.value.tabs.find((item) => item.id === tabID)
  if (tab) dropWorkbenchTab(event, tab)
}

function clearWorkbenchTabDragState() {
  draggedWorkbenchTabID.value = null
  dragOverWorkbenchTabID.value = null
  dragOverWorkbenchTabPlacement.value = 'before'
}

function workbenchTabDropPlacement(event: DragEvent): WorkbenchTabDropPlacement {
  const target = event.currentTarget
  if (!(target instanceof HTMLElement)) return 'before'
  const rect = target.getBoundingClientRect()
  return event.clientX > rect.left + rect.width / 2 ? 'after' : 'before'
}

function workbenchTabIcon(tab: WorkbenchTabDescriptor): Component {
  if (tab.kind === 'preview') return AppWindow
  if (tab.kind === 'code') return FileCode
  if (tab.kind === 'review') return ClipboardList
  if (tab.kind === 'providers') return PanelRight
  if (tab.kind === 'integrations') return Link2
  if (tab.kind === 'publishing') return Globe
  if (tab.kind === 'history') return GitBranch
  if (tab.kind === 'settings') return Settings2
  if (tab.kind === 'skills') return Plug
  if (tab.kind === 'launcher') return Plus
  return Wrench
}

function workbenchTabByID(tabID: string): WorkbenchTabDescriptor | null {
  return workbench.value.tabs.find((tab) => tab.id === tabID) ?? null
}

function workbenchTabIconByID(tabID: string): Component {
  const tab = workbenchTabByID(tabID)
  return tab ? workbenchTabIcon(tab) : Wrench
}

function workbenchTabProviderIconURL(tabID: string): string | undefined {
  const tab = workbenchTabByID(tabID)
  return tab?.kind === 'provider' ? tab.providerTool?.iconURL : undefined
}

function workbenchTabPanelID(tab: WorkbenchTabDescriptor): string {
  return `app-studio-workbench-panel-${tab.id.replace(/[^a-zA-Z0-9_-]/g, '-')}`
}

function workbenchTabControlID(tab: WorkbenchTabDescriptor): string {
  return `app-studio-workbench-tab-${tab.id.replace(/[^a-zA-Z0-9_-]/g, '-')}`
}

function onWorkbenchTabKeydown(event: KeyboardEvent, tabID: string): void {
  if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return
  event.preventDefault()
  const tabs = workbench.value.tabs
  const currentIndex = tabs.findIndex(tab => tab.id === tabID)
  if (currentIndex < 0 || tabs.length === 0) return
  const nextIndex = event.key === 'Home'
    ? 0
    : event.key === 'End'
      ? tabs.length - 1
      : (currentIndex + (event.key === 'ArrowRight' ? 1 : -1) + tabs.length) % tabs.length
  const nextTab = tabs[nextIndex]
  activateWorkbenchTabByID(nextTab.id)
  void nextTick(() => document.getElementById(workbenchTabControlID(nextTab))?.focus())
}

function onWorkbenchTabKeydownByID(tabID: string, event: KeyboardEvent): void {
  onWorkbenchTabKeydown(event, tabID)
}

async function requestDeleteProject(project: Project) {
  if (deletingProjectName.value) return
  const name = project.name
  const target = projectIdentity(project)
  const currentAtStart = visibleProjectNamed(name)
  // A retry action can outlive the row that created it. Require the current
  // row to carry the same UID before even opening confirmation; a same-name
  // replacement must never inherit the old destructive action.
  if (!currentAtStart || !sameProjectIdentity(target, currentAtStart)) return
  // Keep the confirmation tied to the route, authenticated context, and
  // immutable project identity that opened it. A host transition can happen
  // while the modal is open; in that case the action becomes a no-op.
  const operation = projectDeletion.begin(target, projectDeletionContext())
  const operationIsCurrent = () =>
    appComponentMounted && projectDeletion.isCurrent(operation, projectDeletionContext())
  const confirmed = await confirmDialog({
    title: 'Delete project?',
    message: deleteProjectMessage(project),
    confirmLabel: 'Delete project',
    danger: true,
  })
  if (!confirmed || !operationIsCurrent() ||
      !projectDeletion.matchesCurrent(operation, projectDeletionContext(), visibleProjectNamed(name))) return
  const projectLabel = project.displayName || name
  const deletionScope = workbenchPersistenceScope(name)
  const deletionContextKey = workbenchPersistenceContextKey(deletionScope)
  const lifecycleIsCurrent = () => operationIsCurrent() &&
    deletionContextKey === workbenchPersistenceContextKey(workbenchPersistenceContext())
  const responseIsCurrent = () => lifecycleIsCurrent() &&
    sameProjectIdentity(target, visibleProjectNamed(name))
  const busyOwner = beginBusyOperation()
  deletingProjectName.value = name
  deletingProjectUID.value = target.uid ?? ''
  error.value = null
  projectDeletionError.value = null
  projectDeletionRetry.value = null
  invalidateProjectListRequests()
  try {
    await api.deleteProject(props.ctx, name, target.uid ?? '')
    // Use the scope captured before the await. The active identity may have
    // changed while the server deleted the old project.
    projectDeletion.acknowledge(operation)
    removeWorkbenchPersistence(deletionScope)
    if (!responseIsCurrent()) return
    // The API server accepts the delete immediately; the object stays visible,
    // terminating, until its finalizer has torn down the instances, released
    // the repository, purged the conversation and revoked the identity. Watch
    // it disappear rather than reading the terminating projection back — but
    // do not block the UI on it: the local row goes either way, and a
    // finalizer that is still working is not an error the user can act on.
    void api.awaitProjectDeleted(props.ctx, name, target.uid ?? '')
      .then((gone) => {
        if (!gone || !responseIsCurrent()) return
        invalidateProjectListRequests()
      })
      .catch(() => {
        // The project list refresh below is the backstop for a poll that
        // could not read the object at all.
      })
    invalidateProjectListRequests()
    removeProjectFromLocalList(target)
    if (!projects.value.some((item) => item.name === name)) removeProjectThumbnail(name)
    const hasRemainingProjects = projects.value.length > 0
    const selectedProjectWasDeleted = sameProjectIdentity(target, selected.value)
    if (selectedProjectWasDeleted) {
      // Detach the deleted project's live conversation before clearing the
      // selection. Route reconciliation will run next, but it must not get a
      // chance to append late assistant events to the landing surface.
      beginAssistantThreadRequest()
      assistantRunController.disconnect()
      activeAssistantSubscription?.abort()
      activeAssistantSubscription = null
      setActiveAssistantRun(null)
      activeAssistantProject = ''
      activeAssistantThreadID.value = ''
      resetActiveAssistantThreadSequence()
      messageStreaming.value = false
      conversationStatus.value = ''
      reviewPanelHold.value = null
      assistantStopRequestedRunID.value = ''
      assistantPendingStartStopRequested.value = false
      assistantStopError.value = null
      queuedAssistantMessages.value = []
      queuedAssistantSteeringID.value = ''
      queuedAssistantDeliveryBusy.value = false
      resetProjectOpenLatch()
      resetThreadHistoryLatch()
      resetConversationRefreshLatch()
      resetThreadMutationLatch()
      selected.value = null
      messages.value = []
      assistantThreads.value = []
      resetWorkbench()
      showSettings.value = false
      props.navigate(hasRemainingProjects ? '' : CREATE_PROJECT_ROUTE)
    }
    toast('info', `Deletion accepted for ${projectLabel}. Cleanup continues in the background.`)
    if (!hasRemainingProjects && !selectedProjectWasDeleted) props.navigate(CREATE_PROJECT_ROUTE)
  } catch {
    if (responseIsCurrent()) {
      // Keep provider and transport details out of the contextual message.
      // They may contain implementation paths or other data unsuitable for
      // a user-facing surface; the retry action carries the recovery path.
      const failureMessage = `Could not delete project ${projectLabel}`
      const retryContextFingerprint = operation.context.fingerprint
      const retryRoutePath = operation.context.routePath
      const retryDeletion = () => {
        // Bind retry to the original route, workspace, and project UID.
        if (appContextFingerprint(props.ctx) !== retryContextFingerprint || routePath.value !== retryRoutePath) return
        const current = visibleProjectNamed(name)
        if (!current || !sameProjectIdentity(target, current)) return
        void requestDeleteProject(current)
      }
      error.value = null
      projectDeletionError.value = failureMessage
      projectDeletionRetry.value = retryDeletion
    }
  } finally {
    if (lifecycleIsCurrent()) {
      deletingProjectName.value = ''
      deletingProjectUID.value = ''
      releaseBusyOperation(busyOwner)
      scheduleProjectListRefresh()
      if (isProjectIndexRoute.value) void hydrateProjectThumbnails(projects.value)
    }
  }
}

async function sendMessage(activeRunIntent: 'queue' | 'steer' = 'queue'): Promise<boolean> {
  if (threadMutationBusy.value) return false
  const content = prompt.value.trim()
  const initialProjectName = selected.value?.name ?? ''
  const initialProjectUID = selected.value?.uid ?? ''
  const initialThreadID = activeAssistantThreadID.value
  const initialModelID = selectedLLMModel.value?.id ?? selectedLLMModelID.value
  const preferenceScopeGeneration = assistantReasoningPreferenceScopeGeneration
  const activeLiveRun = Boolean(messageStreaming.value && activeAssistantRun?.id && !assistantRunTerminal(activeAssistantRun.status))
  const steeringActiveRun = activeLiveRun && activeAssistantRun?.status === 'running' && activeRunIntent === 'steer'
  if (assistantReasoningPreferencePreparing.value && !steeringActiveRun) return false
  if (!steeringActiveRun && initialProjectName && initialThreadID &&
    !assistantThreads.value.some((thread) => thread.id === initialThreadID)) {
    if (assistantReasoningPreferencesHydrating.value) return false
    const preparationOwner = ++assistantReasoningPreferencePreparationSerial
    assistantReasoningPreferencePreparing.value = true
    assistantReasoningPreferencesHydrating.value = true
    let hydrated = false
    try {
      hydrated = await ensureAssistantThreadPreferencesHydrated(initialProjectName, initialThreadID)
    } finally {
      if (assistantReasoningPreferencePreparationSerial === preparationOwner) {
        assistantReasoningPreferencesHydrating.value = false
        assistantReasoningPreferencePreparing.value = false
      }
    }
    if (!hydrated) {
      if (preferenceScopeGeneration !== assistantReasoningPreferenceScopeGeneration) return false
      error.value = 'Could not load this thread’s reasoning preferences. Try again before sending.'
      return false
    }
    if (
      selected.value?.name !== initialProjectName ||
      (selected.value?.uid ?? '') !== initialProjectUID ||
      activeAssistantThreadID.value !== initialThreadID ||
      (selectedLLMModel.value?.id ?? selectedLLMModelID.value) !== initialModelID ||
      preferenceScopeGeneration !== assistantReasoningPreferenceScopeGeneration
    ) return false
  }
  const requestedModelID = selectedLLMModel.value?.id ?? selectedLLMModelID.value
  const requestedReasoningEffort = assistantReasoningEffort.value
  const initialThreadReasoningEffortByModel = supportedThreadReasoningEffortSnapshot(
    initialReasoningEffortSnapshot(
      reasoningEffortsForDraftScope(unthreadedReasoningEfforts.value, [
        appContextFingerprint(props.ctx),
        initialProjectName,
      ]),
      requestedModelID,
      requestedReasoningEffort,
    ),
  )
  if (assistantComposerAttachmentsPending.value) {
    error.value = 'Resolve attachment uploads before sending (retry or remove the failed attachment).'
    return false
  }
  if (activeLiveRun && activeRunIntent === 'queue') {
    if (assistantReasoningPreferenceError.value) {
      error.value = assistantReasoningPreferenceError.value
      return false
    }
    if (!content || conversationInteractionBusy.value || llmSettingsLoading.value || assistantResumeBusy.value) return false
    if (assistantComposerParts.value.some((part) => part.type !== 'text') || selectedTurnSkills.value.length || selectedTurnResources.value.length) {
      error.value = 'Attached context can be sent after the current response finishes. Follow-up queue messages are text only.'
      return false
    }
    if (!enqueueAssistantMessage(content)) {
      error.value = `The follow-up queue is limited to ${ASSISTANT_MESSAGE_QUEUE_MAX_ITEMS} messages.`
      return false
    }
    error.value = null
    prompt.value = ''
    assistantComposerParts.value = []
    track('session_prompt_sent', { kind: 'queued' })
    return true
  }
  if (!steeringActiveRun && assistantReasoningPreferenceError.value) {
    error.value = assistantReasoningPreferenceError.value
    return false
  }
  if (steeringActiveRun && (
    assistantComposerParts.value.some((part) => part.type !== 'text') ||
    selectedTurnSkills.value.length > 0 ||
    selectedTurnResources.value.length > 0
  )) {
    error.value = 'Steer messages are text only. Send annotations, attachments, skills, and resources after the current response finishes.'
    return false
  }
  const hasStructuredContent = !steeringActiveRun && assistantComposerParts.value.some((part) => part.type !== 'text')
  if ((!content && !hasStructuredContent) || !selected.value || !llmConfigured.value || conversationInteractionBusy.value || llmSettingsLoading.value || (messageStreaming.value && !steeringActiveRun) || assistantResumeBusy.value || approvalModeLoading.value || approvalModeSaving.value) return false
  const projectName = selected.value.name
  const projectUID = selected.value.uid ?? ''
  const sendContext = props.ctx
  const sendContextFingerprint = projectContextFingerprint(sendContext)
  const submissionThreadID = activeAssistantThreadID.value
  const firstProjectPending = firstProjectSubmissionMatches(
    pendingFirstProjectSubmission,
    projectName,
    content,
    requestedModelID,
    requestedReasoningEffort,
  ) ? pendingFirstProjectSubmission : null
  const turnSkills = steeringActiveRun ? [] : [...selectedTurnSkills.value]
  const turnResources = steeringActiveRun ? [] : [...selectedTurnResources.value]
  const turnContentParts = steeringActiveRun ? [] : [...assistantComposerParts.value]
  const capturedComposerDraft = currentAssistantComposerDraft()
  capturedComposerDraft.content = content
  const submittingComposerDraft: AssistantComposerDraft = { ...capturedComposerDraft, content: '' }
  const turnContext = {
    ...(turnSkills.length ? { skills: turnSkills.map((skill) => skill.id) } : {}),
    ...(turnResources.length ? { contextResources: turnResources } : {}),
    ...(turnContentParts.length ? { contentParts: turnContentParts } : {}),
  }
  const reasoningPreferenceKey = submissionThreadID ? threadReasoningPreferenceKey(submissionThreadID, requestedModelID) : ''
  const cachedThread = submissionThreadID ? assistantThreads.value.find((thread) => thread.id === submissionThreadID) : undefined
  const reasoningPreferenceNeedsSave = Boolean(submissionThreadID && (
    !cachedThread ||
    threadReasoningPreferenceSaves.has(threadReasoningPreferenceScopeKey(submissionThreadID, projectName)) ||
    Object.prototype.hasOwnProperty.call(threadReasoningPreferenceDrafts.value, reasoningPreferenceKey) ||
    threadReasoningEffort(cachedThread?.reasoningEffortByModel, requestedModelID) !== requestedReasoningEffort
  ))
  if (!steeringActiveRun && reasoningPreferenceNeedsSave) {
    if (assistantReasoningPreferencePreparing.value) return false
    const preparationOwner = ++assistantReasoningPreferencePreparationSerial
    assistantReasoningPreferencePreparing.value = true
    try {
      const saved = await saveAssistantReasoningEffortBeforeSend(
        projectName,
        submissionThreadID,
        requestedModelID,
        requestedReasoningEffort,
      )
      if (!saved) {
        if (preferenceScopeGeneration !== assistantReasoningPreferenceScopeGeneration) return false
        error.value = submissionThreadID
          ? threadReasoningPreferenceErrors.value[threadReasoningPreferenceKey(submissionThreadID, requestedModelID)] || 'Could not save this thread’s reasoning preference. Retry before sending.'
          : 'Could not prepare the thread’s reasoning preference. Retry before sending.'
        return false
      }
      if (
        selected.value?.name !== projectName ||
        (selected.value?.uid ?? '') !== projectUID ||
        activeAssistantThreadID.value !== submissionThreadID ||
        (selectedLLMModel.value?.id ?? selectedLLMModelID.value) !== requestedModelID ||
        assistantReasoningEffort.value !== requestedReasoningEffort ||
        preferenceScopeGeneration !== assistantReasoningPreferenceScopeGeneration ||
        projectContextFingerprint(props.ctx) !== sendContextFingerprint
      ) return false
    } finally {
      if (assistantReasoningPreferencePreparationSerial === preparationOwner) {
        assistantReasoningPreferencePreparing.value = false
      }
    }
  }
  prompt.value = ''
  const submissionBusyOwner = beginBusyOperation()
  assistantComposerSubmitting.value = true
  messageStreaming.value = true
  error.value = null
  const startOperation = {
    content,
    collaborationMode: firstProjectPending ? 'default' as const : assistantIntent.value,
    ...(!steeringActiveRun ? { modelID: requestedModelID, reasoningEffort: requestedReasoningEffort } : {}),
    ...turnContext,
    ...(steeringActiveRun ? { expectedRunID: activeAssistantRun!.id } : {}),
  }
  const submissionFingerprint = assistantRunStartFingerprint(projectName, startOperation)
  const requestFingerprint = JSON.stringify([submissionFingerprint, sendContextFingerprint])
  const clientRequestID = firstProjectPending?.clientRequestID ??
    (pendingMessageSubmission?.fingerprint === requestFingerprint ? pendingMessageSubmission.clientRequestID : crypto.randomUUID())
  const payload = { ...startOperation, clientRequestID }
  const ownedPendingSubmission: PendingAssistantMessageSubmission = {
    fingerprint: requestFingerprint,
    clientRequestID,
  }
  pendingMessageSubmission = ownedPendingSubmission
    const submissionOwner: AssistantMessageSubmissionOwner = {
      generation: ++assistantSubmissionGeneration,
      busyOwner: submissionBusyOwner,
      projectName,
      projectUID,
      threadID: submissionThreadID,
      postAccepted: false,
    }
  activeAssistantSubmissionOwner = submissionOwner
  const submissionIsCurrent = () => appComponentMounted &&
    submissionOwner.generation === assistantSubmissionGeneration &&
    sendContextFingerprint === projectContextFingerprint(props.ctx) &&
    selected.value?.name === submissionOwner.projectName &&
    (selected.value?.uid ?? '') === submissionOwner.projectUID &&
    activeAssistantThreadID.value === submissionOwner.threadID
  const restoreCapturedComposerDraft = (selectionsOnly = false) => {
    const currentDraft = currentAssistantComposerDraft()
    if (
      !submissionIsCurrent() ||
      (selectionsOnly && currentDraft.content !== '' && currentDraft.content !== capturedComposerDraft.content) ||
      !assistantComposerDraftMatches(currentDraft, submittingComposerDraft, selectionsOnly)
    ) return false
    if (!currentDraft.content) prompt.value = capturedComposerDraft.content
    if (!selectionsOnly) {
      assistantComposerParts.value = [...capturedComposerDraft.contentParts]
      assistantComposerAttachmentsPending.value = false
    }
    selectedTurnSkills.value = turnSkills
    selectedTurnResources.value = turnResources
    assistantIntent.value = capturedComposerDraft.responseMode
    writeAssistantComposerDraft(
      assistantComposerDraftScope(projectName, submissionOwner.threadID, sendContext, projectUID),
      selectionsOnly ? currentAssistantComposerDraft() : capturedComposerDraft,
    )
    return true
  }
  const clearOwnedPendingSubmission = () => {
    if (pendingMessageSubmission === ownedPendingSubmission) pendingMessageSubmission = null
  }
  const finishAcceptedSubmission = () => {
    clearOwnedPendingSubmission()
    if (pendingFirstProjectSubmission === firstProjectPending) pendingFirstProjectSubmission = null
    return true
  }
  const optimisticID = firstProjectPending
    ? messages.value.find((message) => message.projectID === projectName && message.role === 'user' && message.content === content)?.id ?? `optimistic-${clientRequestID}`
    : `optimistic-${clientRequestID}`
  const optimisticUserMessage: ProjectMessage = {
    id: optimisticID,
    projectID: projectName,
    role: 'user',
    actorID: optimisticAIMessageActor(props.ctx?.user),
    content,
    metadata: {
      ...(turnSkills.length ? { assistantSkills: turnSkills } : {}),
      ...(turnResources.length ? { assistantContextResources: turnResources } : {}),
      ...(turnContentParts.length ? { assistantContentParts: turnContentParts } : {}),
    },
    createdAt: new Date().toISOString(),
  }
  if (!messages.value.some((message) => message.id === optimisticID)) messages.value = [...messages.value, optimisticUserMessage]
  let startPostAccepted = false
  let acceptedTurnID = ''
  let acceptedThreadID = submissionThreadID
  let acceptedRunControllerStarted = false
  try {
    let started: ProjectAssistantRunStart
    if (steeringActiveRun) {
      if (!activeAssistantThreadID.value) throw new Error('active assistant thread is missing')
      await api.steerAssistantTurn(props.ctx, projectName, activeAssistantThreadID.value, activeAssistantRun!.id, {
        content,
        clientUserMessageID: clientRequestID,
      })
      startPostAccepted = true
      submissionOwner.postAccepted = true
      track('session_prompt_sent', { kind: 'steer' })
      acceptedTurnID = activeAssistantRun!.id
      acceptedThreadID = submissionOwner.threadID
      // Steering acceptance consumes the submitted draft just like a new
      // turn. Clear the captured owner scope before any projection/recovery
      // work, even if navigation has already moved the view elsewhere.
      clearStoredAssistantComposerDraft(projectName, submissionOwner.threadID, sendContext, projectUID)
      if (!submissionIsCurrent()) return finishAcceptedSubmission()
      rememberAcceptedAssistantOptimisticMessage({
        projectName,
        projectUID: selected.value?.uid ?? '',
        threadID: acceptedThreadID,
        clientRequestID,
        optimisticID,
        turnID: acceptedTurnID,
        steering: true,
      })
      assistantComposerParts.value = []
      const page = await api.listAssistantThreadItemPage(props.ctx, projectName, activeAssistantThreadID.value)
      if (!submissionIsCurrent()) return finishAcceptedSubmission()
      const items = page.items
      commitAssistantThreadItemPage(page)
      synchronizeActiveAssistantThreadSequence(projectName, acceptedThreadID, maxAssistantThreadSequence(items))
      reconcileAcceptedAssistantOptimisticMessages(projectName, acceptedThreadID, items, {
        id: acceptedTurnID,
        clientUserMessageID: clientRequestID,
      })
      const projectedMessages = projectAssistantThreadItems(items, projectName, true)
      const projectedIDs = new Set(projectedMessages.map((message) => message.id))
      const unresolvedOptimisticMessages = [...pendingAcceptedAssistantOptimisticMessages.values()]
        .filter((pending) => pending.projectName === projectName && pending.projectUID === projectUID && pending.threadID === acceptedThreadID)
        .map((pending) => messages.value.find((message) => message.id === pending.optimisticID))
        .filter((message): message is ProjectMessage => Boolean(message && !projectedIDs.has(message.id)))
      messages.value = [...projectedMessages, ...unresolvedOptimisticMessages]
      // Steering rotates the durable assistant segment while retaining the
      // turn ID. Rebind the run to that replacement before reconnecting from
      // the list's sequence; otherwise the old segment remains active and the
      // first replacement delta can be applied to (or dropped from) it.
      if (!rebindAssistantRunFromThreadItems(items, projectName, activeAssistantRun!.id)) {
        await recoverAssistantConversation(projectName)
        if (!submissionIsCurrent()) return finishAcceptedSubmission()
      }
      clearOwnedPendingSubmission()
      return true
    } else {
      let thread = assistantThreads.value.find((candidate) => candidate.id === activeAssistantThreadID.value)
      if (!thread) {
        thread = await api.createAssistantThread(
          props.ctx,
          projectName,
          undefined,
          undefined,
          initialThreadReasoningEffortByModel,
        )
        if (!submissionIsCurrent()) return false
        if (!submissionThreadID) {
          const provisionalDraftScope = assistantComposerDraftScope(projectName, '', sendContext, projectUID)
          const threadDraftScope = assistantComposerDraftScope(projectName, thread.id, sendContext, projectUID)
          const provisionalScopeKey = activeAssistantComposerDraftScopeKey.value
          const threadScopeKey = assistantComposerDraftStorageKey(threadDraftScope)
          transferAssistantComposerDraftToThread(provisionalDraftScope, threadDraftScope)
          if (provisionalScopeKey && threadScopeKey) {
            const receiptIDs = turnContentParts.flatMap((part) => part.type === 'attachment' ? [part.attachment.id] : [])
            assistantComposerRef.value?.adoptAttachmentDraftScope?.(provisionalScopeKey, threadScopeKey, projectName, receiptIDs)
          }
        }
        assistantThreads.value = [thread, ...assistantThreads.value]
        submissionOwner.threadID = thread.id
        activeAssistantThreadID.value = thread.id
        persistAssistantThreadFocus(assistantThreadFocusScope(projectName), thread.id)
        // A first-send thread is created after the draft was captured. Bind
        // that draft to the new durable thread before the POST so a failed
        // submission still survives refresh.
        writeAssistantComposerDraft(
          assistantComposerDraftScope(projectName, thread.id, sendContext, projectUID),
          capturedComposerDraft,
        )
      }
      const canonical = startOperation.collaborationMode === 'review'
        ? await api.startAssistantReview(props.ctx, projectName, thread.id, {
            clientUserMessageID: clientRequestID,
            modelID: payload.modelID,
            reasoningEffort: payload.reasoningEffort ?? '',
            target: { type: 'current_workspace', instructions: content },
            ...turnContext,
          })
        : await api.startAssistantTurn(props.ctx, projectName, thread.id, {
            content,
            clientUserMessageID: clientRequestID,
            modelID: payload.modelID,
            reasoningEffort: payload.reasoningEffort ?? '',
            collaborationMode: startOperation.collaborationMode,
            ...turnContext,
      })
      startPostAccepted = true
      submissionOwner.postAccepted = true
      const requestedThreadID = thread.id
      const canonicalThreadID = canonical.thread.id.trim() || requestedThreadID
      track('session_prompt_sent', {
        kind: startOperation.collaborationMode === 'review' ? 'review' : startOperation.collaborationMode === 'plan' ? 'plan' : 'turn',
      })
      acceptedTurnID = canonical.turn.id.trim()
      acceptedThreadID = canonicalThreadID
      // The POST response is the acceptance boundary. Later projection or
      // stream setup failures must not make already-consumed attachments look
      // available for a second turn.
      clearStoredAssistantComposerDraft(projectName, requestedThreadID, sendContext, projectUID)
      commitAttachments(turnContentParts, assistantComposerDraftScope(projectName, submissionOwner.threadID, sendContext, projectUID))
      if (!submissionIsCurrent()) return finishAcceptedSubmission()
      clearSelectedTurnAttachments()
      if (canonicalThreadID !== requestedThreadID) {
        assistantThreads.value = [
          canonical.thread,
          ...assistantThreads.value.filter((candidate) => candidate.id !== canonicalThreadID && candidate.id !== requestedThreadID),
        ]
      } else {
        replaceAssistantThread(canonical.thread)
      }
      submissionOwner.threadID = canonicalThreadID
      activeAssistantThreadID.value = canonicalThreadID
      persistAssistantThreadFocus(assistantThreadFocusScope(projectName), canonicalThreadID)
      rememberAcceptedAssistantOptimisticMessage({
        projectName,
        projectUID: selected.value?.uid ?? '',
        threadID: canonicalThreadID,
        clientRequestID: canonical.turn.clientUserMessageID || clientRequestID,
        optimisticID,
        turnID: acceptedTurnID,
      })
      const acceptedStatus: AssistantRun['status'] = canonical.turn.status === 'in_progress' ? 'running' : canonical.turn.status
      if (acceptedTurnID) {
        const acceptedRun: AssistantRun = {
          id: acceptedTurnID,
          mode: canonical.turn.mode,
          status: acceptedStatus,
          revision: 1,
          clientRequestID: canonical.turn.clientUserMessageID || clientRequestID,
          userMessageID: optimisticID,
          activeMessageID: '',
        }
        setActiveAssistantRun(acceptedRun)
        activeAssistantProject = projectName
        messageStreaming.value = assistantRunRequiresLiveControls(acceptedRun)
        if (assistantRunRequiresLiveControls(acceptedRun)) {
          conversationStatus.value = 'Working'
          startAssistantRunController(acceptedRun)
          acceptedRunControllerStarted = true
        }
      } else {
        // The accepted response is authoritative even if a damaged response
        // omitted the run ID. Keep the response recoverable until the thread
        // reconciliation supplies a durable run identity.
        setActiveAssistantRun(null)
        activeAssistantProject = ''
        messageStreaming.value = true
        conversationStatus.value = 'Reconnecting'
      }
      const page = await api.listAssistantThreadItemPage(props.ctx, projectName, canonicalThreadID)
      if (!submissionIsCurrent()) {
        return finishAcceptedSubmission()
      }
      const items = page.items
      synchronizeActiveAssistantThreadSequence(projectName, canonicalThreadID, maxAssistantThreadSequence(items))
      const userItem = [...items].reverse().find((item) => item.turnID === canonical.turn.id && item.type === 'userMessage')
      const assistantItem = [...items].reverse().find((item) => item.turnID === canonical.turn.id && item.type === 'agentMessage')
      if (!userItem || !assistantItem) throw new Error('assistant turn did not create its canonical message items')
      const canonicalMessages = assistantThreadItemsToMessages(items, projectName)
      const user = canonicalMessages.find((message) => message.id === userItem.id)
      const assistant = canonicalMessages.find((message) => message.id === assistantItem.id)
      if (!user || !assistant) throw new Error('assistant turn message projection is incomplete')
      if (assistantThreadViewingOlderHistory.value) {
        // An accepted turn belongs to the live tail, not the historical page
        // that happened to be mounted when the user sent it. Replace the
        // entire window before applying the start snapshot so omitted recent
        // turns cannot be bridged by an incoherent old-page/new-turn merge.
        messages.value = canonicalMessages.map(toProjectMessageView)
      }
      commitAssistantThreadItemPage(page)
      started = {
        run: {
          id: canonical.turn.id,
          mode: canonical.turn.mode,
          approvalMode: canonical.turn.approvalMode,
          status: acceptedStatus,
          revision: 1,
          clientRequestID: canonical.turn.clientUserMessageID || clientRequestID,
          userMessageID: user.id,
          activeMessageID: assistant.id,
          createdAt: canonical.turn.createdAt,
          updatedAt: canonical.turn.updatedAt,
        },
        user,
        assistant,
      }
    }
    if (started.user) {
      messages.value = replaceOptimisticUserMessage(messages.value, optimisticID, started.user).map(toProjectMessageView)
      clearAcceptedAssistantOptimisticMessage(optimisticID)
    }
    const applied = applyAssistantSnapshot({ run: started.run, message: started.assistant }, projectName, 'start')
    if (applied.accepted && applied.current) {
      if (!assistantRunTerminal(applied.current.status) && !acceptedRunControllerStarted) startAssistantRunController(applied.current)
      clearOwnedPendingSubmission()
      if (firstProjectPending && firstProjectSubmissionAccepted(firstProjectPending, started.user)) pendingFirstProjectSubmission = null
      return true
    }
    if (startPostAccepted) {
      clearOwnedPendingSubmission()
      if (firstProjectPending && firstProjectSubmissionAccepted(firstProjectPending, started.user)) pendingFirstProjectSubmission = null
      return true
    }
    return false
  } catch (e) {
    if (startPostAccepted) {
      const stillCurrent = submissionIsCurrent() && (!acceptedThreadID || activeAssistantThreadID.value === acceptedThreadID)
      finishAcceptedSubmission()
      if (!stillCurrent) return true
    } else if (!submissionIsCurrent()) {
      return false
    }
    if (!startPostAccepted) messages.value = messages.value.filter((message) => message.id !== optimisticID)
    if (startPostAccepted) {
      try {
        const recovered = await recoverAssistantConversation(projectName)
        if (!submissionIsCurrent() || (acceptedThreadID && activeAssistantThreadID.value !== acceptedThreadID)) return true
        if (recovered?.current || !messageStreaming.value) {
          error.value = null
        } else {
          error.value = 'Turn accepted, but its response could not be reattached. Use Stop to retry recovery or return to this conversation.'
        }
      } catch {
        if (!submissionIsCurrent() || (acceptedThreadID && activeAssistantThreadID.value !== acceptedThreadID)) return true
        // Keep the accepted run/controller alive. The bound run remains
        // stoppable, and a later focus/reconnect can retry the same durable
        // conversation recovery without restoring or resending the draft.
        error.value = 'Turn accepted, but its response could not be refreshed. Use Stop to interrupt it or return to this conversation to recover it.'
      }
      return true
    }
    if (e instanceof ProjectAPIRequestError && e.status === 409) {
      if (isAssistantAttachmentReceiptUnavailableError(e) && turnContentParts.some((part) => part.type === 'attachment')) {
        // A receipt rejection is a pre-acceptance failure, not an active-run
        // conflict. Reconcile it before attempting normal conflict recovery.
        const attachmentRecovery = await recoverUnavailableAssistantAttachmentSend(projectName, content, turnContentParts, submissionIsCurrent)
        if (attachmentRecovery.stale || attachmentRecovery.candidateCount > 0) {
          if (!attachmentRecovery.stale) restoreCapturedComposerDraft(true)
          return false
        }
      }
      let recoveredSameRequest = false
      try {
        const recovered = await recoverAssistantConversation(projectName)
        if (!submissionIsCurrent()) return false
        const persistedUserID = recovered?.current?.userMessageID
        const persistedPrompt = persistedUserID
          ? messages.value.find((message) => message.id === persistedUserID && message.role === 'user')
          : undefined
        const expectedServerContent = assistantRunExpectedServerContent(payload)
        if (persistedPrompt?.content === expectedServerContent && assistantRunMatchesStartRequest(recovered?.current, payload)) {
          recoveredSameRequest = true
          clearOwnedPendingSubmission()
          clearStoredAssistantComposerDraft(projectName, submissionOwner.threadID, sendContext, projectUID)
          commitAttachments(turnContentParts, assistantComposerDraftScope(projectName, submissionOwner.threadID, sendContext, projectUID))
          clearSelectedTurnAttachments()
          if (firstProjectPending && firstProjectSubmissionAccepted(firstProjectPending, persistedPrompt)) pendingFirstProjectSubmission = null
        } else {
          clearOwnedPendingSubmission()
          restoreCapturedComposerDraft()
        }
        if (!recovered?.current) messageStreaming.value = false
      } catch (recoveryError) {
        if (!submissionIsCurrent()) return false
        messageStreaming.value = false
        restoreCapturedComposerDraft()
        const detail = recoveryError instanceof Error ? recoveryError.message : String(recoveryError)
        error.value = detail ? `Could not recover the active assistant run: ${detail}` : 'Could not recover the active assistant run. Your prompt is preserved.'
      }
      if (!recoveredSameRequest) track('session_prompt_failed', { kind: steeringActiveRun ? 'steer' : 'turn', reason: 'conflict' })
      return recoveredSameRequest
    }
    if (isAssistantAttachmentReceiptUnavailableError(e) && turnContentParts.some((part) => part.type === 'attachment')) {
      // The start POST was rejected before acceptance. Reconcile stale
      // receipts into the composer while preserving the authored prompt; do
      // not replay this request with a changed payload or risk two turns.
      const attachmentRecovery = await recoverUnavailableAssistantAttachmentSend(projectName, content, turnContentParts, submissionIsCurrent)
      if (attachmentRecovery.stale || attachmentRecovery.candidateCount > 0) {
        if (!attachmentRecovery.stale) restoreCapturedComposerDraft(true)
        return false
      }
    }
    track('session_prompt_failed', { kind: steeringActiveRun ? 'steer' : 'turn', reason: failureReason(e) })
    error.value = e instanceof Error ? e.message : String(e)
    restoreCapturedComposerDraft()
    messageStreaming.value = false
    return false
  } finally {
    if (submissionIsCurrent()) {
      assistantComposerSubmitting.value = false
      if (!startPostAccepted) persistCurrentAssistantComposerDraft()
      releaseBusyOperation(submissionOwner.busyOwner)
      if (!messageStreaming.value) {
        assistantPendingStartStopRequested.value = false
        if (!startPostAccepted) conversationStatus.value = ''
      }
      if (activeAssistantSubmissionOwner === submissionOwner) activeAssistantSubmissionOwner = null
    }
  }
}

function cancelMessageStream() {
  const runID = activeAssistantRun?.id
  const projectName = selected.value?.name
  const projectUID = selected.value?.uid ?? ''
  const stopRequestSerial = assistantThreadRequestSerial
  const stopContextFingerprint = assistantStopContextFingerprint(props.ctx)
  if (!projectName || assistantRunTerminal(activeAssistantRun?.status)) return
  if (!runID) {
    if (!messageStreaming.value || assistantPendingStartStopRequested.value) return
    const pendingSubmission = activeAssistantSubmissionOwner
    if (
      assistantComposerSubmitting.value &&
      pendingSubmission &&
      !pendingSubmission.postAccepted &&
      pendingSubmission.projectName === projectName &&
      pendingSubmission.projectUID === projectUID &&
      pendingSubmission.threadID === activeAssistantThreadID.value
    ) {
      // Before the start POST is accepted there is no durable run to recover.
      // Keep the user's Stop intent latched for the acceptance boundary; an
      // early 204 here would otherwise clear it before a run ID exists.
      assistantPendingStartStopRequested.value = true
      assistantStopError.value = null
      conversationStatus.value = 'Stopping'
      return
    }
    const recoveryGeneration = ++assistantStopRequestGeneration
    const threadID = activeAssistantThreadID.value
    const recoveryIsCurrent = () =>
      assistantStopRequestGeneration === recoveryGeneration &&
      assistantThreadRequestSerial === stopRequestSerial &&
      assistantStopContextFingerprint(props.ctx) === stopContextFingerprint &&
      selected.value?.name === projectName &&
      (selected.value?.uid ?? '') === projectUID &&
      activeAssistantThreadID.value === threadID
    assistantPendingStartStopRequested.value = true
    assistantStopError.value = null
    conversationStatus.value = 'Stopping'
    void recoverAssistantConversation(projectName).then((recovered) => {
      if (!recoveryIsCurrent() || !assistantPendingStartStopRequested.value) return
      if (recovered?.current && assistantRunRequiresLiveControls(recovered.current)) {
        // A successful reconciliation normally consumes this latch while
        // attaching the controller. Release it if that attachment was refused.
        assistantPendingStartStopRequested.value = false
        messageStreaming.value = true
        conversationStatus.value = 'Reconnecting'
        assistantStopError.value = 'The active response could not be reattached. Try Stop again.'
        return
      }
      assistantPendingStartStopRequested.value = false
      if (recovered) {
        if (assistantRunTerminal(recovered.current?.status)) error.value = null
        conversationStatus.value = ''
      } else {
        assistantStopError.value = 'Could not verify the active response. Try Stop again.'
        conversationStatus.value = ''
      }
    }).catch(() => {
      if (!recoveryIsCurrent()) return
      assistantPendingStartStopRequested.value = false
      assistantStopError.value = 'Could not verify the active response. Try Stop again.'
      conversationStatus.value = ''
    })
    return
  }
  if (assistantStopRequestedRunID.value === runID) return
  const stopRequestGeneration = ++assistantStopRequestGeneration
  assistantStopRequestedRunID.value = runID
  assistantStopError.value = null
  conversationStatus.value = 'Stopping'
  void assistantRunController.stop().catch(async (e) => {
    if (
      assistantStopRequestGeneration !== stopRequestGeneration ||
      assistantThreadRequestSerial !== stopRequestSerial ||
      assistantStopContextFingerprint(props.ctx) !== stopContextFingerprint ||
      selected.value?.name !== projectName ||
      (selected.value?.uid ?? '') !== projectUID ||
      assistantStopRequestedRunID.value !== runID ||
      (activeAssistantRun && activeAssistantRun.id !== runID)
    ) return
    if (assistantStopRequestedRunID.value === runID) assistantStopRequestedRunID.value = ''
    assistantStopError.value = e instanceof Error && e.message.trim()
      ? `Could not stop the response: ${e.message}`
      : 'Could not stop the response. Try again.'
    try {
      await recoverAssistantConversation(projectName)
    } catch {
      // The inline error and restored stop control remain actionable. A
      // subsequent retry reuses the same durable stop request identity.
    }
  })
}

function handleAssistantComposerPrimaryAction(event: MouseEvent) {
  if (assistantComposerShowsStop.value) {
    event.preventDefault()
    track('session_stop_requested')
    cancelMessageStream()
    return
  }
  if (messageStreaming.value && (event.metaKey || event.ctrlKey)) {
    event.preventDefault()
    void sendMessage('steer')
  }
}

async function resolveToolPermission(message: ProjectMessageView, interrupt: ProjectAssistantUIInterruptRequest, decision: 'allow' | 'deny') {
  const projectName = message.projectID
  const projectUID = selected.value?.name === projectName ? selected.value.uid ?? '' : ''
  const threadID = activeAssistantThreadID.value
  const context = props.ctx
  const contextFingerprint = appContextFingerprint(context)
  const runID = interrupt.action?.runId
  const requestID = interrupt.action?.requestId
  const scopeKey = assistantActionScopePrefix(projectName, projectUID, threadID, contextFingerprint)
  const key = assistantActionKey(scopeKey, runID || '', requestID || interrupt.interruptId)
  if (!projectName || !runID || !requestID || !key || permissionBusy.value[key]) return
  const isCurrent = () => appComponentMounted &&
    appContextFingerprint(props.ctx) === contextFingerprint &&
    selected.value?.name === projectName &&
    (selected.value?.uid ?? '') === projectUID &&
    activeAssistantThreadID.value === threadID
  if (!isCurrent()) return

  permissionErrors.value = { ...permissionErrors.value, [key]: '' }
  permissionBusy.value = { ...permissionBusy.value, [key]: decision }
  reviewPanelHold.value = { kind: 'approval', message, interrupt, runID, key, scopeKey, decision }
  conversationStatus.value = 'Working'
  let responseApplied = false
  try {
    if (!threadID) throw new Error('active assistant thread is missing')
    await api.respondAssistantTurn(context, projectName, threadID, runID, 'approval', { requestID, decision })
    responseApplied = true
    if (reviewPanelHold.value?.key === key) reviewPanelHold.value = null
    if (!isCurrent()) return
    markInterruptResolvedLocally(projectName, message.id, interrupt)
    await refreshSelectedProjectConversation(projectName)
    if (!isCurrent()) return
  } catch (e) {
    // Keep the durable interrupt pending until the response is accepted. A late
    // failure may retire its own hold, but must never patch another thread.
    if (!responseApplied && reviewPanelHold.value?.key === key) reviewPanelHold.value = null
    if (!isCurrent()) return
    await handleResumeFailure(projectName, key, e, {
      panelMessage: responseApplied ? 'Approval updated, but the conversation did not refresh. Reopen this project.' : 'Could not update approval. Try again.',
      isCurrent,
      setPanelError: (message) => {
        permissionErrors.value = { ...permissionErrors.value, [key]: message }
      },
      restorePending: responseApplied ? undefined : () => markInterruptPendingLocally(projectName, message.id, interrupt),
    })
  } finally {
    if (!isCurrent() && reviewPanelHold.value?.key === key) reviewPanelHold.value = null
    const next = { ...permissionBusy.value }
    delete next[key]
    permissionBusy.value = next
    if (isCurrent() && conversationStatus.value === 'Working') conversationStatus.value = ''
  }
}

async function submitFollowUpAnswer(message: ProjectMessageView, interrupt: ProjectAssistantUIInterruptRequest) {
  const projectName = message.projectID
  const projectUID = selected.value?.name === projectName ? selected.value.uid ?? '' : ''
  const threadID = activeAssistantThreadID.value
  const context = props.ctx
  const contextFingerprint = appContextFingerprint(context)
  const runID = interrupt.action?.runId
  const requestID = interrupt.action?.requestId
  const scopeKey = assistantActionScopePrefix(projectName, projectUID, threadID, contextFingerprint)
  const key = assistantActionKey(scopeKey, runID || '', requestID || interrupt.interruptId)
  const questions = followUpQuestions(interrupt)
  const values = followUpAnswers.value[key] || {}
  const responseAnswers = Object.fromEntries(questions.map((question) => [
    question.id,
    { answers: [(values[question.id] || '').trim()].filter(Boolean) },
  ]))
  if (!projectName || !runID || !requestID || !key || followUpBusy.value[key]) return
  const isCurrent = () => appComponentMounted &&
    appContextFingerprint(props.ctx) === contextFingerprint &&
    selected.value?.name === projectName &&
    (selected.value?.uid ?? '') === projectUID &&
    activeAssistantThreadID.value === threadID
  if (!isCurrent()) return
  if (questions.length === 0 || Object.values(responseAnswers).some((answer) => answer.answers.length === 0)) {
    followUpErrors.value = { ...followUpErrors.value, [key]: 'Answer each question before continuing.' }
    return
  }

  followUpErrors.value = { ...followUpErrors.value, [key]: '' }
  followUpBusy.value = { ...followUpBusy.value, [key]: true }
  reviewPanelHold.value = { kind: 'follow_up', message, interrupt, runID, key, scopeKey }
  conversationStatus.value = 'Working'
  let responseApplied = false
  try {
    if (!threadID) throw new Error('active assistant thread is missing')
    await api.respondAssistantTurn(context, projectName, threadID, runID, 'input', { requestID, answers: responseAnswers })
    responseApplied = true
    if (reviewPanelHold.value?.key === key) reviewPanelHold.value = null
    if (!isCurrent()) return
    markInterruptResolvedLocally(projectName, message.id, interrupt)
    await refreshSelectedProjectConversation(projectName)
    if (!isCurrent()) return
    const storedAnswers = { ...followUpAnswers.value }
    delete storedAnswers[key]
    followUpAnswers.value = storedAnswers
  } catch (e) {
    // Keep the durable interrupt pending until the response is accepted. A late
    // failure may retire its own hold, but must never patch another thread.
    if (!responseApplied && reviewPanelHold.value?.key === key) reviewPanelHold.value = null
    if (!isCurrent()) return
    await handleResumeFailure(projectName, key, e, {
      panelMessage: responseApplied ? 'Answer sent, but the conversation did not refresh. Reopen this project.' : 'Could not send answer. Try again.',
      isCurrent,
      setPanelError: (message) => {
        followUpErrors.value = { ...followUpErrors.value, [key]: message }
      },
      restorePending: responseApplied ? undefined : () => markInterruptPendingLocally(projectName, message.id, interrupt),
    })
  } finally {
    if (!isCurrent() && reviewPanelHold.value?.key === key) reviewPanelHold.value = null
    const next = { ...followUpBusy.value }
    delete next[key]
    followUpBusy.value = next
    if (isCurrent() && conversationStatus.value === 'Working') conversationStatus.value = ''
  }
}

function followUpQuestions(interrupt: ProjectAssistantUIInterruptRequest): ProjectAssistantFollowUpQuestion[] {
  return (interrupt.questions || []).map((question, index) => typeof question === 'string'
    ? { id: `question_${index + 1}`, question, isOther: true, options: [] }
    : question)
}

function submitReviewRequest(interrupt: ProjectAssistantInterruptView) {
  const request = pendingFollowUp.value
  if (request?.interrupt === interrupt) void submitFollowUpAnswer(request.message, interrupt)
}

function decideReviewRequest(interrupt: ProjectAssistantInterruptView, decision: 'allow' | 'deny') {
  const request = pendingApproval.value
  if (request?.interrupt === interrupt) void resolveToolPermission(request.message, interrupt, decision)
}

function updateFollowUpAnswer(interrupt: ProjectAssistantUIInterruptRequest, questionID: string, value: string) {
  const key = followUpKey(interrupt)
  followUpAnswers.value = {
    ...followUpAnswers.value,
    [key]: {
      ...(followUpAnswers.value[key] || {}),
      [questionID]: value,
    },
  }
}

function markInterruptResolvedLocally(projectName: string, assistantMessageID: string, interrupt: ProjectAssistantUIInterruptRequest) {
  applyAssistantInterrupt(projectName, assistantMessageID, { ...interrupt, status: 'resolved' })
}

function markInterruptPendingLocally(projectName: string, assistantMessageID: string, interrupt: ProjectAssistantUIInterruptRequest) {
  applyAssistantInterrupt(projectName, assistantMessageID, { ...interrupt, status: 'pending' })
}

async function handleResumeFailure(
  projectName: string,
  key: string,
  e: unknown,
  options: { panelMessage: string; setPanelError: (message: string) => void; restorePending?: () => void; isCurrent?: () => boolean },
) {
  if (options.isCurrent && !options.isCurrent()) return
  let refreshed = false
  try {
    await refreshSelectedProjectConversation(projectName)
    refreshed = true
  } catch {
    if (!options.isCurrent || options.isCurrent()) options.restorePending?.()
    // Keep the original resume failure visible below.
  }
  if (options.isCurrent && !options.isCurrent()) return
  if (hasPendingInterruptKey(key)) {
    options.setPanelError(options.panelMessage)
    return
  }
  if (refreshed) {
    return
  }
  error.value = e instanceof Error ? e.message : String(e)
}

function projectMessagesForConversation(source: ProjectMessageView[]): ProjectMessageView[] {
  return orderConversationMessages(hideCommentaryRepresentedInTrace(source))
}

function assistantMessageIDForThreadItem(item: ProjectAssistantThreadItem, turnID = ''): string {
  const explicit = item.assistantMessageID?.trim()
  if (explicit) return explicit
  if (item.phase === 'commentary') {
    const derived = /^commentary-(.+)-(\d+)$/u.exec(item.id.trim())?.[1]?.trim()
    if (derived) return derived
  }
  if (item.type === 'agentMessage') return item.id
  const scopedTurnID = item.turnID || turnID
  const scoped = messages.value.filter((message) => {
    if (message.role !== 'assistant') return false
    if (message.metadata?.assistantPhase === 'commentary') return false
    return !scopedTurnID || message.metadata?.assistantTurnID === scopedTurnID
  })
  return scoped[scoped.length - 1]?.id
    || (activeAssistantRun?.id === scopedTurnID ? activeAssistantRun.activeMessageID : '')
}

function assistantMessageIndexForThreadItem(item: ProjectAssistantThreadItem, turnID = ''): number {
  if (item.phase === 'commentary') return -1
  const messageID = assistantMessageIDForThreadItem(item, turnID)
  if (!messageID) return -1
  return messages.value.findIndex((message) =>
    message.role === 'assistant' && message.metadata?.assistantPhase !== 'commentary' && (message.id === messageID || message.metadata?.assistantMessageID === messageID),
  )
}

function updateActiveRunFromAssistantItem(item: ProjectAssistantThreadItem, runID: string, projectName: string) {
  const itemRun = assistantThreadItemToRun(item)
  const current = activeAssistantRun
  if (!itemRun || !current || current.id !== runID) return
  const isCurrentSegment = itemRun.activeMessageID === current.activeMessageID
  const isReplacementSegment = itemRun.revision > current.revision
  if (!isCurrentSegment && !isReplacementSegment) return
  const next: AssistantRun = {
    ...current,
    ...itemRun,
    id: runID,
    clientRequestID: current.clientRequestID,
    userMessageID: current.userMessageID,
  }
  const message = messages.value.find((candidate) =>
    candidate.role === 'assistant' &&
    candidate.metadata?.assistantPhase !== 'commentary' &&
    (candidate.id === next.activeMessageID || candidate.metadata?.assistantMessageID === next.activeMessageID),
  )
  if (message) {
    // Agent-message updates can carry the terminal revision before the
    // separate turn.interrupted event. Route them through the canonical
    // snapshot transition so the local stop latch, streaming state, and
    // controller all settle even when a recovery list advances the SSE cursor
    // past that later lifecycle event.
    applyAssistantSnapshot({ run: next, message }, projectName, 'stream')
    return
  }
  setActiveAssistantRun(next)
  assistantRunRevisions[runID] = next
  activeAssistantProject = selected.value?.name ?? activeAssistantProject
  assistantRunController.setRevision(next.revision)
  messageStreaming.value = assistantRunRequiresLiveControls(next)
}

interface AssistantPlanEventVersion {
  revision?: number
  sequence?: number
  eventSequence?: number
}

function finiteAssistantPlanVersion(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : undefined
}

function assistantPlanEventVersion(item: ProjectAssistantThreadItem, event: ProjectAssistantThreadEvent): AssistantPlanEventVersion {
  return {
    revision: finiteAssistantPlanVersion(item.revision) ?? finiteAssistantPlanVersion(item.data?.revision),
    sequence: finiteAssistantPlanVersion(item.sequence) ?? finiteAssistantPlanVersion(event.sequence),
    eventSequence: finiteAssistantPlanVersion(event.sequence),
  }
}

function assistantPlanEventIsNewer(
  metadata: Record<string, unknown>,
  item: ProjectAssistantThreadItem,
  event: ProjectAssistantThreadEvent,
): boolean {
  const incoming = assistantPlanEventVersion(item, event)
  const current: AssistantPlanEventVersion = {
    revision: finiteAssistantPlanVersion(metadata.assistantPlanRevision)
      ?? (metadata.assistantPlan !== undefined ? finiteAssistantPlanVersion(metadata.assistantRevision) : undefined),
    sequence: finiteAssistantPlanVersion(metadata.assistantPlanSequence),
    eventSequence: finiteAssistantPlanVersion(metadata.assistantPlanEventSequence),
  }
  let compared = false
  for (const [currentValue, incomingValue] of [
    [current.revision, incoming.revision],
    [current.sequence, incoming.sequence],
    [current.eventSequence, incoming.eventSequence],
  ] as Array<[number | undefined, number | undefined]>) {
    if (currentValue === undefined || incomingValue === undefined) continue
    compared = true
    if (incomingValue < currentValue) return false
    if (incomingValue > currentValue) return true
  }
  if (compared) return false
  // A pre-versioned durable snapshot has no safe ordering basis. Accept the
  // first versioned live event so subsequent reconnects are protected; reject
  // unversioned replacements rather than allowing them to erase progress.
  return metadata.assistantPlan === undefined || incoming.revision !== undefined || incoming.sequence !== undefined || incoming.eventSequence !== undefined
}

function applyAssistantThreadEvent(event: ProjectAssistantThreadEvent, projectName: string, runID: string) {
  const payload = event.payload ?? {}
  const rawItem = payload.item as ProjectAssistantThreadItem | undefined
  const rawThread = payload.thread as Partial<ProjectAssistantThread> | undefined
  const eventThreadID = typeof rawThread?.id === 'string' && rawThread.id
    ? rawThread.id
    : event.threadID
  const threadScopeKey = threadReasoningPreferenceScopeKey(eventThreadID, projectName)
  if (event.sequence > (assistantThreadEventSequences.get(threadScopeKey) ?? 0)) {
    assistantThreadEventSequences.set(threadScopeKey, event.sequence)
  }
  if (rawThread && Object.prototype.hasOwnProperty.call(rawThread, 'reasoningEffortByModel') &&
    event.sequence > (assistantThreadReasoningEventSequences.get(threadScopeKey) ?? 0)) {
    assistantThreadReasoningEventSequences.set(threadScopeKey, event.sequence)
  }
  if (event.type === 'thread.updated' || event.type === 'thread.title.updated' || rawThread?.title !== undefined || typeof payload.title === 'string') {
    const title = typeof rawThread?.title === 'string'
      ? rawThread.title
      : typeof payload.title === 'string'
        ? payload.title
        : undefined
    const threadPatch: Partial<ProjectAssistantThread> = {
      ...(title !== undefined ? (title ? { title } : { title: undefined }) : {}),
      ...(typeof rawThread?.status === 'string' ? { status: rawThread.status as ProjectAssistantThread['status'] } : {}),
      ...(typeof rawThread?.updatedAt === 'string' ? { updatedAt: rawThread.updatedAt } : {}),
    }
    if (rawThread && Object.prototype.hasOwnProperty.call(rawThread, 'reasoningEffortByModel')) {
      threadPatch.reasoningEffortByModel = rawThread.reasoningEffortByModel ?? {}
    }
    if (Object.keys(threadPatch).length) updateAssistantThreadFromEvent(eventThreadID, threadPatch)
  }
  if (event.type === 'item.delta' && event.itemID) {
    const delta = typeof payload.delta === 'string' ? payload.delta : ''
    if (delta) {
      let index = messages.value.findIndex((message) =>
        message.role === 'assistant' && (message.id === event.itemID || message.metadata?.assistantMessageID === event.itemID),
      )
      // The mirror guarantees item.started before item.delta, but creating a
      // placeholder here makes the stream lossless across reconnect races and
      // old servers that did not persist the started event.
      if (index < 0) index = ensureAssistantMessage(projectName, event.itemID, event.turnID || runID)
      const next = [...messages.value]
      next[index] = { ...next[index], content: next[index].content + delta }
      messages.value = next
    }
  } else if (rawItem?.id && (rawItem.type === 'userMessage' || rawItem.type === 'agentMessage')) {
    const role = rawItem.type === 'userMessage' ? 'user' : 'assistant'
    if (role === 'user') reconcileAcceptedAssistantOptimisticMessages(projectName, eventThreadID, [rawItem], null)
    if (role === 'assistant' && rawItem.phase === 'commentary') {
      const assistantMessageID = assistantMessageIDForThreadItem(rawItem, event.turnID || runID)
      if (assistantMessageID) {
        let ownerIndex = messages.value.findIndex((message) =>
          message.role === 'assistant' &&
          message.metadata?.assistantPhase !== 'commentary' &&
          (message.id === assistantMessageID || message.metadata?.assistantMessageID === assistantMessageID),
        )
        // A reconnect can deliver the commentary item before the owner start
        // event. Create the owner placeholder, then append commentary to its
        // canonical progress trace instead of rendering a second message.
        if (ownerIndex < 0) ownerIndex = ensureAssistantMessage(projectName, assistantMessageID, event.turnID || runID)
        const owner = messages.value[ownerIndex]
        // The payload sequence is zero for commentary lifecycle items, while
        // the event sequence is only an SSE cursor. `append...` derives the
        // stable domain progress sequence from the canonical commentary ID.
        const projectedOwner = toProjectMessageView(appendAssistantCommentaryToMessage(owner, rawItem))
        messages.value = messages.value.map((message, index) => index === ownerIndex ? projectedOwner : message)
      }
    } else {
      const messageID = role === 'assistant' && rawItem.phase !== 'commentary'
        ? assistantMessageIDForThreadItem(rawItem, event.turnID || runID)
        : rawItem.id
      const existing = messages.value.find((message) => message.id === messageID || message.id === rawItem.id)
      const itemRun = role === 'assistant' ? assistantThreadItemToRun(rawItem) : undefined
      const itemContent = rawItem.content ?? ''
      const existingContent = existing?.content ?? ''
      const userAssistantSkills = role === 'user' ? assistantSkillsFromThreadItem(rawItem) : []
      const userContextResources = role === 'user' ? assistantContextResourcesFromThreadItem(rawItem) : []
      const userContentParts = role === 'user' ? assistantContentPartsFromThreadItem(rawItem) : []
      const coordinates = assistantThreadMessageCoordinates(rawItem, event, existing)
      const metadata: Record<string, unknown> = {
        ...(existing?.metadata ?? {}),
        assistantThreadSequence: coordinates.assistantThreadSequence,
        ...(userAssistantSkills.length ? { assistantSkills: userAssistantSkills } : {}),
        ...(userContextResources.length ? { assistantContextResources: userContextResources } : {}),
        ...(userContentParts.length ? { assistantContentParts: userContentParts } : {}),
        ...(role === 'assistant' ? {
          assistantStatus: itemRun?.status ?? (rawItem.phase === 'commentary' && rawItem.status === 'completed' ? 'completed' : 'running'),
          ...(rawItem.createdAt ? { assistantMessageCreatedAt: rawItem.createdAt } : {}),
          assistantMessageID: rawItem.assistantMessageID || messageID,
          ...(rawItem.turnID ? { assistantTurnID: rawItem.turnID } : {}),
          ...(itemRun ? { assistantMode: itemRun.mode, assistantRevision: itemRun.revision } : {}),
          ...(rawItem.error ? { assistantError: rawItem.error } : {}),
          ...(rawItem.phase ? { assistantPhase: rawItem.phase } : {}),
        } : {}),
        ...(role === 'assistant' && rawItem.data?.assistantWorkedDurationMS != null ? { assistantWorkedDurationMS: rawItem.data.assistantWorkedDurationMS } : {}),
        ...(role === 'assistant' && rawItem.data?.assistantProgress ? { assistantProgress: rawItem.data.assistantProgress } : {}),
        ...(role === 'assistant' && rawItem.data?.assistantVerification ? { assistantVerification: rawItem.data.assistantVerification } : {}),
      }
      const projected = toProjectMessageView({
        id: messageID,
        projectID: projectName,
        actorID: role === 'user' ? rawItem.actorID : undefined,
        role,
        content: existingContent.length >= itemContent.length && existingContent.startsWith(itemContent) ? existingContent : itemContent,
        metadata,
        createdAt: coordinates.createdAt,
      })
      messages.value = existing
        ? messages.value.map((message) => message.id === existing.id ? projected : message)
        : [...messages.value, projected]
      if (role === 'assistant') updateActiveRunFromAssistantItem(rawItem, runID, projectName)
    }
  } else if (rawItem?.id && event.turnID) {
    const assistantIndex = assistantMessageIndexForThreadItem(rawItem, event.turnID)
    if (assistantIndex >= 0) {
      const next = [...messages.value]
      const assistant = next[assistantIndex]
      const metadata = { ...(assistant.metadata ?? {}) }
      if ((rawItem.type === 'dynamicToolCall' || rawItem.type === 'modelInput') && rawItem.data) {
        metadata.assistantActionFeed = upsertAssistantActionFeed(metadata.assistantActionFeed, rawItem)
      } else if (rawItem.type === 'plan' && rawItem.data) {
        if (assistantPlanEventIsNewer(metadata, rawItem, event)) {
          const version = assistantPlanEventVersion(rawItem, event)
          metadata.assistantPlan = rawItem.data
          if (version.revision !== undefined) metadata.assistantPlanRevision = version.revision
          if (version.sequence !== undefined) metadata.assistantPlanSequence = version.sequence
          if (version.eventSequence !== undefined) metadata.assistantPlanEventSequence = version.eventSequence
        }
      }
      next[assistantIndex] = toProjectMessageView({ ...assistant, metadata })
      messages.value = next
    }
  }

  const interrupt = payload.interrupt as ProjectAssistantUIInterruptRequest | undefined
  if ((event.type === 'approval.requested' || event.type === 'input.requested') && interrupt) {
    const assistantMessageID = interrupt.action?.assistantMessageId
      || activeAssistantRun?.activeMessageID
    const index = assistantMessageID
      ? messages.value.findIndex((message) => message.role === 'assistant' && message.metadata?.assistantPhase !== 'commentary' && (message.id === assistantMessageID || message.metadata?.assistantMessageID === assistantMessageID))
      : lastAssistantMessageIndex(messages.value)
    if (index >= 0) {
      const next = [...messages.value]
      const message = next[index]
      next[index] = toProjectMessageView({ ...message, metadata: { ...(message.metadata ?? {}), assistantInterrupt: interrupt } })
      messages.value = next
    }
    if (activeAssistantRun?.id === runID) {
      const currentRun = activeAssistantRun
      const nextRun = reconcileAssistantRunInterrupt(
        currentRun,
        event.type,
        interrupt.action?.requestId || event.requestID || '',
      )
      setActiveAssistantRun(nextRun)
      assistantRunRevisions[runID] = nextRun
      assistantRunController.setRevision(nextRun.revision)
    }
  }
  if (event.type === 'approval.resolved' || event.type === 'input.resolved') {
    const requestID = event.requestID || (typeof payload.requestID === 'string' ? payload.requestID : '')
    messages.value = messages.value.map((message) => message.role === 'assistant'
      ? toProjectMessageView({
          ...message,
          metadata: Object.fromEntries(Object.entries(message.metadata ?? {}).filter(([key, value]) => {
            if (key !== 'assistantInterrupt') return true
            if (!requestID) return false
            const interrupt = value as ProjectAssistantUIInterruptRequest
            return interrupt?.action?.requestId !== requestID
          })),
        })
      : message)
    if (activeAssistantRun?.id === runID && !assistantRunTerminal(activeAssistantRun.status)) {
      const currentRun = activeAssistantRun
      const nextRun = reconcileAssistantRunInterrupt(currentRun, event.type, requestID)
      setActiveAssistantRun(nextRun)
      assistantRunRevisions[runID] = nextRun
      assistantRunController.setRevision(nextRun.revision)
      messageStreaming.value = true
      conversationStatus.value = 'Working'
    }
  }
  if ((event.type === 'turn.completed' || event.type === 'turn.failed' || event.type === 'turn.interrupted') && activeAssistantRun?.id === runID) {
    const status: 'completed' | 'failed' | 'interrupted' = event.type === 'turn.completed' ? 'completed' : event.type === 'turn.interrupted' ? 'interrupted' : 'failed'
    const message = messages.value.find((candidate) => candidate.role === 'assistant' &&
      candidate.metadata?.assistantPhase !== 'commentary' &&
      (candidate.id === activeAssistantRun?.activeMessageID || candidate.metadata?.assistantMessageID === activeAssistantRun?.activeMessageID))
    if (message) {
      const rawError = message.metadata?.assistantError
      const error = activeAssistantRun.error || (rawError && typeof rawError === 'object' && typeof (rawError as { message?: unknown }).message === 'string'
        ? { message: (rawError as { message: string }).message, errorInfo: typeof (rawError as { errorInfo?: unknown }).errorInfo === 'string' ? (rawError as { errorInfo: string }).errorInfo : undefined }
        : undefined)
      applyAssistantSnapshot({ run: { ...reconcileAssistantRunTerminal(activeAssistantRun, status), error }, message }, projectName, 'stream')
    }
  }
}

function lastAssistantMessageIndex(source: ProjectMessageView[]): number {
  for (let index = source.length - 1; index >= 0; index--) {
    if (source[index].role === 'assistant' && source[index].metadata?.assistantPhase !== 'commentary') return index
  }
  return -1
}

function toProjectMessageView(message: ProjectMessage): ProjectMessageView {
  const viewStatus = projectMessageViewStatus(message)
  const plan = projectMessagePlan(message)
  const actionFeed = projectMessageActionFeed(message)
  const progress = projectMessageProgress(message)
  const interrupt = projectMessageInterrupt(message)
  if (!viewStatus && !plan && actionFeed.length === 0 && !progress && !interrupt) return message
  return {
    ...message,
    ...(viewStatus ? { viewStatus } : {}),
    ...(plan ? { plan } : {}),
    ...(actionFeed.length > 0 ? { actionFeed } : {}),
    ...(progress ? { progress } : {}),
    ...(interrupt ? { interrupt } : {}),
  }
}

function projectMessageProgress(message: ProjectMessage): AssistantProgress | undefined {
  if (message.role !== 'assistant') return undefined
  return parseAssistantProgress(message.metadata?.assistantProgress)
}

function projectMessageAssistantStatus(message: ProjectMessage): ReturnType<typeof normalizeAssistantRunStatus> {
  return normalizeAssistantRunStatus(message.metadata?.assistantStatus)
}

function assistantMessageOwnsActiveRun(message: ProjectMessageView): boolean {
  activeAssistantRunRevision.value
  const activeRun = activeAssistantRun
  if (!activeRun || message.role !== 'assistant' || message.metadata?.assistantPhase === 'commentary') return false
  return activeRun.activeMessageID === message.id || (
    message.metadata?.assistantMessageID === activeRun.activeMessageID &&
    message.id === message.metadata.assistantMessageID
  )
}

function assistantRunStatusForMessage(message: ProjectMessageView | undefined): ReturnType<typeof normalizeAssistantRunStatus> {
  if (message && !assistantMessageOwnsActiveRun(message)) return projectMessageAssistantStatus(message)
  if (assistantStopRequested.value) return 'stopping'
  return normalizeAssistantRunStatus(activeAssistantRun?.status)
}

function assistantMessageTimestamp(message: ProjectMessageView): string {
  const recorded = message.metadata?.assistantMessageCreatedAt
  return typeof recorded === 'string' ? recorded : message.createdAt
}

function assistantProgressClosed(message: ProjectMessageView): boolean {
  return assistantRunTerminal(assistantRunStatusForMessage(message))
}

function assistantProgressStopping(message: ProjectMessageView): boolean {
  return assistantRunStatusForMessage(message) === 'stopping'
}

/** Map the provider-owned run lifecycle onto AgentKit's neutral progress view. */
function assistantTurnProgressStatus(message: ProjectMessageView | undefined): AITurnProgressStatus {
  if (message?.viewStatus === 'interrupted') return 'interrupted'
  switch (assistantRunStatusForMessage(message)) {
    case 'pending_permission':
    case 'pending_input':
      return 'waiting'
    case 'running':
      return 'running'
    case 'stopping':
      return 'stopping'
    case 'completed':
      return 'completed'
    case 'failed':
      return 'failed'
    case 'interrupted':
      return 'interrupted'
    case 'aborted':
      return 'aborted'
    default:
      // A persisted progress snapshot without an authoritative run status is
      // unresolved; it must not be presented as actively running.
      return 'pending'
  }
}

function assistantProgressHeaderVisible(message: ProjectMessageView): boolean {
  return Boolean(message.progress?.messages.length || message.actionFeed?.length ||
    (assistantMessageOwnsActiveRun(message) && !assistantProgressClosed(message)))
}

function assistantMeasuredWork(message: ProjectMessageView): number | undefined {
  const measured = message.metadata?.assistantWorkedDurationMS
  if (typeof measured === 'number' && Number.isSafeInteger(measured) && measured >= 0) {
    return measured
  }
  return message.progress?.workedDurationMs || undefined
}

function assistantWorkedLabel(message: ProjectMessageView): string {
  const status = assistantTurnProgressStatus(message)
  if (status === 'pending' || status === 'waiting') return ''
  const durationMs = assistantMessageOwnsActiveRun(message) ? activeAssistantWorkDuration.value : assistantMeasuredWork(message)
  return durationMs === undefined ? '' : formatAssistantWorkedDuration(durationMs)
}

function assistantTraceBlocks(message: ProjectMessageView): AssistantTraceBlock[] {
  return buildAssistantTrace(message.progress, message.actionFeed ?? [])
}

function projectMessagePlan(message: ProjectMessage): AssistantPlan | undefined {
  return parseAssistantPlan(message.metadata?.assistantPlan)
}

function projectMessageViewStatus(message: ProjectMessage): ProjectMessageViewStatus | undefined {
  if (message.role !== 'assistant') return undefined
  return String(message.metadata?.assistantStatus ?? '').trim().toLowerCase() === 'interrupted' ? 'interrupted' : undefined
}

function projectMessageActionFeed(message: ProjectMessage): ProjectAssistantActionFeedItem[] {
  if (message.role !== 'assistant') return []
  return parseAssistantActionFeed(message.metadata?.assistantActionFeed)
}

function projectMessageInterrupt(message: ProjectMessage): ProjectAssistantInterruptView | undefined {
  if (message.role !== 'assistant') return undefined
  const raw = message.metadata?.assistantInterrupt
  return parseAssistantInterrupt(raw)
}

function isAbortError(err: unknown): boolean {
  return err instanceof DOMException
    ? err.name === 'AbortError'
    : err instanceof Error && err.name === 'AbortError'
}

function openTool(tool: ProviderTool) {
  revealWorkbenchPane()
  trackWorkbenchTab('provider')
  workbench.value = openWorkbenchProviderTool(workbench.value, tool)
  toolError.value = null
}

function openToolFull() {
  const tool = activeProviderTool.value
  if (!tool) return
  const path = tool.path ? `/${tool.path.replace(/^\/+/, '')}` : ''
  window.location.assign(portalHref(`/ui/providers/${tool.providerName}${path}`, props.ctx))
}

async function mountActiveProviderTool() {
  if (!providerCatalogMatchesCurrentContext()) {
    // A restored provider tab may remain visible while its catalog is being
    // refreshed. Do not turn its old descriptor into a mounted element until
    // the current identity's catalog has loaded successfully.
    toolState.value = 'idle'
    toolError.value = null
    detachMountedTool()
    return
  }
  const tool = activeProviderTool.value
  const host = toolHostRef.value
  if (!activeProviderToolRef.value) return
  if (!tool) {
    toolState.value = 'error'
    toolError.value = 'Provider view is unavailable.'
    detachMountedTool()
    return
  }
  if (!host) return

  const serial = toolLoadSerial
  toolState.value = 'loading'
  toolError.value = null
  detachMountedTool()

  try {
    const tag = tagForProvider(tool.providerName)
    await ensureProviderScript(tool)
    if (serial !== toolLoadSerial || activeProviderTool.value?.id !== tool.id) return

    const el = document.createElement(tag) as HTMLElement & { railgridContext?: unknown }
    el.className = 'block h-full min-h-0 w-full overflow-auto'
    el.style.height = '100%'
    el.addEventListener('railgrid-navigate', onNestedProviderNavigate)
    host.replaceChildren(el)
    mountedToolEl.value = el
    pushToolContext()
    toolState.value = 'ready'
  } catch (e) {
    if (serial !== toolLoadSerial) return
    toolState.value = 'error'
    toolError.value = e instanceof Error ? e.message : String(e)
  }
}

function retryActiveProviderTool(): void {
  if (activeWorkbenchTab.value?.kind !== 'provider' || !activeProviderTool.value) return
  toolLoadSerial += 1
  toolState.value = 'loading'
  toolError.value = null
  detachMountedTool()
  void nextTick(() => void mountActiveProviderTool())
}

async function ensureProviderScript(tool: ProviderTool) {
  const tag = tagForProvider(tool.providerName)
  if (customElements.get(tag)) return

  const scriptID = `railgrid-project-tool-${tool.providerName}`
  if (!document.getElementById(scriptID)) {
    await new Promise<void>((resolve, reject) => {
      const script = document.createElement('script')
      script.id = scriptID
      script.src = `/ui/providers/${tool.providerName}/main.js?v=${encodeURIComponent(tool.provider.version ?? '0')}`
      script.async = true
      script.onload = () => resolve()
      script.onerror = () => reject(new Error(`failed to load ${script.src}`))
      document.head.appendChild(script)
    })
  }

  await Promise.race([
    customElements.whenDefined(tag),
    new Promise<never>((_, reject) => setTimeout(() => reject(new Error(`${tag} did not register`)), 5000)),
  ])
}

function pushToolContext() {
  const el = mountedToolEl.value as (HTMLElement & { railgridContext?: unknown }) | null
  const tool = activeProviderTool.value
  if (!el || !tool) return
  el.railgridContext = {
    subPath: tool.path,
    token: props.ctx?.token,
    user: props.ctx?.user,
    tenant: props.ctx?.tenant,
    theme: props.ctx?.theme,
    basePath: `/ui/providers/${tool.providerName}`,
    navigationBasePath: portalHref(`/providers/${tool.providerName}`, props.ctx),
    orgUUID: props.ctx?.orgUUID,
    workspaceUUID: props.ctx?.workspaceUUID,
  }
}

function onNestedProviderNavigate(e: Event) {
  e.stopPropagation()
  const detail = (e as CustomEvent<{ path?: unknown; replace?: unknown }>).detail
  const path = (typeof detail?.path === 'string' ? detail.path : '').replace(/^\/+/, '')
  const tab = activeWorkbenchTab.value
  if (!tab || tab.kind !== 'provider') return
  // A cancelable nested-provider event uses preventDefault as a synchronous
  // acknowledgement that App Studio owns this navigation. Without it, a
  // provider with standalone hash fallback also mutates the outer URL.
  e.preventDefault()
  // Nested provider tabs have one persisted descriptor rather than their own
  // shell history stack. Updating that descriptor in place is therefore the
  // equivalent of both push and replace navigation, while accepting optional
  // replace metadata keeps the nested event contract aligned with the shell.
  workbench.value = updateWorkbenchProviderToolPath(workbench.value, tab.id, path)
  void nextTick(pushToolContext)
}

function detachMountedTool() {
  if (mountedToolEl.value) {
    mountedToolEl.value.removeEventListener('railgrid-navigate', onNestedProviderNavigate)
  }
  toolHostRef.value?.replaceChildren()
  mountedToolEl.value = null
}

function startResize(e: PointerEvent) {
  if (!splitRegionRef.value || window.innerWidth < 768) return
  const target = e.currentTarget
  if (!(target instanceof HTMLElement)) return
  stopResize()
  e.preventDefault()
  e.stopPropagation()
  splitResizePointerID = e.pointerId
  splitResizeTarget = target
  splitResizing.value = true
  try {
    target.setPointerCapture(e.pointerId)
  } catch {
    // Pointer capture is unavailable in a few embedded browser contexts; the
    // window listeners remain as a best-effort fallback.
  }
  window.addEventListener('pointermove', resizeWorkspace)
  window.addEventListener('pointerup', stopResize)
  window.addEventListener('pointercancel', stopResize)
  window.addEventListener('blur', stopResize)
}

function splitPercentFromPointer(clientX: number, rect: Pick<DOMRect, 'left' | 'width'>, minimumWidth = 0): number | null {
  if (!Number.isFinite(clientX) || !Number.isFinite(rect.left) || !Number.isFinite(rect.width) || rect.width <= 0) return null
  const pct = ((clientX - rect.left) / rect.width) * 100
  const minimumPercent = Number.isFinite(minimumWidth) && minimumWidth > 0
    ? Math.min(SPLIT_MAX_PERCENT, Math.max(SPLIT_MIN_PERCENT, (minimumWidth / rect.width) * 100))
    : SPLIT_MIN_PERCENT
  return Math.min(SPLIT_MAX_PERCENT, Math.max(minimumPercent, pct))
}

function resizeWorkspace(e: PointerEvent) {
  if (!splitResizing.value) return
  if (splitResizePointerID !== null && e.pointerId !== splitResizePointerID) return
  const splitRegion = splitRegionRef.value
  if (!splitRegion) return
  const rect = splitRegion.getBoundingClientRect()
  splitRegionWidth.value = rect.width
  const pct = splitPercentFromPointer(e.clientX, rect, conversationMinimumWidth.value)
  if (pct === null) return
  splitWidth.value = pct
}

function stopResize(event?: Event) {
  const pointerID = event && 'pointerId' in event && typeof event.pointerId === 'number' ? event.pointerId : null
  if (pointerID !== null && splitResizePointerID !== null && pointerID !== splitResizePointerID) return
  const wasResizing = splitResizing.value
  const target = splitResizeTarget
  const activePointerID = splitResizePointerID
  splitResizing.value = false
  splitResizePointerID = null
  splitResizeTarget = null
  window.removeEventListener('pointermove', resizeWorkspace)
  window.removeEventListener('pointerup', stopResize)
  window.removeEventListener('pointercancel', stopResize)
  window.removeEventListener('blur', stopResize)
  if (target && activePointerID !== null) {
    try {
      if (target.hasPointerCapture(activePointerID)) target.releasePointerCapture(activePointerID)
    } catch {
      // The target may already have been detached after capture was lost.
    }
  }
  if (wasResizing) {
    syncSplitRegionGeometry()
    persistSplitWidth()
  }
}

function handleResizeKeydown(event: KeyboardEvent) {
  if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return
  const splitRegion = splitRegionRef.value
  const width = splitRegion?.getBoundingClientRect().width ?? splitRegionWidth.value
  const minimum = splitMinimumPercentForWidth(width, conversationMinimumWidth.value)
  const current = clampSplitPercentForWidth(splitWidth.value, width, conversationMinimumWidth.value)
  const step = event.shiftKey ? 8 : 2
  const next = event.key === 'Home'
    ? minimum
    : event.key === 'End'
      ? SPLIT_MAX_PERCENT
      : current + (event.key === 'ArrowRight' ? step : -step)
  splitWidth.value = Math.min(SPLIT_MAX_PERCENT, Math.max(minimum, next))
  splitRegionWidth.value = Number.isFinite(width) && width > 0 ? width : splitRegionWidth.value
  persistSplitWidth()
  event.preventDefault()
}

function conversationMinimumWidthForLayout(layoutWidth: number): number {
  const safeLayoutWidth = Number.isFinite(layoutWidth) && layoutWidth > 0 ? layoutWidth : 0
  return CONVERSATION_BASE_MIN_WIDTH + safeLayoutWidth
}

function splitMinimumPercentForWidth(width: number, minimumWidth = CONVERSATION_BASE_MIN_WIDTH): number {
  if (!Number.isFinite(width) || width <= 0) return SPLIT_MIN_PERCENT
  return Math.min(SPLIT_MAX_PERCENT, Math.max(SPLIT_MIN_PERCENT, (minimumWidth / width) * 100))
}

function clampSplitPercentForWidth(value: number, width: number, minimumWidth = CONVERSATION_BASE_MIN_WIDTH): number {
  const minimum = splitMinimumPercentForWidth(width, minimumWidth)
  const safeValue = Number.isFinite(value) ? value : 38
  return Math.min(SPLIT_MAX_PERCENT, Math.max(minimum, safeValue))
}

function persistSplitWidth() {
  try {
    localStorage.setItem(SPLIT_WIDTH_KEY, String(splitWidth.value))
  } catch {
    // Split layout is a progressive preference; storage failures are harmless.
  }
}

function syncSplitRegionGeometry() {
  const rect = splitRegionRef.value?.getBoundingClientRect()
  if (!rect || !Number.isFinite(rect.width) || rect.width <= 0) {
    splitRegionWidth.value = 0
    return
  }
  splitRegionWidth.value = rect.width
  const next = clampSplitPercentForWidth(splitWidth.value, rect.width, conversationMinimumWidth.value)
  if (next !== splitWidth.value) {
    splitWidth.value = next
    persistSplitWidth()
  }
}

function observeSplitRegion() {
  splitRegionResizeObserver?.disconnect()
  splitRegionResizeObserver = undefined
  syncSplitRegionGeometry()
  const splitRegion = splitRegionRef.value
  if (!splitRegion || typeof ResizeObserver === 'undefined') return
  splitRegionResizeObserver = new ResizeObserver(syncSplitRegionGeometry)
  splitRegionResizeObserver.observe(splitRegion)
}

function handleSplitViewportResize() {
  syncSplitRegionGeometry()
}

function readSplitWidth(): number {
  try {
    const raw = Number(localStorage.getItem(SPLIT_WIDTH_KEY))
    if (Number.isFinite(raw) && raw >= SPLIT_MIN_PERCENT && raw <= SPLIT_MAX_PERCENT) return raw
  } catch {
    // A blocked localStorage should not prevent the project from rendering.
  }
  return 38
}

function tagForProvider(name: string): string {
  return `railgrid-provider-${name}`
}

function projectTimestamp(project: Project): string {
  return formatRelativeTime(project.updatedAt ?? project.createdAt)
}

function formatRelativeTime(value?: string | null, numeric: Intl.RelativeTimeFormatNumeric = 'auto'): string {
  if (!value) return ''
  const date = new Date(value)
  const elapsedSeconds = Math.round((date.getTime() - Date.now()) / 1000)
  if (numeric === 'always' && Math.abs(elapsedSeconds) < 45) return 'just now'
  const units: Array<[Intl.RelativeTimeFormatUnit, number]> = [
    ['year', 60 * 60 * 24 * 365],
    ['month', 60 * 60 * 24 * 30],
    ['week', 60 * 60 * 24 * 7],
    ['day', 60 * 60 * 24],
    ['hour', 60 * 60],
    ['minute', 60],
    ['second', 1],
  ]
  const formatter = new Intl.RelativeTimeFormat(undefined, { numeric })
  for (const [unit, secondsInUnit] of units) {
    if (Math.abs(elapsedSeconds) >= secondsInUnit || unit === 'second') {
      return formatter.format(Math.round(elapsedSeconds / secondsInUnit), unit)
    }
  }
  return ''
}

function escapeHtml(value: string): string {
  return value
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;')
}

function normalizeAssistantMarkdown(value: string): string {
  // Markdown requires a space after heading markers, but model output sometimes omits it.
  return value.replace(/^(#{2,6})([A-Za-z][^\n]*)$/gm, '$1 $2')
}

function renderMessageContent(content: string, role: ProjectMessage['role'], message?: ProjectMessageView): string {
  if (role !== 'user') return assistantMarkdown.render(normalizeAssistantMarkdown(content))
  if (message) {
    const parts = assistantContentPartsForMessage(message)
    if (parts.length) {
      const skills = assistantSkillsForMessage(message)
      const resources = assistantContextResourcesForMessage(message)
      const rendered = parts.map((part) => {
        if (part.type === 'text') return escapeHtml(part.text).replace(/\n/g, '<br />')
        if (part.type === 'skill') {
          const skill = skills.find((candidate) => candidate.id === part.skillID)
          const label = skill?.name || part.skillID
          return `<span class="assistant-message-chip inline-flex max-w-full items-center gap-1 rounded-sm border border-accent/30 bg-accent/10 px-1.5 py-0.5 align-baseline font-mono text-[11px] leading-4 text-accent" title="${escapeHtml(skill?.scope ? `${label} · ${skill.scope}` : label)}">@ ${escapeHtml(label)}</span>`
        }
        if (part.type === 'resource') {
          const resource = resources[part.resourceIndex]
          if (!resource) return ''
          const label = resource.resourceRef.name
          return `<span class="assistant-message-chip inline-flex max-w-full items-center gap-1 rounded-sm border border-accent/30 bg-accent/10 px-1.5 py-0.5 align-baseline font-mono text-[11px] leading-4 text-accent" title="${escapeHtml(`${resource.provider} · ${resource.resourceRef.kind} · ${label}`)}"># ${escapeHtml(label)}</span>`
        }
        // Annotations render as a single thread attachment outside the prose
        // bubble. Keeping them out of v-html also lets Vue escape the target
        // snapshot and user comment independently in the detail popover.
        return ''
      }).join('')
      // Once durable content parts exist they are the only display authority.
      // `message.content` may be the server-normalized model context (including
      // untrusted annotation envelopes), so it must never become a UI fallback.
      return rendered
    }
  }
  return escapeHtml(content).replace(/\n/g, '<br />')
}

function assistantSkillsForMessage(message: ProjectMessageView): ProjectAssistantSkill[] {
  return projectAssistantSkills(message.metadata?.assistantSkills)
}

function assistantContextResourcesForMessage(message: ProjectMessageView): ProjectAssistantContextResource[] {
  return projectAssistantContextResources(message.metadata?.assistantContextResources)
}

function assistantContentPartsForMessage(message: ProjectMessageView): ProjectAssistantContentPart[] {
  const parts = projectAssistantComposerParts(message.metadata?.assistantContentParts) as ProjectAssistantContentPart[]
  const resources = assistantContextResourcesForMessage(message)
  const skills = assistantSkillsForMessage(message)
  const skillIDs = new Set(skills.map((skill) => skill.id))
  return parts.filter((part) =>
    part.type === 'text' ||
    (part.type === 'skill' && (!skillIDs.size || skillIDs.has(part.skillID))) ||
    (part.type === 'resource' && part.resourceIndex >= 0 && part.resourceIndex < resources.length) ||
    (part.type === 'annotation' && Boolean(part.annotation.comment && part.annotation.documentID)) ||
    (part.type === 'attachment' && Boolean(part.attachment.id && part.attachment.filename)),
  )
}

function assistantAnnotationsForMessage(message: ProjectMessageView): ProjectAssistantAnnotation[] {
  return assistantContentPartsForMessage(message)
    .filter((part): part is Extract<ProjectAssistantContentPart, { type: 'annotation' }> => part.type === 'annotation')
    .map((part) => part.annotation)
}

function assistantAttachmentsForMessage(message: ProjectMessageView) {
  return assistantContentPartsForMessage(message)
    .filter((part): part is Extract<ProjectAssistantContentPart, { type: 'attachment' }> => part.type === 'attachment')
    .map((part) => part.attachment)
}

function messageCopyText(message: ProjectMessageView): string {
  if (message.role === 'assistant') return assistantResponseContent(message)
  const parts = assistantContentPartsForMessage(message)
  if (!parts.length) return message.content || ''
  return parts.map((part) => {
    if (part.type === 'text') return part.text
    if (part.type === 'skill') return `@ ${assistantSkillsForMessage(message).find(skill => skill.id === part.skillID)?.name || part.skillID}`
    if (part.type === 'resource') return `# ${assistantContextResourcesForMessage(message)[part.resourceIndex]?.resourceRef.name || ''}`
    return ''
  }).join('')
}

function userMessageHasVisibleContent(message: ProjectMessageView): boolean {
  const parts = assistantContentPartsForMessage(message)
  // Legacy visibility was: if (parts.length) return parts.some((part) => part.type !== 'annotation')
  if (parts.length) return parts.some((part) => part.type !== 'annotation' && part.type !== 'attachment')
  return Boolean(message.content)
}

function assistantSurfaceCards(message: ProjectMessageView): ProjectAssistantSurfaceCard[] {
  const surface = message.surface
  if (!surface) return []
  return assistantSurfaceChildCards(surface, surface.rootId)
}

function assistantResponseCard(message: ProjectMessageView): ProjectAssistantSurfaceCard | undefined {
  return assistantSurfaceCards(message).find((card) => card.role === 'assistant' && card.body.trim())
}

function assistantResponseContent(message: ProjectMessageView): string {
  return assistantResponseCard(message)?.body || message.content || ''
}

function hasAssistantResponseContent(message: ProjectMessageView): boolean {
  return assistantResponseContent(message).trim().length > 0
}

function renderAssistantResponse(message: ProjectMessageView): string {
  return assistantMarkdown.render(normalizeAssistantMarkdown(assistantResponseContent(message)))
}

function turnResourceHintsForProject(): TurnResourceHint[] {
  const hints: TurnResourceHint[] = []
  const project = selected.value
  if (!project) return hints
  hints.push({
    provider: 'app-studio',
    apiVersion: 'ai.railgrid.ai/v1alpha1',
    kind: 'Project',
    resource: 'projects',
    name: project.name,
  })
  const repoRef = project.repository?.ref?.trim()
  if (repoRef) {
    hints.push({
      provider: 'code',
      apiVersion: 'code.railgrid.ai/v1alpha1',
      kind: 'Repository',
      resource: 'repositories',
      name: repoRef,
    })
  }
  for (const env of project.environments ?? []) {
    for (const binding of env.bindings ?? []) {
      const ref = binding.resourceRef
      if (!ref?.name) continue
      hints.push({
        provider: binding.provider || undefined,
        apiVersion: ref.apiVersion,
        kind: ref.kind,
        resource: ref.resource,
        name: ref.name,
      })
    }
  }
  return hints
}

function annotatedAssistantResponse(message: ProjectMessageView) {
  const html = renderAssistantResponse(message)
  return annotateResourceReferences(html, {
    resources: navigableResources.value,
    turnResources: turnResourceHintsForProject(),
  })
}

function isUnmodifiedPrimaryClick(event: MouseEvent): boolean {
  return !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey && event.button === 0
}

function navigateToPlatformResource(reference: Pick<NavigableResourceEntry, 'target' | 'provider' | 'path' | 'kind' | 'name' | 'label' | 'providerDisplayName'>, event: MouseEvent): void {
  if (!isUnmodifiedPrimaryClick(event)) return
  event.preventDefault()
  if (reference.provider === 'app-studio') {
    props.navigate(reference.path)
    return
  }
  if (reference.target === 'provider' && reference.provider && selected.value) {
    const matchedTool =
      providerTools.value.find((tool) => tool.providerName === reference.provider && reference.path.startsWith(tool.path)) ??
      providerTools.value.find((tool) => tool.providerName === reference.provider)
    if (matchedTool) {
      workbench.value = openWorkbenchProviderTool(workbench.value, {
        ...matchedTool,
        title: reference.name,
        subtitle: `${reference.label} · ${reference.providerDisplayName}`,
        path: reference.path,
      })
      revealWorkbenchPane()
      return
    }
  }
  props.navigate(reference.path, { target: reference.target, provider: reference.provider })
}

function onAssistantProseClick(event: MouseEvent): void {
  if (!(event.target instanceof Element)) return
  const link = event.target.closest<HTMLAnchorElement>('[data-railgrid-resource-provider]')
  if (!link || !isUnmodifiedPrimaryClick(event)) return
  const provider = link.dataset.railgridResourceProvider || ''
  const target = link.dataset.railgridResourceTarget === 'portal' ? 'portal' : 'provider'
  const path = link.dataset.railgridResourcePath || ''
  const kind = link.dataset.railgridResourceKind || ''
  const name = link.dataset.railgridResourceName || ''
  if (!path) return
  const matched = navigableResources.value.find(
    (entry) => entry.provider === provider && entry.kind === kind && entry.name === name,
  )
  navigateToPlatformResource(
    matched ?? {
      target,
      provider,
      path,
      kind,
      name,
      label: kind,
      providerDisplayName: provider,
    },
    event,
  )
}

function assistantSurfaceChildCards(surface: ProjectAssistantSurface, id: string): ProjectAssistantSurfaceCard[] {
  const component = surface.components[id]
  if (!component) return []
  if (component.Column) {
    return component.Column.children.flatMap((child) => assistantSurfaceChildCards(surface, child))
  }
  if (component.Row) {
    return component.Row.children.flatMap((child) => assistantSurfaceChildCards(surface, child))
  }
  if (!component.Card) return []
  return [assistantSurfaceCard(surface, id, component.Card.children)]
}

function assistantSurfaceCard(surface: ProjectAssistantSurface, id: string, children: string[]): ProjectAssistantSurfaceCard {
  const textNodes = children.flatMap((child) => assistantSurfaceTextNodes(surface, child))
  const role = textNodes[0]?.value || 'assistant'
  const body = textNodes.slice(1).map((node) => node.value).filter(Boolean).join('\n')
  return { id, role, body }
}

function assistantSurfaceTextNodes(surface: ProjectAssistantSurface, id: string): Array<{ value: string }> {
  const component = surface.components[id]
  if (!component) return []
  if (component.Text) {
    const value = component.Text.dataKey ? surface.dataModel[component.Text.dataKey] || '' : component.Text.value || ''
    return [{ value }]
  }
  if (component.Column) {
    return component.Column.children.flatMap((child) => assistantSurfaceTextNodes(surface, child))
  }
  if (component.Row) {
    return component.Row.children.flatMap((child) => assistantSurfaceTextNodes(surface, child))
  }
  if (component.Card) {
    return component.Card.children.flatMap((child) => assistantSurfaceTextNodes(surface, child))
  }
  return []
}

function assistantActionScopePrefix(
  projectName = selected.value?.name ?? '',
  projectUID = selected.value?.name === projectName ? selected.value.uid ?? '' : '',
  threadID = activeAssistantThreadID.value,
  contextFingerprint = appContextFingerprint(props.ctx),
): string {
  return JSON.stringify([contextFingerprint, projectName, projectUID, threadID])
}

function assistantActionKey(scopeKey: string, runID: string, requestID: string): string {
  return `${scopeKey}:${runID}:${requestID}`
}

function permissionKey(interrupt: ProjectAssistantUIInterruptRequest, message?: ProjectMessageView): string {
  const projectName = message?.projectID || selected.value?.name || ''
  const projectUID = selected.value?.name === projectName ? selected.value.uid ?? '' : ''
  const scopeKey = assistantActionScopePrefix(projectName, projectUID)
  return assistantActionKey(scopeKey, interrupt.action?.runId || '', interrupt.action?.requestId || interrupt.interruptId)
}

function permissionBusyState(interrupt: ProjectAssistantUIInterruptRequest): 'allow' | 'deny' | undefined {
  const current = permissionBusy.value[permissionKey(interrupt)]
  if (current) return current
  const hold = reviewPanelHold.value
  if (
    hold?.kind === 'approval' &&
    hold.key === permissionKey(interrupt) &&
    hold.interrupt.interruptId === interrupt.interruptId &&
    activeAssistantRun?.id === hold.runID &&
    assistantRunRequiresLiveControls(activeAssistantRun)
  ) return hold.decision ?? 'allow'
  return undefined
}

function permissionError(interrupt: ProjectAssistantUIInterruptRequest): string {
  return permissionErrors.value[permissionKey(interrupt)] || ''
}

function followUpKey(interrupt: ProjectAssistantUIInterruptRequest): string {
  const scopeKey = assistantActionScopePrefix()
  return assistantActionKey(scopeKey, interrupt.action?.runId || '', interrupt.action?.requestId || interrupt.interruptId)
}

function followUpBusyState(interrupt: ProjectAssistantUIInterruptRequest): boolean {
  if (followUpBusy.value[followUpKey(interrupt)]) return true
  const hold = reviewPanelHold.value
  return Boolean(
    hold?.kind === 'follow_up' &&
    hold.key === followUpKey(interrupt) &&
    hold.interrupt.interruptId === interrupt.interruptId &&
    activeAssistantRun?.id === hold.runID &&
    assistantRunRequiresLiveControls(activeAssistantRun),
  )
}

function followUpError(interrupt: ProjectAssistantUIInterruptRequest): string {
  return followUpErrors.value[followUpKey(interrupt)] || ''
}

function hasPendingInterruptKey(key: string): boolean {
  if (!key) return false
  return messages.value.some((message) => {
    const interrupt = message.interrupt
    return interrupt?.status === 'pending' && assistantActionKey(
      assistantActionScopePrefix(message.projectID),
      interrupt.action?.runId || '',
      interrupt.action?.requestId || interrupt.interruptId,
    ) === key
  })
}

function isMissingCodeConnectionError(value: string | null): boolean {
  return value === MISSING_CODE_CONNECTION_ERROR
}

</script>

<template>
  <AIConversationRenameDialog
    v-if="editingAssistantThreadTitle"
    :key="editingAssistantThreadID"
    :title="assistantThreadTitleDraft"
    :busy="threadMutationBusy"
    :error="threadError || ''"
    heading="Rename thread"
    input-label="Thread title"
    overlay-target="#app-studio-overlay-root"
    @save="commitAssistantThreadTitleRename"
    @close="cancelAssistantThreadTitleRename"
  />

  <div v-if="initializing && !loading && !selectedNameFromPath" class="flex h-full min-h-0 items-center justify-center bg-surface px-6 text-text-primary" role="status" aria-live="polite" aria-busy="true">
    <div class="flex max-w-md items-start gap-3 rounded-lg border border-border-subtle bg-surface-raised/70 p-4 text-[13px] text-text-muted">
      <Loader2 class="mt-0.5 h-4 w-4 shrink-0 animate-spin text-accent" :stroke-width="1.75" />
      <div>
        <div class="font-medium text-text-secondary">Preparing App Studio</div>
        <div class="mt-1">{{ initializingMessage }}</div>
      </div>
    </div>
  </div>

  <LoadingSkeleton v-else-if="projectIndexRoutePending" label="Loading App Studio…" tabs />

  <div v-else-if="!isBuilderVisible" class="min-h-0 bg-surface text-text-primary">
    <div class="flex min-h-full w-full flex-col gap-4">
      <Tabs
        v-if="!isCreateModelRoute"
        v-show="createModelSetup || (!isModelEditorPage && !llmProviderDetourActive)"
        :tabs="appStudioSectionTabs"
        :active="isModelsRoute || isCreateModelRoute ? 'setup' : 'projects'"
        aria-label="App Studio sections"
        @select="selectAppStudioSection"
      />

      <header v-if="isProjectIndexRoute" class="mb-4 flex items-center justify-between gap-3">
        <h2 ref="projectCollectionHeading" class="truncate text-[14px] font-medium text-text-primary" tabindex="-1">Projects</h2>
        <div class="flex shrink-0 items-center gap-2">
          <button
            v-if="!projectsLoaded || loading || error || projects.length > 0"
            type="button"
            class="k-btn k-btn--primary"
            :disabled="busy"
            data-track="project_create_open"
            @click="openNewProjectComposer"
          >
            <Plus class="h-4 w-4" :stroke-width="1.75" />
            New project
          </button>
        </div>
      </header>

      <section v-if="isProjectIndexRoute" class="pb-6">
        <div v-if="projects.length > 0 || !projectsLoaded || loading" class="mb-4 flex flex-wrap items-center gap-3">
          <div class="relative w-full max-w-[260px]">
            <Search class="pointer-events-none absolute left-2.5 top-2.5 h-4 w-4 text-text-muted" :stroke-width="1.75" />
            <input
              ref="projectSearchInput"
              v-model="projectQuery"
              class="k-input pl-8 pr-8"
              placeholder="Search"
              aria-label="Search projects"
              :disabled="loading || !projectsLoaded"
              :aria-busy="loading || !projectsLoaded"
            />
            <button
              v-if="projectQuery"
              type="button"
              class="app-studio-touch-target absolute right-1.5 top-1.5 flex h-6 w-6 items-center justify-center rounded-md text-text-muted hover:bg-surface-hover hover:text-text-primary"
              aria-label="Clear project search"
              title="Clear search"
              @click="clearProjectSearch"
            >
              <X class="h-3.5 w-3.5" :stroke-width="1.75" />
            </button>
          </div>
          <div class="min-w-[92px] rounded-lg border border-border-subtle bg-surface-raised px-3 py-2 text-center text-[12px] font-medium text-text-muted" aria-live="polite">
            <template v-if="projectsLoaded">
              {{ projects.length }} {{ projects.length === 1 ? 'project' : 'projects' }}
            </template>
            <span v-else>Loading…</span>
          </div>
          <LayoutSelector v-model="projectLayout" class="ml-auto" aria-label="Project layout" />
        </div>

        <InlineNotification v-if="projectListStale" tone="warning" message="Could not refresh projects. Showing the last loaded list." action-label="Retry" @action="load()" />
        <ResourceDeleteFailure
          v-if="projectDeletionError"
          class="mb-4 max-w-[720px]"
          :title="projectDeletionError"
          message="Confirm the deletion to try again."
          :return-focus="projectCollectionHeading"
          retry-label="Retry deletion"
          @retry="projectDeletionRetry?.()"
          @dismiss="projectDeletionError = null; projectDeletionRetry = null"
        />
        <div v-if="error && !projectDeletionError" class="mb-4 flex max-w-[720px] flex-wrap items-center gap-3 rounded-lg border border-danger/30 bg-danger-subtle p-3 text-[12px] text-danger" role="alert" aria-live="assertive" aria-atomic="true">
          <template v-if="isMissingCodeConnectionError(error)">
            You need to
            <a :href="CODE_CONNECTIONS_URL" class="app-studio-touch-target font-medium underline underline-offset-2 hover:text-danger/80">
              connect to a Git account
            </a>
            before you can continue.
          </template>
          <template v-else>{{ error }}</template>
          <button type="button" class="app-studio-touch-target font-medium underline underline-offset-2" :disabled="loading" @click="load">Retry</button>
        </div>

        <template v-if="projectLayout === 'grid'">
          <div v-if="filteredProjects.length" class="grid grid-cols-[repeat(auto-fill,minmax(min(100%,280px),360px))] justify-start gap-5 pb-8">
            <article
              v-for="project in filteredProjects"
              :key="`${project.name}:${project.uid ?? ''}`"
              class="group relative overflow-hidden rounded-lg border border-border-subtle bg-surface-raised transition hover:border-accent/40 hover:bg-surface-overlay"
              :aria-busy="isProjectDeleting(project) || undefined"
            >
              <component
                :is="isProjectDeleting(project) ? 'div' : 'a'"
                class="app-studio-touch-target block w-full text-left"
                :href="isProjectDeleting(project) ? undefined : projectHref(project.name)"
                @click="followProjectLink($event, project)"
              >
                <div class="relative aspect-[16/9] overflow-hidden border-b border-border-subtle bg-surface">
                  <img
                    v-if="projectThumbnailURLs[project.name]"
                    :src="projectThumbnailURLs[project.name]"
                    :alt="`${project.displayName} app preview`"
                    class="absolute inset-0 z-10 h-full w-full object-cover object-top"
                  />
                  <template v-else>
                    <div class="absolute inset-0 grid grid-cols-4 gap-px bg-border-subtle/70 p-px">
                      <div class="col-span-1 bg-surface-raised" />
                      <div class="col-span-3 bg-surface" />
                      <div class="col-span-4 bg-surface" />
                    </div>
                    <div class="absolute inset-x-3 top-3 flex items-center gap-1.5">
                      <span class="h-1.5 w-1.5 rounded-full bg-danger/70" />
                      <span class="h-1.5 w-1.5 rounded-full bg-warning/70" />
                      <span class="h-1.5 w-1.5 rounded-full bg-success/70" />
                    </div>
                    <div class="absolute left-4 right-4 top-9 grid gap-2">
                      <div class="h-3 w-2/3 rounded bg-text-muted/15" />
                      <div class="grid grid-cols-3 gap-2">
                        <div class="h-10 rounded border border-border-subtle bg-surface-overlay/70" />
                        <div class="h-10 rounded border border-border-subtle bg-surface-overlay/70" />
                        <div class="h-10 rounded border border-border-subtle bg-surface-overlay/70" />
                      </div>
                      <div class="grid gap-1.5">
                        <div class="h-2 rounded bg-text-muted/15" />
                        <div class="h-2 w-4/5 rounded bg-text-muted/10" />
                        <div class="h-2 w-3/5 rounded bg-text-muted/10" />
                      </div>
                    </div>
                    <div class="absolute bottom-3 left-3 flex h-8 w-8 items-center justify-center rounded-md border border-border-subtle bg-surface-raised shadow-sm">
                      <MessageSquare class="h-4 w-4 text-accent" :stroke-width="1.75" />
                    </div>
                  </template>
                </div>
                <div class="p-3">
                  <div class="truncate text-[14px] font-semibold text-text-primary">{{ project.displayName }}</div>
                  <div class="mt-1 line-clamp-2 min-h-[34px] text-[12px] leading-[17px] text-text-muted">
                    {{ project.description || project.name }}
                  </div>
                  <div class="mt-3 flex flex-wrap items-center justify-between gap-2">
                    <StatusBadge :status="isProjectDeleting(project) ? 'Deleting…' : project.phase || 'Pending'" :tone="isProjectDeleting(project) ? 'warning' : null" />
                    <span class="text-[12px] text-text-muted">{{ projectTimestamp(project) }}</span>
                  </div>
                </div>
              </component>
              <button
                class="app-studio-touch-target app-studio-touch-visible absolute right-2 top-2 z-20 flex h-8 w-8 items-center justify-center rounded-md border border-border-subtle bg-surface-raised/90 text-text-muted opacity-0 transition hover:bg-danger-subtle hover:text-danger focus:opacity-100 group-hover:opacity-100 group-focus-within:opacity-100 disabled:cursor-not-allowed disabled:opacity-50"
                type="button"
                title="Delete project"
                :aria-label="`Delete project ${project.displayName}`"
                :disabled="busy || isProjectDeleting(project)"
                @click.stop="requestDeleteProject(project)"
              >
                <Trash2 class="h-4 w-4" :stroke-width="1.75" />
              </button>
              <div
                v-if="isProjectDeleting(project)"
                class="absolute inset-0 z-30 grid place-content-center gap-1 bg-surface/90 p-4 text-center"
                role="status"
                aria-live="polite"
                aria-atomic="true"
              >
                <Loader2 class="mx-auto h-5 w-5 animate-spin text-warning" :stroke-width="1.75" aria-hidden="true" />
                <span class="text-[13px] font-semibold text-text-primary">Deleting…</span>
                <span class="text-[11px] text-text-muted">Cleanup continues in the background.</span>
              </div>
            </article>
          </div>

          <LoadingSkeleton v-else-if="!projectsLoaded && !error" label="Loading projects…" />
          <div v-else-if="error" class="flex min-h-[260px] max-w-[520px] items-center justify-center rounded-lg border border-dashed border-border-subtle bg-surface-raised/50 p-8 text-center text-[13px] text-text-muted" role="status">
            Projects are unavailable. Use Retry above to load them again.
          </div>
          <div v-else class="flex min-h-[260px] max-w-[520px] items-center justify-center rounded-lg border border-dashed border-border-subtle bg-surface-raised/50 p-8 text-center text-[13px] text-text-muted">
            No projects match this search.
          </div>
        </template>

        <ResourceTable
          v-else
          :columns="projectTableColumns"
          :rows="projectTableRows"
          aria-label="Projects"
          row-key="rowKey"
          :loaded="projectsLoaded"
          :loading="loading"
          :row-interactive="(row) => !row.deleting"
          :row-aria-label="(row) => `Open project ${String(row.displayName || row.name)}`"
          :inline-empty="!!error || !!projectQuery.trim()"
          :empty-text="error ? 'Projects are unavailable.' : projectQuery.trim() ? 'No projects match this search.' : 'No projects yet.'"
          @row-click="enterProjectTableRow"
        >
          <template #name="{ row }">
            <component
              :is="row.deleting ? 'span' : 'a'"
              class="focus-visible:underline"
              :class="{ 'k-table-resource-link': !row.deleting }"
              :href="row.deleting ? undefined : projectHref(String(row.name))"
              @click.stop="followProjectLink($event, projectFromTableRow(row))"
            >
              <span class="font-semibold">{{ String(row.displayName || row.name) }}</span>
            </component>
            <span class="mt-1 line-clamp-2 whitespace-normal wrap-anywhere text-xs text-text-muted">{{ String(row.description || row.name) }}</span>
          </template>
          <template #phase="{ value }"><StatusBadge :status="String(value)" :tone="String(value) === 'Deleting…' ? 'warning' : null" /></template>
          <template #updated="{ value }"><span class="whitespace-nowrap text-text-muted">{{ String(value) }}</span></template>
          <template #actions="{ row }">
            <ResourceTableDeleteButton
              :label="`Delete project ${String(row.displayName || row.name)}`"
              :busy-label="`Deleting project ${String(row.displayName || row.name)}…`"
              :busy="deletingProjectName === String(row.name) && deletingProjectUID === String(row.uid || '')"
              :disabled="busy || Boolean(row.deleting)"
              @click="requestDeleteProjectTableRow(row)"
            />
          </template>
        </ResourceTable>
      </section>

      <div v-else-if="showNewProjectComposer">
        <main
          class="flex min-h-0 flex-1 justify-center py-4"
        >
          <section class="w-full" :class="llmConfigured && !wizardOpen && !createModelSetup ? 'max-w-[860px]' : 'max-w-[760px]'">
            <button v-if="projects.length || error" type="button" class="k-btn k-btn--ghost k-back-action mb-4" :disabled="llmSaving || busy" @click="backToProjectList">
              <ArrowLeft class="h-3.5 w-3.5" :stroke-width="1.75" /> Projects
            </button>
            <div v-if="createModelSetup" id="app-studio-create-model-host" />
            <div v-if="wizardOpen" v-show="!createModelSetup && !awaitingCreatedModel">
              <NewProjectWizard
                :ctx="props.ctx"
                :initial-prompt="authCompatibleCreation ? undefined : prompt"
                :initial-draft="authCompatibleCreation ? authCompatibleCreationPrompt : undefined"
                :auth-compatible-only="authCompatibleCreation"
                :creation-error="authCompatibleCreationError"
                :creation-checking="authCompatibleCreationChecking"
                :disabled="projectCreationPending || busy || !canStartProjectFromPrompt || !llmConfigured"
                :disabled-reason="projectCreationPending ? 'Checking project setup…' : createPromptSubmitTitle"
                :setup-items="createSetupItemsForPrompt"
                :setup-error="llmSettingsError || ''"
                :setup-loading="createSetupLoading"
                :code-connections-url="CODE_CONNECTIONS_URL"
                :attachments="preProjectAttachments"
                :attachment-error="preProjectAttachmentError"
                @create="onWizardCreate"
                @cancel="onWizardCancel"
                @add-attachment="stagePreProjectAttachment"
                @remove-attachment="removePreProjectAttachment"
                @retry-attachment="retryPreProjectAttachment"
                @setup-action="onWizardSetupAction"
                @retry-setup="onWizardSetupRetry"
              >
                <template v-if="showProjectSetupJourney" #review-progress>
                  <FirstRunGuide embedded :steps="projectSetupSteps" :current-step="3" journey-label="New project steps" />
                </template>
                <template v-if="reviewedGitConnection || createGitError" #repository-options>
                  <div class="grid min-w-0 gap-2 text-[12px]">
                    <label class="k-checkbox-hit flex items-center gap-2 text-text-primary">
                      <input v-model="createWithGit" type="checkbox" class="k-checkbox" :disabled="projectCreationPending || !reviewedGitConnection" />
                      Create a private Git repository (recommended)
                    </label>
                    <p class="text-text-secondary">{{ createWithGit ? 'Project source will be saved to a new private repository.' : 'Start without Git. Connect a repository later in project settings.' }}</p>
                    <p v-if="createGitError" role="alert" class="text-danger">{{ createGitError }}</p>
                    <div v-if="createGitError || !reviewedGitConnection" class="flex flex-wrap gap-2">
                      <button type="button" class="app-studio-touch-target k-btn k-btn--ghost" :disabled="projectCreationPending" @click="onWizardSetupRetry">Check again</button>
                      <button type="button" class="app-studio-touch-target k-btn k-btn--ghost" :disabled="projectCreationPending" @click="createWithGit = false; createGitError = ''">Continue without Git</button>
                    </div>
                  </div>
                </template>
              </NewProjectWizard>
            </div>

            <section v-if="awaitingCreatedModel && !createModelSetup" class="k-create-surface k-create-surface--wide" aria-labelledby="create-model-activation-title">
              <div class="k-create-body gap-5 p-5 sm:p-6">
                <header>
                  <h2 id="create-model-activation-title" class="k-create-title">Choose a model</h2>
                  <FirstRunGuide embedded :steps="projectSetupSteps" :current-step="1" journey-label="New project steps" />
                </header>
                <ModelActivationFeedback :loading="llmSettingsLoading" :retrying="llmSettingsRetrying" :error="llmSettingsError" @check="retryLLMSettings(true)" />
              </div>
            </section>
            <template v-else-if="!createModelSetup && !wizardOpen">
              <InlineNotification v-if="llmSettingsError" class="mb-3" tone="error" :message="llmSettingsError" action-label="Retry" action-busy-label="Retrying models…" :action-busy="llmSettingsRetrying" @action="retryLLMSettings" />
              <p v-if="!llmConfigured && !llmSettingsError" class="k-inline-notification" role="status">
                <Loader2 class="h-4 w-4 animate-spin text-accent motion-reduce:animate-none" /> Checking workspace setup…
              </p>
              <form v-else-if="llmConfigured" class="grid gap-5" @submit.prevent="createProjectFromPrompt">
                <header class="flex flex-wrap items-start justify-between gap-3">
                  <div class="min-w-0 flex-1 basis-72">
                    <h2 class="text-[28px] font-semibold leading-8 text-text-primary sm:text-[32px] sm:leading-9">
                      What are we building in Railgrid today?
                    </h2>
                    <p class="mt-2 max-w-[65ch] text-[14px] leading-6 text-text-secondary">
                      Describe an app, dashboard, workflow, or API. You’ll review the plan before anything is created.
                    </p>
                  </div>
                  <div ref="landingImportPopoverRef" class="relative grid gap-1">
                    <button
                      ref="landingImportTriggerRef"
                      type="button"
                      class="app-studio-touch-target k-btn k-btn--ghost"
                      :disabled="busy"
                      data-k-tip="Import an existing repository"
                      aria-label="Import an existing repository"
                      aria-haspopup="dialog"
                      aria-controls="landing-import-popover"
                      :aria-expanded="landingImportOpen"
                      data-track="project_import_open"
                      @click="toggleLandingImport"
                    >
                      <GitBranch class="h-3.5 w-3.5" :stroke-width="1.75" />
                      Import repository
                    </button>
                    <div
                      v-if="landingImportOpen"
                      ref="landingImportDialogRef"
                      id="landing-import-popover"
                      role="dialog"
                      aria-label="Import an existing repository"
                      tabindex="-1"
                      class="k-menu absolute left-0 top-full z-20 mt-2 grid w-[min(360px,calc(100vw-5rem))] gap-3 p-3 text-left sm:left-auto sm:right-0"
                      aria-live="polite"
                    >
                      <div class="text-[13px] font-semibold">
                        Import repository
                      </div>
                      <LoadingSkeleton v-if="importRepositoriesLoading && !importRepositoriesHasSnapshot && !importRepositoriesError" label="Loading repositories…" compact />
                      <div v-if="importRepositoriesError" ref="importRepositoriesErrorNotice">
                        <InlineNotification
                          :tone="importRepositoriesHasSnapshot ? 'warning' : 'error'"
                          :title="importRepositoriesHasSnapshot ? 'Repositories may be out of date' : 'Could not load repositories'"
                          :message="importRepositoriesError"
                          action-label="Retry"
                          action-busy-label="Retrying repositories…"
                          :action-busy="importRepositoriesLoading"
                          @action="loadImportRepositories"
                        />
                      </div>
                      <div v-if="importRepositoriesHasSnapshot && importRepositories.length === 0" class="grid gap-2 text-[12px] text-text-secondary">
                        <p role="status">{{ importRepositoriesError ? 'No repositories were listed in the last successful read.' : 'No repositories are available to import.' }}</p>
                        <p>Import a repository into Code, or create one there, then refresh this list. Repositories already linked to a project are excluded.</p>
                        <a
                          :href="portalHref('/providers/code/repositories', props.ctx)"
                          class="app-studio-touch-target w-fit font-medium text-accent underline underline-offset-2"
                          target="_blank"
                          rel="noopener"
                        >Open Code repositories (new tab)</a>
                        <button v-if="!importRepositoriesError" type="button" class="k-btn k-btn--ghost w-fit" data-import-refresh :aria-disabled="importRepositoriesLoading ? 'true' : undefined" :aria-busy="importRepositoriesLoading ? 'true' : undefined" @click="loadImportRepositories">{{ importRepositoriesLoading ? 'Refreshing…' : 'Refresh' }}</button>
                      </div>
                      <div v-else-if="importRepositories.length" class="grid gap-2">
                        <div v-if="importRepositoriesLoading" class="flex items-center gap-2 text-[11px] text-text-secondary" role="status" aria-busy="true">
                          <Loader2 class="h-3.5 w-3.5 animate-spin text-accent motion-reduce:animate-none" :stroke-width="1.75" />
                          Updating repositories…
                        </div>
                        <label for="landing-import-repository" class="text-[11px] font-medium text-text-secondary">Choose a repository</label>
                        <select
                          id="landing-import-repository"
                          v-model="importSelectedRepository"
                          class="app-studio-touch-target k-input h-9 min-w-0 text-[16px] md:text-[12px]"
                          :disabled="importRepositoriesLoading || importBusy"
                        >
                          <option value="" disabled>Select a repository…</option>
                          <option v-for="repo in importRepositories" :key="repo.ref" :value="repo.ref">
                            {{ repo.name || repo.ref }}
                          </option>
                        </select>
                        <button
                          type="button"
                          class="app-studio-touch-target inline-flex h-8 w-fit items-center gap-1.5 rounded-md bg-accent px-3 text-[12px] font-medium text-on-accent shadow-[0_0_16px_var(--color-accent-glow)] transition hover:bg-accent-hover hover:shadow-[0_0_22px_var(--color-accent-glow)] disabled:cursor-not-allowed disabled:opacity-60"
                          :disabled="!importSelectedRepository || importBusy || importRepositoriesLoading"
                          @click="importRepositoryProject"
                        >
                          <Loader2 v-if="importBusy" class="h-3.5 w-3.5 animate-spin motion-reduce:animate-none" :stroke-width="1.75" />
                          Import project
                        </button>
                      </div>
                      <InlineNotification v-if="importError" tone="error" title="Could not import repository" :message="importError" />
                    </div>
                  </div>
                </header>
                <label for="landing-project-prompt" class="sr-only">
                  Describe what you want to build
                </label>
                <AssistantPreProjectComposer
                  ref="promptRef"
                  v-model="prompt"
                  input-id="landing-project-prompt"
                  :attachments="preProjectAttachments"
                  :error="preProjectAttachmentError"
                  :disabled="busy"
                  @add-attachment="stagePreProjectAttachment"
                  @remove-attachment="removePreProjectAttachment"
                  @retry-attachment="retryPreProjectAttachment"
                  @submit="createProjectFromPrompt"
                >
                  <template #actions>
                    <AIModelReasoningPicker
                      v-if="llmConfigured"
                      compact
                      class="min-w-[8rem] max-w-full"
                      :models="configuredLLMModels"
                      :selected-i-d="selectedLLMModel?.id || ''"
                      :effort="landingReasoningEffort"
                      :effort-options="selectedReasoningEffortChoices"
                      :default-effort-label="selectedModelDefaultEffortLabel"
                      :disabled="busy || llmSettingsLoading"
                      :reasoning-disabled="busy || llmSettingsLoading"
                      :validation-error="landingReasoningEffortError"
                      :reset-required="landingReasoningEffortResetRequired"
                      :edit-model-required="selectedModelDefaultEffortUnsupported"
                      @select="selectedLLMModelID = $event"
                      @update:effort="selectLandingReasoningEffort"
                      @edit-model-settings="editSelectedModelReasoningSettings"
                    />
                    <button
                      type="submit"
                      class="app-studio-touch-target k-btn k-btn--primary shrink-0 whitespace-nowrap"
                      :disabled="busy || !canStartProjectFromPrompt"
                      :title="createPromptSubmitTitle"
                    >
                      Review project <ArrowRight class="h-4 w-4" :stroke-width="1.75" />
                    </button>
                  </template>
                </AssistantPreProjectComposer>
                <section aria-labelledby="landing-starting-points-title">
                  <h3 id="landing-starting-points-title" class="mb-2 text-[13px] font-semibold">Starting points</h3>
                  <div class="grid gap-2 sm:grid-cols-2">
                    <button
                      v-for="starter in landingStarterPrompts"
                      :key="starter.id"
                      type="button"
                      class="app-studio-touch-target group flex min-h-11 w-full min-w-0 items-center gap-3 rounded-md border px-3 py-2 text-left transition hover:border-accent/30 hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40"
                      :class="prompt.trim() === starter.prompt ? 'border-accent/40 bg-accent/10' : 'border-border-subtle bg-surface'"
                      :aria-label="`Use ${starter.label} starting point`"
                      :aria-pressed="prompt.trim() === starter.prompt"
                      data-track="project_starter_selected"
                      :data-track-starter="starter.id"
                      @click="applyLandingStarterPrompt(starter)"
                    >
                      <span class="flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-border-subtle bg-surface-raised text-accent" aria-hidden="true">
                        <component :is="starter.icon" class="h-4 w-4" :stroke-width="1.75" />
                      </span>
                      <span class="min-w-0 flex-1">
                        <span class="block text-[13px] font-semibold text-text-primary">{{ starter.label }}</span>
                        <span class="block text-[12px] leading-4 text-text-secondary">{{ starter.description }}</span>
                      </span>
                      <ArrowRight class="h-3.5 w-3.5 shrink-0 text-text-muted transition-transform group-hover:translate-x-0.5 group-focus-visible:translate-x-0.5" :stroke-width="1.75" aria-hidden="true" />
                    </button>
                  </div>
                </section>
              </form>
            </template>
          </section>
        </main>
      </div>

      <section v-else-if="isModelsRoute || isCreateModelRoute" :class="isModelEditorPage ? 'k-create-page' : 'min-h-0 pb-6'">
        <button v-if="isModelEditorPage" type="button" class="k-btn k-btn--ghost k-back-action" :disabled="llmSaving" @click="cancelLLMEditor">
          <ArrowLeft class="h-3.5 w-3.5" :stroke-width="1.75" /> {{ llmCreateReturnLabel }}
        </button>
        <header v-if="isModelEditorPage" class="k-create-header">
          <h1 ref="modelCreateHeadingRef" class="k-create-title" tabindex="-1">{{ llmEditingModelID ? 'Edit model' : 'Connect model' }}</h1>
          <p class="k-create-description">Configure a workspace model connection.</p>
        </header>
        <div id="app-studio-models-host" class="min-h-[420px]" />
      </section>

      <div v-if="error" class="mx-auto mt-4 w-full max-w-[860px] rounded-lg border border-danger/30 bg-danger-subtle p-3 text-[12px] text-danger" role="alert" aria-live="assertive" aria-atomic="true">
        <template v-if="isMissingCodeConnectionError(error)">
          You need to
          <a :href="CODE_CONNECTIONS_URL" class="app-studio-touch-target font-medium underline underline-offset-2 hover:text-danger/80">
            connect to a Git account
          </a>
          before you can continue.
        </template>
        <template v-else>{{ error }}</template>
      </div>
    </div>
  </div>

  <section v-else-if="projectDetailReplaced" class="p-4" aria-labelledby="app-studio-project-replaced">
    <h1 id="app-studio-project-replaced" ref="projectReplacementHeading" class="mb-3 text-[15px] font-semibold text-text-primary" tabindex="-1">This project was replaced</h1>
    <InlineNotification
      tone="warning"
      message="Reopen the project to review the replacement. Any unsaved settings for the previous project will be discarded."
      action-label="Reopen project"
      action-busy-label="Reopening…"
      :action-busy="loading"
      @action="load"
    />
    <InlineNotification v-if="error" class="mt-3" tone="error" :message="error" />
  </section>
  <div v-else ref="workspaceRef" data-app-studio-workspace class="flex h-full min-h-0 w-full flex-col overflow-hidden bg-surface-raised/70" :aria-busy="conversationLoading || conversationRefreshing" tabindex="-1">
    <InlineNotification
      v-if="projectDetailStale"
      class="mx-3 mt-3"
      tone="warning"
      announce="polite"
      message="Could not refresh the project. Showing the last successful project details."
      action-label="Retry"
      :action-busy="projectOpenLoading"
      @action="load"
    />
    <ResourceDeleteFailure
      v-if="projectDeletionError && (!projectSettingsDeleteButton || (settingsInWorkbench && !workbenchVisible))"
      class="mx-3 mt-3"
      :title="projectDeletionError"
      message="Confirm the deletion to try again."
      :return-focus="workspaceRef"
      retry-label="Retry deletion"
      @retry="projectDeletionRetry?.()"
      @dismiss="projectDeletionError = null; projectDeletionRetry = null"
    />
    <div ref="splitRegionRef" class="relative flex min-h-0 flex-1 flex-col overflow-hidden md:flex-row">
      <section data-app-studio-conversation-pane class="min-h-0 min-w-0 shrink-0 basis-full flex-col md:flex md:min-w-[var(--conversation-min-width)] md:[flex-basis:var(--conversation-split-basis)]" :style="conversationPaneStyle" :class="[
        'workbench-conversation-pane',
        workbenchVisible ? 'hidden workbench-conversation-entering' : 'flex workbench-conversation-leaving',
        splitResizing ? 'transition-none' : '',
      ]">
        <header data-app-studio-titlebar class="k-ai-conversation-header flex h-14 shrink-0 items-center gap-2 border-b border-border-subtle bg-surface-raised px-3">
          <button
            type="button"
            class="app-studio-touch-target flex h-8 w-8 shrink-0 items-center justify-center rounded-md text-text-muted transition hover:bg-surface-hover hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40"
            title="Toggle thread side panel"
            aria-label="Toggle thread side panel"
            :aria-expanded="threadRailExpanded"
            aria-controls="app-studio-thread-rail"
            @click="toggleThreadPanel"
            @keydown.esc.stop.prevent="closeThreadPanel"
            @pointerenter="previewThreadPanel"
            @pointerleave="closeThreadPanelPreview"
            @focusin="previewThreadPanel"
            @focusout="closeThreadPanelPreview"
          >
            <PanelLeft class="h-4 w-4" :stroke-width="1.75" />
          </button>
          <ResourceBackLink
            class="k-ai-conversation-back"
            icon-only
            :href="props.ctx?.navigationBasePath || portalHref('/ui/providers/app-studio', props.ctx)"
            aria-label="Back to projects"
            title="Back to projects"
            @back="props.navigate('')"
          />
          <div class="k-ai-conversation-header__divider" aria-hidden="true" />
          <AIConversationIdentity class="min-w-0 flex-1">
            <template #icon>
              <img :src="APP_STUDIO_ICON_URL" alt="" class="h-4 w-4 object-contain" />
            </template>
            <template #title>
              <div v-if="!selected" class="shimmer h-3.5 w-32 rounded bg-surface-overlay" aria-hidden="true" />
              <button
                v-else
                type="button"
                class="app-studio-touch-target flex max-w-full min-w-0 items-center rounded-sm text-left text-[13px] font-semibold text-text-primary transition hover:text-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40 disabled:cursor-not-allowed disabled:opacity-60"
                :disabled="!activeAssistantThread || threadActionsDisabled"
                :title="activeAssistantThread ? `Rename thread: ${activeAssistantThreadTitle}` : undefined"
                aria-label="Rename thread"
                @click="beginAssistantThreadTitleRename()"
              >
                <span class="truncate">{{ activeAssistantThreadTitle }}</span>
              </button>
            </template>
            <template #context>
              <div v-if="!selected" class="shimmer h-2.5 w-48 rounded bg-surface-overlay" aria-hidden="true" />
              <div v-else class="flex min-w-0 items-center gap-1.5 truncate text-[11px] text-text-muted">
                <span class="truncate">{{ selected.displayName || selected.name || 'Project' }}</span>
                <span v-if="selected.repository?.ref" class="app-studio-titlebar-git flex min-w-0 items-center gap-1.5">
                  <span aria-hidden="true">·</span>
                  <GitBranch class="h-3 w-3 shrink-0" :stroke-width="2" />
                  <span v-if="selected.repository?.ref" class="truncate">{{ selected.repository.name || selected.repository.ref }}</span>
                </span>
              </div>
            </template>
          </AIConversationIdentity>
          <button
            ref="workbenchToggleRef"
            type="button"
            class="app-studio-touch-target flex h-8 w-8 shrink-0 items-center justify-center rounded-md border border-transparent text-text-muted transition hover:border-border-subtle hover:bg-surface-hover hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40"
            :title="workbenchVisible ? 'Hide workbench' : 'Show workbench'"
            :aria-label="workbenchVisible ? 'Hide workbench' : 'Show workbench'"
            :aria-expanded="workbenchVisible"
            aria-controls="app-studio-workbench-pane"
            data-app-studio-workbench-toggle
            @click="toggleWorkbenchPane"
          >
            <PanelRight class="h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
          </button>
          <button
            type="button"
            class="k-btn k-btn--primary k-btn--sm app-studio-touch-target"
            ref="shareButtonRef"
            title="Share project"
            aria-label="Share project"
            :disabled="!selected"
            @click="openShareDialog"
          >
            <Users class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
            <span class="app-studio-titlebar-share__label">Share</span>
          </button>
        </header>

        <AIConversationLayout class="relative flex min-h-0 flex-1 flex-col overflow-hidden md:flex-row">
          <AIConversationRail
            ref="threadRailRef"
            :default-anchored="false"
            :threads="assistantThreads"
            :active-thread-i-d="activeAssistantThreadID"
            :unread-thread-i-ds="unreadAssistantThreadIDs"
            :pinned-thread-i-ds="pinnedAssistantThreadIDs"
            :loading="threadHistoryLoading || projectOpenLoading"
            :selecting-thread-i-d="selectingThreadID"
            :actioning-thread-i-d="threadActioningID"
            :disabled="threadNavigationDisabled"
            :busy="threadMutationBusy"
            :capabilities="{ create: true, rename: !threadActionsDisabled, pin: true, unread: true, archive: !messageStreaming }"
            :labels="{
              heading: 'Threads',
              create: 'New thread',
              createDisabled: 'Please wait while the conversation loads',
              search: 'Search threads',
              loading: 'Loading threads',
              list: 'Assistant threads',
              unread: 'Unread thread',
              updating: 'Updating thread',
              pin: 'Pin thread',
              unpin: 'Unpin thread',
              archive: 'Archive thread',
              pinned: 'Pinned',
              threads: 'Threads',
              pinMenu: 'Pin thread',
              unpinMenu: 'Unpin thread',
              markRead: 'Mark thread read',
              markUnread: 'Mark thread unread',
              archiveMenu: 'Archive thread',
              resize: 'Resize thread panel',
              empty: 'No threads yet.',
              emptySearch: 'No threads match this search.',
            }"
            :storage-scope="assistantConversationRailStorageScope"
            overlay-target="#app-studio-overlay-root"
            panel-id="app-studio-thread-rail"
            aria-label="Project conversation threads"
            @select="selectAssistantThread"
            @create="createAssistantThread"
            @archive="archiveAssistantThread"
            @rename="renameAssistantThreadFromRail"
            @toggle-pin="toggleThreadPin"
            @set-unread="setThreadUnread"
          />
          <section class="flex min-h-[360px] min-w-0 flex-1 flex-col border-b border-border-subtle md:min-h-0 md:min-w-[360px] md:border-b-0 md:border-r">
      <div
        v-if="threadError"
        class="mx-3 mt-3 rounded-lg border border-danger/30 bg-danger-subtle p-3 text-[12px] text-danger"
        role="alert"
        aria-live="assertive"
        aria-atomic="true"
      >
        {{ threadError }}
      </div>
      <div v-if="error && !projectRouteFailure" class="mx-3 mt-3 rounded-lg border border-danger/30 bg-danger-subtle p-3 text-[12px] text-danger" role="alert" aria-live="assertive" aria-atomic="true">
        <template v-if="isMissingCodeConnectionError(error)">
          You need to
          <a :href="CODE_CONNECTIONS_URL" class="app-studio-touch-target font-medium underline underline-offset-2 hover:text-danger/80">
            connect to a Git account
          </a>
          before you can continue.
        </template>
        <template v-else>{{ error }}</template>
      </div>
      <InlineNotification
        v-if="selected?.commitBlock"
        class="mx-3 mt-3"
        tone="warning"
        :title="selected.commitBlock.reason === 'RepositoryCommitFailed' ? 'Git commit retry scheduled' : 'Git commit needs attention'"
      >
        <span class="block break-words">{{ selected.commitBlock.message }}</span>
        <span v-if="selected.commitBlock.reason !== 'RepositoryCommitFailed'" class="block">Your saved commit is preserved. Ask a workspace administrator to resolve the cause and retry it.</span>
      </InlineNotification>
      <template v-if="selected || projectRouteShellVisible">
        <div class="relative min-h-0 flex-1">
          <div
            ref="messagesRef"
            class="k-ai-transcript-scroll h-full"
            :aria-busy="messageStreaming || conversationLoading || conversationRefreshing || assistantThreadOlderLoading"
            aria-label="Conversation transcript"
            role="region"
            tabindex="-1"
          >
          <div v-if="projectRouteFailure" class="flex min-h-full items-center justify-center py-6">
            <div class="w-full max-w-[720px] rounded-lg border border-danger/30 bg-danger-subtle p-4 text-[12px] text-danger" role="alert">
              <div class="font-medium">Project unavailable</div>
              <div class="mt-1">{{ error }}</div>
          <button type="button" class="app-studio-touch-target mt-3 font-medium underline underline-offset-2" @click="load">Retry project load</button>
            </div>
          </div>
          <div v-else-if="conversationRefreshing" class="sticky top-0 z-10 mb-3 flex items-center gap-2 rounded-lg border border-border-subtle bg-surface-overlay/90 px-3 py-2 text-[11px] text-text-muted" role="status" aria-live="polite" aria-busy="true">
            <Loader2 class="h-3.5 w-3.5 animate-spin text-accent" :stroke-width="1.75" />
            Updating conversation…
          </div>
          <LoadingSkeleton v-if="conversationLoading" class="mx-auto w-full max-w-[720px] py-6" label="Loading conversation history…" />
          <div v-else-if="messages.length === 0 && !assistantThreadViewingOlderHistory && !assistantThreadOlderCursor && !assistantThreadOlderError" class="flex min-h-full items-center justify-center py-6">
            <div class="w-full max-w-[720px] rounded-lg border border-border-subtle bg-surface-raised/70 p-4">
              <div class="flex items-start gap-3">
                <div
                  class="flex h-8 w-8 shrink-0 items-center justify-center rounded-md border border-border-subtle bg-surface text-text-muted"
                  :class="llmSettings?.configured ? 'text-success' : 'text-accent'"
                >
                  <Check v-if="llmSettings?.configured" class="h-4 w-4" :stroke-width="1.75" />
                  <Settings2 v-else class="h-4 w-4" :stroke-width="1.75" />
                </div>
                <div class="min-w-0 flex-1">
                  <div class="text-[13px] font-semibold text-text-primary">
                    {{ llmSettingsLoading ? 'Loading model settings' : llmSettingsError ? 'Model settings unavailable' : llmSettings?.configured ? 'Ready to start' : 'Set up LLM to start chatting' }}
                  </div>
                  <p class="mt-1 max-w-2xl text-[12px] leading-5 text-text-muted">
                    {{
                      llmSettingsLoading
                        ? 'Checking the model configuration before enabling chat.'
                        : llmSettingsError
                          ? llmSettingsError
                          : llmSettings?.configured
                        ? 'The project is ready. Try a starter prompt or write your own message below.'
                        : 'App Studio needs an LLM key before the first message can be sent. Open settings to add one, then come back here to start the conversation.'
                    }}
                  </p>
                  <div v-if="llmSettingsError" class="mt-3 flex flex-wrap items-center gap-2 text-[12px] text-danger" role="alert">
                    <span>{{ llmSettingsError }}</span>
                    <button type="button" class="app-studio-touch-target font-medium underline underline-offset-2" @click="loadLLMSettings()">Retry</button>
                  </div>
                  <div v-else-if="!llmSettingsLoading && !llmSettings?.configured" class="mt-3">
                    <button
                      type="button"
                      class="app-studio-touch-target inline-flex items-center gap-1.5 rounded-md border border-accent/30 bg-accent/10 px-2.5 py-1.5 text-[12px] font-medium text-accent transition hover:bg-accent/20"
                      data-track="model_setup_open"
                      data-track-placement="project"
                      @click="openSettings"
                    >
                      <Settings2 class="h-3.5 w-3.5" :stroke-width="1.75" />
                      Open LLM settings
                    </button>
                  </div>
                </div>
              </div>

              <div class="mt-4 border-t border-border-subtle pt-4">
                <div class="mb-2 text-[11px] font-semibold uppercase text-text-muted">Starter prompts</div>
                <div class="app-studio-starter-prompts grid gap-2">
                  <button
                    type="button"
                    v-for="starterPrompt in starterPrompts"
                    :key="starterPrompt"
                    class="app-studio-touch-target flex min-h-[72px] items-start justify-between gap-3 rounded-md border border-border-subtle bg-surface px-3 py-2 text-left text-[12px] text-text-secondary transition hover:border-accent/30 hover:bg-surface-hover hover:text-text-primary"
                    @click="applyStarterPrompt(starterPrompt)"
                  >
                    <span>{{ starterPrompt }}</span>
                    <ArrowRight class="mt-0.5 h-3.5 w-3.5 shrink-0 text-text-muted" :stroke-width="1.75" />
                  </button>
                </div>
              </div>
            </div>
          </div>
          <AITranscript v-else>
            <div v-if="assistantThreadOlderCursor || assistantThreadViewingOlderHistory || assistantThreadOlderError" class="flex flex-col items-center gap-2" role="group" aria-label="Older conversation history">
              <button
                v-if="assistantThreadViewingOlderHistory"
                ref="assistantThreadReturnLatestRef"
                type="button"
                class="app-studio-touch-target inline-flex min-h-8 items-center gap-2 rounded-md border border-border-subtle bg-surface-raised px-3 py-1.5 text-[12px] font-medium text-text-secondary transition hover:border-accent/30 hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40 disabled:cursor-wait disabled:opacity-60"
                :disabled="assistantThreadOlderLoading"
                @click="returnToLatestAssistantThreadItems"
              >
                <Loader2 v-if="assistantThreadHistoryOperation === 'latest'" class="h-3.5 w-3.5 animate-spin motion-reduce:animate-none" :stroke-width="1.75" aria-hidden="true" />
                <ArrowUp v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                {{ assistantThreadHistoryOperation === 'latest' ? 'Returning to latest messages…' : 'Return to latest' }}
              </button>
              <button
                v-if="assistantThreadOlderCursor"
                ref="assistantThreadLoadEarlierRef"
                type="button"
                class="app-studio-touch-target inline-flex min-h-8 items-center gap-2 rounded-md border border-border-subtle bg-surface-raised px-3 py-1.5 text-[12px] font-medium text-text-secondary transition hover:border-accent/30 hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40 disabled:cursor-wait disabled:opacity-60"
                :disabled="assistantThreadOlderLoading || messageStreaming"
                @click="loadOlderAssistantThreadItems"
              >
                <Loader2 v-if="assistantThreadHistoryOperation === 'earlier'" class="h-3.5 w-3.5 animate-spin motion-reduce:animate-none" :stroke-width="1.75" aria-hidden="true" />
                <History v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                {{ assistantThreadHistoryOperation === 'earlier' ? 'Loading earlier messages…' : 'Load earlier messages' }}
              </button>
              <div v-if="assistantThreadOlderError" class="text-[12px] text-danger" role="alert">
                {{ assistantThreadOlderError }}
              </div>
            </div>
            <AIConversationTurn
              v-for="message in conversationMessages"
              :key="message.id"
              :turn-id="message.id"
              :role="message.role"
              :copy-text="messageCopyText(message)"
              :bubble="message.role === 'user' && userMessageHasVisibleContent(message)"
              :aria-label="message.role === 'user' ? `Message from ${formatAIMessageAuthor(userLabel(message.actorID))}` : 'Assistant message'"
            >
              <template v-if="message.role === 'user' && (assistantAttachmentsForMessage(message).length || assistantAnnotationsForMessage(message).length)" #before>
                <AssistantMessageAttachments
                  :attachments="assistantAttachmentsForMessage(message)"
                  :ctx="props.ctx"
                  :project-name="message.projectID"
                />
                <AssistantMessageAnnotations
                  :annotations="assistantAnnotationsForMessage(message)"
                  :current-document-id="developmentPreviewAnnotationDocumentID"
                  :disclosure-id="`assistant-message-annotations-${message.id}`"
                />
              </template>
              <template v-if="message.role === 'assistant' && assistantProgressHeaderVisible(message)" #progress>
                <AITurnProgress
                  class="k-ai-turn-progress--divided"
                  :turn-id="message.id"
                  :status="assistantTurnProgressStatus(message)"
                  :duration="assistantWorkedLabel(message)"
                  :interrupted="message.viewStatus === 'interrupted'"
                />
                <div
                  v-if="!assistantProgressClosed(message) && assistantTraceBlocks(message).length"
                  class="k-ai-turn-progress k-ai-turn-progress__content"
                  role="log"
                  aria-live="polite"
                  aria-relevant="additions"
                >
                  <template
                    v-for="(traceBlock, traceIndex) in assistantTraceBlocks(message)"
                    :key="traceBlock.key"
                  >
                    <AssistantActionLog
                      v-if="traceBlock.kind === 'actions'"
                      :message-id="`${message.id}-trace-${traceIndex}`"
                      :items="traceBlock.items"
                      :stopping="assistantProgressStopping(message)"
                    />
                    <div
                      v-else
                      class="k-ai-prose"
                      v-html="renderMessageContent(traceBlock.message, 'assistant')"
                    />
                  </template>
                </div>

              </template>
              <template
                v-if="(message.role === 'user' && userMessageHasVisibleContent(message)) || (message.role === 'assistant' && (hasAssistantResponseContent(message) || assistantRunErrorForMessage(message.id) || canImplementPlan(message)))"
                #default
              >
                <div
                  v-if="message.role === 'user' && userMessageHasVisibleContent(message)"
                  v-html="renderMessageContent(message.content, message.role, message)"
                />
                <div
                  v-else-if="message.role === 'assistant'"
                >
                  <div
                    v-if="hasAssistantResponseContent(message)"
                    class="k-ai-prose"
                    :role="messageStreaming && activeAssistantRun?.activeMessageID === message.id ? 'status' : undefined"
                    :aria-live="messageStreaming && activeAssistantRun?.activeMessageID === message.id ? 'polite' : undefined"
                    aria-atomic="false"
                    v-html="annotatedAssistantResponse(message).html"
                    @click="onAssistantProseClick"
                  />
                  <div
                    v-if="assistantRunErrorForMessage(message.id)"
                    class="mt-3 rounded-lg border border-danger/30 bg-danger-subtle px-3 py-2 text-[12px] leading-5 text-danger"
                    role="alert"
                  >
                    {{ assistantRunErrorForMessage(message.id) }}
                  </div>
                  <p
                    v-if="assistantSpendCapChangesNoticeForMessage(message)"
                    class="mt-2 text-[12px] leading-5 text-muted"
                  >
                    Completed file changes have already been applied. Review the activity before trying again.
                  </p>
                  <button
                    v-if="canImplementPlan(message)"
                    type="button"
                    class="app-studio-touch-target mt-3 inline-flex items-center gap-1.5 rounded-md border border-accent/30 bg-accent-subtle px-3 py-1.5 text-[12px] font-medium text-accent transition hover:bg-accent/15 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40"
                    data-track="session_plan_implement"
                    @click="implementPlan(message)"
                  >
                    Implement plan
                    <ArrowRight class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                  </button>
                </div>
              </template>
              <template #interrupt>
                <div
                  v-if="message.role === 'assistant' && message.viewStatus === 'interrupted' && !assistantProgressHeaderVisible(message)"
                  class="mt-2 inline-flex items-center gap-1 text-[11px] font-medium text-text-muted"
                  role="status"
                  aria-live="polite"
                  aria-atomic="true"
                  title="The assistant stopped before completing this turn"
                >
                  <TriangleAlert class="h-3 w-3 text-warning/80" :stroke-width="2" aria-hidden="true" />
                  Interrupted
                </div>
              </template>
              <template
                v-if="message.role === 'user'"
                #after
              >
                <div
                  v-if="!assistantContentPartsForMessage(message).length && assistantSkillsForMessage(message).length"
                  class="flex max-w-full flex-wrap justify-end gap-1.5"
                  aria-label="Skills used for this turn"
                >
                  <span
                    v-for="skill in assistantSkillsForMessage(message)"
                    :key="skill.id"
                    class="inline-flex max-w-full items-center gap-1 rounded-sm border border-border-subtle bg-surface-raised px-2 py-1 text-[10px] text-text-secondary"
                    :title="`${skill.name} · ${skill.scope}`"
                  >
                    <Plug class="h-3 w-3 shrink-0 text-accent" :stroke-width="2" aria-hidden="true" />
                    <span class="max-w-40 truncate font-medium text-text-primary">{{ skill.name }}</span>
                    <span class="max-w-24 truncate text-text-muted">{{ skill.scope }}</span>
                  </span>
                </div>
                <div
                  v-if="!assistantContentPartsForMessage(message).length && assistantContextResourcesForMessage(message).length"
                  class="flex max-w-full flex-wrap justify-end gap-1.5"
                  aria-label="Resources referenced for this turn"
                >
                  <span
                    v-for="resource in assistantContextResourcesForMessage(message)"
                    :key="assistantResourceSelectionKey(resource)"
                    class="inline-flex max-w-full items-center gap-1 rounded-sm border border-border-subtle bg-surface-raised px-2 py-1 text-[10px] text-text-secondary"
                    :title="`${resource.provider} · ${resource.resourceRef.kind} · ${resource.resourceRef.name}`"
                  >
                    <Link2 class="h-3 w-3 shrink-0 text-accent" :stroke-width="2" aria-hidden="true" />
                    <span class="max-w-40 truncate font-mono text-text-primary">{{ resource.resourceRef.name }}</span>
                    <span class="max-w-24 truncate text-text-muted">{{ resource.resourceRef.kind }}</span>
                  </span>
                </div>
                <span class="k-ai-message-metadata k-ai-message-author">{{ formatAIMessageAuthor(userLabel(message.actorID)) }}</span>
                <AITimestamp
                  v-if="isValidTimestamp(message.createdAt)"
                  :value="message.createdAt"
                />
              </template>
              <template v-else-if="message.role === 'assistant'" #after>
                <AITimestamp v-if="assistantProgressClosed(message)" :value="assistantMessageTimestamp(message)" />
                <AIResourceReferences
                  v-if="hasAssistantResponseContent(message) && annotatedAssistantResponse(message).references.length"
                  :references="annotatedAssistantResponse(message).references"
                  @navigate="navigateToPlatformResource"
                />
              </template>
            </AIConversationTurn>
            <AIConversationStatus :label="conversationWorkingLabel" />
          </AITranscript>
          </div>

        </div>

        <form class="k-ai-composer-dock" @submit.prevent="sendMessage(assistantActiveRunSubmitIntent())">
          <ReviewRequest
            v-if="pendingReviewProps" class="mb-2"
            v-bind="pendingReviewProps"
            @answer="updateFollowUpAnswer"
            @submit="submitReviewRequest"
            @decide="decideReviewRequest"
          />
          <div v-if="approvalModeError" class="mb-2 text-[11px] leading-4 text-danger" role="alert">
            {{ approvalModeError }}
          </div>
          <div v-if="assistantStopError" class="mb-2 text-[11px] leading-4 text-danger" role="alert">
            {{ assistantStopError }}
          </div>
          <AssistantMessageQueue
            :messages="queuedAssistantMessages"
            :steering-id="queuedAssistantSteeringID"
            :queueing-enabled="assistantQueueingEnabled"
            @steer="steerQueuedAssistantMessage"
            @remove="removeQueuedAssistantMessage"
            @edit="editQueuedAssistantMessage"
            @toggle-queueing="toggleAssistantQueueing"
          />
          <div id="assistant-plan-mobile-anchor" class="mb-2 flex justify-end empty:hidden md:hidden" />
          <AIComposer
            class="k-ai-composer--adaptive"
            :has-queued-messages="queuedAssistantMessages.length > 0"
            :disabled="assistantComposerSurfaceDisabled"
          >
            <template #editor>
              <AssistantRichComposer
              ref="assistantComposerRef"
              :response-mode="assistantIntent"
              :submitting="assistantComposerSubmitting"
              v-model="prompt"
              :content-parts="assistantComposerParts"
              :draft-scope-key="activeAssistantComposerDraftScopeKey"
              :project-name="selected?.name || ''"
              :skills="assistantSkills"
              :selected-skills="selectedTurnSkills"
              :selected-resources="selectedTurnResources"
              :ctx="props.ctx"
              :providers="providers"
              :annotation-document-id="developmentPreviewAnnotationDocumentID"
              :annotation-page-path="developmentPreviewAnnotationPagePath"
              :unresolved-annotation-ids="developmentPreviewUnresolvedAnnotationIDs"
              :placeholder="messageStreaming ? 'Add a follow-up…' : 'Message this project'"
              :disabled="assistantComposerControlsDisabled"
              :active-run="messageStreaming"
              :queueing-enabled="assistantQueueingEnabled"
              @update:content-parts="updateAssistantComposerParts"
              @update:attachments-pending="updateAssistantComposerAttachmentsPending"
              @update:selected-skills="updateAssistantComposerSkills"
              @update:selected-resources="updateAssistantComposerResources"
              @select-mode="selectAssistantResponseMode"
              @submit="submitAssistantComposer"
            >
              <template #controls>
                <ApprovalModePicker
                  :mode="approvalMode"
                  :busy="approvalModeLoading || approvalModeSaving"
                  :disabled="messageStreaming || loading || conversationInteractionBusy || llmSettingsLoading || approvalModeLoading || approvalModeSaving"
                  @select="selectApprovalMode"
                />
              </template>
              <template #actions>
                <AIModelReasoningPicker
                  compact
                  :models="configuredLLMModels"
                  :selected-i-d="selectedLLMModel?.id || ''"
                  :effort="assistantReasoningEffort"
                  :effort-options="selectedReasoningEffortChoices"
                  :default-effort-label="selectedModelDefaultEffortLabel"
                  :disabled="messageStreaming || loading || conversationInteractionBusy || llmSettingsLoading || assistantReasoningPreferencesHydrating || assistantReasoningPreferencePreparing"
                  :reasoning-disabled="messageStreaming || loading || conversationInteractionBusy || llmSettingsLoading || assistantReasoningPreferencesHydrating || assistantReasoningPreferencePreparing"
                  :saving="assistantReasoningPreferenceSaving"
                  :validation-error="assistantReasoningSelectionError"
                  :save-error="assistantReasoningPreferenceSaveError"
                  :reset-required="assistantReasoningEffortResetRequired"
                  :edit-model-required="selectedModelDefaultEffortUnsupported"
                  @select="selectedLLMModelID = $event"
                  @update:effort="selectAssistantReasoningEffort"
                  @retry="retryAssistantReasoningPreferenceSave"
                  @edit-model-settings="editSelectedModelReasoningSettings"
                />
              </template>
              </AssistantRichComposer>
            </template>
            <template #primary>
              <AIPrimaryAction
                :state="assistantComposerShowsStop ? assistantComposerStopDisabled ? 'stopping' : 'stop' : 'send'"
                :type="assistantComposerShowsStop ? 'button' : 'submit'"
                :disabled="assistantComposerShowsStop ? assistantComposerStopDisabled : busy || conversationInteractionBusy || threadMutationBusy || !canSendPrompt"
                :title="assistantComposerShowsStop
                  ? assistantComposerStopDisabled ? 'Stop requested' : 'Stop generating'
                  : !llmConfigured ? 'Configure a model before sending'
                  : messageStreaming
                    ? assistantQueueingEnabled ? 'Queue message · Command+Enter to steer now' : 'Steer now · Queueing is off'
                  : 'Send'"
                :aria-label="assistantComposerShowsStop
                  ? assistantComposerStopDisabled ? 'Stop requested' : 'Stop generating'
                  : !llmConfigured ? 'Configure a model before sending'
                  : messageStreaming ? assistantQueueingEnabled ? 'Queue message' : 'Steer now'
                  : 'Send'"
                @click="handleAssistantComposerPrimaryAction"
              />
            </template>
          </AIComposer>
        </form>
      </template>

      <LoadingSkeleton v-else-if="loading" class="p-6" label="Loading projects…" />
      <div v-else class="flex min-h-0 flex-1 items-center justify-center p-6 text-center text-[13px] text-text-muted">
        Select or create a project.
      </div>
          </section>
        </AIConversationLayout>
      </section>

      <Transition name="workbench-divider">
        <AIPaneDivider
          v-show="workbenchVisible"
          role="separator"
          aria-orientation="vertical"
          aria-label="Resize conversation and workbench panes"
          :aria-valuemin="splitMinimumPercent"
          :aria-valuemax="SPLIT_MAX_PERCENT"
          :aria-valuenow="renderedSplitWidth"
          :aria-valuetext="`${Math.round(renderedSplitWidth)}% conversation pane`"
          tabindex="0"
          desktop-only
          :resizing="splitResizing"
          title="Resize"
          @pointerdown="startResize"
          @pointerup="stopResize"
          @pointercancel="stopResize"
          @lostpointercapture="stopResize"
          @keydown="handleResizeKeydown"
        />
      </Transition>

      <Transition name="workbench-pane">
        <section data-app-studio-workbench-pane
          id="app-studio-workbench-pane"
          ref="workbenchPaneRef"
          v-show="workbenchVisible"
          class="app-studio-workbench flex min-h-0 min-w-0 flex-1 flex-col"
          :aria-hidden="!workbenchVisible"
        >
      <header class="app-studio-workbench-header flex min-h-14 shrink-0 items-center gap-2 border-b border-border-subtle px-3">
        <button
          ref="mobileWorkbenchBackRef"
          type="button"
          class="app-studio-touch-target flex h-8 w-8 shrink-0 items-center justify-center rounded-md text-text-muted transition hover:bg-surface-hover hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40 md:hidden"
          aria-label="Back to conversation"
          @click="toggleWorkbenchPane"
        >
          <ArrowLeft class="h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
        </button>
        <div class="flex min-w-0 flex-1 items-center gap-1">
          <AIWorkbenchTabs
            :tabs="workbenchTabItems"
            class="min-w-0 flex-1"
            aria-label="Workbench tabs"
            launcher
            fit-viewport
            @dragstart="startWorkbenchTabDragByID"
            @dragover="dragOverWorkbenchTabByID"
            @drop="dropWorkbenchTabByID"
            @dragend="clearWorkbenchTabDragState"
            @select="activateWorkbenchTabByID"
            @keydown="onWorkbenchTabKeydownByID"
            @close="closeWorkbenchTabByID"
            @launch="openWorkbenchLauncher"
          >
            <template #leading>
              <GripVertical class="app-studio-workbench-header__grip ml-1 h-3 w-3 shrink-0 text-current/50" :stroke-width="1.75" aria-hidden="true" />
            </template>
            <template #icon="{ tab }">
              <img v-if="workbenchTabProviderIconURL(tab.id)" :src="workbenchTabProviderIconURL(tab.id)" alt="" class="object-contain" />
              <component v-else :is="workbenchTabIconByID(tab.id)" :stroke-width="1.75" aria-hidden="true" />
            </template>
            <template #after-label="{ tab }">
              <span
                v-if="tab.id === 'review' && pendingReviewCount"
                class="min-w-4 shrink-0 rounded-sm bg-accent-subtle px-1 text-center text-[11px] font-semibold tabular-nums text-accent"
              >
                <span aria-hidden="true">{{ pendingReviewCount }}</span>
                <span class="sr-only">{{ pendingReviewLabel }}</span>
              </span>
            </template>
          </AIWorkbenchTabs>
        </div>
        <div
          v-if="(pendingReviewCount && activeWorkbenchTab?.kind !== 'review') || activeProviderTool"
          class="app-studio-workbench-header__actions flex shrink-0 items-center gap-1"
        >
          <button
            v-if="pendingReviewCount && activeWorkbenchTab?.kind !== 'review'"
            type="button"
            class="app-studio-touch-target k-btn k-btn--ghost shrink-0"
            :aria-label="`Open Review requests, ${pendingReviewLabel}`"
            :title="`Review requests · ${pendingReviewLabel}`"
            @click="openReviewRequests"
          >
            <ClipboardList class="h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
            <span class="tabular-nums" aria-hidden="true">{{ pendingReviewCount }}</span>
          </button>
          <button
            v-if="activeProviderTool"
            class="app-studio-touch-target flex h-8 w-8 items-center justify-center rounded-md border border-border-subtle text-text-muted transition hover:bg-surface-hover hover:text-text-primary"
            title="Open full provider"
            aria-label="Open full provider"
            @click="openToolFull"
          >
            <ExternalLink class="h-4 w-4" :stroke-width="1.75" />
          </button>
        </div>
      </header>

      <div
        v-show="!projectRouteLoading && !projectRouteFailure && activeWorkbenchTab?.kind === 'settings'"
        class="k-ai-workbench-canvas min-h-0 flex-1 overflow-hidden"
        role="tabpanel"
        :id="activeWorkbenchTab?.kind === 'settings' ? workbenchTabPanelID(activeWorkbenchTab) : undefined"
        :aria-labelledby="activeWorkbenchTab?.kind === 'settings' ? workbenchTabControlID(activeWorkbenchTab) : undefined"
      >
        <div id="app-studio-project-settings-host" class="h-full min-h-0 overflow-hidden" />
      </div>

      <div
        v-show="!projectRouteLoading && !projectRouteFailure && activeWorkbenchTab?.kind === 'publishing'"
        class="k-ai-workbench-canvas min-h-0 flex-1 overflow-hidden"
        role="tabpanel"
        :id="activeWorkbenchTab?.kind === 'publishing' ? workbenchTabPanelID(activeWorkbenchTab) : undefined"
        :aria-labelledby="activeWorkbenchTab?.kind === 'publishing' ? workbenchTabControlID(activeWorkbenchTab) : undefined"
      >
        <div id="app-studio-publishing-host" class="h-full min-h-0 overflow-hidden" />
      </div>

      <div
        v-show="!projectRouteLoading && !projectRouteFailure && activeWorkbenchTab?.kind === 'history'"
        class="k-ai-workbench-canvas min-h-0 flex-1 overflow-hidden"
        role="tabpanel"
        :id="activeWorkbenchTab?.kind === 'history' ? workbenchTabPanelID(activeWorkbenchTab) : undefined"
        :aria-labelledby="activeWorkbenchTab?.kind === 'history' ? workbenchTabControlID(activeWorkbenchTab) : undefined"
      >
        <div id="app-studio-history-host" class="h-full min-h-0 overflow-hidden" />
      </div>

      <template v-if="projectRouteLoading">
        <LoadingSkeleton class="min-h-0 flex-1 overflow-auto p-4" label="Loading project workspace…">
          <div class="grid gap-3 rounded-lg border border-border-subtle bg-surface-raised/70 p-4">
            <div class="k-loading-shimmer h-4 w-36 rounded" />
            <div class="shimmer h-3 w-3/4 rounded bg-surface-overlay" />
            <div class="mt-2 grid gap-2">
              <div class="shimmer h-20 rounded-md bg-surface-overlay" />
              <div class="shimmer h-3 w-5/6 rounded bg-surface-overlay" />
              <div class="shimmer h-3 w-2/3 rounded bg-surface-overlay" />
            </div>
            <div class="mt-2 grid grid-cols-2 gap-2">
              <div class="shimmer h-12 rounded-md bg-surface-overlay" />
              <div class="shimmer h-12 rounded-md bg-surface-overlay" />
            </div>
          </div>
        </LoadingSkeleton>
      </template>
      <template v-else-if="projectRouteFailure">
        <div class="min-h-0 flex-1 overflow-auto p-4">
          <div class="rounded-lg border border-danger/30 bg-danger-subtle p-4 text-[12px] text-danger" role="alert">
            <div class="font-medium">Project workspace unavailable</div>
            <div class="mt-1">{{ error }}</div>
            <button type="button" class="app-studio-touch-target mt-3 font-medium underline underline-offset-2" @click="load">Retry project load</button>
          </div>
        </div>
      </template>
      <template v-else>
      <div
        v-if="activeWorkbenchTab?.kind === 'launcher'"
        class="k-ai-workbench-canvas min-h-0 flex-1 overflow-auto"
        role="tabpanel"
        :id="workbenchTabPanelID(activeWorkbenchTab)"
        :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
      >
        <AIWorkbenchLauncher
          v-model:query="workbenchLauncherQuery"
          variant="rows"
          description="Open a workbench tab for this project."
          search-label="Search workbench tabs"
          search-placeholder="Search workbench tabs"
          :existing-tabs="launcherExistingTabs"
          :suggested-items="launcherSuggestedItems"
          @select-existing="selectExistingWorkbenchLauncherTab"
          @select="openWorkbenchLauncherItem"
        />
      </div>

      <div
        v-else-if="activeWorkbenchTab?.kind === 'preview'"
        class="k-ai-workbench-canvas min-h-0 flex-1 overflow-auto"
        role="tabpanel"
        :id="workbenchTabPanelID(activeWorkbenchTab)"
        :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
      >
        <div class="flex h-full min-h-[420px] flex-col">
          <DevelopmentPreviewToolbar
            :provider="developmentBinding?.provider || 'app-studio'"
            :phase="developmentPreviewPhase"
            :annotation-mode="developmentPreviewAnnotationMode"
            :annotation-available="developmentPreviewCanAnnotate"
            :annotation-disabled="messageStreaming || !developmentPreviewCanAnnotate"
            :sync-busy="developmentSyncBusy"
            :sync-disabled="!selected || !developmentBinding || messageStreaming || developmentSyncBusy"
            :open-disabled="!selected || !developmentBinding || !developmentPreviewCanOpenInBrowser"
            :open-label="developmentPreviewOpenButtonLabel"
            @annotate="toggleDevelopmentPreviewAnnotation"
            @sync="syncDevelopmentPreview"
            @open-browser="openDevelopmentPreviewInBrowser"
          />
          <div
            v-if="selected?.lastSourceChange || selected?.lastPreviewCheckpoint"
            class="flex shrink-0 flex-wrap gap-x-4 gap-y-1 border-b border-border-subtle px-3 py-1.5 text-[11px] text-text-secondary"
            aria-label="Development source provenance"
          >
            <p v-if="selected?.lastSourceChange">
              <span class="font-medium text-text-secondary">Source change</span>
              · {{ sourceChangeProducer(selected.lastSourceChange) }}
              · Revision {{ selected.lastSourceChange.sourceRevision }}
            </p>
            <p v-if="selected?.lastPreviewCheckpoint">
              <span class="font-medium text-text-secondary">Preview checkpoint</span>
              · {{ sourceChangeProducer(selected.lastPreviewCheckpoint) }}
              · Revision {{ selected.lastPreviewCheckpoint.sourceRevision }}
            </p>
          </div>
          <div v-if="developmentSyncError || developmentPreviewAuthorizationError" class="shrink-0 border-b border-danger/30 bg-danger-subtle px-3 py-2 text-[12px] text-danger" role="alert" aria-live="assertive" aria-atomic="true">
            {{ developmentSyncError || developmentPreviewAuthorizationError }}
          </div>
          <div v-else-if="developmentSyncStatus" class="shrink-0 border-b border-success/30 bg-success-subtle px-3 py-2 text-[12px] text-success" role="status" aria-live="polite" aria-atomic="true">
            {{ developmentSyncStatus }}
          </div>
          <div v-if="developmentPreviewURL" class="relative min-h-[360px] flex-1 overflow-hidden bg-surface">
            <iframe
              ref="developmentPreviewFrameRef"
              :key="developmentPreviewFrameKey"
              :src="developmentPreviewURL"
              title="Development preview"
              sandbox="allow-downloads allow-forms allow-modals allow-pointer-lock allow-popups allow-scripts allow-same-origin"
			  referrerpolicy="no-referrer"
			  class="block h-full w-full border-0 bg-surface"
			  :class="{ invisible: !developmentPreviewFrameVisible }"
			  :inert="!developmentPreviewFrameVisible"
			  @load="handleDevelopmentPreviewFrameLoad"
			/>
			<div
				v-if="developmentPreviewAnnotationHoverAnnotation"
					class="pointer-events-none absolute inset-0 [z-index:var(--app-studio-z-tooltip)]"
				aria-live="polite"
				aria-atomic="true"
			>
				<div
					:style="developmentPreviewAnnotationHoverStyle"
					class="pointer-events-none absolute rounded-lg border border-accent/40 bg-surface-overlay/95 px-2.5 py-2 text-[12px] leading-4 text-text-primary shadow-lg backdrop-blur"
					role="tooltip"
				>
					<div class="flex items-start gap-1.5">
						<MessageSquare class="mt-0.5 h-3.5 w-3.5 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
						<span class="min-w-0 whitespace-pre-wrap break-words">{{ developmentPreviewAnnotationHoverAnnotation.comment }}</span>
					</div>
				</div>
			</div>
			<div
				v-if="developmentPreviewAnnotationDraft"
					class="absolute [z-index:var(--app-studio-z-menu)] flex flex-col items-stretch gap-3 rounded-lg border border-border-default bg-surface-overlay/95 p-3 shadow-2xl backdrop-blur"
				:style="developmentPreviewAnnotationEditorStyle"
				role="dialog"
				:aria-label="developmentPreviewAnnotationEditing ? 'Edit annotation' : 'Add annotation'"
			>
				<label for="development-preview-annotation-comment" class="sr-only">{{ developmentPreviewAnnotationEditing ? 'Edit annotation on' : 'Comment on' }} {{ developmentPreviewAnnotationDraft.target.name || developmentPreviewAnnotationDraft.target.tag || 'preview element' }}</label>
				<textarea
					id="development-preview-annotation-comment"
					ref="developmentPreviewAnnotationInputRef"
					v-model="developmentPreviewAnnotationDraft.comment"
					maxlength="2048"
					rows="3"
						class="app-studio-touch-target min-h-20 w-full resize-none rounded-md border-0 bg-transparent px-1 py-1 text-[14px] leading-5 text-text-primary outline-none placeholder:text-text-muted focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
					placeholder="What should change?"
					@keydown.meta.enter.prevent="commitDevelopmentPreviewAnnotation"
					@keydown.ctrl.enter.prevent="commitDevelopmentPreviewAnnotation"
					@keydown.esc.prevent="cancelDevelopmentPreviewAnnotation"
				/>
				<div class="flex items-center border-t border-border-subtle pt-2">
					<button v-if="developmentPreviewAnnotationEditing" type="button" class="app-studio-touch-target flex h-8 w-8 items-center justify-center rounded-md text-text-muted transition hover:bg-danger-subtle hover:text-danger" title="Delete annotation" aria-label="Delete annotation" @click="deleteDevelopmentPreviewAnnotation">
						<Trash2 class="h-4 w-4" :stroke-width="1.75" />
					</button>
					<div class="ml-auto flex items-center gap-2">
						<button type="button" class="app-studio-touch-target rounded-md border border-border-subtle bg-surface px-3 py-1.5 text-[13px] font-medium text-text-primary transition hover:bg-surface-hover" title="Cancel annotation" @click="cancelDevelopmentPreviewAnnotation">Cancel</button>
						<button type="button" class="app-studio-touch-target rounded-md bg-text-primary px-3 py-1.5 text-[13px] font-medium text-surface transition hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-40" :disabled="!developmentPreviewAnnotationDraft.comment.trim()" @click="commitDevelopmentPreviewAnnotation">Save</button>
					</div>
				</div>
			</div>
				<div
				v-if="!developmentPreviewFrameVisible && (developmentPreviewFrameWaitExceeded || developmentPreviewRecoveryError)"
				ref="developmentPreviewRecoveryPanel"
				class="absolute inset-0 flex items-center justify-center bg-surface p-6 text-center"
			>
				<div class="max-w-sm">
					<div :role="developmentPreviewRecoveryError && !developmentPreviewFrameLoaded ? 'alert' : 'status'" aria-atomic="true">
						<div class="text-[13px] font-semibold text-text-primary">
							{{ developmentPreviewRecoveryError && !developmentPreviewFrameLoaded ? 'Preview did not finish loading' : 'Preview is taking longer than expected' }}
						</div>
						<div v-if="developmentPreviewFrameLoaded" class="mt-1 text-[12px] leading-5 text-text-muted">Show the loaded page to continue if sign-in is required.</div>
					</div>
					<div class="mt-3 flex flex-wrap justify-center gap-2">
						<button type="button" class="k-btn k-btn--ghost app-studio-touch-target" data-track="preview_retry" @click="retryDevelopmentPreview">Retry preview</button>
						<button v-if="developmentPreviewFrameLoaded" type="button" class="k-btn k-btn--primary app-studio-touch-target" @click="showUnverifiedDevelopmentPreview">Show preview</button>
					</div>
				</div>
			</div>
				<div
				v-else-if="!developmentPreviewFrameVisible"
				class="absolute inset-0 flex items-center justify-center bg-surface p-6 text-center"
				role="status"
				aria-live="polite"
			>
				<div class="flex items-center gap-2 text-[13px] text-text-secondary">
					<Loader2 class="k-spin h-4 w-4 text-accent" :stroke-width="1.75" aria-hidden="true" />
					Connecting to preview…
				</div>
			</div>
          </div>
          <div v-else class="flex min-h-[360px] flex-1 items-center justify-center bg-surface p-6 text-center">
            <div class="max-w-xs">
              <AppWindow class="mx-auto h-5 w-5 text-text-muted" :stroke-width="1.75" aria-hidden="true" />
              <div class="mt-3 text-[13px] font-semibold text-text-primary">{{ developmentPreviewUnavailableTitle }}</div>
              <div class="mt-1 text-[12px] leading-5 text-text-muted">{{ developmentPreviewUnavailableMessage }}</div>
            </div>
          </div>
        </div>
      </div>

      <div
        v-else-if="activeWorkbenchTab?.kind === 'code'"
        class="k-ai-workbench-canvas min-h-0 flex-1 overflow-hidden"
        role="tabpanel"
        :id="workbenchTabPanelID(activeWorkbenchTab)"
        :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
      >
        <CodeExplorer
          :ctx="props.ctx"
          :project-name="selected?.name || ''"
          :refresh-revision="codeExplorerRefreshRevision"
        />
      </div>

      <div
        v-else-if="activeWorkbenchTab?.kind === 'skills'"
        class="k-ai-workbench-canvas min-h-0 flex-1 overflow-auto"
        role="tabpanel"
        :id="workbenchTabPanelID(activeWorkbenchTab)"
        :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
      >
        <SkillsWorkbench
          :ctx="props.ctx"
          :project-name="selected?.name || ''"
          :skills="assistantSkills"
          :has-snapshot="assistantSkillsHasSnapshot"
          :loading="assistantSkillsLoading"
          :error="assistantSkillsError"
          :warnings="assistantSkillsWarnings"
          @catalog-updated="applyAssistantSkillsCatalogResponse"
        />
      </div>

      <div
        v-else-if="activeWorkbenchTab?.kind === 'review'"
        class="k-ai-workbench-canvas min-h-0 flex-1 overflow-auto"
        role="tabpanel"
        :id="workbenchTabPanelID(activeWorkbenchTab)"
        :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
      >
        <AIWorkbenchPane title="Review requests" description="Approve actions or answer questions for this thread.">
        <template #actions>
          <span class="text-[12px] tabular-nums text-text-secondary" role="status">{{ pendingReviewLabel }}</span>
        </template>
        <div class="grid gap-3">
          <ReviewRequest
            v-if="pendingReviewProps"
            v-bind="pendingReviewProps"
            @answer="updateFollowUpAnswer"
            @submit="submitReviewRequest"
            @decide="decideReviewRequest"
          />
          <div v-else class="py-2 text-[12px] text-text-muted" role="status">
            No requests are waiting for this thread.
          </div>
        </div>
        </AIWorkbenchPane>
      </div>

      <div
        v-else-if="activeWorkbenchTab?.kind === 'providers'"
        class="k-ai-workbench-canvas min-h-0 flex-1 overflow-auto"
        role="tabpanel"
        :id="workbenchTabPanelID(activeWorkbenchTab)"
        :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
      >
        <AIWorkbenchPane title="Providers" description="Open workspace tools in the workbench.">
        <label class="k-ai-search k-ai-search--clearable">
          <Search class="k-ai-search__icon" :stroke-width="1.75" aria-hidden="true" />
          <input
            ref="providerSearchInput"
            v-model="providerQuery"
            type="search"
            class="k-input k-ai-search__input"
            placeholder="Search provider views"
            aria-label="Search provider views"
          />
          <button
            v-if="providerQuery"
            type="button"
            class="app-studio-touch-target k-ai-search__clear"
            aria-label="Clear provider search"
            @click="clearProviderSearch"
          >
            <X :stroke-width="1.75" aria-hidden="true" />
          </button>
        </label>
        <InlineNotification
          v-if="providerCatalogError"
          :tone="providerCatalogLoaded ? 'warning' : 'error'"
          :message="providerCatalogError"
          action-label="Retry"
          :action-busy="providersLoading"
          @action="loadProviders"
        />
        <LoadingSkeleton v-if="providersLoading && !providerCatalogLoaded && !providerCatalogError" label="Loading provider views…" compact />
        <span class="sr-only" role="status">{{ providersLoading && providerCatalogLoaded ? 'Refreshing provider views…' : '' }}</span>
        <ul v-if="filteredProviderTools.length" class="k-ai-launcher--rows" aria-label="Provider views">
          <li v-for="tool in filteredProviderTools" :key="tool.id">
            <button type="button" class="app-studio-touch-target k-ai-launcher__card" @click="openTool(tool)">
              <span class="k-ai-launcher__icon">
                <img v-if="tool.iconURL" :src="tool.iconURL" alt="" />
                <Wrench v-else :stroke-width="1.75" aria-hidden="true" />
              </span>
              <span class="k-ai-launcher__copy">
                <strong>{{ tool.title }}</strong>
                <small>{{ tool.subtitle }}</small>
              </span>
              <PanelRight :stroke-width="1.75" aria-hidden="true" />
            </button>
          </li>
        </ul>
        <p v-else-if="providerCatalogLoaded && !providerCatalogError" class="border-t border-border-subtle py-4 text-[12px] text-text-muted" role="status">
          {{ providerQuery.trim() ? 'No provider views match your search.' : 'No provider views are available in this workspace.' }}
        </p>
        </AIWorkbenchPane>
      </div>

      <div
        v-else-if="activeWorkbenchTab?.kind === 'integrations'"
        class="k-ai-workbench-canvas min-h-0 flex-1 overflow-auto"
        role="tabpanel"
        :id="workbenchTabPanelID(activeWorkbenchTab)"
        :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
      >
        <ProjectIntegrations
          :ctx="props.ctx"
          :project-name="selected?.name || ''"
          :providers="providers"
          :providers-loading="providersLoading"
        />
      </div>

      <div
        v-else-if="activeWorkbenchTab?.kind === 'provider'"
        class="k-ai-workbench-canvas relative min-h-0 flex-1 overflow-hidden"
        role="tabpanel"
        :id="workbenchTabPanelID(activeWorkbenchTab)"
        :aria-labelledby="workbenchTabControlID(activeWorkbenchTab)"
      >
        <div
          v-if="providerCatalogError && providerCatalogLoaded"
          class="absolute inset-x-3 top-3 z-20 flex flex-wrap items-center gap-2 rounded-lg border border-danger/30 bg-danger-subtle p-3 text-[12px] text-danger"
          role="status"
        >
          <span>{{ providerCatalogError }}</span>
          <button type="button" class="app-studio-touch-target font-medium underline underline-offset-2" @click="loadProviders">Retry</button>
        </div>
        <LoadingSkeleton
          v-else-if="!providerCatalogLoaded && providersLoading"
          class="absolute inset-0 z-20 bg-surface/90 p-4"
          label="Loading provider catalog…"
        />
        <div
          v-else-if="providerCatalogError && !activeProviderTool"
          class="absolute inset-3 z-20 flex flex-col items-start gap-2 rounded-lg border border-danger/30 bg-danger-subtle p-3 text-[12px] text-danger"
          role="alert"
        >
          <span>{{ providerCatalogError }}</span>
          <button type="button" class="app-studio-touch-target font-medium underline underline-offset-2" @click="loadProviders">Retry</button>
        </div>
        <LoadingSkeleton
          v-if="toolState === 'loading'"
          class="absolute inset-0 z-10 bg-surface/80 p-4"
          :label="`Loading ${activeWorkbenchTab.title}…`"
        />
        <div
          v-if="toolState === 'error'"
          class="absolute inset-3 z-10 rounded-lg border border-danger/30 bg-danger-subtle p-3 text-[12px] text-danger"
          role="alert"
          aria-live="assertive"
          aria-atomic="true"
        >
          <div>{{ toolError || 'Provider view is unavailable.' }}</div>
          <button type="button" class="app-studio-touch-target mt-3 font-medium underline underline-offset-2" @click="retryActiveProviderTool">Retry provider view</button>
        </div>
        <div ref="toolHostRef" class="h-full min-h-0 w-full overflow-auto p-4" />
      </div>
      </template>
        </section>
      </Transition>
    </div>
  </div>

  <Teleport v-if="!projectDetailReplaced" defer :to="projectControlSurfaceTarget">
    <div
      v-if="createModelSetup || showSettings || publishingInWorkbench || historyInWorkbench || ((isModelsRoute || isCreateModelRoute) && !(initializing && !loading))"
      :class="settingsSurfaceInline
        ? 'h-full min-h-0'
        : 'fixed inset-0 [z-index:var(--app-studio-z-modal-backdrop)] flex items-center justify-center bg-surface/60 px-4 py-6 backdrop-blur-sm'"
      @click.self="!settingsSurfaceInline && closeSettings()"
    >
      <div
        class="flex w-full flex-col"
        :class="projectControlSurfaceInWorkbench
          ? 'k-ai-workbench-canvas h-full min-h-0 overflow-hidden'
          : createModelSetup || isCreateModelRoute
            ? ''
          : isModelsRoute
            ? ''
          : 'max-h-[90vh] max-w-2xl rounded-xl border border-border-subtle shadow-2xl'"
      >
        <header
          v-if="!createModelSetup && !settingsInWorkbench && !publishingInWorkbench && !historyInWorkbench && !isCreateModelRoute && !isModelsRoute"
          class="flex items-center justify-between gap-3 border-b border-border-subtle bg-surface-overlay/60 px-4 py-3"
        >
          <div class="min-w-0">
            <div class="flex items-center gap-2">
              <Settings2 class="h-4 w-4 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
              <h2 class="truncate text-[15px] font-semibold text-text-primary">{{ settingsTitle }}</h2>
            </div>
            <p class="k-ai-workbench-pane__description">
              {{ settingsDescription }}
            </p>
          </div>
          <button
            type="button"
            class="app-studio-touch-target flex h-8 w-8 shrink-0 items-center justify-center rounded-md text-text-muted transition hover:bg-surface-hover hover:text-text-primary"
            title="Close"
            @click="closeSettings"
          >
            <X class="h-4 w-4" :stroke-width="1.75" />
          </button>
        </header>

        <div :class="createModelSetup || isCreateModelRoute ? '' : isModelsRoute ? 'min-h-0' : publishingInWorkbench || historyInWorkbench ? 'min-h-0 overflow-auto' : settingsInWorkbench ? 'min-h-0 flex-1 overflow-hidden' : 'min-h-0 overflow-auto p-4'">
          <div :class="settingsInWorkbench ? 'flex h-full min-h-0 flex-col' : 'grid gap-4'">
          <component
            v-if="settingsProject && !publishingInWorkbench && !historyInWorkbench"
            :is="settingsInWorkbench ? AIWorkbenchPane : 'section'"
            id="project-settings-pane-project"
            aria-label="Project settings"
            :tabindex="settingsInWorkbench ? -1 : undefined"
            :class="settingsInWorkbench ? undefined : 'grid gap-4'"
            v-bind="settingsInWorkbench ? { title: settingsTitle, description: settingsDescription } : {}"
          >
          <AIWorkbenchSection title="Project" description="Update the project name and description shown in App Studio.">
          <form class="grid gap-3" @submit.prevent="saveProjectSettings">
            <label class="grid gap-1.5">
              <span class="text-[12px] font-medium text-text-secondary">Name</span>
              <input
                v-model="projectSettingsName"
                class="k-input min-w-0"
                placeholder="Project name"
                :disabled="projectSettingsSaving"
              />
            </label>
            <label class="grid gap-1.5">
              <span class="text-[12px] font-medium text-text-secondary">Description</span>
              <textarea
                v-model="projectSettingsDescription"
                class="k-input min-h-[88px] min-w-0 resize-y leading-5"
                placeholder="Describe this project"
                :disabled="projectSettingsSaving"
              />
            </label>
            <InlineNotification
              v-if="projectSettingsError || projectSettingsStatus"
              :tone="projectSettingsError ? 'error' : 'success'"
              :message="projectSettingsError || projectSettingsStatus || ''"
            />
            <div class="flex justify-end">
              <button
                class="k-btn k-btn--primary"
                :disabled="projectSettingsSaving || !settingsProject?.uid || !projectSettingsName.trim()"
                title="Save project details"
              >
                <Loader2 v-if="projectSettingsSaving" class="h-4 w-4 animate-spin" :stroke-width="1.75" />
                <Check v-else class="h-4 w-4" :stroke-width="1.75" />
                Save project
              </button>
            </div>
          </form>
          </AIWorkbenchSection>
          <ProjectAuthentication
            v-if="settingsProject"
            :key="settingsProject.uid || settingsProject.name"
            :ctx="props.ctx"
            :project="settingsProject"
            @create-compatible-project="openAuthCompatibleProjectCreation"
            @setup-auth="setupAuthInCurrentProjectDraft"
          />
          <GitConnectionSettings
            v-if="settingsProject" :key="settingsProject.name"
            v-model:open="projectGitSettingsOpen"
            :ctx="props.ctx" :project="settingsProject"
            @connected="onProjectGitConnected"
            @ready="onGitSettingsReady"
          />
          <AIWorkbenchSection
            title="Development"
            description="Configure the development runtime and who can access its preview."
            aria-label="Development settings"
          >
            <AIWorkbenchSection
              title="Runtime template"
              heading-id="development-template-heading"
              disclosure
              :summary="selectedDevelopmentTemplate?.displayName || selected?.template || 'Not selected'"
            >
              <label class="grid max-w-sm gap-1.5">
                <span class="text-[12px] font-medium text-text-secondary">Runtime template</span>
                <span class="relative block">
                  <Loader2 v-if="developmentTemplatesLoading || developmentTemplateBusy" class="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 animate-spin text-text-muted" :stroke-width="1.75" />
                  <LayoutTemplate v-else class="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-text-muted" :stroke-width="1.75" />
                  <select
                    :value="selected?.template || ''"
                    class="k-input appearance-none pl-9 pr-9 disabled:cursor-not-allowed disabled:opacity-60"
                    aria-describedby="development-template-hint"
                    :disabled="developmentTemplatesLoading || developmentTemplateBusy || messageStreaming || developmentTemplates.length === 0"
                    @change="changeDevelopmentTemplate"
                  >
                    <option v-if="!selected?.template" value="" disabled>Select a template</option>
                    <option
                      v-if="selected?.template && !developmentTemplates.some((template) => template.name === selected?.template)"
                      :value="selected.template"
                    >
                      {{ selected.template }}
                    </option>
                    <option v-for="template in developmentTemplates" :key="template.name" :value="template.name">
                      {{ template.displayName || template.name }}
                    </option>
                  </select>
                  <ChevronRight class="pointer-events-none absolute right-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 rotate-90 text-text-muted" :stroke-width="1.75" />
                </span>
              </label>
              <p id="development-template-hint" class="text-[12px] leading-5 text-text-muted">Choose the runtime used for development. Changing it replaces the running development instance while preserving workspace and Git files.</p>
              <p v-if="messageStreaming" class="text-[12px] leading-5 text-text-muted">Wait for or stop the active assistant run before changing templates.</p>
              <div v-if="developmentTemplatesError" class="flex flex-wrap items-center gap-2 rounded-lg border border-danger/30 bg-danger-subtle px-3 py-2 text-[12px] text-danger" role="alert">
                <span>{{ developmentTemplatesError }}</span>
                <button type="button" class="app-studio-touch-target font-medium underline underline-offset-2" @click="loadDevelopmentTemplates">Retry</button>
              </div>
              <div
                v-if="developmentTemplateError || developmentTemplateStatus"
                class="rounded-lg border px-3 py-2 text-[12px]"
                :class="developmentTemplateError
                  ? 'border-danger/30 bg-danger-subtle text-danger'
                  : 'border-success/30 bg-success-subtle text-success'"
                :role="developmentTemplateError ? 'alert' : 'status'"
                aria-live="polite"
              >
                {{ developmentTemplateError || developmentTemplateStatus }}
              </div>
            </AIWorkbenchSection>
            <AIWorkbenchSection
              v-if="developmentPreviewAccessConfigurable"
              title="Preview access"
              heading-id="development-preview-access-heading"
              disclosure
              :summary="developmentPreviewSettingsSummary"
            >
              <label class="grid max-w-sm gap-1.5">
                <span class="text-[12px] font-medium text-text-secondary">Visibility</span>
                <span class="relative block">
                  <Loader2 v-if="developmentPreviewAccessBusy || !developmentPreviewAccessConverged" class="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 animate-spin text-text-muted" :stroke-width="1.75" />
                  <Globe v-else-if="developmentPreviewDesiredAccess === 'public'" class="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-text-muted" :stroke-width="1.75" />
                  <Lock v-else class="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-text-muted" :stroke-width="1.75" />
                  <select
                    :value="developmentPreviewDesiredAccess"
                    class="k-input appearance-none pl-9 pr-9 disabled:cursor-not-allowed disabled:opacity-60"
                    aria-describedby="development-preview-access-hint"
                    :disabled="developmentPreviewAccessBusy || !developmentPreviewAccessConverged || messageStreaming"
                    @change="changeDevelopmentPreviewAccess(($event.target as HTMLSelectElement).value)"
                  >
                    <option value="private">Restricted</option>
                    <option value="public">Anyone with link</option>
                  </select>
                  <ChevronRight class="pointer-events-none absolute right-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 rotate-90 text-text-muted" :stroke-width="1.75" />
                </span>
              </label>
              <p id="development-preview-access-hint" class="text-[12px] leading-5 text-text-muted">Workspace members and invited people can open a restricted preview. A public preview exposes the running app to anyone with its URL without granting project access.</p>
              <p v-if="developmentPreviewAccessBusy || !developmentPreviewAccessConverged" class="text-[11px] text-text-muted" role="status" aria-live="polite">Updating access…</p>
              <p v-if="developmentPreviewAccessError" class="rounded-lg border border-danger/30 bg-danger-subtle px-3 py-2 text-[12px] text-danger" role="alert">{{ developmentPreviewAccessError }}</p>
            </AIWorkbenchSection>
          </AIWorkbenchSection>
          <AIWorkbenchSection
            title="Delete project"
            :description="selected?.repository?.ref
              ? 'Remove this App Studio project without deleting its associated repository resource.'
              : 'Remove this App Studio project. No Git repository contains an external copy of its source.'"
          >
            <template #actions>
              <button
                ref="projectSettingsDeleteButton"
                type="button"
                class="k-btn k-btn--danger-solid"
                :disabled="busy && !isProjectDeleting(settingsProject)"
                :aria-disabled="isProjectDeleting(settingsProject) || undefined"
                :aria-busy="isProjectDeleting(settingsProject) || undefined"
                @click="requestDeleteProject(settingsProject)"
              >
                <Loader2 v-if="isProjectDeleting(settingsProject)" class="h-4 w-4 animate-spin" :stroke-width="1.75" aria-hidden="true" />
                <Trash2 v-else class="h-4 w-4" :stroke-width="1.75" aria-hidden="true" />
                {{ isProjectDeleting(settingsProject) ? 'Deleting…' : 'Delete project' }}
              </button>
            </template>
            <ResourceDeleteFailure
              v-if="projectDeletionError && (!settingsInWorkbench || workbenchVisible)"
              :title="projectDeletionError"
              message="Confirm the deletion to try again."
              :return-focus="projectSettingsDeleteButton"
              retry-label="Retry deletion"
              @retry="projectDeletionRetry?.()"
              @dismiss="projectDeletionError = null; projectDeletionRetry = null"
            />
          </AIWorkbenchSection>
          </component>

          <AIWorkbenchPane
            title="Publishing"
            description="Deploy and share your app."
            v-else-if="publishingInWorkbench"
            ref="publishingPaneRef"
            tabindex="-1"
            aria-label="Publishing"
            class="outline-none"
          >
            <template #actions>
              <button type="button" aria-label="Refresh production status" class="k-btn k-btn--ghost"
                :disabled="promotionBusy || publishingRefreshBusy" @click="refreshProduction">
                <Loader2 v-if="promotionBusy || publishingRefreshBusy" class="h-3.5 w-3.5 animate-spin motion-reduce:animate-none" :stroke-width="1.75" aria-hidden="true" />
                <RefreshCw v-else class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                {{ publishingRefreshBusy ? 'Refreshing…' : 'Refresh' }}
              </button>
            </template>
            <AIWorkbenchSection
              title="Production"
              :description="!selected?.repository?.ref
                ? 'Build and preview without Git. Production publishing requires a connected repository, a Git commit, and a successful build.'
                : !promotion || promotionError ? productionOverviewDescription : undefined"
              :aria-busy="promotionLoading && !promotion"
            >
              <template #actions>
                <StatusBadge :status="productionOverview.label" :tone="productionOverview.tone" />
              </template>
              <button v-if="selected && !selected.repository?.ref" type="button" class="k-btn k-btn--primary justify-self-start" data-track="project_git_connect_open" data-track-placement="publishing" @click="openGitSettings">Connect Git</button>

              <ProductionSettingsLoadingShell v-if="promotionLoading && !promotion" />
              <template v-else-if="promotion">
                  <ReleasePipeline
                    :pipeline="releasePipeline"
                    :hide-summary="releasePipeline.state === 'ready' && productionReleaseReadyForDeploy"
                    :taking-longer="releaseTakingLonger"
                    :needs-attention="releaseArtifactNeedsAttention"
                    :refreshing="publishingRefreshBusy"
                    @refresh="refreshProduction"
                  />

                  <section
                    v-if="latestDeployableRelease && (!productionBinding || !latestDeployableRelease.live)"
                    class="publishing-release grid gap-x-6 gap-y-4 border-y border-border-subtle py-5"
                    :class="{ 'publishing-release--reviewing': productionDeployReviewRelease }"
                    aria-label="Release ready for production"
                  >
                    <div class="min-w-0">
                      <h4 class="text-[18px] font-semibold leading-6 text-text-primary" aria-live="polite">
                        {{ productionBinding ? 'Ready to update production to' : 'Ready to deploy' }}
                        <code class="font-mono text-[16px] font-medium text-text-primary">{{ productionReleaseSHA }}</code>
                      </h4>
                      <div class="mt-1 flex items-center gap-2 text-[12px] font-semibold text-success">
                        <Check class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />
                        Verified release
                      </div>
                      <p class="mt-2 max-w-xl text-[13px] leading-5 text-text-secondary">
                        {{ productionBinding
                          ? 'Current production stays online until this exact release is observed. Its access policy will not change.'
                          : 'Every component image is available. The app starts invite-only, and your development instance keeps running.' }}
                      </p>

                      <div class="mt-4 divide-y divide-border-subtle border-y border-border-subtle" aria-label="Verified component images">
                        <div
                          v-for="component in latestDeployableRelease.components ?? []"
                          :key="component.name"
                          class="flex min-w-0 flex-wrap items-center justify-between gap-x-3 gap-y-1 py-2.5 text-[12px]"
                        >
                          <span class="min-w-0 wrap-anywhere font-medium text-text-primary">{{ component.name }}</span>
                          <span class="inline-flex shrink-0 items-center gap-1.5 text-success"><Check class="h-3.5 w-3.5" :stroke-width="2" aria-hidden="true" />Image verified</span>
                        </div>
                        <div v-if="!(latestDeployableRelease.components?.length)" class="flex items-center justify-between gap-3 py-2.5 text-[12px]">
                          <span class="text-text-secondary">Component images</span>
                          <span class="font-mono text-success">{{ releasePipeline.builtCount }} of {{ releasePipeline.totalCount }} verified</span>
                        </div>
                      </div>
                    </div>

                    <aside class="publishing-release__consequences min-w-0 border-t border-border-subtle pt-4" aria-label="Deployment consequences">
                      <h4 class="text-[11px] font-semibold uppercase tracking-wide text-text-secondary">What will happen</h4>
                      <dl class="mt-3 divide-y divide-border-subtle">
                        <div class="py-3 first:pt-0">
                          <dt class="flex items-center gap-2 text-[12px] font-medium text-text-primary"><Settings2 class="h-3.5 w-3.5 text-text-muted" :stroke-width="1.75" aria-hidden="true" />Production runtime</dt>
                          <dd class="mt-1 text-[12px] leading-4 text-text-secondary">{{ productionSettingsSummary }}</dd>
                        </div>
                        <div class="py-3">
                          <dt class="flex items-center gap-2 text-[12px] font-medium text-text-primary"><Lock class="h-3.5 w-3.5 text-text-muted" :stroke-width="1.75" aria-hidden="true" />Access policy</dt>
                          <dd class="mt-1 text-[12px] leading-4 text-text-secondary">
                            {{ productionBinding
                              ? (publishing?.publication?.mode === 'public' ? 'Public access stays enabled.' : 'Invite-only access stays enabled.')
                              : 'Starts invite-only. Use Share afterward to invite people or make it public.' }}
                          </dd>
                        </div>
                        <div class="py-3 pb-0">
                          <dt class="flex items-center gap-2 text-[12px] font-medium text-text-primary"><AppWindow class="h-3.5 w-3.5 text-text-muted" :stroke-width="1.75" aria-hidden="true" />Development</dt>
                          <dd class="mt-1 text-[12px] leading-4 text-text-secondary">Your preview and workspace keep running unchanged.</dd>
                        </div>
                      </dl>
                    </aside>
                    <div v-show="!productionDeployReviewRelease" class="min-w-0">
                      <div class="flex flex-wrap items-center gap-3">
                        <button
                          ref="productionDeployButtonRef"
                          type="button"
                          class="k-btn k-btn--primary"
                          :disabled="!canPromoteLatestRelease"
                          data-track="publish_deploy_open"
                          @click="openProductionDeployReview(latestDeployableRelease)"
                        >
                          <Loader2 v-if="promotionBusy" class="h-3.5 w-3.5 animate-spin motion-reduce:animate-none" :stroke-width="1.75" aria-hidden="true" />
                          {{ promotionBusy ? 'Deploying…' : `Deploy ${productionReleaseSHA}` }}
                        </button>
                        <span class="text-[12px] text-text-secondary">{{ productionBinding ? 'Production update' : 'First production deployment' }}</span>
                      </div>
                      <p v-if="currentBuildActionDisabledReason" class="mt-2 text-[12px] leading-5 text-text-secondary" role="status">{{ currentBuildActionDisabledReason }}</p>
                    </div>
                  </section>

                  <section
                    v-if="productionDeployReviewRelease"
                    class="grid gap-4 rounded-lg border border-accent/35 bg-accent-subtle p-4"
                    aria-labelledby="production-deploy-review-title"
                  >
                    <div>
                      <h4 id="production-deploy-review-title" class="text-[15px] font-semibold text-text-primary">Deploy this release to production?</h4>
                      <p class="mt-1 text-[12px] leading-5 text-text-secondary">
                        {{ productionBinding
                          ? 'This updates production after the new rollout is observed. Current production remains online during convergence.'
                          : 'This creates the production runtime with invite-only access. Development remains online.' }}
                      </p>
                    </div>
                    <dl class="publishing-review-facts grid gap-x-5 gap-y-3 border-y border-border-subtle py-3">
                      <div class="min-w-0"><dt class="text-[11px] font-semibold text-text-secondary">Release</dt><dd :title="productionDeployReviewRelease.commitSHA" class="mt-1 font-mono text-[12px] font-medium text-text-primary">{{ productionDeployReviewSHA }}</dd></div>
                      <div class="min-w-0"><dt class="text-[11px] font-semibold text-text-secondary">Runtime</dt><dd class="mt-1 text-[12px] font-medium text-text-primary">{{ productionSettingsSummary }}</dd></div>
                      <div class="min-w-0"><dt class="text-[11px] font-semibold text-text-secondary">Access</dt><dd class="mt-1 text-[12px] font-medium text-text-primary">{{ productionBinding ? 'Policy unchanged' : 'Invite-only after deploy' }}</dd></div>
                    </dl>
                    <p v-if="!canPromoteRelease(productionDeployReviewRelease) && currentBuildActionDisabledReason" class="text-[12px] leading-5 text-text-secondary" role="status">{{ currentBuildActionDisabledReason }}</p>
                    <div class="flex flex-wrap justify-end gap-2">
                      <button type="button" class="k-btn k-btn--ghost" @click="closeProductionDeployReview">Cancel</button>
                      <button ref="productionDeployConfirmRef" type="button" class="k-btn k-btn--primary" data-track="publish_deploy_submit" :disabled="!canPromoteRelease(productionDeployReviewRelease)" @click="confirmProductionDeploy">
                        Deploy release
                      </button>
                    </div>
                  </section>

                  <p v-if="!latestDeployableRelease && currentBuildActionDisabledReason" class="border-t border-border-subtle pt-3 text-[12px] leading-5 text-text-secondary" role="status">{{ currentBuildActionDisabledReason }}</p>

                  <div v-if="productionAccess.label === 'Live'" class="grid gap-3 border-t border-border-subtle pt-4">
                    <div class="flex min-w-0 items-center gap-2">
                      <Link2 class="h-4 w-4 shrink-0 text-text-muted" :stroke-width="1.75" aria-hidden="true" />
                      <a :href="productionURL" data-track="publish_open_production" target="_blank" rel="noopener noreferrer" class="app-studio-touch-target inline-flex min-w-0 items-center truncate font-mono text-[13px] font-medium text-accent hover:underline">{{ productionURL }}</a>
                    </div>
                    <div class="flex flex-wrap items-center justify-between gap-3">
                      <div>
                        <div class="text-[11px] font-semibold uppercase tracking-wide text-text-secondary">Who can open the link</div>
                        <div class="mt-1 text-[12px] text-text-secondary">{{ publishing?.publication?.mode === 'public' ? 'Anyone with the link' : `${productionViewerCount} invited viewer${productionViewerCount === '1' ? '' : 's'}` }}</div>
                      </div>
                      <div class="flex flex-wrap items-center gap-2">
                        <button type="button" class="k-btn k-btn--ghost" @click="openShareDialog">
                          <Users class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />Manage sharing
                        </button>
                        <a :href="productionURL" data-track="publish_open_production" target="_blank" rel="noopener noreferrer" class="k-btn k-btn--ghost no-underline"><ExternalLink class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />Open app</a>
                      </div>
                    </div>
                  </div>
                  <div v-else-if="publishing?.published || (productionDeployment.ready && publishing)" class="grid gap-3 border-t border-border-subtle pt-4">
                    <div v-if="publishing?.published" class="grid gap-2">
                      <div class="flex flex-wrap items-center justify-between gap-2">
                        <div>
                          <div class="text-[11px] font-semibold uppercase tracking-wide text-text-secondary">Who can open the link</div>
                          <div class="mt-1 text-[12px] text-text-secondary">{{ productionDescription }}</div>
                        </div>
                        <StatusBadge :status="productionPublicationStatus.label" :tone="productionPublicationStatus.tone" />
                      </div>
                      <InlineNotification v-if="publishing?.publication?.error && !publishing?.publication?.ready" tone="error" :message="publishing.publication.error" />
                      <div class="flex flex-wrap justify-end gap-2"><button type="button" class="k-btn k-btn--ghost" @click="openShareDialog"><Users class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />Manage sharing</button></div>
                    </div>
                    <div v-else-if="productionDeployment.ready && publishing && !publishing.published" class="flex flex-wrap items-center gap-3">
                      <button type="button" class="k-btn" :class="productionReleaseReadyForDeploy ? 'k-btn--ghost' : 'k-btn--primary'" @click="openShareDialog"><Users class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />Set up sharing</button>
                      <p class="text-[12px] leading-5 text-text-secondary">App sign-in is managed in Railgrid Auth.</p>
                    </div>
                  </div>
                  <InlineNotification v-if="publishingActionError" tone="error" :message="publishingActionError" />
                  <div v-if="promotionFeedback" role="status" aria-live="polite" class="wrap-anywhere text-[12px] leading-5" :class="promotionFeedback.tone === 'success' ? 'text-success' : 'text-warning'">{{ promotionFeedback.message }}</div>
              </template>
              <div v-else class="flex min-h-[190px] flex-col items-start justify-center gap-2 rounded-lg border border-danger/30 bg-danger-subtle p-4 text-[12px] text-danger" role="alert">
                <div>{{ promotionError || 'Production status is unavailable. Refresh to retry.' }}</div>
                <button type="button" class="app-studio-touch-target font-medium underline underline-offset-2" @click="loadPromotion">Retry</button>
              </div>
            </AIWorkbenchSection>

            <AIWorkbenchSection
              v-if="!promotionLoading || promotion"
              v-model:open="productionSettingsOpen"
              title="Deployment configuration"
              description="Choose how the production app runs. Manage sharing and sign-in separately."
              :summary="productionConfigurationDisclosureSummary"
              disclosure
            >
              <div v-if="currentProductionRelease" class="flex flex-wrap items-center gap-x-2 gap-y-1 border-y border-border-subtle py-2 text-[11px] text-text-secondary" aria-label="Current production release">
                <span class="font-semibold uppercase tracking-wide">Current production release</span>
                <code class="font-mono text-text-primary">{{ shortReleaseSHA(currentProductionRelease.commitSHA) }}</code>
              </div>
              <ProductionForm
                v-if="promotion"
                :schema="promotion?.productionSchema ?? null"
                :values="promotionValues"
                :image-inputs="(promotion?.build.components ?? []).map(component => component.imageInput).filter(Boolean)"
                :disabled="promotionBusy || !promotion?.productionSchema"
                :immutable-paths="promotion?.immutableProductionInputs ?? []"
                :existing-production="Boolean(productionBinding)"
                @update:values="updateProductionForm"
                @validity="productionFormValid = $event"
              />
              <div v-if="promotion" class="flex flex-wrap items-center justify-between gap-3 border-t border-border-subtle pt-3">
                <p class="text-[12px] leading-5 text-text-secondary">{{ productionBinding ? 'Saving configuration redeploys the current release. Access does not change.' : 'These values will be reviewed and applied with the first deployment.' }}</p>
                <button
                  v-if="productionBinding"
                  type="button"
                  class="k-btn k-btn--ghost"
                  :disabled="promotionBusy || !promotionValuesDirty || !canRedeployCurrentProduction"
                  @click="redeployCurrentProduction"
                >
                  <Loader2 v-if="promotionBusy" class="h-3.5 w-3.5 animate-spin motion-reduce:animate-none" :stroke-width="1.75" aria-hidden="true" />
                  {{ promotionBusy ? 'Redeploying…' : 'Save configuration and redeploy' }}
                </button>
              </div>
              <p v-if="promotion && promotionValuesDirty && productionBinding && !canRedeployCurrentProduction" class="text-[12px] leading-5 text-text-secondary" role="status">{{ productionSettingsActionDisabledReason }}</p>
              <div v-if="!promotion" class="flex min-h-[180px] flex-col items-start justify-center gap-2 rounded-lg border border-danger/30 bg-danger-subtle p-3 text-[12px] text-danger" role="alert">
                <div>Production configuration is unavailable. Refresh to retry.</div>
                <button type="button" class="app-studio-touch-target font-medium underline underline-offset-2" @click="loadPromotion">Retry</button>
              </div>
            </AIWorkbenchSection>
            <AIWorkbenchSection
              v-model:open="productionTechnicalOpen"
              title="Technical details"
              :summary="productionRolloutSummary"
              disclosure
            >
              <dl class="grid gap-2 text-[12px]">
                <div class="publishing-technical-row grid gap-1"><dt class="text-text-muted">Requested rollout</dt><dd class="wrap-anywhere font-mono">{{ releasePipeline.requestedRevision || 'Not requested' }}</dd></div>
                <div class="publishing-technical-row grid gap-1"><dt class="text-text-muted">Observed rollout</dt><dd class="wrap-anywhere font-mono">{{ releasePipeline.observedRevision || 'Not observed' }}</dd></div>
              </dl>
              <div class="grid gap-2">
                <div class="text-[11px] font-semibold uppercase tracking-wide text-text-muted">Project and preview</div>
                <dl class="grid gap-2 text-[12px]">
                  <div class="publishing-technical-row grid gap-1"><dt class="text-text-muted">Project</dt><dd class="wrap-anywhere font-medium text-text-primary">{{ productionProjectName || 'No project selected' }}</dd></div>
                  <div class="publishing-technical-row grid gap-1"><dt class="text-text-muted">Development preview</dt><dd class="wrap-anywhere text-text-primary">{{ productionSummaryTarget }}</dd></div>
                  <div class="publishing-technical-row grid gap-1"><dt class="text-text-muted">Suggested domain</dt><dd class="wrap-anywhere font-mono text-text-primary">{{ productionDefaultDomain }}</dd></div>
                </dl>
                <p class="text-[12px] leading-5 text-text-muted">The authoritative production URL appears above only after the publication reports Ready.</p>
              </div>
              <div v-if="productionBinding" class="grid min-w-0 gap-2">
                <div class="flex flex-wrap items-center justify-between gap-2">
                  <div class="text-[11px] font-semibold uppercase tracking-wide text-text-muted">Provider binding</div>
                  <span class="min-w-0 wrap-anywhere font-mono text-[11px] text-text-muted">Revision {{ promotion?.observedRolloutRevision || 'not observed' }}</span>
                </div>
                <pre class="max-h-56 min-w-0 overflow-auto rounded-lg border border-border-subtle bg-surface-overlay p-2.5 font-mono text-[12px] leading-5 text-text-secondary">{{ JSON.stringify(productionBinding, null, 2) }}</pre>
              </div>
              <div class="flex flex-wrap items-center justify-between gap-2 border-t border-border-subtle pt-2"><p class="text-[12px] leading-5 text-text-muted">Redeploy updates the production deployment only. It does not publish or change access.</p></div>
            </AIWorkbenchSection>
            <p class="text-[12px] leading-5 text-text-muted">Your development instance keeps running while production is deployed and published.</p>
          </AIWorkbenchPane>

          <section
            v-else-if="historyInWorkbench"
            ref="historyPaneRef"
            tabindex="-1"
            aria-label="History"
            class="grid gap-3 outline-none"
          >
            <ProjectHistory
              :repository-ref="selected?.repository?.ref"
              :repository-status="selected?.repository?.status"
              :repository-message="selected?.repository?.message"
              :commits="historyCommits"
              :selected-commit="selectedHistoryCommitSHA"
              :refreshing="historyRefreshing"
              :restore-busy="historyRestoreBusy"
              :restore-disabled="Boolean(historyRestoreDisabledReason)"
              :restore-disabled-reason="historyRestoreDisabledReason"
              :error="historyError || selected?.repository?.commitsError || null"
              :feedback="historyFeedback"
              @select="selectedHistoryCommitSHA = $event"
              @refresh="refreshProjectHistory"
              @restore="restoreProjectHistory"
            >
              <template #connect>
                <button type="button" class="k-btn k-btn--ghost justify-self-start" data-track="project_git_connect_open" data-track-placement="history" @click="openGitSettings">Connect Git in project settings</button>
              </template>
            </ProjectHistory>
          </section>

          <ModelsSettings
            v-if="!publishingInWorkbench && !historyInWorkbench && (createModelSetup || (!settingsProject && (isModelsRoute || isCreateModelRoute)))"
            :onboarding="createModelSetup"
            :ctx="props.ctx"
            :route-page="isModelsRoute"
            :provider-connections-route="isProviderConnectionsRoute"
            :usage-route="isModelUsageRoute"
            :provider-detour-active="llmProviderDetourActive"
            :connections="llmConnections"
            :connections-loading="llmConnectionsLoading"
            :connections-loaded="llmConnectionsLoaded"
            :connections-error="llmConnectionsError"
            :connection-status-checking="llmConnectionStatusChecking"
            :connection-status-timed-out="llmConnectionStatusTimedOutFor === llmBindingConnectionRef"
            :model-tests="llmModelTests"
            :settings="llmSettings"
            :loading="llmSettingsLoading"
            :load-error="llmSettingsError"
            :saving="llmSaving"
            :action-error="llmActionError"
            :deleting-row="deletingLLMRow"
            :delete-failures="llmDeleteFailures"
            @dismiss-delete-failure="dismissLLMDeleteFailure"
            :editor-open="!isModelUsageRoute && (llmEditorOpen || isCreateModelRoute)"
            :creation-route="isCreateModelRoute"
            :editing-model-i-d="llmEditingModelID"
            :connection-ref="llmBindingConnectionRef"
            :name="llmName"
            :model="llmModel"
            :reasoning-effort="llmReasoningEffort"
            :reasoning-effort-options="editorReasoningEffortOptions"
            :reasoning-effort-error="editorReasoningEffortError"
            :name-error="llmNameError"
            :model-error="llmModelError"
            :model-hint="llmModelHint"
            :discovered-models="llmDiscoveredModels"
            :can-discover="Boolean(llmDiscoveryConnection)"
            :discovery-complete="llmDiscoveryComplete"
            :discovery-loading="llmDiscoveryLoading"
            :discovery-error="llmDiscoveryError"
            :testing="llmTesting"
            :test-status="llmTestStatus"
            :test-error="llmTestError"
            :require-connection-test="llmConnectionTestRequired"
            :name-only-edit="llmNameOnlyEdit"
            @retry="loadLLMSettings"
            @retry-connections="loadModelProviderConnections"
            @open-editor="openModelEditor"
            @navigate="navigateModelSettings"
            @begin-provider-detour="beginLLMProviderDetour"
            @continue-model-with-provider="continueModelWithProvider"
            @cancel-provider-detour="cancelLLMProviderDetour"
            @select-connection="selectLLMModelConnection"
            @discover-connection="discoverLLMModels"
            @connections-changed="handleModelConnectionsChanged"
            @retry-connection-status="retryLLMConnectionStatus"
            @delete-connection="deleteModelProviderConnection"
            @cancel-editor="createModelSetup ? cancelCreateModelSetup() : cancelLLMEditor()"
            @save="verifyAndSaveLLMSettings"
            @test-saved="testSavedLLMModel"
            @delete="deleteLLMModel"
            @set-default="setDefaultLLMModel"
            @select-discovered-model="selectDiscoveredLLMModel"
            @update:name="updateLLMName"
            @update:model="updateLLMModel"
            @update:reasoning-effort="updateLLMReasoningEffort"
          >
            <template v-if="createModelSetup" #provider-progress>
              <FirstRunGuide embedded :steps="projectSetupSteps" :current-step="0" journey-label="New project steps" />
            </template>
            <template v-if="createModelSetup" #model-progress>
              <FirstRunGuide embedded :steps="projectSetupSteps" :current-step="1" journey-label="New project steps" />
            </template>
          </ModelsSettings>

          </div>
        </div>
      </div>
    </div>
  </Teleport>

  <Teleport to="body">
    <ConfirmDialog />
  </Teleport>
  <ToastHost owner="fallback" />
  <ProjectShareDialog
    v-if="shareDialogOpen"
    :open="shareDialogOpen"
    :project-name="productionProjectName"
    v-model:mode="shareMode"
    :published="Boolean(publishing?.published)"
    :publication-state-available="publishingStateAvailable"
    :publication="publishing?.publication"
    :production-url="productionURL"
    :production-ready="Boolean(productionBinding && productionDeployment.ready)"
    :members="publishingMembers"
    :grants="publishing?.grants ?? []"
    v-model:preview-mode="previewMode"
    :preview-saved-mode="previewAccess?.mode === 'public' ? 'public' : 'restricted'"
    :preview-url="previewAccess?.url ?? ''"
    :preview-supported="Boolean(previewAccess?.supported)"
    :preview-unverified="previewAccessUnverified"
    :preview-converged="previewAccess?.converged !== false"
    :preview-grants="previewAccess?.grants ?? []"
    :busy="publishingActionBusy || developmentPreviewAccessBusy"
    :busy-action="publishingBusyAction"
    :busy-target="publishingBusyTarget ?? undefined"
    :loading="publishingLoadState === 'loading'"
    :refreshing="publishingReadBusy"
    :error="publishingActionError"
    :load-state="publishingLoadState"
    :load-error="publishingLoadError"
    :members-error="publishingMembersError"
    @close="closeShareDialog"
    @save="publishCurrentProject"
    @save-preview="savePreviewAccess"
    @preview-grant="grantCurrentProjectPreviewAccess"
    @preview-invite="inviteCurrentProjectPreviewAccess"
    @preview-revoke="revokeCurrentProjectPreviewAccess"
    @grant="grantCurrentProjectAccess"
    @invite="inviteCurrentProjectAccess"
    @revoke="revokeCurrentProjectAccess"
    @disable="unpublishCurrentProject"
    @open-publishing="openPublishingFromShare"
    @retry="retryPublishing"
  />
</template>

<style scoped>
.app-studio-workbench { container: app-studio-workbench / inline-size; }

@container app-studio-workbench (max-width: 30rem) {
  .app-studio-workbench-header { flex-wrap: wrap; row-gap: 4px; padding-block: 4px; }
  .app-studio-workbench-header__actions { flex-basis: 100%; justify-content: flex-end; }
}

@container app-studio-workbench (max-width: 21rem) {
  /* Keep the native scroll viewport usable when there is little room for tab chrome. */
  .app-studio-workbench-header { --k-workbench-tabs-scroll-control-display: none; }
  .app-studio-workbench-header__grip { display: none; }
}

@container ai-workbench-pane (min-width: 36rem) {
  .publishing-review-facts { grid-template-columns: minmax(0, 1fr) minmax(0, 2fr) minmax(0, 1fr); }
}

@container ai-workbench-pane (min-width: 28rem) {
  .publishing-technical-row { grid-template-columns: 9.375rem minmax(0, 1fr); }
}

@container ai-workbench-pane (min-width: 42rem) {
  .publishing-release { grid-template-columns: minmax(0, 1fr) minmax(0, 15rem); }
  .publishing-release__consequences {
    grid-area: 1 / 2 / span 2;
    border-block-start-width: 0;
    border-inline-start: 1px solid var(--color-border-subtle);
    padding-block-start: 0;
    padding-inline-start: 16px;
  }
  .publishing-release--reviewing .publishing-release__consequences { grid-row-end: auto; }
}

.app-studio-starter-prompts { grid-template-columns: repeat(auto-fit, minmax(min(100%, 220px), 1fr)); }
@media (hover: none), (any-pointer: coarse) {
  [data-app-studio-titlebar] { gap: 4px; }
  [data-app-studio-titlebar] > [aria-hidden="true"], .app-studio-titlebar-git, .app-studio-titlebar-share__label { display: none; }
}

.workbench-pane-enter-active,
.workbench-pane-leave-active {
  transition: opacity var(--k-ai-pane-enter-duration) ease-out;
}

.workbench-pane-leave-active {
  transition-duration: var(--k-ai-pane-leave-duration);
}

.workbench-pane-enter-from,
.workbench-pane-leave-to {
  opacity: 0;
}

.workbench-divider-enter-active,
.workbench-divider-leave-active {
  transition: opacity 140ms ease-out;
}

.workbench-divider-leave-active {
  transition-duration: 110ms;
}

@media (min-width: 768px) {
  .workbench-conversation-pane {
    transition: flex-basis var(--k-ai-pane-enter-duration) var(--k-ai-pane-easing);
  }

  .workbench-conversation-pane.workbench-conversation-leaving {
    transition-duration: var(--k-ai-pane-leave-duration);
  }

  .workbench-conversation-pane.transition-none {
    transition-property: none;
  }

  .workbench-pane-enter-active {
    transition: transform var(--k-ai-pane-enter-duration) var(--k-ai-pane-easing), opacity var(--k-ai-pane-enter-duration) ease-out;
  }

  .workbench-pane-leave-active {
    transition: transform var(--k-ai-pane-leave-duration) var(--k-ai-pane-easing), opacity var(--k-ai-pane-leave-duration) ease-out;
  }

  .workbench-pane-enter-from,
  .workbench-pane-leave-to {
    transform: translateX(18px);
  }
}

@media (prefers-reduced-motion: reduce) {
  .workbench-conversation-pane {
    transition: none;
  }

  .workbench-pane-enter-active,
  .workbench-pane-leave-active,
  .workbench-divider-enter-active,
  .workbench-divider-leave-active {
    transition: none;
  }

  .workbench-pane-enter-from,
  .workbench-pane-leave-to {
    transform: none;
  }
}
</style>
