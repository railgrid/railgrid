// Static definitions for the provider and tool connection forms, ported from
// v1's conn-defs.ts. Connections are TYPE-DRIVEN: pick what you are
// connecting, then a form with only that type's fields, each labelled with
// where to get the value.

import type { ProviderType, ToolConnectionAuthSpec, ToolConnectionType } from './types'

/**
 * A provider belongs to one of two FAMILIES, and they are not variants of each
 * other (apis/v1alpha1/types_modelprovider.go):
 *
 *   - "chat": a base URL plus a key, asked which models it serves.
 *   - "harness": the login a coding harness on an edge runs as. No endpoint,
 *     nothing to ask; the Secret's shape is the whole verdict.
 */
export type ProviderFamily = 'chat' | 'harness'

export interface ProviderPreset {
  id: string
  label: string
  /** The spec.type this preset writes. */
  type: ProviderType
  family: ProviderFamily
  /** The base URL the form fills in; '' leaves spec.baseURL to the type's default. */
  baseURL: string
  /** Whether the person types the base URL. */
  editableURL: boolean
  modelHint: string
  /** The one line under the Provider select. */
  guidance: string
  /** Harness identities only: where the value comes from. */
  origin?: string
  /** The provider's own usage and billing console, for a key whose usage it does not report through its API. */
  usageURL?: string
}

export const PROVIDER_PRESETS: ProviderPreset[] = [
  { id: 'openai', label: 'OpenAI', type: 'openai', family: 'chat', baseURL: '', editableURL: false, modelHint: 'gpt-5', guidance: 'Uses OpenAI’s standard API endpoint, https://api.openai.com/v1.', usageURL: 'https://platform.openai.com/usage' },
  { id: 'anthropic', label: 'Anthropic', type: 'anthropic', family: 'chat', baseURL: '', editableURL: false, modelHint: 'claude-sonnet-5-5', guidance: 'Anthropic’s Messages API at https://api.anthropic.com/v1, with an API key.', usageURL: 'https://console.anthropic.com/settings/usage' },
  { id: 'google', label: 'Google Gemini', type: 'google', family: 'chat', baseURL: '', editableURL: false, modelHint: 'gemini-3-pro', guidance: 'The Gemini API at generativelanguage.googleapis.com, with an API key.', usageURL: 'https://aistudio.google.com/usage' },
  { id: 'openrouter', label: 'OpenRouter', type: 'openai-compatible', family: 'chat', baseURL: 'https://openrouter.ai/api/v1', editableURL: false, modelHint: 'anthropic/claude-sonnet-5-5', guidance: 'Use a provider or gateway that implements OpenAI Chat Completions and GET /models.' },
  { id: 'custom', label: 'Custom OpenAI-compatible', type: 'openai-compatible', family: 'chat', baseURL: '', editableURL: true, modelHint: 'model-name', guidance: 'Use a provider or gateway that implements OpenAI Chat Completions and GET /models.' },
  {
    id: 'claude-code', label: 'Claude Code (harness identity)', type: 'claude-code', family: 'harness', baseURL: '', editableURL: false, modelHint: '',
    guidance: 'Runs Claude Code via ACP on an edge. Choose Host login (edge-managed) to use an edge’s cached session, or store a subscription token or Anthropic API key here.',
    origin: 'For Host login, opt the edge in and run `railgrid-agent harness login claude` on that machine. Otherwise run claude setup-token or paste an Anthropic API key.',
  },
  {
    id: 'codex', label: 'Codex (harness identity)', type: 'codex', family: 'harness', baseURL: '', editableURL: false, modelHint: '',
    guidance: 'Runs Codex via ACP on an edge. Choose Host login (edge-managed) to use an edge’s cached session, or paste an auth.json file here.',
    origin: 'For Host login, opt the edge in and run `railgrid-agent harness login codex` on that machine. Otherwise run codex login and paste the contents of auth.json.',
  },
  {
    id: 'antigravity', label: 'Antigravity (harness identity)', type: 'antigravity', family: 'harness', baseURL: '', editableURL: false, modelHint: '',
    guidance: 'Runs Google Antigravity CLI (`agy acp`) on an edge. Choose Host login (edge-managed) to use an edge’s cached `agy acp --login` session, or store a Gemini API key or GCP ADC JSON credential here.',
    origin: 'For Host login, opt the edge in and run `railgrid-agent harness login antigravity` on that machine. Otherwise paste a Gemini API key or `application_default_credentials.json`.',
  },
]

