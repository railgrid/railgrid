const FOCUSABLE_SELECTOR = [
  'a[href]',
  'button:not(:disabled)',
  'input:not(:disabled)',
  'select:not(:disabled)',
  'textarea:not(:disabled)',
  '[tabindex]:not([tabindex="-1"])',
].join(', ')

function isElementVisible(el: HTMLElement): boolean {
  if (el.getAttribute('aria-hidden') === 'true') return false
  if (el.closest('[inert], [aria-hidden="true"]')) return false
  if (el.offsetParent !== null) return true
  if (typeof el.getClientRects === 'function' && el.getClientRects().length > 0) return true
  return typeof document !== 'undefined' && el === document.activeElement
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
  if (!root || event.key !== 'Tab') return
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
