import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)
const projectImportSource = await readFile(path.join(here, '../agentkit/projectImport.ts'), 'utf8')
const projectImportMod = { exports: {} }
new Function('module', 'exports', 'require', ts.transpileModule(projectImportSource, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
}).outputText)(projectImportMod, projectImportMod.exports, () => ({}))

const source = await readFile(path.join(here, 'devAddonDiagnostics.ts'), 'utf8')
const { outputText } = ts.transpileModule(source, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})
const mod = { exports: {} }
new Function('module', 'exports', 'require', outputText)(mod, mod.exports, name => {
  if (name === '@/agentkit/projectImport') return projectImportMod.exports
  if (name === '@/auth/session') return { authFetch: async () => new Response('', { status: 404 }) }
  throw new Error(`unexpected import ${name}`)
})
const diag = mod.exports

test('findDevAddonProject matches the development AddonRequest for the add-on and fails silently', async () => {
  const fetcher = async url => {
    assert.equal(url, '/clusters/c-1/apis/extensions.railgrid.ai/v1alpha1/addonrequests')
    return new Response(JSON.stringify({
      items: [
        {
          metadata: { labels: { 'apps.ai.railgrid.ai/project': 'railframe', 'apps.ai.railgrid.ai/addon-stage': 'production' } },
          status: { addon: 'addon-prod' },
        },
        {
          metadata: { labels: { 'apps.ai.railgrid.ai/project': 'railframe', 'apps.ai.railgrid.ai/addon-stage': 'development' } },
          status: { addon: 'addon-dev' },
        },
      ],
    }), { status: 200 })
  }
  assert.equal(await diag.findDevAddonProject('c-1', 'addon-dev', fetcher), 'railframe')
  assert.equal(await diag.findDevAddonProject('c-1', 'addon-missing', fetcher), '')
  assert.equal(await diag.findDevAddonProject('c-1', 'addon-dev', async () => new Response('', { status: 403 })), '')
  assert.equal(await diag.findDevAddonProject('c-1', 'addon-dev', async () => { throw new Error('offline') }), '')

  // Missing project label returns ''.
  const noLabel = async () => new Response(JSON.stringify({
    items: [{ metadata: { labels: { 'apps.ai.railgrid.ai/addon-stage': 'development' } }, status: { addon: 'addon-dev' } }],
  }), { status: 200 })
  assert.equal(await diag.findDevAddonProject('c-1', 'addon-dev', noLabel), '')

  // Missing stage label is ignored (matches hub's strict IsDevelopmentAddon check).
  const noStage = async () => new Response(JSON.stringify({
    items: [{ metadata: { labels: { 'apps.ai.railgrid.ai/project': 'railframe' } }, status: { addon: 'addon-dev' } }],
  }), { status: 200 })
  assert.equal(await diag.findDevAddonProject('c-1', 'addon-dev', noStage), '')

  // Terminating requests are skipped in favor of a live one.
  const terminatingFirst = async () => new Response(JSON.stringify({
    items: [
      { metadata: { deletionTimestamp: '2026-12-31T13:00:00Z', labels: { 'apps.ai.railgrid.ai/project': 'old-project', 'apps.ai.railgrid.ai/addon-stage': 'development' } }, status: { addon: 'addon-dev' } },
      { metadata: { labels: { 'apps.ai.railgrid.ai/project': 'new-project', 'apps.ai.railgrid.ai/addon-stage': 'development' } }, status: { addon: 'addon-dev' } },
    ],
  }), { status: 200 })
  assert.equal(await diag.findDevAddonProject('c-1', 'addon-dev', terminatingFirst), 'new-project')
})

test('fetchDevServerProcess unwraps the verb result envelope and selects addon component', async () => {
  const fetcher = async url => {
    assert.equal(url, '/clusters/c-1/apis/apps.ai.railgrid.ai/v1alpha1/projects/railframe/development-status')
    return new Response(JSON.stringify({
      result: {
        developmentProcesses: {
          worker: { configured: true, running: true, portReachable: true },
          addon: { configured: true, running: false, portReachable: false, logTail: 'undefined: Foo' },
        },
      },
    }), { status: 200 })
  }
  const proc = await diag.fetchDevServerProcess('c-1', 'railframe', fetcher)
  assert.deepEqual(proc, { configured: true, running: false, portReachable: false, logTail: 'undefined: Foo' })
  assert.equal(diag.isDevServerStopped(proc), true)
  assert.equal(diag.isDevServerStopped({ configured: true, running: true, portReachable: false }), false)
  assert.equal(diag.isDevServerStopped({ configured: false, running: false, portReachable: false }), false)

  // Non-wrapped response also works cleanly.
  const flat = await diag.fetchDevServerProcess('c-1', 'railframe', async () => new Response(JSON.stringify({
    developmentProcesses: { beta: { configured: true, running: true, portReachable: true }, alpha: { configured: true, running: false, portReachable: false } },
  }), { status: 200 }))
  assert.equal(flat.running, false)

  // Errors return null.
  assert.equal(await diag.fetchDevServerProcess('c-1', 'railframe', async () => new Response('', { status: 404 })), null)
  assert.equal(await diag.fetchDevServerProcess('c-1', 'railframe', async () => { throw new Error('network') }), null)
})

test('buildDevServerFixDraft formats prompt and respects maxLength by keeping log tail', () => {
  const short = diag.buildDevServerFixDraft('Railframe (dev)', 'railframe', 'line 1\nFAIL: exit status 1')
  assert.match(short, /Railframe \(dev\)/)
  assert.match(short, /project railframe/)
  assert.match(short, /FAIL: exit status 1/)

  const longLog = 'x'.repeat(500) + '\nEND_ERROR'
  const capped = diag.buildDevServerFixDraft('Railframe (dev)', 'railframe', longLog, 220)
  assert.ok(capped.length <= 220)
  assert.match(capped, /END_ERROR/)

  const noLog = diag.buildDevServerFixDraft('Railframe (dev)', '', '')
  assert.equal(noLog, 'The development add-on server for Railframe (dev) stopped while rebuilding. Please diagnose and fix the error.')
})