export const DEFAULT_PROVIDER_PRESET = PROVIDER_PRESETS[0]

export function providerPreset(id: string): ProviderPreset {
  return PROVIDER_PRESETS.find(item => item.id === id) || DEFAULT_PROVIDER_PRESET
}

/**
 * presetFor is the preset a STORED provider opens in: its type, and for an
 * openai-compatible one its base URL, which is the only thing that tells
 * OpenRouter from any other gateway.
 */
export function presetFor(provider: { type?: string; baseURL?: string } | undefined): ProviderPreset {
  if (!provider?.type) return DEFAULT_PROVIDER_PRESET
  if (provider.type !== 'openai-compatible') return PROVIDER_PRESETS.find(item => item.type === provider.type) || DEFAULT_PROVIDER_PRESET
  const url = (provider.baseURL || '').trim().replace(/\/+$/, '')
  return PROVIDER_PRESETS.find(item => item.type === 'openai-compatible' && item.baseURL && item.baseURL === url) || providerPreset('custom')
}

/** The credential modes a claude-code identity offers, in the order shown. */
export const CLAUDE_CODE_KEYS = [
  { value: 'host', label: 'Host login (edge-managed)' },
  { value: 'oauthToken', label: 'Subscription token (claude setup-token)' },
  { value: 'apiKey', label: 'Anthropic API key' },
] as const

/** The credential modes a codex identity offers, in the order shown. */
export const CODEX_CREDENTIAL_OPTIONS = [
  { value: 'host', label: 'Host login (edge-managed)' },
  { value: 'auth.json', label: 'Codex auth.json' },
] as const

/** The credential modes an antigravity identity offers, in the order shown. */
export const ANTIGRAVITY_CREDENTIAL_OPTIONS = [
  { value: 'host', label: 'Host login (edge-managed)' },
  { value: 'apiKey', label: 'Gemini API key' },
  { value: 'adc.json', label: 'GCP ADC JSON' },
] as const

/** Harness provider CLI name used by `railgrid-agent harness login <name>`. */
export function harnessAuthCommandTarget(type: string | undefined): string {
  if (type === 'claude-code') return 'claude'
  if (type === 'codex') return 'codex'
  if (type === 'antigravity') return 'antigravity'
  return ''
}

// ---- tool connections ------------------------------------------------------

export interface ConnField {
  key: string
  label: string
  hint?: string
  placeholder?: string
  password?: boolean
  required?: boolean
}
export interface ConnMode {
  id: string
  label: string
  fields: ConnField[]
  advanced?: ConnField[]
}
/** What a tool connection form writes: the spec's URL, explicit auth, and any initial Secret entries. */
export interface ConnectionWrite {
  type: ToolConnectionType
  url?: string
  auth: ToolConnectionAuthSpec
  secretData?: Record<string, string>
}
export interface ConnTypeDef {
  id: ToolConnectionType
  label: string
  desc: string
  // setup is an ordered list of setup steps, shown at the top of the form so
  // people know what to prepare.
  setup?: string[]
  fields?: ConnField[]
  modes?: ConnMode[]
  advanced?: ConnField[]
  build: (v: Record<string, string>, mode: string) => ConnectionWrite
}

