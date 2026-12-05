// The follow-up queue: messages written while a turn runs, sent one at a
// time once it ends (App Studio's assistantMessageQueue.ts). v1 also kept
// the queue in localStorage per thread; here it lives as long as the page,
// and the queueing preference per browser.

export interface QueuedAssistantMessage {
  id: string
  content: string
  createdAt: string
}

export const ASSISTANT_MESSAGE_QUEUE_MAX_ITEMS = 20
export const ASSISTANT_MESSAGE_QUEUE_MAX_CONTENT_LENGTH = 32_000

const QUEUEING_KEY = 'railgrid:apps:assistant-message-queueing:v1'

export function readQueueingEnabled(): boolean {
  try {
    return globalThis.localStorage?.getItem(QUEUEING_KEY) !== 'off'
  } catch {
    return true
  }
}

export function writeQueueingEnabled(enabled: boolean): void {
  try {
    if (enabled) globalThis.localStorage?.removeItem(QUEUEING_KEY)
    else globalThis.localStorage?.setItem(QUEUEING_KEY, 'off')
  } catch {
    // Storage blocked: the preference lasts for the page.
  }
}
