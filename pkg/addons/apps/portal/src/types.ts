import type { AddonContext } from '@portal/addons/addonContext'

import type { JSONSchema } from './productionForm'

// RailgridContext is what the console hands the add-on's element
// (portal/src/addons/addonContext.ts): the workspace's kcp cluster, the
// signed-in user, the theme, the add-on's base path and sub-path, and the
// host-owned fetch, allowed only to /clusters/<cluster>/ and the add-on's own
// ui path. v1's tenant is v2's cluster.
export type RailgridContext = AddonContext

export interface ProjectMemory {
  goals?: string[]
  requirements?: string[]
  constraints?: string[]
}

/** Immutable attribution for the latest durable source or preview checkpoint. */
export interface ProjectSourceChange {
  threadID?: string
  runID?: string
  sourceRevision: number
}

export interface ProjectMessage {
  actorID?: string
  id: string
  projectID: string
  role: 'user' | 'assistant'
  content: string
  contentEncrypted?: boolean
  contentKeyID?: string
  metadata?: Record<string, unknown>
  createdAt: string
}

export type ProjectAssistantRunStatus = 'pending_permission' | 'pending_input' | 'running' | 'stopping' | 'completed' | 'failed' | 'interrupted' | 'aborted'
export type ProjectAssistantAbortReason = 'interrupted' | 'replaced' | 'budget_limited' | 'iteration_limited'
export type ProjectAssistantRunMode = 'default' | 'plan' | 'review'

export interface ProjectAssistantReviewTarget {
  type: 'current_workspace'
  instructions?: string
}
export type ProjectAssistantApprovalMode = 'on_request' | 'always_ask' | 'never'

export interface ProjectAssistantApprovalPreference {
  mode: ProjectAssistantApprovalMode
  updatedAt?: string
}

/** An installed assistant skill exposed through the project catalog. */
export interface ProjectAssistantSkill {
  id: string
  name: string
  description: string
  scope: string
  /** Skills can be disabled without removing or modifying their content. */
  enabled?: boolean
  /** Bundled skill content is read-only; project skill content may be managed through the API. */
  editable?: boolean
  /** Stable project package identity (never use a qualified ID as a route). */
  packageName?: string
  version?: string
  digest?: string
  contentDigest?: string
  resources?: ProjectAssistantSkillResource[]
  status?: string
}

export interface ProjectAssistantContextResourceRef {
  apiVersion: string
  kind: string
  resource: string
  name: string
}

/** Public, canonical resource selection. Discovery metadata stays browser-only. */
export interface ProjectAssistantContextResource {
  provider: string
  resourceRef: ProjectAssistantContextResourceRef
}

export interface ProjectAssistantAnnotationRect {
  x: number
  y: number
  width: number
  height: number
}

export interface ProjectAssistantAnnotationViewport {
  width: number
  height: number
}

/** Normalized click point within the selected target element. */
export interface ProjectAssistantAnnotationAnchor {
  x: number
  y: number
}

/** Bounded semantic target captured by the authenticated development preview. */
export interface ProjectAssistantAnnotationTarget {
  tag?: string
  role?: string
  name?: string
  text?: string
  locator?: string
  locatorStrategy?: 'role' | 'text' | 'aria' | 'testID' | 'css' | 'xpath' | string
  ancestors?: string[]
  rect?: ProjectAssistantAnnotationRect
}

/** One user-authored comment bound to a preview document generation. */
export interface ProjectAssistantAnnotation {
  id: string
  comment: string
  documentID: string
  pagePath: string
  viewport: ProjectAssistantAnnotationViewport
  target: ProjectAssistantAnnotationTarget
  anchor?: ProjectAssistantAnnotationAnchor
}

/**
 * The only annotation data that may cross back into the preview iframe.
 *
 * Comments are user intent for the assistant and must remain in the portal
 * conversation/model payload; the preview only needs the semantic target to
 * position a numbered pin. Keep this contract separate from
 * ProjectAssistantAnnotation so adding fields to the durable annotation can
 * never accidentally leak them through the MessagePort.
 */
export interface ProjectAssistantAnnotationPin {
  id: string
  number: number
  documentID: string
  pagePath: string
  boundingRect: ProjectAssistantAnnotationRect
  target: ProjectAssistantAnnotationTarget
  anchor?: ProjectAssistantAnnotationAnchor
}

