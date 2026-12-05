// routeHref is a route as a real address (open in a new tab, copy the link):
// the console's page for the add-on followed by the route's subPath. v1's
// hashFor played this part.

import type { ApiClient } from '../api'
import { pathFor, type Route } from '../routes'

export function routeHref(api: ApiClient | null | undefined, route: Route): string {
  const base = (api?.ctx.basePath ?? '').replace(/\/+$/, '')
  return `${base}/${pathFor(route)}`
}

// isDeleting is an object kcp is deleting (v1's store tracked this itself).
export function isDeleting(item: { metadata: { deletionTimestamp?: string } } | null | undefined): boolean {
  return !!item?.metadata.deletionTimestamp
}
