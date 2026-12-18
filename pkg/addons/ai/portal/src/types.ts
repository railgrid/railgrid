import type { AddonContext } from '@portal/addons/addonContext'
import type { ConditionInfo } from '@portal/portalkit/ConditionsPanel.vue'

// RailgridContext is what the console tells the element (its
// `railgridContext` property): the workspace's cluster, a fetch that acts as
// the signed-in user in that workspace, and the add-on's own addressing.
export type RailgridContext = AddonContext

export type { ConditionInfo }

export type ProviderType = 'openai-compatible' | 'openai' | 'anthropic' | 'google' | 'claude-code' | 'codex' | 'antigravity'

export type ProviderAuthMode = 'secret' | 'host'

export function isHarness(type: string | undefined): boolean {
  return type === 'claude-code' || type === 'codex' || type === 'antigravity'
}

export const PROVIDER_TYPE_LABELS: Record<ProviderType, string> = {
  openai: 'OpenAI',
  anthropic: 'Anthropic',
  google: 'Google Gemini',
  'openai-compatible': 'OpenAI-compatible',
  'claude-code': 'Claude Code',
  codex: 'Codex',
  antigravity: 'Antigravity',
}

// Readiness is what a Ready condition says, flattened. `ready` undefined is
// "not looked at this spec yet", a different statement from "looked and it is
// broken" (v1's statusLabel).
export interface Readiness {
  ready?: boolean
  reason?: string
  message?: string
}

interface Meta {
  name: string
  uid?: string
  resourceVersion?: string
  generation?: number
  observedGeneration?: number
  creationTimestamp?: string
  conditions: ConditionInfo[]
}

export interface ModelProvider extends Meta, Readiness {
  type: ProviderType
  authMode?: ProviderAuthMode
  baseURL?: string
  // endpoint is where it is called: baseURL, else the type's own.
  endpoint: string
  secretName: string
  secretKey: string
  models: string[]
  lastProbeTime?: string
}

export type ModelWire = 'chat' | 'responses' | 'messages'

export interface ModelPrice {
  inputPerMillion?: string
  outputPerMillion?: string
}

export interface Model extends Meta, Readiness {
  provider: string
  model: string
  displayName?: string
  reasoningEffort?: string
  markedDefault: boolean
  // isDefault is the workspace's honoured default (the Default condition).
  isDefault: boolean
  defaultMessage?: string
  wire?: ModelWire
  contextWindow?: number
  maxOutputTokens?: number
  price?: ModelPrice
}

export interface SkillResource {
  name: string
  content: string
}

// Skill is one of the workspace's own skills: a Skill object.
export interface Skill {
  name: string
  uid?: string
  resourceVersion?: string
  document: string
  resources: SkillResource[]
}

export type ToolConnectionType = 'mcp' | 'http' | 'github' | 'websearch'

export type ToolConnectionAuthMode = 'none' | 'bearer' | 'oauth'

export type ToolConnectionOAuthScope = 'workspace' | 'user'

export interface ToolConnectionBearerAuth {
  secretKey?: string
}

export interface ToolConnectionOAuthAuth {
  scope: ToolConnectionOAuthScope
  authorizationEndpoint: string
  tokenEndpoint: string
  resource?: string
  scopes?: string[]
  clientID?: string
  clientSecretKey?: string
}

export interface ToolConnectionAuthSpec {
  mode: ToolConnectionAuthMode
  bearer?: ToolConnectionBearerAuth
  oauth?: ToolConnectionOAuthAuth
}

export interface ToolConnectionHeader {
  name: string
  value?: string
  secretKey?: string
}

export interface ToolConnection extends Meta, Readiness {
  type: ToolConnectionType
  displayName?: string
  url?: string
  auth: ToolConnectionAuthSpec
  headers?: ToolConnectionHeader[]
  secretName?: string
  secretKey?: string
  oauthAuthorized?: boolean
  authorizedUsers?: number
  tokenExpiresAt?: string
}

export interface OAuthDiscoverResult {
  requiresAuth: boolean
  supportsOAuth: boolean
  requiresClientID?: boolean
  dcrUsed?: boolean
  authorizationEndpoint?: string
  tokenEndpoint?: string
  registrationEndpoint?: string
  callbackURL?: string
  resource?: string
  scopes?: string[]
  clientID?: string
  clientSecret?: string
  message?: string
}

export interface OAuthStatusResult {
  discovery?: OAuthDiscoverResult
  scope?: ToolConnectionOAuthScope | string
  callbackURL?: string
  authorized: boolean
  expiresAt?: string
  needsReconnect?: boolean
  error?: string
  message?: string
}

// ProbeResult is what the test verb answered, as v1 presented a probe: ok
// with the models, or not with a headline and the add-on's own words as the
// technical detail.
export interface ProbeResult {
  ok: boolean
  models: string[]
  message?: string
  error?: string
  technicalDiagnostic?: string
}

// ProviderUsage is what the usage verb answered: how much of the credential's
// allowance is left, one window per limit the provider keeps. supported false
// is a provider that reports nothing; supported with no windows and a message
// is one that should have answered and could not be asked.
export interface ProviderUsageWindow {
  name: 'allowance' | 'credits' | (string & {})
  unit: 'tokens' | 'usd' | (string & {})
  limit?: number
  used?: number
  remaining?: number
  renewal: 'none' | 'fixed' | 'continuous' | (string & {})
  periodSeconds?: number
  // resetTime is the window's end when renewal is fixed, and when the
  // allowance is full again when it is continuous.
  resetTime?: string
}

export interface ProviderUsage {
  supported: boolean
  source: 'switchboard' | 'openrouter' | '' | (string & {})
  message?: string
  observedTime?: string
  windows?: ProviderUsageWindow[]
  expiresAt?: string
}

export interface HarnessModelCatalogEntry {
  id: string
  displayName?: string
  reasoningEfforts?: string[]
  defaultReasoningEffort?: string
}

export interface EdgeHarnessCatalog {
  models: Record<string, HarnessModelCatalogEntry[]>
  settlingProviders: string[]
}