/** Immutable server receipt referenced by an assistant attachment content part. */
export interface ProjectAssistantAttachmentReceipt {
  id: string
  filename: string
  contentType: string
  sizeBytes: number
  sha256: string
  createdAt: string
}

/** Canonical rich-composer content parts persisted on user thread items. */
export type ProjectAssistantContentPart =
  | { type: 'text'; text: string }
  | { type: 'skill'; skillID: string }
  | { type: 'resource'; resourceIndex: number }
  | { type: 'annotation'; annotation: ProjectAssistantAnnotation }
  | { type: 'attachment'; attachment: ProjectAssistantAttachmentReceipt }

export interface ProjectAssistantSkillResource {
  path: string
  size?: number
  digest?: string
  content?: string
}

export interface ProjectAssistantSkillDetail extends ProjectAssistantSkill {
  instructions?: string
  /** Some older/provisional responses call the author-visible body content. */
  content?: string
  authorInstructions?: string
}

export interface ProjectAssistantSkillPackageResource {
  path: string
  content: string
}

export interface ProjectAssistantSkillPackage {
  packageName: string
  name: string
  description: string
  instructions: string
  resources: ProjectAssistantSkillPackageResource[]
}

export interface ProjectAssistantSkillExport {
  filename?: string
  content?: string
  package?: ProjectAssistantSkillPackage
}

/** Catalog returned by GET /api/projects/{project}/assistant/skills. */
export interface ProjectAssistantSkillsResponse {
  skills: ProjectAssistantSkill[]
  catalogDigest?: string
  warnings?: string[]
}

export type ProjectAssistantThreadStatus = 'idle' | 'active' | 'archived'
export type ProjectAssistantTurnStatus = 'in_progress' | 'completed' | 'interrupted' | 'failed'
export type ProjectAssistantMessagePhase = 'commentary' | 'final_answer'

export interface ProjectAssistantThread {
  id: string
  title?: string
  status: ProjectAssistantThreadStatus
  createdAt: string
  updatedAt: string
  reasoningEffortByModel?: Record<string, string>
}

export interface ProjectAssistantTurn {
  id: string
  threadID: string
  clientUserMessageID: string
  mode: ProjectAssistantRunMode
  approvalMode: ProjectAssistantApprovalMode
  status: ProjectAssistantTurnStatus
  createdAt: string
  updatedAt: string
  error?: { message?: string; errorInfo?: string }
}

export interface ProjectAssistantThreadEvent {
  threadID: string
  turnID?: string
  sequence: number
  type: string
  itemID?: string
  requestID?: string
  payload?: Record<string, unknown>
  createdAt: string
}

export interface ProjectAssistantThreadItem {
  actorID?: string
  id: string
  turnID?: string
  type: 'userMessage' | 'agentMessage' | 'dynamicToolCall' | string
  phase?: ProjectAssistantMessagePhase
  status: 'in_progress' | 'completed' | 'failed' | string
  content?: string
  data?: Record<string, unknown>
  /**
   * Assistant message segment that owns this item. The field was added after
   * the first thread mirror shipped, so projections must retain their
   * event-order fallback when it is absent on historical items.
   */
  assistantMessageID?: string
  /** Run presentation fields are carried on agent messages (and mirrored on
   * activity items for live/reload association). */
  mode?: ProjectAssistantRunMode
  revision?: number
  error?: { message?: string; errorInfo?: string }
  sequence: number
  createdAt: string
}

export interface ProjectAssistantRun {
  id: string
  mode: ProjectAssistantRunMode
  approvalMode?: ProjectAssistantApprovalMode
  status: ProjectAssistantRunStatus
  revision: number
  activeMessageID: string
  clientRequestID?: string
  userMessageID?: string
  requestID?: string
  createdAt?: string
  updatedAt?: string
  error?: { message: string; errorInfo?: string }
  abortReason?: ProjectAssistantAbortReason
}

export interface ProjectAssistantSnapshot {
  run: ProjectAssistantRun
  message: ProjectMessage
}

export interface ProjectAssistantRunStart {
  run: ProjectAssistantRun
  user?: ProjectMessage
  assistant: ProjectMessage
}

