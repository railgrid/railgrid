// What the assistant tells the add-on page in view (AddonContext
// onAssistantEvent): when the person opens, from the Agents overlay, an
// object of the add-on whose page is showing (a resource the assistant
// cited, by the add-on's resource routes), the page hears of it and may
// show it itself (highlight it, refresh) instead of the console navigating.
//
// It is one page at a time, and one kind of event; not a message bus. The
// add-on page registers while its element is attached; the overlay offers
// each navigation to it first.

export interface AssistantResourceEvent {
  type: 'resource'
  // resource is the plural resource name in the add-on's API, name the
  // object's, and path the add-on's own page for it (below its basePath).
  resource: string
  name: string
  path: string
}

export type AssistantEvent = AssistantResourceEvent

// AssistantEventHandler returns true when it showed the object itself: the
// console then does not navigate.
export type AssistantEventHandler = (event: AssistantEvent) => boolean | void

let page: { addon: string; deliver: (event: AssistantEvent) => boolean } | null = null

// showAssistantPage registers the add-on page in view; the returned function
// unregisters it (and only it).
export function showAssistantPage(addon: string, deliver: (event: AssistantEvent) => boolean): () => void {
  const entry = { addon, deliver }
  page = entry
  return () => {
    if (page === entry) page = null
  }
}

// offerAssistantEvent gives the event to the page of addon, if that is the
// page in view. It reports whether the page showed it.
export function offerAssistantEvent(addon: string, event: AssistantEvent): boolean {
  if (!page || page.addon !== addon) return false
  try {
    return page.deliver(event)
  } catch {
    return false
  }
}

// AssistantHandlers is one context's handlers: onAssistantEvent adds one,
// and the context's end drops them all.
export class AssistantHandlers {
  private handlers = new Set<AssistantEventHandler>()

  add(handler: AssistantEventHandler): () => void {
    if (typeof handler !== 'function') return () => {}
    this.handlers.add(handler)
    return () => { this.handlers.delete(handler) }
  }

  // deliver calls every handler; true when any showed the object.
  deliver(event: AssistantEvent): boolean {
    let shown = false
    for (const handler of [...this.handlers]) {
      try {
        if (handler(event) === true) shown = true
      } catch {
        // One bundle's error is not the console's.
      }
    }
    return shown
  }

  clear(): void {
    this.handlers.clear()
  }
}
