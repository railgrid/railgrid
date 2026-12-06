// What the host tells an add-on's element, as its `railgridContext` property.
// The host sets it before the element is attached and again whenever any of
// it changes. It is the element's whole view of the portal: the bundle reads
// nothing else of the host's.

import type { AddonFetch } from './addonFetch'
import type { AddonResourceRoutes } from './addonResourceRoutes'
import type { AddonOverlay } from './overlayContext'

export interface AddonContext {
  // addon is the add-on's name, as the workspace bound it.
  addon: string
  user: { id: string; email: string } | null
  // cluster is the kcp logical cluster of the workspace: the add-on's kinds
  // are at /clusters/<cluster>/apis/…
  cluster: string
  orgUUID: string
  workspaceUUID: string
  theme: 'light' | 'dark'
  // basePath is the add-on's own page in the portal, as an href.
  basePath: string
  // subPath is what follows basePath in the address bar: the add-on's own
  // routing. No leading slash; empty on the add-on's first page.
  subPath: string
  // fetch reaches the workspace in kcp and the bundle's own files, as the
  // signed-in user (addonFetch.ts).
  fetch: AddonFetch
  // navigate moves the address bar to basePath/subPath through the portal's
  // router, so back and forward work across the add-on's pages.
  navigate: (subPath: string, options?: { replace?: boolean }) => void
  // openTerminal opens a terminal in the portal's dock, which stays open
  // across pages. path is below the workspace's cluster (apis/<group>/…) and
  // names a verb that speaks the portal's terminal protocol; the portal makes
  // the connection, as the signed-in user.
  openTerminal: (session: { path: string; title: string }) => void
  // downloadKubeconfig saves a kubeconfig for a Kubernetes API served at a
  // path below the workspace's cluster. It is the workspace's kubeconfig
  // pointed there, so it signs in the same way. It rejects with what went
  // wrong.
  downloadKubeconfig: (target: { path: string; name: string }) => Promise<void>
  // hrefFor is the address of another page in the same workspace, for a real
  // <a href> (middle-click, copy the link): an add-on's page, or one of the
  // console's own. An add-on the workspace has not bound gives the add-on
  // catalog, which says so. null for a target the console refuses
  // (addonNavigation.ts). Optional: a host before it has neither this nor
  // navigateTo; @portal/addons/addonLinks.ts falls back to basePath.
  hrefFor?: (target: AddonTarget) => string | null
  // navigateTo goes there through the console's router, without reloading
  // the document. It returns false when it refused the target or the context
  // has ended.
  navigateTo?: (target: AddonTarget, options?: { replace?: boolean }) => boolean
  // resourceRoutes is the workspace's add-ons with pages and which of their
  // pages shows one object of a resource (addonResourceRoutes.ts): where a
  // resource citation in an assistant's reply links. It reads the catalog
  // the console holds now. Optional: an older host has none, and citations
  // render as plain names.
  resourceRoutes?: () => readonly AddonResourceRoutes[]
  // takeChatHandoff takes, once, a message another console surface (the
  // workspace home's Agents composer) left for this agent's chat, to send in
  // a new chat (chatHandoff.ts). Optional, and only the agents add-on's.
  takeChatHandoff?: (agent: string) => string | undefined
  // overlay is set when the element is mounted as the console's Agents
  // overlay over another page rather than as the add-on's own page
  // (overlayContext.ts). Optional, and only the agents add-on's.
  overlay?: AddonOverlay
}

// ConsolePage is a console page an add-on may link to: the workspace's home
// (its add-on catalog) and its MCP page.
export type ConsolePage = 'home' | 'mcp'

// AddonTarget is a page in the workspace the add-on's page is open in. path
// is below the add-on's page ("models", "agents/a1/config?tab=x"), with no
// dot or empty segments.
export type AddonTarget = { addon: string; path?: string } | { console: ConsolePage }
