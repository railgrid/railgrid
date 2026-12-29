// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// Shared Pull Request / Merge Request URL parsing and display helpers.
// Authoritative extraction, persistence, live status enrichment, and dismissal
// live on the server (pkg/addons/agents/engine/pull_requests.go).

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
  source?: string
  dismissible?: boolean
  lastSeenSeq?: number
  updatedAt?: string
}

const GITHUB_PULL_PATH = /^\/([^/]+)\/([^/]+)\/pull\/(\d+)(?:\/(?:files|commits|checks|changes|diff|conversation|conflicts)(?:\/.*)?)?\/?$/
const GITLAB_MR_PATH = /^\/(.+)\/([^/]+)\/-\/merge_requests\/(\d+)(?:\/(?:diffs|commits|pipelines|reports|builds|edit)(?:\/.*)?)?\/?$/
const BITBUCKET_PR_PATH = /^\/([^/]+)\/([^/]+)\/pull-requests\/(\d+)(?:\/(?:diff|commits|overview|activity|tasks)(?:\/.*)?)?\/?$/

const IGNORED_PR_HOSTS = new Set(['example.com', 'example.org', 'example.net', 'example', 'invalid', 'test'])
const IGNORED_PR_HOST_SUFFIXES = ['.example.com', '.example.org', '.example.net', '.example', '.invalid', '.test']

interface ParsedPullRequestURL {
  key: string
  url: string
  provider: PullRequestProvider
  host: string
  owner: string
  repo: string
  number: number
}

function stripTrailingURLPunctuation(raw: string): string {
  return raw.replace(/[.,;:!?)\]>'"`]+$/g, '')
}

function validOwnerOrRepoPath(value: string): boolean {
  if (!value || /\s/.test(value)) return false
  const parts = value.split('/')
  return parts.every(part => part.length > 0 && part !== '.' && part !== '..')
}

function isIgnoredPRHost(hostname: string): boolean {
  const host = hostname.trim().toLowerCase().replace(/\.+$/, '')
  if (!host) return true
  if (IGNORED_PR_HOSTS.has(host)) return true
  return IGNORED_PR_HOST_SUFFIXES.some(suffix => host.endsWith(suffix))
}

function canonicalPullRequestKey(
  provider: PullRequestProvider,
  host: string,
  owner: string,
  repo: string,
  number: number,
): string {
  return `${provider}:${host.toLowerCase()}/${owner.toLowerCase()}/${repo.toLowerCase()}#${number}`
}

export function parsePullRequestURL(rawURL: string): ParsedPullRequestURL | null {
  if (typeof rawURL !== 'string' || rawURL.includes('\\')) return null
  const cleaned = stripTrailingURLPunctuation(rawURL.trim())
  if (!cleaned || (!cleaned.startsWith('http://') && !cleaned.startsWith('https://'))) return null
  let parsed: URL
  try {
    parsed = new URL(cleaned)
  } catch {
    return null
  }
  if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return null
  if (isIgnoredPRHost(parsed.hostname)) return null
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
