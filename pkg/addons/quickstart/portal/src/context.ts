// The console's side of the contract: the element's railgridContext
// (@portal/addons/addonContext.ts says what each field is).

import type { AddonContext } from '@portal/addons/addonContext'
import type { AssistantEventHandler } from '@portal/addons/assistantEvents'

export type { AssistantEvent } from '@portal/addons/assistantEvents'

export type QuickstartContext = AddonContext

// The assistant's fields are newer than the rest: a console without them
// leaves them undefined, so every use goes through these two.

// canAskAssistant reports whether the page may offer an explicit,
// domain-specific action that drafts into the workspace assistant overlay.
// Do not use it for generic "Ask the assistant" header buttons — publish
// passive context via ctx.publishViewState(...) instead.
export function canAskAssistant(ctx: QuickstartContext | null | undefined): boolean {
  return !!ctx && ctx.assistantAvailable === true && typeof ctx.askAssistant === 'function'
}

// subscribeAssistant hears the assistant's events, and returns the
// unsubscribe; with a console that has no assistant it hears nothing. The
// handler returns true when the page showed the object itself, and the
// console then does not navigate to it.
export function subscribeAssistant(ctx: QuickstartContext | null | undefined, handler: AssistantEventHandler): () => void {
  if (!ctx || typeof ctx.onAssistantEvent !== 'function') return () => {}
  return ctx.onAssistantEvent(handler)
}
