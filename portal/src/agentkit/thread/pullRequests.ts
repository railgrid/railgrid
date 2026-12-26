// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// Tracks Pull Requests and Merge Requests referenced over the course of a
// thread (from user/assistant messages, tool calls and results, and subagent
// traces), merged with session.settings.pullRequests persisted by the engine
// so older PRs survive snapshot pagination and reloads.

import type { ChatState } from './reducer'
import { compareTimestamps, compareTimestampsDesc } from './sessionFreshness'
import type { Item, Session } from './types'

export type PullRequestProvider = 'github' | 'gitlab' | 'bitbucket'
export type PullRequestState = 'open' | 'draft' | 'merged' | 'closed'

export interface TrackedPullRequest {
  key: string
  url: string
  provider: PullRequestProvider
  host: string
  owner: string
  repo: string
  number: number
  title?: string
  state?: PullRequestState
  lastSeenSeq?: number
  updatedAt?: string
}

export const MAX_TRACKED_PULL_REQUESTS = 50
const BULK_LIST_THRESHOLD = 3
const MAX_TITLE_LENGTH = 256
const MAX_JSON_DEPTH = 6

const TITLE_PRIORITY_NONE = 0
const TITLE_PRIORITY_LINK = 1
const TITLE_PRIORITY_STRUCTURED = 2

const GITHUB_PULL_PATH = /^\/([^/]+)\/([^/]+)\/pull\/(\d+)(?:\/(?:files|commits|checks|changes|diff|conversation|conflicts)(?:\/.*)?)?\/?$/
const GITLAB_MR_PATH = /^\/(.+)\/([^/]+)\/-\/merge_requests\/(\d+)(?:\/(?:diffs|commits|pipelines|reports|builds|edit)(?:\/.*)?)?\/?$/
const BITBUCKET_PR_PATH = /^\/([^/]+)\/([^/]+)\/pull-requests\/(\d+)(?:\/(?:diff|commits|overview|activity|tasks)(?:\/.*)?)?\/?$/

