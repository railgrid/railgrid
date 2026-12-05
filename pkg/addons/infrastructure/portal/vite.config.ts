import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { resolve } from 'path'

// The console loads this add-on as one classic <script>,
// /services/portal/addons/infrastructure/main.js, and waits for the custom element
// <railgrid-addon-infrastructure> to be defined. So the build is a single IIFE named
// exactly main.js, whose side effect is customElements.define.
//
// The shared UI kit is the console's own (portal/src/portalkit), imported
// from source so there is one copy to keep. Its files sit outside this
// project, so vue and the icons are pinned to this project's copies: two
// Vues in one bundle do not share reactivity.
const portal = resolve(__dirname, '../../../../portal/src')

export default defineConfig({
  plugins: [vue()],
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
  base: '/services/portal/addons/infrastructure/',
  build: {
    outDir: 'dist',
    // dist/.gitkeep keeps the directory the Go binary embeds.
    emptyOutDir: false,
    target: 'es2022',
    cssCodeSplit: false,
    lib: {
      entry: 'src/main.ts',
      formats: ['iife'],
      name: 'RailgridAddonInfrastructure',
      fileName: () => 'main.js',
    },
    rollupOptions: { output: { inlineDynamicImports: true } },
  },
})
