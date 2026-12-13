import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { existsSync } from 'fs'
import { resolve } from 'path'

// The console loads this add-on as one classic <script>, main.js, and waits
// for the add-on's custom element to be defined. So the build is a single
// IIFE named exactly main.js, whose side effect is customElements.define.
//
// @portal is the console's shared UI kit (portalkit), conversation kit
// (agentkit), and add-on contract (addons/). Inside the railgrid repository
// it is the console's own source, one copy for every add-on. An add-on
// exported from it carries copies in src/portalkit, src/agentkit, and
// src/addons, and @portal is src. tsconfig.json lists the same two places
// in the same order. vue and the icons are pinned to this project's copies:
// two Vues in one bundle do not share reactivity.
const vendored = resolve(__dirname, 'src')
const portal = existsSync(resolve(vendored, 'portalkit')) ? vendored : resolve(__dirname, '../../../../portal/src')

export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: { '@portal': portal },
    dedupe: ['vue', 'lucide-vue-next', 'dompurify', 'marked'],
  },
  // Library mode leaves Vue's feature flags and NODE_ENV unreplaced; a bare
  // <script> has no `process`.
  define: {
    'process.env.NODE_ENV': JSON.stringify('production'),
    __VUE_OPTIONS_API__: 'false',
    __VUE_PROD_DEVTOOLS__: 'false',
    __VUE_PROD_HYDRATION_MISMATCH_DETAILS__: 'false',
  },
  build: {
    outDir: 'dist',
    // dist/.gitkeep keeps the directory the Go binary embeds.
    emptyOutDir: false,
    target: 'es2022',
    cssCodeSplit: false,
    lib: {
      entry: 'src/main.ts',
      formats: ['iife'],
      name: 'RailgridAddonQuickstart',
      fileName: () => 'main.js',
    },
    rollupOptions: { output: { inlineDynamicImports: true } },
  },
})
