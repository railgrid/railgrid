// The add-on's own addresses, below the page the console gives it:
//
//	(nothing)        the edges of the workspace
//	connect          connect a new edge
//	<kind>/<name>    one edge

import type { EdgeKind } from './types'

export type Route =
  | { page: 'list' }
  | { page: 'connect' }
  | { page: 'edge'; kind: EdgeKind; name: string }
  | { page: 'unknown' }

export function parseRoute(subPath: string): Route {
  const parts = subPath.split('/').filter(Boolean)
  if (parts.length === 0) return { page: 'list' }
  if (parts.length === 1 && parts[0] === 'connect') return { page: 'connect' }
  if (parts.length === 2 && (parts[0] === 'kubernetes' || parts[0] === 'server')) {
    let name: string
    try {
      name = decodeURIComponent(parts[1])
    } catch {
      return { page: 'unknown' }
    }
    return { page: 'edge', kind: parts[0], name }
  }
  return { page: 'unknown' }
}

export function edgePath(kind: EdgeKind, name: string): string {
  return `${kind}/${encodeURIComponent(name)}`
}
