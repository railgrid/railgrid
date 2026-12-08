// The add-on's custom element: a Vue app in the element's light DOM, so the
// console's own styles and tokens reach it. The console sets
// `railgridContext` before attaching the element and again whenever the
// workspace, the address or the theme changes; the app renders from it.

import { createApp, h, shallowRef, type App as VueApp } from 'vue'
import App from './App.vue'
import type { QuickstartContext } from './context'

export class QuickstartElement extends HTMLElement {
  private app: VueApp | null = null
  private context = shallowRef<QuickstartContext | null>(null)

  set railgridContext(value: QuickstartContext | null) {
    this.context.value = value
  }
  get railgridContext(): QuickstartContext | null {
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
