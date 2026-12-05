// <railgrid-addon-apps>: a Vue app in the element's light DOM, so the
// console's own styles and tokens reach it. The console sets
// `railgridContext` before attaching the element and again whenever the
// address or the theme changes; the app renders from it.
//
// As in v1, the element also holds the overlay root that the pages' Vue
// Teleports target (#app-studio-overlay-root): the add-on's Tailwind output
// is scoped to the element, so an overlay teleported to <body> would lose it.

import { createApp, h, shallowRef, type App as VueApp } from 'vue'
import App from './App.vue'
import { ensureAppStudioStyles } from './styles'
import type { RailgridContext } from './types'

export const OVERLAY_ROOT_ID = 'app-studio-overlay-root'

export class AppsElement extends HTMLElement {
  private app: VueApp | null = null
  private mountPoint: HTMLDivElement | null = null
  private overlayRoot: HTMLDivElement | null = null
  private context = shallowRef<RailgridContext | null>(null)

  set railgridContext(value: RailgridContext | null) {
    this.context.value = value
  }
  get railgridContext(): RailgridContext | null {
    return this.context.value
  }

  connectedCallback(): void {
    if (this.app) return
    ensureAppStudioStyles()
    this.style.display = 'block'
    this.style.height = '100%'
    this.style.width = '100%'
    this.style.minHeight = '0'
    this.mountPoint = document.createElement('div')
    this.mountPoint.className = 'apps-vue-root h-full min-h-0 w-full'
    this.overlayRoot = document.createElement('div')
    this.overlayRoot.id = OVERLAY_ROOT_ID
    this.overlayRoot.className = 'app-studio-overlay-root'
    this.appendChild(this.mountPoint)
    this.appendChild(this.overlayRoot)
    this.app = createApp({ render: () => h(App, { ctx: this.context.value, host: this }) })
    this.app.mount(this.mountPoint)
  }

  disconnectedCallback(): void {
    this.app?.unmount()
    this.app = null
    this.mountPoint?.remove()
    this.mountPoint = null
    this.overlayRoot?.remove()
    this.overlayRoot = null
  }
}
