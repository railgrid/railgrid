import type { AddonResourceRoutes } from './addonResourceRoutes'
import { resourceRouteName } from './pageContext'
import { isObjectUID } from '../agentkit/resourceCitations'
import type { ObjectIdentityState } from '../portalkit/kube'

export interface ExpectedObject {
  key: string
  addon: string
  group: string
  version: string
  resource: string
  name: string
  uid: string
  label: string
}

export interface ExpectedObjectNotice {
  tone: 'warning' | 'error'
  title: string
  message: string
}

function singular(resource: string): string {
  if (resource.endsWith('ies')) return `${resource.slice(0, -3)}y`
  if (resource.endsWith('sses')) return resource.slice(0, -2)
  if (resource.endsWith('s')) return resource.slice(0, -1)
  return resource
}

/**
 * Resolve the expected object from the host's route catalog and current add-on
 * page subPath + `?expectedUID=`. Derived solely from the host catalog and
 * router so an add-on bundle cannot forge or suppress destination checks.
 */
export function expectedObjectForAddonPage(
  addon: string,
  subPath: string,
  expectedUIDQuery: unknown,
  catalog: readonly AddonResourceRoutes[],
): ExpectedObject | null {
  if (!addon || !subPath || !isObjectUID(expectedUIDQuery)) return null
  const entry = catalog.find(candidate => candidate.addon === addon)
  if (!entry) return null
  const path = subPath.split(/[?#]/, 1)[0].replace(/^\/+|\/+$/g, '')
  if (!path) return null
  for (const route of entry.routes) {
    const template = route.pathTemplate?.trim() || `${route.resource}/{name}`
    const name = resourceRouteName(template, path)
    if (name === null) continue
    return {
      key: JSON.stringify([addon, path, expectedUIDQuery]),
      addon,
      group: route.group || entry.group,
      version: route.version || entry.version,
      resource: route.resource,
      name,
      uid: expectedUIDQuery,
      label: singular(route.resource),
    }
  }
  return null
}

/** User-facing notice when the destination object no longer matches expectedUID. */
export function expectedObjectNotice(
  object: Pick<ExpectedObject, 'label' | 'name'>,
  state: ObjectIdentityState,
): ExpectedObjectNotice | null {
  const { label, name } = object
  switch (state) {
    case 'replaced':
      return {
        tone: 'warning',
        title: `This ${label} was replaced`,
        message: `The ${label} named ${name} that this link pointed to was deleted. You are viewing a different ${label} that now has the same name.`,
      }
    case 'missing':
      return {
        tone: 'warning',
        title: `${name} no longer exists`,
        message: `The ${label} this link pointed to was deleted.`,
      }
    case 'forbidden':
      return {
        tone: 'error',
        title: `You can’t view ${name}`,
        message: `You don’t have access to the ${label} this link points to.`,
      }
    default:
      return null
  }
}
