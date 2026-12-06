// The resource routes of a workspace's add-ons: which add-on page shows one
// object of a resource (Addon spec.ui.resourceRoutes). An assistant's reply
// that cites an object it read links to that page
// (agentkit/resourceCitations.ts). The host hands the add-ons' bundles this
// catalog through their context; it is the add-ons the workspace has bound
// with pages, read from the catalog the console has already loaded, so
// showing a transcript reads nothing more.

import type { AddonRow } from '../lib/extensionsApi'

export interface AddonResourceRoute {
  // resource is the plural resource name in the add-on's API.
  resource: string
  // pathTemplate is the page below the add-on's own, with {name} for the
  // object's name. Empty is "<resource>/{name}".
  pathTemplate?: string
}

export interface AddonResourceRoutes {
  // addon is the add-on's name; displayName how the catalog shows it.
  addon: string
  displayName: string
  // group and version are the API the routes' resources are in: the one the
  // add-on serves its pages in.
  group: string
  version: string
  routes: AddonResourceRoute[]
}

// resourceRouteCatalog is the catalog of add-ons with pages, in the order
// given, leaving out those that declare no routes.
export function resourceRouteCatalog(rows: readonly Pick<AddonRow, 'name' | 'displayName' | 'bound' | 'hasUI' | 'api' | 'resourceRoutes'>[]): AddonResourceRoutes[] {
  const out: AddonResourceRoutes[] = []
  for (const row of rows) {
    if (!row.bound || !row.hasUI || !row.api?.group || !row.resourceRoutes?.length) continue
    out.push({
      addon: row.name,
      displayName: row.displayName || row.name,
      group: row.api.group,
      version: row.api.version,
      routes: row.resourceRoutes.map(route => ({ resource: route.resource, ...(route.pathTemplate ? { pathTemplate: route.pathTemplate } : {}) })),
    })
  }
  return out
}
