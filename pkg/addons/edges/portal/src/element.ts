// <railgrid-addon-edges>: a Vue app in the element's light DOM, so the
// console's own styles and tokens reach it. The console sets
// `railgridContext` before attaching the element and again whenever the
// workspace, the address or the theme changes; the app renders from it.

import { createApp, h, shallowRef, type App as VueApp } from 'vue'
import App from './App.vue'
import type { EdgesContext } from './types'

export class EdgesElement extends HTMLElement {
  private app: VueApp | null = null
  private context = shallowRef<EdgesContext | null>(null)

  set railgridContext(value: EdgesContext | null) {
    this.context.value = value
  }
  get railgridContext(): EdgesContext | null {
    return this.context.value
  }

  connectedCallback(): void {
    if (this.app) return
    this.app = createApp({ render: () => (this.context.value ? h(App, { ctx: this.context.value }) : null) })
    this.app.mount(this)
  }

  disconnectedCallback(): void {
    this.app?.unmount()
    this.app = null
  }
}
