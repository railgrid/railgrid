import { defineConfig, type Plugin } from 'vite'
import vue from '@vitejs/plugin-vue'
import tailwindcss from '@tailwindcss/vite'
import { existsSync, readFileSync, watch } from 'fs'
import { join, resolve, sep } from 'path'

// Vite's file watcher always ignores '**/.git/**', and that cannot be turned
// off. When the checkout itself lives under a .git directory (a nested git
// worktree) Vite therefore sees no edits at all and keeps serving the modules
// it transformed at startup. There, watch the root ourselves and hand each
// change to Vite's watcher, which does the rest (invalidation, HMR, restart on
// a config change).
function watchInsideGitDir(): Plugin {
  return {
    name: 'watch-inside-git-dir',
    apply: 'serve',
    configureServer(server) {
      const root = server.config.root
      if (!root.split(sep).includes('.git')) return
      const skipped = /^(node_modules|dist|\.vite-cache)(\/|$)/
      const watcher = watch(root, { recursive: true }, (_event, name) => {
        if (!name || skipped.test(name)) return
        const file = join(root, name)
        server.watcher.emit(existsSync(file) ? 'change' : 'unlink', file)
      })
      server.httpServer?.once('close', () => watcher.close())
    },
  }
}

function serveLocalAgentsAddon(): Plugin {
  const distDir = resolve(__dirname, '../pkg/addons/agents/portal/dist')
  const pubDir = resolve(__dirname, '../pkg/addons/agents/portal/public')
  return {
    name: 'serve-local-agents-addon',
    apply: 'serve',
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        const cleanUrl = (req.url || '').split('?')[0]
        if (cleanUrl === '/services/portal/addons/agents/main.js') {
          const target = join(distDir, 'main.js')
          if (existsSync(target)) {
            res.statusCode = 200
            res.setHeader('Content-Type', 'application/javascript; charset=utf-8')
            res.setHeader('Cache-Control', 'no-store')
            res.end(readFileSync(target))
            return
          }
        }
        if (cleanUrl === '/services/portal/addons/agents/icon.svg') {
          const target = join(pubDir, 'icon.svg')
          if (existsSync(target)) {
            res.statusCode = 200
            res.setHeader('Content-Type', 'image/svg+xml; charset=utf-8')
            res.setHeader('Cache-Control', 'no-store')
            res.end(readFileSync(target))
            return
          }
        }
        next()
      })
    },
  }
}

export default defineConfig(() => ({
  // Always serve from /services/portal/ so URLs match whether the portal is:
  //  - served by the hub behind kcp's address (production),
  //  - or accessed directly on the Vite port
  //    (http://localhost:3000/services/portal/).
  base: '/services/portal/',
  // Production builds run npm ci while Tilt can still be serving this tree.
  // Keep optimized modules outside node_modules so reinstalling dependencies
  // cannot delete the JavaScript URLs held by an existing browser tab.
  cacheDir: resolve(__dirname, '.vite-cache/dev'),
  plugins: [vue(), tailwindcss(), watchInsideGitDir(), serveLocalAgentsAddon()],
  resolve: {
    alias: {
      '@': resolve(__dirname, 'src'),
    },
  },
  server: {
    port: 3000,
    allowedHosts: ['console.dev.kyrosos.com'],
    https: process.env.VITE_TLS_CERT && process.env.VITE_TLS_KEY
      ? {
          cert: readFileSync(process.env.VITE_TLS_CERT),
          key: readFileSync(process.env.VITE_TLS_KEY),
        }
      : undefined,
    // Vite's default deny list also has '**/.git/**', which rejects every file
    // when the checkout itself lives under a .git directory (a nested git
    // worktree). Nothing under the portal root is a .git directory.
    fs: { deny: ['.env', '.env.*', '*.{crt,pem}'] },
    proxy: {
      // The hub's services and the kcp API share one origin; in dev that
      // origin is VITE_HUB_URL. /services/portal itself is served by Vite.
      '/services/authentication': {
        target: process.env.VITE_HUB_URL || 'https://localhost:6443',
        changeOrigin: true,
        secure: false,
      },
      '/services/tenancy': {
        target: process.env.VITE_HUB_URL || 'https://localhost:6443',
        changeOrigin: true,
        secure: false,
      },
      '/services/extensions': {
        target: process.env.VITE_HUB_URL || 'https://localhost:6443',
        changeOrigin: true,
        secure: false,
      },
      '/services/management': {
        target: process.env.VITE_HUB_URL || 'https://localhost:6443',
        changeOrigin: true,
        secure: false,
      },
      // Add-ons' micro-frontends: under the portal's path, served by the hub.
      '/services/portal/addons': {
        target: process.env.VITE_HUB_URL || 'https://localhost:6443',
        changeOrigin: true,
        secure: false,
      },
      '/clusters': {
        target: process.env.VITE_HUB_URL || 'https://localhost:6443',
        changeOrigin: true,
        secure: false,
      },
    },
  },
  build: {
    outDir: 'dist',
  },
}))
