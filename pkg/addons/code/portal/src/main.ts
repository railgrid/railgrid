// The entry the console loads as a single <script>. Its side effect is the
// point: it defines <railgrid-addon-code> and adds the element's stylesheet.

import { CodeElement } from './element'
import styles from './style.css?raw'

const TAG = 'railgrid-addon-code'

if (!customElements.get(TAG)) {
  const style = document.createElement('style')
  style.id = `${TAG}-css`
  style.textContent = styles
  document.head.appendChild(style)
  customElements.define(TAG, CodeElement)
}
