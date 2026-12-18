// The entry the console loads as a single <script>. Its side effect is the
// point: it defines <railgrid-addon-agents> and adds the element's
// stylesheet. AgentKit's recipes (portal/src/agentkit) come with the bundle
// and are added once for the document by ensureAgentUIStyles.

import { ensureAgentUIStyles } from '@portal/agentkit/styles'
import { AgentsElement } from './element'
import styles from './style.css?inline'

const TAG = 'railgrid-addon-agents'

ensureAgentUIStyles()

if (!customElements.get(TAG)) {
  const styleID = `${TAG}-css`
  if (!document.getElementById(styleID)) {
    const style = document.createElement('style')
    style.id = styleID
    style.textContent = styles
    document.head.appendChild(style)
  }
  customElements.define(TAG, AgentsElement)
}
