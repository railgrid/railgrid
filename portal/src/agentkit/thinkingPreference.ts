// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...
//
// Per-viewer preference controlling whether low-level model reasoning blocks
// are visible inside thread activity disclosures. Stored in localStorage and
// synchronized across the console bundle, embedded add-on micro-frontends, and
// sibling browser tabs via window events.

import { getCurrentScope, onScopeDispose, readonly, ref, type Ref } from 'vue'
import { readPreferenceItem, writePreferenceItem, type PreferenceStorage } from '../portalkit/preferenceStorage'

export const THINKING_VISIBILITY_STORAGE_KEY = 'railgrid:agent-thinking-visibility:v1'
export const THINKING_VISIBILITY_EVENT = 'railgrid:agent-thinking-visibility-change'
export const DEFAULT_SHOW_THINKING = false

const sharedShowThinking = ref<boolean>(DEFAULT_SHOW_THINKING)
let initialized = false
let subscriberCount = 0

export function parseShowThinking(raw: string | null): boolean {
  if (raw === '1' || raw === 'true') return true
  return DEFAULT_SHOW_THINKING
}

export function readShowThinking(storage?: PreferenceStorage | null): boolean {
  return parseShowThinking(readPreferenceItem(THINKING_VISIBILITY_STORAGE_KEY, storage))
}

export function writeShowThinking(show: boolean, storage?: PreferenceStorage | null): void {
  const next = Boolean(show)
  writePreferenceItem(THINKING_VISIBILITY_STORAGE_KEY, next ? '1' : '0', storage)
  if (storage !== undefined) return
  sharedShowThinking.value = next
  initialized = true
  if (typeof window === 'undefined' || typeof window.dispatchEvent !== 'function') return
  if (typeof CustomEvent !== 'function') return
  window.dispatchEvent(new CustomEvent<{ show: boolean }>(THINKING_VISIBILITY_EVENT, { detail: { show: next } }))
}

function handleVisibilityEvent(event: Event): void {
  const detail = (event as CustomEvent<{ show?: unknown }>).detail
  if (typeof detail?.show === 'boolean') {
    sharedShowThinking.value = detail.show
    return
  }
  sharedShowThinking.value = readShowThinking()
}

function isLocalStorageArea(area: Storage | null | undefined): boolean {
  if (!area) return true
  try {
    return typeof window !== 'undefined' && area === window.localStorage
  } catch {
    return false
  }
}

function handleStorageEvent(event: Event): void {
  const storageEvent = event as StorageEvent
  if (!isLocalStorageArea(storageEvent.storageArea)) return
  if (storageEvent.key === THINKING_VISIBILITY_STORAGE_KEY) {
    sharedShowThinking.value = parseShowThinking(storageEvent.newValue)
    return
  }
  if (storageEvent.key === null) {
    sharedShowThinking.value = readShowThinking()
  }
}

function attachListeners(): void {
  if (typeof window === 'undefined') return
  if (typeof window.addEventListener !== 'function') return
  window.addEventListener(THINKING_VISIBILITY_EVENT, handleVisibilityEvent)
  window.addEventListener('storage', handleStorageEvent)
}

function detachListeners(): void {
  if (typeof window === 'undefined') return
  if (typeof window.removeEventListener !== 'function') return
  window.removeEventListener(THINKING_VISIBILITY_EVENT, handleVisibilityEvent)
  window.removeEventListener('storage', handleStorageEvent)
}

export interface UseShowThinkingResult {
  readonly showThinking: Readonly<Ref<boolean>>
  setShowThinking: (show: boolean) => void
  toggleShowThinking: () => boolean
}

export function useShowThinking(): UseShowThinkingResult {
  if (getCurrentScope()) {
    if (subscriberCount === 0) {
      sharedShowThinking.value = readShowThinking()
      initialized = true
      attachListeners()
    }
    subscriberCount += 1
    onScopeDispose(() => {
      subscriberCount = Math.max(0, subscriberCount - 1)
      if (subscriberCount === 0) {
        detachListeners()
        initialized = false
      }
    })
  } else if (!initialized) {
    sharedShowThinking.value = readShowThinking()
    initialized = true
  }

  function setShowThinking(show: boolean): void {
    writeShowThinking(show)
  }

  function toggleShowThinking(): boolean {
    const next = !sharedShowThinking.value
    writeShowThinking(next)
    return next
  }

  return {
    showThinking: readonly(sharedShowThinking),
    setShowThinking,
    toggleShowThinking,
  }
}

export function resetShowThinkingForTest(): void {
  detachListeners()
  sharedShowThinking.value = DEFAULT_SHOW_THINKING
  initialized = false
  subscriberCount = 0
}
