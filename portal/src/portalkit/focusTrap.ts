const FOCUSABLE_SELECTOR = [
  'a[href]',
  'button:not(:disabled)',
  'input:not(:disabled):not([type="hidden"])',
  'select:not(:disabled)',
  'textarea:not(:disabled)',
  '[tabindex]:not([tabindex="-1"])',
].join(', ')

function isElementVisible(el: HTMLElement): boolean {
  if (typeof el.matches === 'function' && el.matches(':disabled')) return false
  if (el.getAttribute('aria-hidden') === 'true') return false
  if (el.closest('[inert], [hidden], [aria-hidden="true"]')) return false
  if (typeof el.tabIndex === 'number' && el.tabIndex < 0) return false
  if (typeof getComputedStyle === 'function' && getComputedStyle(el).visibility !== 'visible') return false
  if (el.offsetParent !== null) return true
  if (typeof el.getClientRects === 'function' && el.getClientRects().length > 0) return true
  return typeof document !== 'undefined' && el === document.activeElement
}

export function isEscapeDismissEvent(event: KeyboardEvent): boolean {
  return event.key === 'Escape' && !event.defaultPrevented && !event.isComposing && event.keyCode !== 229
}

export function focusableInContainer(root: HTMLElement): HTMLElement[] {
  return Array.from(root.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(isElementVisible)
}

export function focusFirstInContainer(root: HTMLElement | null): void {
  if (!root) return
  const first = focusableInContainer(root)[0]
  if (first) first.focus()
  else root.focus()
}

export function trapTabInContainer(event: KeyboardEvent, root: HTMLElement | null): void {
  if (!root || event.key !== 'Tab' || event.isComposing || event.keyCode === 229 || event.defaultPrevented) return
  const items = focusableInContainer(root)
  if (!items.length) {
    event.preventDefault()
    root.focus()
    return
  }
  const active = typeof document !== 'undefined' ? (document.activeElement as HTMLElement | null) : null
  const first = items[0]!
  const last = items[items.length - 1]!
  if (event.shiftKey) {
    if (!active || active === root || active === first || !root.contains(active)) {
      event.preventDefault()
      last.focus()
    }
  } else if (!active || active === last || !root.contains(active)) {
    event.preventDefault()
    first.focus()
  }
}

export function restoreFocusTarget(target: HTMLElement | null): void {
  if (target && target.isConnected && typeof target.focus === 'function') {
    target.focus()
  }
}

const SHELL_MAIN_INERT_KEY = Symbol.for('railgrid.portalkit.shellMainInert')

interface ShellMainInertStore {
  count: number
  subscribers: Set<(active: boolean) => void>
  fallbackSaved: Array<{ el: HTMLElement; wasInert: boolean }>
}

function getShellMainInertStore(): ShellMainInertStore {
  const owner = document as Document & { [SHELL_MAIN_INERT_KEY]?: ShellMainInertStore }
  if (!owner[SHELL_MAIN_INERT_KEY]) {
    owner[SHELL_MAIN_INERT_KEY] = {
      count: 0,
      subscribers: new Set(),
      fallbackSaved: [],
    }
  }
  return owner[SHELL_MAIN_INERT_KEY]
}

function applyFallbackShellMainInert(store: ShellMainInertStore): void {
  if (store.fallbackSaved.length > 0) return
  store.fallbackSaved = Array.from(document.querySelectorAll<HTMLElement>('.railgrid-shell-main')).map(el => {
    const wasInert = el.hasAttribute('inert')
    if (!wasInert) el.setAttribute('inert', '')
    return { el, wasInert }
  })
}

function clearFallbackShellMainInert(store: ShellMainInertStore): void {
  if (store.fallbackSaved.length === 0) return
  for (const { el, wasInert } of store.fallbackSaved) {
    if (!wasInert && el.isConnected) el.removeAttribute('inert')
  }
  store.fallbackSaved = []
}

function notifyShellMainInert(store: ShellMainInertStore): void {
  const active = store.count > 0
  for (const listener of store.subscribers) listener(active)
}

/**
 * Subscribe to the document-scoped modal inert counter so AppLayout can own
 * `.railgrid-shell-main`'s declarative `:inert` binding without fighting
 * imperative DOM mutations from teleported overlays across bundles.
 */
export function subscribeShellMainInert(listener: (active: boolean) => void): () => void {
  if (typeof document === 'undefined') return () => {}
  const store = getShellMainInertStore()
  const hadSubscribers = store.subscribers.size > 0
  store.subscribers.add(listener)
  if (!hadSubscribers) clearFallbackShellMainInert(store)
  listener(store.count > 0)
  let unsubscribed = false
  return () => {
    if (unsubscribed) return
    unsubscribed = true
    store.subscribers.delete(listener)
    if (store.subscribers.size === 0 && store.count > 0) {
      applyFallbackShellMainInert(store)
    }
  }
}

/**
 * Mark `.railgrid-shell-main` inert while a body-teleported modal overlay is
 * open so keyboard and screen-reader users cannot reach obscured page chrome.
 */
export function acquireShellMainInert(): () => void {
  if (typeof document === 'undefined') return () => {}
  const store = getShellMainInertStore()
  store.count += 1
  if (store.subscribers.size > 0) {
    notifyShellMainInert(store)
  } else if (store.count === 1) {
    applyFallbackShellMainInert(store)
  }
  let released = false
  return () => {
    if (released) return
    released = true
    store.count = Math.max(0, store.count - 1)
    if (store.count === 0) {
      if (store.subscribers.size > 0) notifyShellMainInert(store)
      else clearFallbackShellMainInert(store)
    }
  }
}

/**
 * Mark siblings along `container`'s ancestor chain up to `.railgrid-shell-main`
 * (or `options.stopAt`) inert for non-teleported modal overlays so the dialog
 * itself stays interactive while obscured sibling UI cannot receive focus.
 */
export function acquireInertSiblings(
  container: HTMLElement | null,
  options: { stopAt?: HTMLElement | null; exclude?: (el: HTMLElement) => boolean } = {},
): () => void {
  if (typeof document === 'undefined' || !container) return () => {}
  const boundary = options.stopAt ?? container.closest<HTMLElement>('.railgrid-shell-main') ?? document.body
  const saved: Array<{ el: HTMLElement; wasInert: boolean }> = []
  let node: HTMLElement | null = container
  while (node && node !== boundary && node.parentElement) {
    const parent: HTMLElement = node.parentElement
    for (const child of Array.from(parent.children)) {
      if (!(child instanceof HTMLElement) || child === node) continue
      if (options.exclude?.(child)) continue
      const wasInert = child.hasAttribute('inert')
      if (!wasInert) child.setAttribute('inert', '')
      saved.push({ el: child, wasInert })
    }
    if (parent === boundary) break
    node = parent
  }
  let released = false
  return () => {
    if (released) return
    released = true
    for (const { el, wasInert } of saved) {
      if (!wasInert && el.isConnected) el.removeAttribute('inert')
    }
  }
}