export type ProjectAssistantActionKind = 'inspect' | 'clarify' | 'edit' | 'run' | 'commit' | 'plan' | 'other'
export type ProjectAssistantActionMediaKind = 'image'
export type ProjectAssistantActionStatus = 'running' | 'waiting' | 'succeeded' | 'skipped' | 'failed' | 'rejected' | 'canceled' | 'retrying' | 'recovered'
export type ProjectAssistantActionSeverity = 'normal' | 'attention' | 'error'
export type ProjectAssistantDiagnosticCategory = 'timeout' | 'permission' | 'validation' | 'runtime' | 'provider' | 'unknown'

export interface ProjectAssistantActionDiagnostic {
  category: ProjectAssistantDiagnosticCategory
  message: string
  referenceID: string
  code?: string
  operation?: string
  path?: string
  guidance?: string
}

/** Server-owned, bounded disclosure for the live development exec tool. */
export interface ProjectAssistantExecDisclosure {
  component?: string
  argv?: string[]
  workdir?: string
  timeoutSeconds?: number
  authorityProfile?: string
  networkProfile?: string
  writebackPolicy?: string
  sourceRevision?: number
  sourceDigest?: string
  syncStatus?: string
  status?: string
  summary?: string
  sourceStale?: boolean
  exitCode?: number | null
  durationMs?: number
  stdout?: string[]
  stderr?: string[]
  outputTruncated?: boolean
  detail?: string
  detailURL?: string
}

export interface ProjectAssistantActionFeedItem {
  id: string
  kind: ProjectAssistantActionKind
  mediaKind?: ProjectAssistantActionMediaKind
  status: ProjectAssistantActionStatus
  title: string
  target?: string
  outcome?: string
  count?: number
  severity: ProjectAssistantActionSeverity
  groupKey?: string
  groupTitle?: string
  sequence: number
  recoveryOf?: string
  diagnostic?: ProjectAssistantActionDiagnostic
  exec?: ProjectAssistantExecDisclosure
}

export interface ProjectAssistantUIComponent {
  id: string
  component: {
    Text?: {
      value?: string
      dataKey?: string
      usageHint?: 'caption' | 'body' | 'title' | string
    }
    Column?: {
      children: string[]
    }
    Card?: {
      children: string[]
    }
    Row?: {
      children: string[]
    }
  }
}

export interface ProjectAssistantUIInterruptRequest {
  interruptId: string
  kind?: 'permission' | 'follow_up'
  surfaceId?: string
  description?: string
  questions?: Array<ProjectAssistantFollowUpQuestion | string>
  status?: 'pending' | 'resolved'
  exec?: ProjectAssistantExecDisclosure
  action?: {
    runId: string
    requestId: string
    assistantMessageId?: string
    exec?: ProjectAssistantExecDisclosure
  }
}

export interface ProjectAssistantFollowUpQuestion {
  id: string
  header?: string
  question: string
  isOther?: boolean
  options?: ProjectAssistantFollowUpQuestionOption[]
}

export interface ProjectAssistantFollowUpQuestionOption {
  label: string
  description: string
}

export interface Project {
  commitBlock?: { requestID: string; reason: string; message: string }
  /** Where the project's source and sandbox stand, from its conditions (projectSetup reads the same). */
  setup?: { state: 'ok' | 'waiting' | 'failed'; line?: string; condition?: string }
  name: string
  /** Immutable Kubernetes identity; names can be reused after deletion. */
  uid?: string
  displayName: string
  description?: string
  phase?: string
  /** True when metadata.deletionTimestamp is present on the Project. */
  deleting?: boolean
  template?: string
  repository?: {
    canRetryCreation?: boolean
    ref: string
    name?: string
    connectionRef?: string
    htmlURL?: string
    status?: string
    message?: string
    ready?: boolean
    commits?: ProjectRepositoryCommit[]
    commitsError?: string
  }
  memory?: ProjectMemory
  sharing?: {
    preview?: { mode?: 'private' | 'public' }
    publishing?: { mode?: 'private' | 'shared' | 'public' }
  }
  environments?: ProjectEnvironment[]
  createdAt: string
  updatedAt?: string
  sourceRevision?: number
  lastSourceChange?: ProjectSourceChange
  lastPreviewCheckpoint?: ProjectSourceChange
  thumbnail?: {
    available: boolean
    refreshing?: boolean
    commitSHA?: string
    previewRevision?: number
    revision?: string
  }
}

export interface ProjectEnvironment {
  name: string
  mode?: string
  phase?: string
  bindings?: ProjectProviderBinding[]
}

