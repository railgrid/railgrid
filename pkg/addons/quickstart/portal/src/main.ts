// The entry the console loads as a single <script>. Its side effect is the
// point: it defines the add-on's element and adds the element's stylesheet.

import { elementTag } from './addon'
import { QuickstartElement } from './element'
import styles from './style.css?raw'

// Read while the script runs: document.currentScript is null afterwards.
const tag = elementTag(document.currentScript)

if (!customElements.get(tag)) {
  const style = document.createElement('style')
  style.id = `${tag}-css`
  style.textContent = styles
  document.head.appendChild(style)
  // A class of its own per name: one constructor cannot be defined under
  // two names.
  customElements.define(tag, class extends QuickstartElement {})
}
