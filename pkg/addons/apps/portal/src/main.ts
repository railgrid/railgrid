// The entry the console loads as a single <script>. Its side effect is the
// point: it defines <railgrid-addon-apps>. The add-on's Tailwind output is
// added when the element connects (styles.ts); AgentKit's recipes
// (portal/src/agentkit) come with the bundle and are added once for the
// document by ensureAgentUIStyles.

import { ensureAgentUIStyles } from '@portal/agentkit/styles'
import { AppsElement } from './element'
import { APPS_TAG } from './styles'

ensureAgentUIStyles()

if (!customElements.get(APPS_TAG)) {
  customElements.define(APPS_TAG, AppsElement)
}