export interface ProjectProviderBinding {
  name: string
  provider?: string
  kind?: 'providerReference' | 'providerResource' | string
  resourceRef?: ProjectProviderResourceReference
  allowedActions?: ProjectProviderActionGrant[]
  phase?: string
  url?: string
  previewURL?: string
  outputs?: Record<string, string>
}

export interface ProjectProviderResourceReference {
  name: string
  apiVersion: string
  kind: string
  resource: string
}

export interface ProjectProviderActionGrant {
  name: string
  version: string
  schemaDigest: string
  grantedBy?: string
  grantedAt?: string
  revoked?: boolean
  revokedBy?: string
  revokedAt?: string
}

export interface ProjectIntegration {
  environment: string
  alias: string
  provider: string
  kind: string
  resourceRef?: ProjectProviderResourceReference
  allowedActions: ProjectProviderActionGrant[]
  phase?: string
}

export interface AvailableProjectIntegration {
  environment: string
  alias: string
  provider: string
  kind: string
  resourceRef: ProjectProviderResourceReference
  /** Catalog metadata is descriptive; these actions are not persisted grants. */
  actions: ProviderAction[]
}

export type ProjectIntegrationsDiscoveryState = 'available' | 'partial' | 'unavailable'

export interface ProjectIntegrationsDiscoveryIssue {
  code: string
  message: string
  provider?: string
  resource?: string
}

export interface ProjectIntegrationsDiscovery {
  state: ProjectIntegrationsDiscoveryState
  issues: ProjectIntegrationsDiscoveryIssue[]
}

export interface ProjectIntegrationsResponse {
  /** Persisted project bindings. */
  items: ProjectIntegration[]
  /** Read-only provider resources discovered for assistant use. */
  available: AvailableProjectIntegration[]
  discovery: ProjectIntegrationsDiscovery
}

export interface ProjectRepositoryCommit {
  name: string
  phase?: string
  branch?: string
  commitSHA?: string
  commitURL?: string
  message?: string
  fileCount?: number
  createdAt: string
  completedAt?: string
}

export interface ProjectLLMModelSettings {
  catalog?: { inputPer1M: number; outputPer1M: number; contextWindow?: number; vision?: boolean; toolCall?: boolean; reasoning?: boolean }
  id: string
  /** Current Studio model revision; optimistic identity for model editor writes. */
  revisionID: string
  name: string
  /** The saved provider account used by this model binding. Older direct entries omit it. */
  connectionRef?: string
  connectionSnapshot?: ProjectLLMConnectionSnapshot
  connectionName?: string
  connectionFingerprint?: string
  provider: string
  baseURL: string
  anthropicWorkspaceID?: string
  credentialMode?: ProjectLLMCredentialMode
  model: string
  reasoningEffort?: string
  configured: boolean
  default?: boolean
}

export interface ProjectLLMConnectionSnapshot {
  connectionRef: string
  connectionUID: string
  provider: string
  baseURL: string
  anthropicWorkspaceID?: string
  secretRef: { name: string }
  secretKey: string
  secretUID: string
  secretResourceVersion: string
  connectionFingerprint: string
  generatedSecretID?: string
}

export interface ProjectLLMSettings {
  provider: string
  baseURL: string
  model: string
  configured: boolean
  defaultModelID?: string
  models: ProjectLLMModelSettings[]
}

export type ProjectLLMModelCompatibility = 'recommended' | 'available' | 'unsuitable'

export interface ProjectLLMDiscoveredModel {
  id: string
  name: string
  compatibility: ProjectLLMModelCompatibility
  capabilities?: string[]
}

export interface ProjectLLMModelDiscovery {
  models: ProjectLLMDiscoveredModel[]
  source: string
}

export interface ProjectModelProviderConnectionCondition {
  type: 'SecretResolved' | 'Reachable' | 'Ready' | string
  status: 'True' | 'False' | 'Unknown' | string
  reason?: string
  message?: string
  lastTransitionTime?: string
}

