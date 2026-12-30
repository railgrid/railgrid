import { createApp } from 'vue'
import { createPinia } from 'pinia'
import App from './App.vue'
import { router } from './router'
import { chunkRecoveryAttemptCount, recoverFromChunkError } from './router/chunkRecovery'
import { initTheme } from './stores/theme'
import { initPlatformClass } from './lib/platform'
// Self-hosted webfonts. Imported before main.css so @font-face rules are
// registered ahead of the stylesheet that references them.
import '@fontsource-variable/instrument-sans' // UI / body
import '@fontsource-variable/archivo/wdth.css' // brand display (width axis)
import '@fontsource/ibm-plex-mono/400.css' // data / mono
import '@fontsource/ibm-plex-mono/500.css'
import '@fontsource/ibm-plex-mono/600.css'
import './assets/main.css'
import { ensureTooltips } from './portalkit/tooltip'
import { installMarkdownRuntime } from './lib/registerMarkdownRuntime'
import { installTelemetry } from './telemetry/install'

// Apply theme before mount to prevent flash
initTheme()
initPlatformClass()
ensureTooltips()
installMarkdownRuntime()

if (typeof window !== 'undefined') {
  window.addEventListener('vite:preloadError', () => {
    const attemptsBefore = chunkRecoveryAttemptCount()
    setTimeout(() => {
      if (chunkRecoveryAttemptCount() !== attemptsBefore) return
      recoverFromChunkError(window.location.pathname + window.location.search)
    }, 0)
  })
}

const app = createApp(App)
app.use(createPinia())
app.use(router)
installTelemetry(router)
app.mount('#app')