// v1's tool half. Its instance-backed modes (an MCP server or SearXNG run as
// an Infrastructure instance, reached by name) and GitHub OAuth have no field
// in the ToolConnection API, so they are not offered: a self-hosted service is
// named by its URL.
export const CONN_DEFS: ConnTypeDef[] = [
  {
    id: 'github',
    label: 'GitHub',
    desc: 'Issues, PRs, code search via the GitHub MCP server',
    fields: [{ key: 'token', label: 'Personal access token', password: true, required: true, hint: 'Create at github.com/settings/tokens — grant repo (and read:org for org access).' }],
    advanced: [{ key: 'url', label: 'MCP endpoint (GitHub Enterprise only)', placeholder: 'https://api.githubcopilot.com/mcp' }],
    build: v => ({
      type: 'github',
      url: v.url || undefined,
      auth: { mode: 'bearer' },
      secretData: v.token ? { token: v.token } : undefined,
    }),
  },
  {
    id: 'mcp',
    label: 'MCP server',
    desc: 'Any Model Context Protocol server reachable over streamable HTTP',
    fields: [
      { key: 'url', label: 'Server endpoint', required: true, placeholder: 'https://example.com/mcp', hint: 'The server’s streamable-HTTP MCP URL.' },
    ],
    build: v => ({
      type: 'mcp',
      url: v.url,
      auth: v.token ? { mode: 'bearer' } : { mode: 'none' },
      secretData: v.token ? { token: v.token } : undefined,
    }),
  },
  {
    id: 'websearch',
    label: 'Web search',
    desc: 'Give agents web_search — your own SearXNG instance, or a Brave API key',
    setup: [
      'Self-hosted needs no API key and no per-query bill: give the address of a SearXNG instance the add-on can reach.',
      'Brave is the alternative if you would rather not run anything — it needs a free-tier API key from api.search.brave.com/app/keys.',
    ],
    modes: [
      { id: 'searxng', label: 'Self-hosted (SearXNG)', fields: [{ key: 'url', label: 'SearXNG URL', required: true, placeholder: 'https://search.example.com', hint: 'The instance’s address; it must answer /search?format=json.' }] },
      { id: 'brave', label: 'Brave API', fields: [{ key: 'token', label: 'API key', password: true, required: true, hint: 'Brave Search API key — api.search.brave.com/app/keys (free tier available).' }] },
    ],
    build: (v, mode) => mode === 'brave'
      ? { type: 'websearch', auth: { mode: 'bearer' }, secretData: v.token ? { token: v.token } : undefined }
      : { type: 'websearch', url: v.url, auth: { mode: 'none' } },
  },
  {
    id: 'http',
    label: 'HTTP API',
    desc: 'Generic HTTP endpoint',
    fields: [
      { key: 'url', label: 'Base URL', required: true, placeholder: 'https://api.example.com' },
    ],
    build: v => ({
      type: 'http',
      url: v.url,
      auth: v.token ? { mode: 'bearer' } : { mode: 'none' },
      secretData: v.token ? { token: v.token } : undefined,
    }),
  },
]

export function connDef(type: string | undefined): ConnTypeDef | undefined {
  return CONN_DEFS.find(def => def.id === type)
}

export function activeMode(def: ConnTypeDef, selected: string): ConnMode | undefined {
  if (!def.modes) return undefined
  return def.modes.find(mode => mode.id === selected) ?? def.modes[0]
}

export function fieldsFor(def: ConnTypeDef, mode: string): ConnField[] {
  return def.modes ? activeMode(def, mode)?.fields ?? [] : def.fields ?? []
}

export function advancedFor(def: ConnTypeDef, mode: string): ConnField[] {
  return [...(def.advanced ?? []), ...(activeMode(def, mode)?.advanced ?? [])]
}

/** missingFields names the required fields the values leave empty. */
export function missingFields(def: ConnTypeDef, mode: string, values: Record<string, string>): string[] {
  return [...fieldsFor(def, mode), ...advancedFor(def, mode)].filter(field => field.required && !(values[field.key] ?? '').trim()).map(field => field.label)
}