/** Public, non-secret view of a reusable workspace model provider connection. */
export interface ProjectModelProviderConnection {
  activeSnapshot?: ProjectLLMConnectionSnapshot
  activationPending?: boolean
  name: string
  /** Public Kubernetes identity metadata used to reject stale edits. */
  uid?: string
  resourceVersion?: string
  generation?: number
  observedGeneration?: number
  displayName?: string
  provider: string
  baseURL: string
  anthropicWorkspaceID?: string
  credentialMode?: ProjectLLMCredentialMode
  secretResolved?: boolean
  reachable?: boolean
  ready?: boolean
  connectionFingerprint?: string
  /** Secret identity metadata only. The portal never reads Secret data. */
  secretUID?: string
  secretResourceVersion?: string
  secretName?: string
  secretKey?: string
  generatedSecretID?: string
  models: ProjectLLMDiscoveredModel[]
  conditions: ProjectModelProviderConnectionCondition[]
  lastProbeTime?: string
  lastProbeError?: string
  deleting?: boolean
}

export type ProjectLLMCredentialMode = 'api-key' | 'service-account-json'

export interface ProjectModelProviderConnectionDraft {
  provider: string
  baseURL: string
  credentialMode?: ProjectLLMCredentialMode
  anthropicWorkspaceID?: string
  /** Write-only; omitted when the saved connection is reused. */
  apiKey?: string
  existingConnectionID?: string
  connectionFingerprint?: string
}

export interface ProjectModelProviderConnectionWrite extends ProjectModelProviderConnectionDraft {
  /** Omitted for create; the portal creates an opaque stable resource name. */
  name?: string
  displayName?: string
  apiKey?: string
}

export interface ProviderChild {
  displayName: string
  builtinRoute: string
}

// ProviderResourceCoordinate is the addressable triple of an exported kind:
// the apiVersion and kind its export resource entry declares, plus the plural
// resource name. It is what an action is bound to — read off the PARENT
// resource entry, which is the only place the catalog publishes it.
export interface ProviderResourceCoordinate {
  apiVersion: string
  kind: string
  resource: string
}

export interface ProviderActionLimits {
  timeoutSeconds?: number
  maxInputBytes?: number
  maxOutputBytes?: number
  maxResultItems?: number
}

export interface ProviderActionConsent {
  required: boolean
  prompt?: string
  scope?: string
}

export interface ProviderActionDeprecation {
  deprecated: boolean
  message?: string
  replacementID?: string
  sunset?: string
}

// ProviderAction is one versioned, schema'd call the catalog publishes. It
// carries no resource coordinate of its own: the kind it is served on is its
// parent ProviderExportResource, declared once there.
export interface ProviderAction {
  // "<name>/<version>" — the string a grant and a consent record key on. The
  // hub derives and publishes it alongside the two fields it comes from.
  id: string
  name: string
  version: string
  displayName: string
  description?: string
  inputSchema?: unknown
  outputSchema?: unknown
  schemaDigest: string
  executionMode?: string
  readOnly: boolean
  risk: string
  idempotency?: string
  limits?: ProviderActionLimits
  consent: ProviderActionConsent
  deprecation?: ProviderActionDeprecation
}

// ProviderVerb is one unversioned call on an exported kind.
export interface ProviderVerb {
  name: string
  description?: string
  stream?: boolean
  readOnly?: boolean
}

// ProviderExportResource is one exported kind with the coordinates on it. It is
// the only place an action's resource coordinate is published, so a grant is
// built from this triple rather than from anything the action carries.
export interface ProviderExportResource {
  name: string
  apiVersion: string
  kind: string
  verbs?: ProviderVerb[]
  actions?: ProviderAction[]
}

export interface ProviderExport {
  name: string
  path?: string
  apiGroups?: string[]
  resources?: ProviderExportResource[]
}

// ProviderUI is present exactly when the provider ships a portal UI.
export interface ProviderUI {
  builtinRoute?: string
  children?: ProviderChild[]
  mainJSIntegrity?: string
}

// ProviderServing mirrors CatalogEntry.spec.serving: presence is the signal, so
// `backend` is an empty object when the hub proxies one and absent otherwise.
export interface ProviderServing {
  ui?: ProviderUI
  backend?: Record<string, never>
  selfHosting?: { supported: boolean; docsURL?: string }
}

// ProviderItem is one entry of the hub's GET /api/providers, whose sections
// follow CatalogEntry.spec one for one. Only what this portal reads is
// declared; the response carries more (requires, hub).
export interface ProviderItem {
  name: string
  displayName: string
  version?: string
  ready: boolean
  iconURL?: string
  category?: string
  builtin?: boolean
  // What a workspace may call once it enables the provider, including every
  // action it publishes. Absent when it exports no API of its own.
  export?: ProviderExport
  // Where the hub reaches the provider. `serving.ui` present means it has a
  // portal UI the workbench can open.
  serving?: ProviderServing
}

