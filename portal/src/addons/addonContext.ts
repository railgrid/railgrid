// What the host tells an add-on's element, as its `railgridContext` property.
// The host sets it before the element is attached and again whenever any of
// it changes. It is the element's whole view of the portal: the bundle reads
// nothing else of the host's.
//
// The bundle is one classic script, main.js, that defines one custom element
// under the name the console gives it in the data-railgrid-element attribute
// of its <script> element (addonScript.ts says how, and why). The same
// contract holds for a core add-on and for an organization's own: an
// organization's add-on is loaded only for whom the hub allows it (its
// authors, and the members of a workspace whose admin approved the build;
// organizationAddonUI.ts), from the address the hub grants, and gets this
// same context.

import type { AddonFetch } from './addonFetch'
import type { AddonResourceRoutes } from './addonResourceRoutes'
import type { AssistantEventHandler } from './assistantEvents'
import type { AddonDock, DockMember } from './dockContext'
import type { AddonOverlay } from './overlayContext'
import type { PageViewState } from './pageContext'

export type AssistantOverlayMode = 'default' | 'hidden'

export interface AgentThreadReturn {
  href: string
  navigate: () => void
  claim: () => (() => void) | void
}

export interface PublicShareViewerAuth {
  signedIn: boolean
  displayName?: string
  email?: string
  consoleUrl: string
  loginUrl: string
  signupUrl: string
}

export interface PublicShareContext {
  token: string
  endpointBase: string
  viewer?: PublicShareViewerAuth
}

export interface AssistantDraftQuote {
  text: string
  label?: string
  source?: string
}

export interface AssistantDraft {
  text?: string
  quotes?: readonly AssistantDraftQuote[]
}

