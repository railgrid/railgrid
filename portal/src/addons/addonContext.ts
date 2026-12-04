// What the host tells an add-on's element, as its `railgridContext` property.
// The host sets it before the element is attached and again whenever any of
// it changes. It is the element's whole view of the portal: the bundle reads
// nothing else of the host's.

import type { AddonFetch } from './addonFetch'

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
}