export interface ListResponse<T> {
  items: T[]
}

// One infrastructure template that can back a development environment
// (declares development components). Served by
// GET /api/projects/development-templates.
export interface DevelopmentTemplate {
  browserPreview?: boolean
  name: string
  displayName?: string
  description?: string
  category?: string
  components: Record<string, string>
  instanceKind?: string
  resourceKinds?: Array<{ kind: string; conditional?: boolean }>
  hasScaffold?: boolean
  previewAccessModes?: Array<'private' | 'public'>
  // Verified from the template's current Ready Railgrid Auth capability.
  // Missing fields from older servers are treated as unsupported.
  railgridAuthSupported?: boolean
  railgridAuthReason?: string
  // What the template declares a project of it has (spec.provides): values
  // of the infrastructure API's closed vocabularies, the same facts project
  // planning uses. Absent when the template declares none.
  provides?: TemplateProvides
}

export interface TemplateProvides {
  persistence: string[]
  compute: string[]
  userInterface: string[]
}

export interface ProjectFileInfo {
  path: string
  size?: number
}

export interface ProjectFileList {
  files: ProjectFileInfo[]
  truncated?: boolean
  limit?: number
}

export interface ProjectFileContent {
  path: string
  content?: string
  /** Decoded file size in bytes; for truncated or binary files this is the full size. */
  size: number
  /** "sha256:<hex>" of the file bytes; pass as If-Match to guard replace/delete. */
  version?: string
  binary?: boolean
  truncated?: boolean
}

/** Result of a workspace file write (PUT content or multipart upload). */
export interface ProjectFileWriteResult {
  path: string
  size: number
  version?: string
  binary?: boolean
}

export interface ProjectPlanScaffold {
  repository: string
  ref?: string
}

export interface ProjectPlan {
  allowEmptyTemplate?: boolean
  displayName: string
  repositoryName: string
  template?: string
  components?: Record<string, string>
  scaffold?: ProjectPlanScaffold
  availableTemplates: DevelopmentTemplate[]
}

// One Code repository a new project can be imported from (unclaimed).
// Served by GET /api/projects/import-repositories.
export interface ImportRepository {
  ref: string
  name?: string
  connectionRef?: string
  htmlURL?: string
}

// Result of POST /api/projects/{name}/restore-workspace. Unlike hydration,
// restoration replaces the public workspace tree with one exact Git commit.
export interface ProjectRestoreResult {
  commitSHA: string
  written?: string[]
  deleted?: string[]
  sourceRevision?: number
}

// One launchable component's build state, from GET /api/projects/{name}/promotion.
export interface ProjectBuildComponent {
  name: string
  imageInput: string
  built: boolean
  image?: string
  digest?: string
  /** Human-facing immutable tag that identifies the reviewed commit. */
  tag?: string
}

/** One immutable release returned by GET /api/projects/{name}/releases. */
export interface ProjectRelease {
  // name, phase and branch are the RepositoryCommit's (v2 reports them).
  name?: string
  phase?: string
  branch?: string
  commitSHA: string
  /** Server-derived identity for the exact component digest set. */
  releaseID?: string
  commitURL?: string
  message?: string
  createdAt?: string
  completedAt?: string
  deployable: boolean
  live: boolean
  /** A release listed after the one production runs: promoting it rolls production back. */
  olderThanLive?: boolean
  /** Evidence that keeps an incomplete release disabled in the picker. */
  missing?: string[]
  components?: ProjectBuildComponent[]
}

export interface ProjectReleasesResponse {
  items?: ProjectRelease[]
}

export interface ProjectBuildRunJob {
  name?: string
  status?: string
  conclusion?: string
  failureLog?: string
}

export interface ProjectBuildRun {
  found: boolean
  runID?: number
  url?: string
  headSHA?: string
  status?: 'queued' | 'in_progress' | 'completed' | string
  conclusion?: 'success' | 'failure' | 'cancelled' | 'neutral' | 'skipped' | string
  jobs?: ProjectBuildRunJob[]
}

export type ProjectBuildCheckStatus = 'built' | 'incomplete' | 'none' | 'unsupported'

