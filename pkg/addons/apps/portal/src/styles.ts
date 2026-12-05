import rawStyles from './style.css?inline'

// Tailwind's `@theme inline` still emits semantic tokens into a global
// `:root,:host` block. The declarations are self-referential and would win
// over the console's own variables, so they are removed before the add-on's
// stylesheet is injected. Generated utilities keep their host-token
// fallbacks.
const styles = rawStyles.replace(/--color-[\w-]+:var\(--color[^;}]*;?/g, '')

// The console does not scan add-on sources, so the add-on's element carries
// its own Tailwind output, scoped to it: rules in style.css are authored
// relative to this boundary (:scope for the element, unprefixed selectors
// for its descendants).
export const APPS_TAG = 'railgrid-addon-apps'
const scopedStyles = `@scope (${APPS_TAG}) {\n${styles}\n}`

const STYLE_ID = 'railgrid-addon-apps-css'

export function ensureAppStudioStyles(): void {
  if (typeof document === 'undefined') return
  const existing = document.getElementById(STYLE_ID)
  if (existing?.tagName === 'STYLE') {
    // A newer bundle in the same document refreshes the rules.
    if (existing.textContent !== scopedStyles) existing.textContent = scopedStyles
    return
  }
  existing?.remove()
  const style = document.createElement('style')
  style.id = STYLE_ID
  style.textContent = scopedStyles
  document.head.appendChild(style)
}
