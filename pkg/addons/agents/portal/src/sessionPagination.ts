import type { ApiClient } from './api'
import type { Session } from './types'

export function isSideQuestionSession(session?: Pick<Session, 'settings'> | null): boolean {
  return session?.settings?.kind === 'side-question'
}

export function isHiddenSession(session?: Pick<Session, 'settings'> | null): boolean {
  return session?.settings?.hidden === true
}

export function isSubagentSession(session?: Pick<Session, 'settings'> | null): boolean {
  return session?.settings?.kind === 'subagent'
}

export function isHiddenChildSession(session?: Pick<Session, 'settings'> | null): boolean {
  return isSideQuestionSession(session) || isSubagentSession(session)
}

export interface PaginatedSessionsResult {
  items: Session[]
  primaryCount: number
  hasMore: boolean
}

export interface PaginatedSessionsOptions {
  archived?: boolean
  targetPrimaryCount: number
  pageSize?: number
  maxPages?: number
  shouldContinue?: () => boolean
}

const DEFAULT_MAX_PAGES = 10

/**
 * Fetches session pages via `continue` cursor until `targetPrimaryCount` non-side-question
 * sessions have been gathered, there are no more pages, or the safety page cap is reached.
 * Side-question sessions remain included in `items` for launcher history and cascade actions.
 * `shouldContinue` is consulted before each page after the first.
 */
export async function listSessionsWithTargetCount(
  api: Pick<ApiClient, 'sessions'>,
  agent: string,
  opts: PaginatedSessionsOptions,
): Promise<PaginatedSessionsResult> {
  const targetPrimaryCount = Math.max(1, opts.targetPrimaryCount)
  const pageSize = Math.max(1, opts.pageSize ?? targetPrimaryCount)
  const maxPages = Math.max(1, opts.maxPages ?? DEFAULT_MAX_PAGES)
  const items: Session[] = []
  const seen = new Set<string>()
  let primaryCount = 0
  let cursor = ''
  let pages = 0

  while (pages < maxPages) {
    // shouldContinue gates further pages only: the first page is what the
    // caller asked for. A caller may start a load during component setup,
    // before it is mounted, when its own "still current" check is still false.
    if (pages > 0 && opts.shouldContinue && !opts.shouldContinue()) break
    pages += 1
    const page = await api.sessions(agent, {
      ...(opts.archived ? { archived: true } : {}),
      limit: pageSize,
      ...(cursor ? { continue: cursor } : {}),
    })
    for (const session of page?.items ?? []) {
      if (!session?.id || seen.has(session.id)) continue
      seen.add(session.id)
      items.push(session)
      if (!isHiddenChildSession(session) && !isHiddenSession(session)) primaryCount += 1
    }
    const nextCursor = typeof page?.continue === 'string' ? page.continue.trim() : ''
    if (primaryCount >= targetPrimaryCount) {
      return { items, primaryCount, hasMore: Boolean(nextCursor) }
    }
    if (!nextCursor || nextCursor === cursor) {
      return { items, primaryCount, hasMore: false }
    }
    cursor = nextCursor
  }

  return { items, primaryCount, hasMore: Boolean(cursor) }
}