// Deterministic artifact status. The workflow run below is explanatory only;
// exact-commit Package images remain the promotion authority.
export interface ProjectBuildCheck {
  status: ProjectBuildCheckStatus
  commitSHA?: string
  builder?: string
  registry?: string
  components?: ProjectBuildComponent[]
  missing?: string[]
  note: string
  run?: ProjectBuildRun
  runError?: string
}

// Result of GET /api/projects/{name}/promotion — gates the Promote to Prod
// action and reports the live production environment.
export interface ProjectPromotionReadiness {
  template?: string
  instance?: string
  productionSchema?: JSONSchema
  productionValues?: Record<string, unknown>
  immutableProductionInputs?: string[]
  requestedRolloutRevision?: string
  observedRolloutRevision?: string
  promotable: boolean
  build: ProjectBuildCheck
  production?: ProjectProviderBinding
  /** Set for a project of an add-on Template: its production add-on. */
  addon?: ProjectAddonPromotion
}

// One step of an add-on project's promotion, from the Project's
// status.productionAddon conditions: done, waiting, failed or pending.
export interface ProjectAddonPromotionStep {
  name: string
  state: 'done' | 'waiting' | 'failed' | 'pending'
  message?: string
}

// The production add-on of an add-on project, as the promotion view reports
// it (virtual-workspaces/apps/release/addon.go).
export interface ProjectAddonPromotion {
  request?: string
  displayName: string
  author?: string
  addon?: string
  phase?: string
  message?: string
  kubeconfigSecret?: string
  steps: ProjectAddonPromotionStep[]
  mayPromote: boolean
  refusal?: string
  databaseSizes?: string[]
  bindingNote: string
  pagesNote: string
  rollbackNote: string
}

// One of the four project lifecycle checkpoints. The API key remains `ci` for
// compatibility, but its user-facing label is `Source`: it reports whether
// project source has been committed, not whether CI is configured.
// state: done | pending | blocked | error.
export interface ProjectCheckpoint {
  key: string
  label: string
  state: string
  reason?: string
  remediation?: {
    kind: string // auto | manual
    tool?: string
    actionUrl?: string
    message?: string
  }
}

// Result of GET /api/projects/{name}/checkpoints.
export interface ProjectCheckpoints {
  items: ProjectCheckpoint[]
}

// Result of POST /api/projects/{name}/promote.
export interface ProjectPromoteResult {
  environment: string
  instance: string
  rolloutRevision?: string
  commitSHA?: string
  releaseID?: string
  components?: ProjectBuildComponent[]
  addon?: ProjectAddonPromotion
}

export type ProjectPublishingMode = 'public' | 'restricted'

// ProjectPreviewAccess is the visibility of the development preview URL.
// `converged` is false while the reconciler has not yet applied a just-changed
// mode — the URL still has its previous visibility, so the UI must show pending
// rather than claiming the change is live. `supported` is false when the
// project's development template exposes no URL, in which case there is
// nothing to control and the toggle should be hidden.
export interface ProjectPreviewAccess {
  mode: ProjectPublishingMode
  url?: string
  converged: boolean
  supported: boolean
}

export interface ProjectPublishingTarget {
  apiVersion: string
  kind: string
  resource: string
  name: string
  uid: string
}

// ProjectPublishingPublication is production as published. mode is
// 'private' while it is unpublished (open to the workspace's members alone).
export interface ProjectPublishingPublication {
  name: string
  uid: string
  mode: ProjectPublishingMode | 'private'
  host?: string
  url?: string
  ready: boolean
  phase?: string
  // error is why the app cannot be served as asked: the gate's AccessReady=False.
  error?: string
  target: ProjectPublishingTarget
}

// ProjectPublishingGrant is one person an app is shared with: a
// ClusterRoleBinding (its name) the console wrote. user is the person as kcp
// names them (railgrid:<email>), email their email when kcp names them by it.
export interface ProjectPublishingGrant {
  name: string
  uid?: string
  user: string
  email?: string
  publication: string
  revoked: boolean
  phase?: string
}

export interface ProjectPublishing {
  published: boolean
  publication?: ProjectPublishingPublication
  grants?: ProjectPublishingGrant[]
  // policy is spec.sharing.publishing.mode: private, shared, public, or
  // empty when the project never chose.
  policy?: 'private' | 'shared' | 'public' | ''
}