export interface AddonContext {
  // addon is the add-on's name, as the workspace bound it.
  addon: string
  user: { id: string; email: string; displayName?: string } | null
  // cluster is the kcp logical cluster of the workspace: the add-on's kinds
  // are at /clusters/<cluster>/apis/…
  cluster: string
  orgUUID: string
  workspaceUUID: string
  theme: 'light' | 'dark'
  // setTheme lets a public-share viewer switch the host console's light/dark theme.
  setTheme?: (theme: 'light' | 'dark') => void
  // publicShare is set when the add-on is mounted on a chromeless /s/<addon>/<token>
  // public share route instead of an authenticated workspace page.
  publicShare?: PublicShareContext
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
  // takeChatHandoff takes, once, a message another console surface left for
  // the agents add-on's chat (chatHandoff.ts): on its chat page, the
  // workspace home's Agents composer's, to send in a new chat; in the Agents
  // overlay, an add-on page's askAssistant, to draft. Optional, and only the
  // agents add-on's.
  takeChatHandoff?: (agent: string) => string | undefined
  // takeChatHandoffPayload takes, once, a message plus optional pinned skills
  // and inline content parts left by another console surface (e.g. Home DashboardAgentComposer).
  takeChatHandoffPayload?: (agent: string) => {
    text: string
    skills?: string[]
    contentParts?: Array<
      | { type: 'text'; text: string }
      | { type: 'skill'; skillID: string }
      | { type: 'command'; commandID: string; label?: string }
    >
    model?: string
    reasoningEffortByModel?: Record<string, string>
    project?: string
    edgeWorkspace?: import('../agentkit/edgeWorkspace').EdgeWorkspaceSetting
    sessionID?: string
    attachments?: import('../agentkit/composer').AgentKitAttachmentReceipt[]
  } | undefined
  // assistantAvailable says askAssistant opens the Agents overlay: the
  // workspace has bound the agents add-on, and this is not its own page.
  // The host sets a new context when it changes.
  assistantAvailable?: boolean
  // askAssistant opens the Agents overlay over this page with draft text
  // and/or inline quote chips in its composer, for the person to read and
  // send (it is never sent for them). When quotes are provided, the chips
  // append into the active overlay thread instead of starting a new one.
  // A no-op when assistantAvailable is false.
  askAssistant?: (draft: string | AssistantDraft) => void
  // onAssistantEvent registers a handler for what the assistant does to
  // this page: { type: 'resource', resource, name, path } when the person
  // opens, from the Agents overlay, an object of this add-on (by its
  // resource routes) while this page is showing. A handler that shows the
  // object itself returns true, and the console does not navigate; else
  // the console goes to `path` below basePath as usual. Returns the
  // function that removes the handler; the context's end removes them all.
  onAssistantEvent?: (handler: AssistantEventHandler) => () => void
  // publishViewState reports the add-on page's bounded live editor state
  // (selected elements, cursor/range, dirty/edits counters) so the Agents
  // overlay can attach it as untrusted reference data when a user sends a
  // message over this page. Optional: an older host has none.
  publishViewState?: (state: PageViewState | null) => void
  // viewStateSkillTags says the view state this host takes may carry
  // skillTags. A host before it has none, and drops a whole view state that
  // carries them, so a page publishes skillTags only when this is true.
  viewStateSkillTags?: boolean
  // overlay is set when the element is mounted as the console's Agents
  // overlay over another page rather than as the add-on's own page
  // (overlayContext.ts). Optional, and only the agents add-on's.
  overlay?: AddonOverlay
  // setFullBleed asks the console to give this add-on's page the full
  // viewport content area (no outer scrollbars or page padding), for
  // split-pane workbenches and chat surfaces. Optional: an older host has
  // none. Resets to false when the page detaches.
  setFullBleed?: (fullBleed: boolean) => void
  // openNavigation asks the console to open its mobile navigation drawer when
  // a full-bleed page collapses the host rail out of flow below 768px.
  openNavigation?: () => void
  // setAssistantOverlay asks the console whether to offer its floating
  // Workspace Assistant overlay on this add-on's current page. Chat-native
  // pages pass 'hidden' to avoid competing chat surfaces; resets to
  // 'default' when the page detaches. Optional: an older host has none.
  setAssistantOverlay?: (mode: AssistantOverlayMode) => void
  // agentThreadReturn is set when the person opened this page from an agent
  // thread citation (`fromThread`), so the add-on's detail page may claim the
  // return link in its own back-link slot instead of the host's fallback bar.
  agentThreadReturn?: AgentThreadReturn
  // track records a product telemetry event from a core add-on (no-op for
  // organization add-ons and when telemetry is disabled).
  track?: (name: string, props?: Record<string, string>) => void
  // dock is set when the element is mounted as the add-on's dock.
  dock?: AddonDock
  // dockAvailable says whether <addon> has a dock mounted in this workspace.
  dockAvailable?: (addon: string) => boolean
  // openDock asks <addon>'s dock to open, handing it a payload it understands.
  // A no-op when that add-on has no dock here.
  openDock?: (addon: string, payload?: unknown) => void
  // docks lists the docks mounted in this workspace, so a page can offer a
  // button for each without knowing any add-on by name. displayName is the
  // add-on's name in the catalog.
  docks?: () => Array<{ addon: string; displayName: string }>
  // members lists the workspace's effective members (for @mentions, pickers)
  // via the Console host's compatibility cache backed by the workspace
  // directory. New add-ons should prefer @portal/portalkit/workspaceDirectory
  // (useWorkspaceDirectory / fetchWorkspaceDirectory). May reject.
  members?: () => Promise<DockMember[]>
}

// ConsolePage is a console page an add-on may link to: the workspace's home
// (its add-on catalog) and its MCP page.
export type ConsolePage = 'home' | 'mcp'

// AddonTarget is a page in the workspace the add-on's page is open in. path
// is below the add-on's page ("models", "agents/a1/config?tab=x"), with no
// dot or empty segments.
export type AddonTarget = { addon: string; path?: string } | { console: ConsolePage }
