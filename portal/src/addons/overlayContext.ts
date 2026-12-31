// The Agents overlay's host contract: what the console tells the agents
// add-on's element when it mounts it as a panel over any page of a workspace
// that has bound the agents add-on (components/AgentsOverlay.vue), rather
// than as the add-on's own page.
//
// It is the same element, <railgrid-addon-agents>, loaded through the same
// trusted-script path (addonScript.ts), with the same railgridContext: the
// workspace, the signed-in person's fetch, navigateTo, resourceRoutes. The
// overlay is one more field of that context, `overlay`. With it set the
// element renders one agent's chat, compact, instead of its pages; it does
// not route (its subPath is empty) and leaves the address bar alone.
//
// The overlay is a convenience over the chat page, never a second authority:
// every request is the person's own through the context's fetch, and opening
// the full chat page is navigateTo({ addon: 'agents', path }).

import type { AssistantDraftQuote } from './addonContext'
import type { PageContext } from './pageContext'

export interface OverlaySessionInfo {
  agent: string
  threadID?: string
  title?: string
}

export interface AddonOverlay {
  // open reports whether the overlay panel is currently visible to the user.
  // The custom element stays mounted across collapse/reopen, so views use this
  // to pause ephemeral streams (such as shared-thread viewer presence).
  open?: boolean
  // agent is the agent the overlay talks to: the person's choice, which the
  // console keeps per workspace in this browser. null until they choose.
  agent: string | null
  // project names the active project when the overlay opens over /addons/agents/projects/:name.
  project?: string | null
  // selectAgent records a choice. The console sets a new context with it.
  selectAgent: (name: string) => void
  // pageContext is what the person is looking at now (pageContext.ts), read
  // when a message is sent; null when there is nothing to say.
  pageContext: () => PageContext | null
  // close closes the overlay. The element stays mounted for this workspace.
  close: () => void
  // pendingDraft is a draft offered by an add-on page's askAssistant while the
  // overlay is mounted; consumeDraft clears it once applied. When quotes are
  // present, the overlay appends them into the active thread instead of
  // starting a new chat.
  pendingDraft?: { id: number; text: string; quotes?: AssistantDraftQuote[] } | null
  consumeDraft?: (id: number) => void
  // pendingSend is a prompt submitted from the workspace home composer to
  // start and immediately send a new chat inside the overlay.
  pendingSend?: { id: number; agent: string; text: string } | null
  consumeSend?: (id: number) => void
  // reportSession informs the host which agent/thread is currently active in
  // the overlay so chat-native views (Home) can offer a resume affordance.
  reportSession?: (session: OverlaySessionInfo | null) => void
}
