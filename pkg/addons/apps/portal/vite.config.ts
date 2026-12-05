import { defineConfig, type Plugin } from 'vite'
import vue from '@vitejs/plugin-vue'
import tailwindcss from '@tailwindcss/vite'
import { resolve } from 'path'

// The console loads this add-on as one classic <script>,
// /services/portal/addons/apps/main.js, and waits for the custom element
// <railgrid-addon-apps> to be defined. So the build is a single IIFE named
// exactly main.js, whose side effect is customElements.define.
//
// The shared UI kits are the console's own (portal/src/portalkit and
// portal/src/agentkit), imported from source so there is one copy to keep.
// Their files sit outside this project, so vue and the icons are pinned to
// this project's copies: two Vues in one bundle do not share reactivity.
//
// App Studio's v1 pages are written in Tailwind utilities, compiled into the
// bundle (src/style.css, scoped to the element by src/styles.ts), as v1 did.
const portal = resolve(__dirname, '../../../../portal/src')

// The components' own <style> blocks come out of a library build as a
// separate .css file, which the console never loads: it loads main.js only.
// This puts that CSS into main.js, added to the document once when the
// script runs.
function injectComponentCSS(): Plugin {
  return {
    name: 'railgrid-inject-component-css',
    apply: 'build',
    enforce: 'post',
    generateBundle(_options, bundle) {
      const assets = Object.values(bundle).filter(file => file.type === 'asset' && file.fileName.endsWith('.css'))
      const entry = Object.values(bundle).find(file => file.type === 'chunk' && file.isEntry)
      if (!assets.length || !entry || entry.type !== 'chunk') return
      const css = assets.map(asset => (asset.type === 'asset' ? String(asset.source) : '')).join('\n')
      for (const asset of assets) delete bundle[asset.fileName]
      const id = 'railgrid-addon-apps-components-css'
      entry.code = `(function(){if(typeof document==="undefined"||document.getElementById(${JSON.stringify(id)}))return;var s=document.createElement("style");s.id=${JSON.stringify(id)};s.textContent=${JSON.stringify(css)};document.head.appendChild(s)})();\n` + entry.code
    },
  }
}

export default defineConfig({
  plugins: [vue(), tailwindcss(), injectComponentCSS()],
  resolve: {
    alias: { '@portal': portal },
    dedupe: ['vue', 'lucide-vue-next'],
  },
  // Library mode leaves Vue's feature flags and NODE_ENV unreplaced; a bare
  // <script> has no `process`.
  define: {
    'process.env.NODE_ENV': JSON.stringify('production'),
    __VUE_OPTIONS_API__: 'false',
    __VUE_PROD_DEVTOOLS__: 'false',
    __VUE_PROD_HYDRATION_MISMATCH_DETAILS__: 'false',
  },
  base: '/services/portal/addons/apps/',
  build: {
    outDir: 'dist',
    // dist/.gitkeep keeps the directory the Go binary embeds.
    emptyOutDir: false,
    target: 'es2022',
    cssCodeSplit: false,
    lib: {
      entry: 'src/main.ts',
      formats: ['iife'],
      name: 'RailgridAddonApps',
      fileName: () => 'main.js',
    },
    rollupOptions: { output: { inlineDynamicImports: true } },
  },
})
