// The extensions service is a Kubernetes-style resource API
// (extensions.railgrid.ai/v1alpha1). This module is the one place that knows
// its paths, annotation keys and object shapes.
//
// An add-on has three parts, reached at three addresses:
//   - Request:      /services/extensions/clusters/<org>/…       asks for an add-on workspace
//   - Addon:        /clusters/<cluster>/…                       the contract, stored in the
//                   add-on workspace itself and edited there with the caller's own access
//   - catalog and bindings:
//                   /services/extensions/clusters/<org>:<ws>/…  what a workspace may bind,
//                   and what it has bound

import { EXTENSIONS_API } from './constants'

const GROUP = 'extensions.railgrid.ai'
const API_VERSION = `${GROUP}/v1alpha1`
const BOUND_ANNOTATION = `${GROUP}/bound`
// The tenancy group's retry key: a Request is a workspace of the hub's.
const REQUEST_ID_ANNOTATION = 'tenants.railgrid.ai/request-id'

// LOGO_TYPES are the image types an Addon's logo may have.
export const LOGO_TYPES = ['image/png', 'image/jpeg', 'image/webp', 'image/svg+xml']
// LOGO_MAX_LENGTH is the longest logo data: URI the API stores.
export const LOGO_MAX_LENGTH = 131072

// AddonUISection places an add-on's pages in the portal's navigation.
export type AddonUISection = 'work' | 'workspace'

export interface AddonSpec {
  displayName?: string
  description?: string
  logo?: string
  docsURL?: string
  export?: { name?: string } | null
  // ui names the API whose "ui" resource holds the add-on's micro-frontend.
  ui?: {
    group?: string
    version?: string
    section?: string
    resourceRoutes?: { group?: string; version?: string; resource?: string; pathTemplate?: string; fullBleed?: boolean }[] | null
    // pages are the add-on's sections, as the navigation lists them.
    pages?: { displayName?: string; path?: string; fullBleed?: boolean }[] | null
    // dock says the console mounts the add-on's element over every page.
    dock?: boolean
  } | null
  // requires names the add-ons a workspace must have bound to bind this one.
  requires?: { name?: string; optional?: boolean }[] | null
}

export interface AddonObject {
  metadata?: { name?: string; annotations?: Record<string, string> }
  spec?: AddonSpec
  status?: { phase?: string; message?: string; clusterName?: string; export?: string }
}

// AddonRow is one add-on as a catalog shows it.
export interface AddonRow {
  name: string
  displayName: string
  description: string
  logo: string
  docsURL: string
  exportName: string
  // bound says whether the current workspace has bound this add-on.
  bound: boolean
  // hasUI says the add-on brings pages of its own to the portal.
  hasUI: boolean
  // section optionally places the add-on in "work" or "workspace".
  section: AddonUISection | ''
  // requires is the names of mandatory add-ons this one requires.
  requires: string[]
  // optionalRequires is the names of optional add-ons skipped when binding.
  optionalRequires: string[]
  // api is the API the add-on's pages are served in, and resourceRoutes
  // the pages there that show one object of a resource: where a resource
  // citation in an assistant's reply links (addons/addonResourceRoutes.ts).
  api: { group: string; version: string }
  resourceRoutes: { group?: string; version?: string; resource: string; pathTemplate: string; fullBleed?: boolean }[]
  // pages are the add-on's sections the navigation lists below it: a name
  // and a path below the add-on's own page.
  pages: { displayName: string; path: string; fullBleed?: boolean }[]
  // dock says the add-on's element is also mounted over every page of a
  // workspace that bound it (components/AddonDocks.vue), not only on its own.
  dock: boolean
}

// ===== paths =====

function scoped(resource: string, cluster: string, name?: string): string {
  const base = `${EXTENSIONS_API}/clusters/${cluster}/apis/${API_VERSION}/${resource}`
  return name ? `${base}/${encodeURIComponent(name)}` : base
}

function workspaceScope(orgUUID: string, workspaceUUID: string): string {
  return `${encodeURIComponent(orgUUID)}:${encodeURIComponent(workspaceUUID)}`
}

// requestsURL is an organization's add-on requests, or one of them.
export function requestsURL(orgUUID: string, name?: string): string {
  return scoped('requests', encodeURIComponent(orgUUID), name)
}

// catalogURL is the add-ons a workspace may bind.
export function catalogURL(orgUUID: string, workspaceUUID: string): string {
  return scoped('addons', workspaceScope(orgUUID, workspaceUUID))
}

// addonBindingsURL is the add-ons a workspace has bound, or one binding.
export function addonBindingsURL(orgUUID: string, workspaceUUID: string, name?: string): string {
  return scoped('addonbindings', workspaceScope(orgUUID, workspaceUUID), name)
}

