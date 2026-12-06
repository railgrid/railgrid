// What the management pages share about their lists: the count in the page
// heading, matched by the same search the table applies.
import { filterTableRows } from '@/portalkit/table'

// matchingCount is how many rows the table's search keeps for the query.
export function matchingCount(rows: Array<Record<string, unknown>>, query: string, searchKeys: string[]): number {
  return query.trim() ? filterTableRows(rows, query, searchKeys, {}).length : rows.length
}

// countLabel is "3 users", or "1 of 3 users" while a search narrows them, and
// '' until the list has been read.
export function countLabel(shown: number, total: number, noun: { one: string; other: string }, loaded: boolean): string {
  if (!loaded) return ''
  const word = total === 1 ? noun.one : noun.other
  return shown === total ? `${total} ${word}` : `${shown} of ${total} ${word}`
}

// queryParam reads a search passed in the URL (?q=…).
export function queryParam(value: unknown): string {
  const first = Array.isArray(value) ? value[0] : value
  return typeof first === 'string' ? first : ''
}