const MARKDOWN_LINK_RE = /\[([^\]\n]{1,300})\]\((https?:\/\/[^\s)<>"]+)\)/g
const BARE_URL_RE = /https?:\/\/[^\s<>()"'`]+/g

const GENERIC_LINK_LABELS = new Set([
  'link',
  'here',
  'this pr',
  'this mr',
  'this pull request',
  'this merge request',
  'pull request',
  'merge request',
  'pr',
  'mr',
  'view',
  'open',
  'details',
  'diff',
  'review',
])

const GH_MUTATION_OUTCOME_RE = /\b(merged|closed|reopened)\s+pull\s+request\s+(?:([A-Za-z0-9._-]+\/[A-Za-z0-9._-]+))?#(\d+)(?:\s+\(([^\r\n]+)\))?[ \t\r]*$/gim
const GH_READY_OUTCOME_RE = /\bmarked\s+pull\s+request\s+(?:([A-Za-z0-9._-]+\/[A-Za-z0-9._-]+))?#(\d+)\s+as\s+(?:ready\s+for\s+review|"ready\s+for\s+review")/gi
const GH_READY_BANG_RE = /✓\s*Pull\s+request\s+(?:([A-Za-z0-9._-]+\/[A-Za-z0-9._-]+))?#(\d+)\s+is\s+marked\s+as\s+"ready\s+for\s+review"/gi

interface ParsedPullRequestURL {
  key: string
  url: string
  provider: PullRequestProvider
  host: string
  owner: string
  repo: string
  number: number
}

interface PullRequestSignal extends ParsedPullRequestURL {
  title?: string
  titlePriority: number
  state?: PullRequestState
  seq?: number
  updatedAt?: string
}

interface TrackedEntry {
  pr: TrackedPullRequest
  titlePriority: number
}

function record(value: unknown): Record<string, unknown> {
  return value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : {}
}

function stripTrailingURLPunctuation(raw: string): string {
  return raw.replace(/[.,;:!?)\]>'"`]+$/g, '')
}

function cleanSingleLine(value: string, maxLen = MAX_TITLE_LENGTH): string {
  const collapsed = value.replace(/\s+/g, ' ').trim()
  if (!collapsed) return ''
  if (collapsed.length <= maxLen) return collapsed
  return collapsed.slice(0, maxLen).trim()
}

function validOwnerOrRepoPath(value: string): boolean {
  if (!value || /\s/.test(value)) return false
  const parts = value.split('/')
  return parts.every(part => part.length > 0 && part !== '.' && part !== '..')
}

export function canonicalPullRequestKey(
  provider: PullRequestProvider,
  host: string,
  owner: string,
  repo: string,
  number: number,
): string {
  return `${provider}:${host.toLowerCase()}/${owner.toLowerCase()}/${repo.toLowerCase()}#${number}`
}

export function parsePullRequestURL(rawURL: string): ParsedPullRequestURL | null {
  if (typeof rawURL !== 'string') return null
  const cleaned = stripTrailingURLPunctuation(rawURL.trim())
  if (!cleaned || (!cleaned.startsWith('http://') && !cleaned.startsWith('https://'))) return null
  let parsed: URL
  try {
    parsed = new URL(cleaned)
  } catch {
    return null
  }
  if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return null
  const host = parsed.host.toLowerCase()
  if (!host) return null

  const path = parsed.pathname
  let match = path.match(GITLAB_MR_PATH)
  if (match) {
    const owner = match[1]
    const repo = match[2]
    const number = Number.parseInt(match[3], 10)
    if (!validOwnerOrRepoPath(owner) || !validOwnerOrRepoPath(repo) || !Number.isSafeInteger(number) || number <= 0) {
      return null
    }
    const provider: PullRequestProvider = 'gitlab'
    return {
      key: canonicalPullRequestKey(provider, host, owner, repo, number),
      url: `${parsed.protocol}//${host}/${owner}/${repo}/-/merge_requests/${number}`,
      provider,
      host,
      owner,
      repo,
      number,
    }
  }

  match = path.match(BITBUCKET_PR_PATH)
  if (match) {
    const owner = match[1]
    const repo = match[2]
    const number = Number.parseInt(match[3], 10)
    if (!validOwnerOrRepoPath(owner) || !validOwnerOrRepoPath(repo) || !Number.isSafeInteger(number) || number <= 0) {
      return null
    }
    const provider: PullRequestProvider = 'bitbucket'
    return {
      key: canonicalPullRequestKey(provider, host, owner, repo, number),
      url: `${parsed.protocol}//${host}/${owner}/${repo}/pull-requests/${number}`,
      provider,
      host,
      owner,
      repo,
      number,
    }
  }

  match = path.match(GITHUB_PULL_PATH)
  if (match) {
    const owner = match[1]
    const repo = match[2]
    const number = Number.parseInt(match[3], 10)
    if (!validOwnerOrRepoPath(owner) || !validOwnerOrRepoPath(repo) || !Number.isSafeInteger(number) || number <= 0) {
      return null
    }
    const provider: PullRequestProvider = 'github'
    return {
      key: canonicalPullRequestKey(provider, host, owner, repo, number),
      url: `${parsed.protocol}//${host}/${owner}/${repo}/pull/${number}`,
      provider,
      host,
      owner,
      repo,
      number,
    }
  }

  return null
}

export function formatPullRequestNumber(pr: Pick<TrackedPullRequest, 'provider' | 'number'>): string {
  return pr.provider === 'gitlab' ? `!${pr.number}` : `#${pr.number}`
}

export function pullRequestStateLabel(state?: PullRequestState): string | undefined {
  switch (state) {
    case 'open': return 'Open'
    case 'draft': return 'Draft'
    case 'merged': return 'Merged'
    case 'closed': return 'Closed'
    default: return undefined
  }
}

export function openPullRequestExternal(pr: Pick<TrackedPullRequest, 'url'>): void {
  if (typeof window === 'undefined' || !/^https?:\/\//i.test(pr.url)) return
  window.open(pr.url, '_blank', 'noopener,noreferrer')
}

function normalizeState(raw: unknown): PullRequestState | undefined {
  if (typeof raw !== 'string') return undefined
  const lower = raw.trim().toLowerCase()
  if (lower === 'open' || lower === 'opened') return 'open'
  if (lower === 'draft') return 'draft'
  if (lower === 'merged') return 'merged'
  if (lower === 'closed') return 'closed'
  return undefined
}

function cleanMarkdownPRTitle(rawLabel: string, pr: ParsedPullRequestURL): string | undefined {
  let label = cleanSingleLine(rawLabel)
  if (!label) return undefined
  label = label.replace(/^[`]+|[`]+$/g, '').trim()
  if (!label) return undefined
  const lower = label.toLowerCase()
  if (lower.startsWith('http://') || lower.startsWith('https://')) return undefined
  if (GENERIC_LINK_LABELS.has(lower)) return undefined
  if (/^[#!]?\d+$/.test(label)) return undefined
  if (/^(?:pr|mr|pull request|merge request)\s*[#!]?\d+$/i.test(label)) return undefined
  if (/^[^/\s]+\/[^/\s]+[#!]?\d+$/.test(label)) return undefined
  if (lower === `${pr.owner.toLowerCase()}/${pr.repo.toLowerCase()}`) return undefined
  return label
}

function normalizePersistedPR(raw: unknown): TrackedPullRequest | null {
  const obj = record(raw)
  const rawURL = typeof obj.url === 'string' ? obj.url : ''
  const parsed = parsePullRequestURL(rawURL)
  if (!parsed) return null
  const title = typeof obj.title === 'string' ? cleanSingleLine(obj.title) : ''
  const state = normalizeState(obj.state)
  const lastSeenSeq = typeof obj.lastSeenSeq === 'number' && Number.isFinite(obj.lastSeenSeq) && obj.lastSeenSeq > 0
    ? Math.trunc(obj.lastSeenSeq)
    : undefined
  const updatedAt = typeof obj.updatedAt === 'string' && obj.updatedAt.trim() ? obj.updatedAt.trim() : undefined
  return {
    ...parsed,
    ...(title ? { title } : {}),
    ...(state ? { state } : {}),
    ...(lastSeenSeq ? { lastSeenSeq } : {}),
    ...(updatedAt ? { updatedAt } : {}),
  }
}

export function pullRequestsFromSession(session?: Pick<Session, 'settings'> | null): TrackedPullRequest[] {
  const rawList = session?.settings?.pullRequests
  if (!Array.isArray(rawList)) return []
  const map = new Map<string, TrackedEntry>()
  for (const raw of rawList) {
    const pr = normalizePersistedPR(raw)
    if (!pr) continue
    applySignal(map, {
      ...pr,
      titlePriority: pr.title ? TITLE_PRIORITY_STRUCTURED : TITLE_PRIORITY_NONE,
      seq: pr.lastSeenSeq,
    }, false)
  }
  return sortAndCap(map)
}

function applySignal(map: Map<string, TrackedEntry>, signal: PullRequestSignal, onlyExisting: boolean): void {
  const existing = map.get(signal.key)
  if (!existing && onlyExisting) return
  if (!existing) {
    map.set(signal.key, {
      pr: {
        key: signal.key,
        url: signal.url,
        provider: signal.provider,
        host: signal.host,
        owner: signal.owner,
        repo: signal.repo,
        number: signal.number,
        ...(signal.title ? { title: signal.title } : {}),
        ...(signal.state ? { state: signal.state } : {}),
        ...(signal.seq && signal.seq > 0 ? { lastSeenSeq: signal.seq } : {}),
        ...(signal.updatedAt ? { updatedAt: signal.updatedAt } : {}),
      },
      titlePriority: signal.title ? signal.titlePriority : TITLE_PRIORITY_NONE,
    })
    return
  }

  const next: TrackedPullRequest = {
    ...existing.pr,
    url: signal.url || existing.pr.url,
  }
  let nextPriority = existing.titlePriority
  if (signal.title && signal.titlePriority >= existing.titlePriority) {
    next.title = signal.title
    nextPriority = signal.titlePriority
  }
  if (signal.state) {
    next.state = signal.state
  }
  if (signal.seq && signal.seq > (existing.pr.lastSeenSeq ?? 0)) {
    next.lastSeenSeq = signal.seq
  }
  if (signal.updatedAt && (!existing.pr.updatedAt || compareTimestamps(signal.updatedAt, existing.pr.updatedAt) >= 0)) {
    next.updatedAt = signal.updatedAt
  }
  map.set(signal.key, { pr: next, titlePriority: nextPriority })
}

function sortAndCap(map: Map<string, TrackedEntry>): TrackedPullRequest[] {
  const sorted = [...map.values()].map(entry => entry.pr).sort((a, b) => {
    const seqDiff = (b.lastSeenSeq ?? 0) - (a.lastSeenSeq ?? 0)
    if (seqDiff !== 0) return seqDiff
    const timeDiff = compareTimestampsDesc(a.updatedAt, b.updatedAt)
    if (timeDiff !== 0) return timeDiff
    const numDiff = b.number - a.number
    if (numDiff !== 0) return numDiff
    return a.key.localeCompare(b.key)
  })
  return sorted.slice(0, MAX_TRACKED_PULL_REQUESTS)
}

function extractTextSignals(
  text: string,
  seq: number | undefined,
  updatedAt: string | undefined,
): PullRequestSignal[] {
  if (!text) return []
  const out: PullRequestSignal[] = []
  MARKDOWN_LINK_RE.lastIndex = 0
  let match: RegExpExecArray | null
  while ((match = MARKDOWN_LINK_RE.exec(text)) !== null) {
    const parsed = parsePullRequestURL(match[2])
    if (!parsed) continue
    const title = cleanMarkdownPRTitle(match[1], parsed)
    out.push({
      ...parsed,
      ...(title ? { title } : {}),
      titlePriority: title ? TITLE_PRIORITY_LINK : TITLE_PRIORITY_NONE,
      seq,
      updatedAt,
    })
  }
  BARE_URL_RE.lastIndex = 0
  while ((match = BARE_URL_RE.exec(text)) !== null) {
    const parsed = parsePullRequestURL(match[0])
    if (!parsed) continue
    out.push({
      ...parsed,
      titlePriority: TITLE_PRIORITY_NONE,
      seq,
      updatedAt,
    })
  }
  return out
}

function extractCommandString(args: unknown): string {
  if (typeof args === 'string') {
    const trimmed = args.trim()
    if (!trimmed) return ''
    if (trimmed.startsWith('{') || trimmed.startsWith('[')) {
      try {
        return extractCommandString(JSON.parse(trimmed))
      } catch {
        return trimmed
      }
    }
    return trimmed
  }
  if (args && typeof args === 'object' && !Array.isArray(args)) {
    const obj = args as Record<string, unknown>
    for (const key of ['CommandLine', 'command', 'cmd']) {
      const val = obj[key]
      if (typeof val === 'string' && val.trim()) return val.trim()
      if (Array.isArray(val)) {
        const parts = val.filter((entry): entry is string => typeof entry === 'string')
        if (parts.length) return parts.join(' ').trim()
      }
    }
    for (const nestedKey of ['arguments', 'Arguments']) {
      if (nestedKey in obj) {
        const nested = extractCommandString(obj[nestedKey])
        if (nested) return nested
      }
    }
  }
  return ''
}

function argsText(args: unknown): string {
  if (typeof args === 'string') return args
  if (args === undefined || args === null) return ''
  try {
    return JSON.stringify(args)
  } catch {
    return String(args)
  }
}

function isBulkListToolCall(toolName: string, command: string): boolean {
  const lowerTool = toolName.trim().toLowerCase()
  if (lowerTool.endsWith('list_pull_requests') || lowerTool.endsWith('list_pullrequests')) {
    return true
  }
  return /\bgh\s+pr\s+list\b/i.test(command)
}

function tokenizeShellWords(command: string): string[] {
  const tokens: string[] = []
  let i = 0
  while (i < command.length) {
    while (i < command.length && /\s/.test(command[i])) i++
    if (i >= command.length) break
    let quote: '"' | "'" | '' = ''
    let token = ''
    while (i < command.length) {
      const ch = command[i]
      if (quote) {
        if (ch === '\\' && quote === '"' && i + 1 < command.length) {
          token += command[i + 1]
          i += 2
          continue
        }
        if (ch === quote) {
          quote = ''
          i++
          continue
        }
        token += ch
        i++
        continue
      }
      if (ch === '"' || ch === "'") {
        quote = ch
        i++
        continue
      }
      if (ch === '\\' && i + 1 < command.length) {
        token += command[i + 1]
        i += 2
        continue
      }
      if (/\s/.test(ch)) break
      token += ch
      i++
    }
    if (token) tokens.push(token)
  }
  return tokens
}

function parseGhPrCreateArgs(command: string): { title?: string; draft: boolean } | null {
  if (!/\bgh\s+pr\s+create\b/i.test(command)) return null
  const tokens = tokenizeShellWords(command)
  let title: string | undefined
  let draft = false
  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i]
    if (tok === '--draft' || tok === '-d') {
      draft = true
      continue
    }
    if ((tok === '--title' || tok === '-t') && i + 1 < tokens.length) {
      const cleaned = cleanSingleLine(tokens[i + 1])
      if (cleaned) title = cleaned
      i++
      continue
    }
    if (tok.startsWith('--title=')) {
      const cleaned = cleanSingleLine(tok.slice('--title='.length))
      if (cleaned) title = cleaned
      continue
    }
    if (tok.startsWith('-t=')) {
      const cleaned = cleanSingleLine(tok.slice('-t='.length))
      if (cleaned) title = cleaned
    }
  }
  return { ...(title ? { title } : {}), draft }
}

function stateFromJSONObject(obj: Record<string, unknown>): PullRequestState | undefined {
  if (obj.merged === true) return 'merged'
  if (typeof obj.mergedAt === 'string' && obj.mergedAt.trim()) return 'merged'
  if (typeof obj.merged_at === 'string' && obj.merged_at.trim()) return 'merged'
  const isDraft = obj.draft === true || obj.isDraft === true
  const rawState = normalizeState(obj.state)
  if (rawState === 'merged') return 'merged'
  if (rawState === 'closed') return 'closed'
  if (rawState === 'draft') return 'draft'
  if (rawState === 'open') return isDraft ? 'draft' : 'open'
  if (isDraft) return 'draft'
  return undefined
}

function urlFromJSONObject(obj: Record<string, unknown>): ParsedPullRequestURL | null {
  for (const key of ['html_url', 'htmlURL', 'web_url', 'webUrl', 'url']) {
    const val = obj[key]
    if (typeof val === 'string') {
      const parsed = parsePullRequestURL(val)
      if (parsed) return parsed
    }
  }
  const links = record(obj.links)
  const html = record(links.html)
  if (typeof html.href === 'string') {
    const parsed = parsePullRequestURL(html.href)
    if (parsed) return parsed
  }
  return null
}

function collectJSONSignals(
  value: unknown,
  depth: number,
  seq: number | undefined,
  updatedAt: string | undefined,
  out: PullRequestSignal[],
): void {
  if (depth > MAX_JSON_DEPTH || value === null || value === undefined) return
  if (Array.isArray(value)) {
    for (const entry of value) {
      if (entry && typeof entry === 'object' && !Array.isArray(entry)) {
        const obj = entry as Record<string, unknown>
        if (obj.type === 'text' && typeof obj.text === 'string') {
          extractJSONFromText(obj.text, seq, updatedAt, out)
          continue
        }
      }
      collectJSONSignals(entry, depth + 1, seq, updatedAt, out)
    }
    return
  }
  if (typeof value !== 'object') return
  const obj = value as Record<string, unknown>
  const parsedURL = urlFromJSONObject(obj)
  if (parsedURL) {
    const title = typeof obj.title === 'string' ? cleanSingleLine(obj.title) : ''
    const state = stateFromJSONObject(obj)
    out.push({
      ...parsedURL,
      ...(title ? { title } : {}),
      titlePriority: title ? TITLE_PRIORITY_STRUCTURED : TITLE_PRIORITY_NONE,
      ...(state ? { state } : {}),
      seq,
      updatedAt,
    })
    return
  }
  for (const nested of Object.values(obj)) {
    if (nested && (typeof nested === 'object' || Array.isArray(nested))) {
      collectJSONSignals(nested, depth + 1, seq, updatedAt, out)
    }
  }
}

function extractJSONFromText(
  text: string,
  seq: number | undefined,
  updatedAt: string | undefined,
  out: PullRequestSignal[],
): void {
  const trimmed = text.trim()
  if (!trimmed) return
  if (trimmed.startsWith('{') || trimmed.startsWith('[')) {
    try {
      collectJSONSignals(JSON.parse(trimmed), 0, seq, updatedAt, out)
      return
    } catch {
      // Fall through to fenced/embedded JSON scanning.
    }
  }
  const fenceRe = /```(?:json)?\s*([\s\S]*?)```/gi
  let match: RegExpExecArray | null
  while ((match = fenceRe.exec(trimmed)) !== null) {
    const block = match[1].trim()
    if (!block.startsWith('{') && !block.startsWith('[')) continue
    try {
      collectJSONSignals(JSON.parse(block), 0, seq, updatedAt, out)
    } catch {
      // Ignore non-JSON fenced blocks.
    }
  }
}

function unwrapMCPTextContent(raw: string): string {
  const trimmed = raw.trim()
  if (!trimmed.startsWith('[')) return raw
  try {
    const parsed = JSON.parse(trimmed)
    if (!Array.isArray(parsed)) return raw
    const texts: string[] = []
    for (const entry of parsed) {
      if (entry && typeof entry === 'object' && (entry as Record<string, unknown>).type === 'text') {
        const text = (entry as Record<string, unknown>).text
        if (typeof text === 'string') texts.push(text)
      }
    }
    return texts.length ? texts.join('\n') : raw
  } catch {
    return raw
  }
}

function extractGhPrViewPlainText(
  text: string,
  seq: number | undefined,
  updatedAt: string | undefined,
): PullRequestSignal | null {
  let rawURL = ''
  let title = ''
  let rawState = ''
  let draftFlag = false
  for (const line of text.split(/\r?\n/)) {
    const sepMatch = line.match(/^([a-zA-Z_-]+):\s*(.+)$/)
    if (!sepMatch) continue
    const key = sepMatch[1].toLowerCase()
    const val = sepMatch[2].trim()
    if (key === 'url' && !rawURL) rawURL = val
    else if (key === 'title' && !title) title = cleanSingleLine(val)
    else if (key === 'state' && !rawState) rawState = val
    else if (key === 'draft') draftFlag = val.toLowerCase() === 'true'
  }
  const parsed = parsePullRequestURL(rawURL)
  if (!parsed) return null
  let state = normalizeState(rawState)
  if (state === 'open' && draftFlag) state = 'draft'
  else if (!state && draftFlag) state = 'draft'
  if (!title && !state) return null
  return {
    ...parsed,
    ...(title ? { title } : {}),
    titlePriority: title ? TITLE_PRIORITY_STRUCTURED : TITLE_PRIORITY_NONE,
    ...(state ? { state } : {}),
    seq,
    updatedAt,
  }
}

function resolveTrackedByRef(
  map: Map<string, TrackedEntry>,
  ownerRepo: string | undefined,
  prNumber: number,
  candidateURLs: readonly ParsedPullRequestURL[],
): ParsedPullRequestURL | null {
  const cleanRepo = ownerRepo?.trim().toLowerCase()
  for (const cand of candidateURLs) {
    if (cand.number !== prNumber) continue
    if (!cleanRepo || `${cand.owner.toLowerCase()}/${cand.repo.toLowerCase()}` === cleanRepo) {
      return cand
    }
  }
  if (cleanRepo) {
    const matches = [...map.values()].filter(entry =>
      entry.pr.number === prNumber &&
      `${entry.pr.owner.toLowerCase()}/${entry.pr.repo.toLowerCase()}` === cleanRepo,
    )
    if (matches.length === 1) return matches[0].pr
    return null
  }
  const matches = [...map.values()].filter(entry => entry.pr.number === prNumber)
  if (matches.length === 1) return matches[0].pr
  return null
}

function extractGhMutationSignals(
  map: Map<string, TrackedEntry>,
  command: string,
  content: string,
  seq: number | undefined,
  updatedAt: string | undefined,
): PullRequestSignal[] {
  const out: PullRequestSignal[] = []
  const candidateURLs: ParsedPullRequestURL[] = []
  const seenKeys = new Set<string>()
  for (const source of [command, content]) {
    BARE_URL_RE.lastIndex = 0
    let match: RegExpExecArray | null
    while ((match = BARE_URL_RE.exec(source)) !== null) {
      const parsed = parsePullRequestURL(match[0])
      if (parsed && !seenKeys.has(parsed.key)) {
        seenKeys.add(parsed.key)
        candidateURLs.push(parsed)
      }
    }
  }

  GH_MUTATION_OUTCOME_RE.lastIndex = 0
  let match: RegExpExecArray | null
  while ((match = GH_MUTATION_OUTCOME_RE.exec(content)) !== null) {
    const verb = match[1].toLowerCase()
    const state: PullRequestState = verb === 'merged' ? 'merged' : verb === 'closed' ? 'closed' : 'open'
    const ownerRepo = match[2]
    const prNumber = Number.parseInt(match[3], 10)
    const rawTitle = match[4] ? cleanSingleLine(match[4]) : ''
    const target = resolveTrackedByRef(map, ownerRepo, prNumber, candidateURLs)
    if (!target) continue
    out.push({
      ...target,
      ...(rawTitle ? { title: rawTitle } : {}),
      titlePriority: rawTitle ? TITLE_PRIORITY_STRUCTURED : TITLE_PRIORITY_NONE,
      state,
      seq,
      updatedAt,
    })
  }

  for (const readyRe of [GH_READY_OUTCOME_RE, GH_READY_BANG_RE]) {
    readyRe.lastIndex = 0
    while ((match = readyRe.exec(content)) !== null) {
      const ownerRepo = match[1]
      const prNumber = Number.parseInt(match[2], 10)
      const target = resolveTrackedByRef(map, ownerRepo, prNumber, candidateURLs)
      if (!target) continue
      out.push({
        ...target,
        titlePriority: TITLE_PRIORITY_NONE,
        state: 'open',
        seq,
        updatedAt,
      })
    }
  }

  if (out.length === 0 && command) {
    const cmdMatch = command.match(/\bgh\s+pr\s+(merge|close|reopen|ready)\b([^;&|\n]*)/i)
    if (cmdMatch) {
      const verb = cmdMatch[1].toLowerCase()
      const rest = cmdMatch[2]
      const isAutoMerge = verb === 'merge' && /\bauto-merge\b|--auto\b/i.test(`${command}\n${content}`)
      if (!isAutoMerge && !/\b(?:error|failed|aborted|cannot|could not|denied)\b/i.test(content)) {
        const state: PullRequestState = verb === 'merge' ? 'merged' : verb === 'close' ? 'closed' : 'open'
        const target = candidateURLs.length === 1
          ? candidateURLs[0]
          : (() => {
              const numMatch = rest.match(/^\s+(?:#)?(\d+)(?:\s|$)/)
              if (!numMatch) return null
              const num = Number.parseInt(numMatch[1], 10)
              return resolveTrackedByRef(map, undefined, num, candidateURLs)
            })()
        if (target) {
          out.push({
            ...target,
            titlePriority: TITLE_PRIORITY_NONE,
            state,
            seq,
            updatedAt,
          })
        }
      }
    }
  }

  return out
}

function processToolCall(
  map: Map<string, TrackedEntry>,
  toolName: string,
  args: unknown,
  rawContent: string,
  completed: boolean,
  failed: boolean,
  seq: number | undefined,
  updatedAt: string | undefined,
): void {
  const command = extractCommandString(args)
  const content = unwrapMCPTextContent(rawContent)
  const signals: PullRequestSignal[] = []

  if (!failed) {
    extractJSONFromText(content, seq, updatedAt, signals)
    const viewSignal = extractGhPrViewPlainText(content, seq, updatedAt)
    if (viewSignal) signals.push(viewSignal)

    if (completed) {
      const createInfo = parseGhPrCreateArgs(command)
      if (createInfo) {
        const createdURLs: ParsedPullRequestURL[] = []
        const seen = new Set<string>()
        BARE_URL_RE.lastIndex = 0
        let m: RegExpExecArray | null
        while ((m = BARE_URL_RE.exec(content)) !== null) {
          const parsed = parsePullRequestURL(m[0])
          if (parsed && !seen.has(parsed.key)) {
            seen.add(parsed.key)
            createdURLs.push(parsed)
          }
        }
        if (createdURLs.length > 0) {
          const created = createdURLs[createdURLs.length - 1]
          signals.push({
            ...created,
            ...(createInfo.title ? { title: createInfo.title } : {}),
            titlePriority: createInfo.title ? TITLE_PRIORITY_STRUCTURED : TITLE_PRIORITY_NONE,
            state: createInfo.draft ? 'draft' : 'open',
            seq,
            updatedAt,
          })
        }
      }
      signals.push(...extractGhMutationSignals(map, command, content, seq, updatedAt))
    }
  }

  if (!failed) {
    signals.push(...extractTextSignals(argsText(args), seq, updatedAt))
    signals.push(...extractTextSignals(content, seq, updatedAt))
  } else {
    signals.push(...extractTextSignals(argsText(args), seq, updatedAt))
  }

  if (!signals.length) return
  const distinctKeys = new Set(signals.map(s => s.key))
  const onlyExisting = isBulkListToolCall(toolName, command) && distinctKeys.size > BULK_LIST_THRESHOLD
  for (const sig of signals) {
    applySignal(map, sig, onlyExisting)
  }
}

export function extractPullRequestsFromItems(
  items: Iterable<Pick<Item, 'seq' | 'type' | 'status' | 'content' | 'data' | 'updatedAt' | 'createdAt'>>,
  base: readonly TrackedPullRequest[] = [],
): TrackedPullRequest[] {
  const map = new Map<string, TrackedEntry>()
  for (const pr of base) {
    const normalized = normalizePersistedPR(pr)
    if (!normalized) continue
    applySignal(map, {
      ...normalized,
      titlePriority: normalized.title ? TITLE_PRIORITY_STRUCTURED : TITLE_PRIORITY_NONE,
      seq: normalized.lastSeenSeq,
    }, false)
  }

  const ordered = Array.from(items).sort((a, b) => (a.seq || 0) - (b.seq || 0))
  for (const item of ordered) {
    if (!item) continue
    const seq = item.seq > 0 ? item.seq : undefined
    const updatedAt = item.updatedAt || item.createdAt || undefined
    const data = record(item.data)

    if (item.type === 'user_message' || item.type === 'agent_message') {
      const content = typeof item.content === 'string' ? item.content : ''
      for (const sig of extractTextSignals(content, seq, updatedAt)) {
        applySignal(map, sig, false)
      }
      continue
    }

    if (item.type === 'tool_call') {
      const failed = item.status === 'failed' || data.error === true
      const completed = item.status === 'completed'
      const toolName = typeof data.name === 'string' ? data.name : ''
      const content = typeof item.content === 'string' ? item.content : ''
      processToolCall(map, toolName, data.arguments, content, completed, failed, seq, updatedAt)
      continue
    }

    if (item.type === 'subagent') {
      const prompt = typeof data.prompt === 'string' ? data.prompt : ''
      for (const sig of extractTextSignals(prompt, seq, updatedAt)) {
        applySignal(map, sig, false)
      }
      const steps = Array.isArray(data.steps) ? data.steps : []
      for (const rawStep of steps) {
        const step = record(rawStep)
        const kind = typeof step.kind === 'string' ? step.kind : ''
        if (kind === 'tool') {
          const stepFailed = step.failed === true || step.status === 'failed'
          const stepCompleted = step.status === 'completed' || (!stepFailed && typeof step.result === 'string' && step.result.length > 0)
          const stepName = typeof step.name === 'string' ? step.name : ''
          const stepResult = typeof step.result === 'string' ? step.result : ''
          processToolCall(map, stepName, step.args, stepResult, stepCompleted, stepFailed, seq, updatedAt)
        } else {
          const text = typeof step.text === 'string' ? step.text : (typeof step.content === 'string' ? step.content : '')
          for (const sig of extractTextSignals(text, seq, updatedAt)) {
            applySignal(map, sig, false)
          }
        }
      }
      const finalText = typeof data.final === 'string' && data.final
        ? data.final
        : (typeof item.content === 'string' ? item.content : '')
      for (const sig of extractTextSignals(finalText, seq, updatedAt)) {
        applySignal(map, sig, false)
      }
    }
  }

  return sortAndCap(map)
}

export function pullRequestsOf(state: ChatState): TrackedPullRequest[] {
  const seeded = pullRequestsFromSession(state.session)
  return extractPullRequestsFromItems(state.items.values(), seeded)
}