// addonURL is the Addon stored in an add-on workspace, addressed in kcp by
// the workspace's cluster. The Addon is named after its workspace.
export function addonURL(clusterName: string, name: string): string {
  return `/clusters/${encodeURIComponent(clusterName)}/apis/${API_VERSION}/addons/${encodeURIComponent(name)}`
}

// apiExportsURL is the APIExports in a workspace, addressed in kcp.
export function apiExportsURL(clusterName: string): string {
  return `/clusters/${encodeURIComponent(clusterName)}/apis/apis.kcp.io/v1alpha2/apiexports`
}

// ===== requests =====

function post(body: unknown): RequestInit {
  return { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }
}

// createAddonRequest never names the add-on: the hub picks the name.
// requestId makes a retry of the same attempt return the same one.
export function createAddonRequest(displayName: string, requestId?: string): RequestInit {
  const metadata = requestId ? { annotations: { [REQUEST_ID_ANNOTATION]: requestId } } : {}
  return post({ apiVersion: API_VERSION, kind: 'Request', metadata, spec: { displayName } })
}

// bindAddonRequest binds the add-on of that name.
export function bindAddonRequest(name: string): RequestInit {
  return post({ apiVersion: API_VERSION, kind: 'AddonBinding', metadata: { name } })
}

// patchAddonRequest changes the contract. A field left empty is removed, so
// what is stored is what the form shows.
export function patchAddonRequest(spec: { displayName: string; description: string; logo: string; docsURL: string; exportName: string }): RequestInit {
  return {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/merge-patch+json' },
    body: JSON.stringify({
      spec: {
        displayName: spec.displayName,
        description: spec.description || null,
        logo: spec.logo || null,
        docsURL: spec.docsURL || null,
        export: spec.exportName ? { name: spec.exportName } : null,
      },
    }),
  }
}

// ===== objects → rows =====

export function addonRow(object: AddonObject): AddonRow {
  const rawSection = object.spec?.ui?.section
  const section: AddonUISection | '' = rawSection === 'work' || rawSection === 'workspace' ? rawSection : ''
  const rawRequires = object.spec?.requires ?? []
  return {
    name: object.metadata?.name ?? '',
    displayName: object.spec?.displayName || object.metadata?.name || '',
    description: object.spec?.description ?? '',
    logo: logoSource(object.spec?.logo),
    docsURL: docsLink(object.spec?.docsURL),
    exportName: object.spec?.export?.name ?? '',
    bound: object.metadata?.annotations?.[BOUND_ANNOTATION] === 'true',
    hasUI: !!object.spec?.ui?.group && !!object.spec?.ui?.version,
    section,
    requires: rawRequires.filter(r => !r.optional).map(r => r.name ?? '').filter(Boolean),
    optionalRequires: rawRequires.filter(r => r.optional).map(r => r.name ?? '').filter(Boolean),
    api: { group: object.spec?.ui?.group ?? '', version: object.spec?.ui?.version ?? '' },
    resourceRoutes: (object.spec?.ui?.resourceRoutes ?? [])
      .map(route => ({
        ...(route.group ? { group: route.group } : {}),
        ...(route.version ? { version: route.version } : {}),
        resource: route.resource ?? '',
        pathTemplate: route.pathTemplate ?? '',
        ...(route.fullBleed === true ? { fullBleed: true } : {}),
      }))
      .filter(route => !!route.resource),
    pages: (object.spec?.ui?.pages ?? [])
      .map(page => ({
        displayName: (page.displayName ?? '').trim(),
        path: page.path ?? '',
        ...(page.fullBleed === true ? { fullBleed: true } : {}),
      }))
      .filter(page => !!page.displayName && PAGE_PATH.test(page.path)),
    dock: object.spec?.ui?.dock === true,
  }
}

// PAGE_PATH is a section's path: plain segments, so a link built from it
// stays below the add-on's page. The API validates this too; the portal does
// not rely on that for what it links to.
const PAGE_PATH = /^[A-Za-z0-9_~-][A-Za-z0-9._~-]*(\/[A-Za-z0-9_~-][A-Za-z0-9._~-]*)*$/

// logoSource is a logo safe to put in an <img>: an inline image of a type the
// API accepts, or nothing. The API validates this too; the portal does not
// rely on that for what it renders.
export function logoSource(logo: string | undefined): string {
  if (!logo || logo.length > LOGO_MAX_LENGTH) return ''
  return LOGO_TYPES.some(type => logo.startsWith(`data:${type};base64,`)) ? logo : ''
}

// docsLink is a documentation link safe to put in an href: https, or nothing.
export function docsLink(url: string | undefined): string {
  return url && url.startsWith('https://') ? url : ''
}

// names reads the names out of a list response.
export async function names(resp: Response): Promise<string[]> {
  const list = (await resp.json()) as { items?: AddonObject[] }
  return (list.items ?? []).map(item => item.metadata?.name ?? '').filter(Boolean)
}
