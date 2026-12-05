// <railgrid-addon-infrastructure>: a Vue app in the element's light DOM, so
// the console's own styles and tokens reach it. The console sets
// `railgridContext` before attaching the element and again whenever the
// workspace, the address or the theme changes; the app renders from it.

import { createApp, h, shallowRef, type App as VueApp } from 'vue'
import App from './App.vue'
import type { RailgridContext } from './types'

export class InfrastructureElement extends HTMLElement {
  private app: VueApp | null = null
  private context = shallowRef<RailgridContext | null>(null)

  set railgridContext(value: RailgridContext | null) {
    this.context.value = value
  }
  get railgridContext(): RailgridContext | null {
    return this.context.value
  }

  connectedCallback(): void {
    if (this.app) return
    this.app = createApp({ render: () => h(App, { ctx: this.context.value }) })
    this.app.mount(this)
  }

  disconnectedCallback(): void {
    this.app?.unmount()
    this.app = null
  }
}
