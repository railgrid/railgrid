import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function load(file, modules = {}) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  const require = name => {
    if (!(name in modules)) throw new Error(`unexpected import ${name}`)
    return modules[name]
  }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, require)
  return mod.exports
}

const sseStreamMod = await load('../portalkit/sseStream.ts')
const sse = await load('thread/sse.ts', { '../../portalkit/sseStream': sseStreamMod })
const projectImportMod = await load('projectImport.ts', { './thread/sse': sse })
const {
  normalizeCodeConnections,
  pickRepositoryResourceName,
  readCreateProjectStream,
  registerExistingCodeRepository,
} = projectImportMod

function sseStream(chunks, onCancel) {
  const encoder = new TextEncoder()
  return new ReadableStream({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(encoder.encode(chunk))
      controller.close()
    },
    cancel(reason) {
      onCancel?.(reason)
    },
  })
}

test('readCreateProjectStream handles status, created, keepalives, comments, and single-space data stripping', async () => {
  const statuses = []
  const stream = sseStream([
    ': keepalive comment\n\n',
    'event: ping\ndata: not-json-keepalive\n\n',
    'event: status\ndata:  {"message":"Cloning repo"}\n\n',
    'event: created\ndata: {"name":"billing-ui","displayName":"Billing UI"}\n\n',
  ])

  const result = await readCreateProjectStream(stream, {
    onStatus: msg => statuses.push(msg),
    mapCreated: payload => ({ name: String(payload.name), displayName: String(payload.displayName) }),
  })
  assert.deepEqual(statuses, ['Cloning repo'])
  assert.deepEqual(result, { name: 'billing-ui', displayName: 'Billing UI' })
})

test('readCreateProjectStream cancels the stream reader when an error event throws', async () => {
  let canceled = false
  const encoder = new TextEncoder()
  const stream = new ReadableStream({
    start(controller) {
      controller.enqueue(encoder.encode('event: error\ndata: {"message":"Repo access denied"}\n\n'))
    },
    cancel() {
      canceled = true
    },
  })

  await assert.rejects(
    () => readCreateProjectStream(stream, { defaultErrorMessage: 'fallback' }),
    /Repo access denied/,
  )
  assert.equal(canceled, true)
})

test('normalizeCodeConnections filters deleting entries and sorts ready first then alphabetically', () => {
  const result = normalizeCodeConnections([
    { metadata: { name: 'zeta' }, spec: { owner: 'acme' }, status: { conditions: [{ type: 'Ready', status: 'True' }] } },
    { metadata: { name: 'beta' }, status: { login: 'octocat', conditions: [{ type: 'Validated', status: 'False' }] } },
    { metadata: { name: 'alpha' }, status: { login: 'org-a', conditions: [{ type: 'Validated', status: 'True' }] } },
    { metadata: { name: 'deleting', deletionTimestamp: '2026-12-23T00:00:00Z' } },
  ])
  assert.deepEqual(result, [
    { name: 'alpha', owner: 'org-a', ready: true },
    { name: 'zeta', owner: 'acme', ready: true },
    { name: 'beta', owner: 'octocat', ready: false },
  ])
})

test('pickRepositoryResourceName prefers repo, then owner-repo, then suffixed slug', () => {
  assert.equal(pickRepositoryResourceName('Acme', 'Billing_UI', new Set()), 'billing-ui')
  assert.equal(pickRepositoryResourceName('Acme', 'Billing_UI', new Set(['billing-ui'])), 'acme-billing-ui')
  assert.equal(
    pickRepositoryResourceName('Acme', 'Billing_UI', new Set(['billing-ui', 'acme-billing-ui']), () => 'xyz123'),
    'acme-billing-ui-xyz123',
  )
})

test('registerExistingCodeRepository reuses matching repositories even when labeled by another project and creates on list failure', async () => {
  let createdManifest = null
  const reused = await registerExistingCodeRepository({
    listRepositories: async () => [
      {
        metadata: { name: 'shared-ui', labels: { 'apps.ai.railgrid.ai/project': 'existing-proj' } },
        spec: { connectionRef: 'gh', owner: 'Acme', name: 'Billing-UI' },
      },
      {
        metadata: { name: 'other-ui' },
        spec: { connectionRef: 'gh', owner: 'acme', name: 'other-ui' },
      },
    ],
    createRepository: async manifest => {
      createdManifest = manifest
      return manifest
    },
  }, { connectionRef: 'gh', owner: 'Acme', repo: 'Billing-UI' })
  assert.deepEqual(reused, { ref: 'shared-ui', name: 'Billing-UI' })
  assert.equal(createdManifest, null)

  const createdAfterListError = await registerExistingCodeRepository({
    listRepositories: async () => { throw new Error('forbidden') },
    createRepository: async manifest => {
      createdManifest = manifest
      return manifest
    },
  }, { connectionRef: 'gh', owner: 'Acme', repo: 'Ops_Portal' })
  assert.deepEqual(createdAfterListError, { ref: 'ops-portal', name: 'Ops_Portal' })
  assert.deepEqual(createdManifest, {
    apiVersion: 'code.railgrid.ai/v1alpha1',
    kind: 'Repository',
    metadata: {
      name: 'ops-portal',
      annotations: { 'code.railgrid.ai/existing-only': 'true' },
    },
    spec: { connectionRef: 'gh', owner: 'Acme', name: 'Ops_Portal' },
  })
})

test('registerExistingCodeRepository matches Railgrid-created CRs without spec.owner via status.htmlURL or connectionOwner and exports PROJECT_CLAIM_LABEL', async () => {
  assert.equal(projectImportMod.PROJECT_CLAIM_LABEL, 'apps.ai.railgrid.ai/project')

  // Matches via status.htmlURL (with trailing slash / .git stripped) when spec.owner is omitted.
  const viaHTML = await registerExistingCodeRepository({
    listRepositories: async () => [
      {
        metadata: { name: 'mono-html' },
        spec: { connectionRef: 'gh', name: 'Monorepo' },
        status: { htmlURL: 'https://github.com/Acme/Monorepo.git/' },
      },
    ],
    createRepository: async () => { throw new Error('should reuse existing CR') },
  }, { connectionRef: 'gh', owner: 'acme', repo: 'monorepo' })
  assert.deepEqual(viaHTML, { ref: 'mono-html', name: 'monorepo' })

  // Matches via connectionOwner when both spec.owner and status.htmlURL are omitted.
  const viaConnOwner = await registerExistingCodeRepository({
    listRepositories: async () => [
      {
        metadata: { name: 'mono-conn' },
        spec: { connectionRef: 'gh', name: 'Monorepo' },
      },
    ],
    createRepository: async () => { throw new Error('should reuse existing CR') },
  }, { connectionRef: 'gh', owner: 'Acme', repo: 'Monorepo', connectionOwner: 'acme' })
  assert.deepEqual(viaConnOwner, { ref: 'mono-conn', name: 'Monorepo' })

  // Does NOT reuse when spec.owner is omitted and neither htmlURL nor connectionOwner matches.
  let created = false
  const noMatch = await registerExistingCodeRepository({
    listRepositories: async () => [
      {
        metadata: { name: 'other-owner-mono' },
        spec: { connectionRef: 'gh', name: 'Monorepo' },
        status: { htmlURL: 'https://github.com/other-org/Monorepo' },
      },
    ],
    createRepository: async manifest => {
      created = true
      return manifest
    },
  }, { connectionRef: 'gh', owner: 'acme', repo: 'Monorepo', connectionOwner: 'different-org' })
  assert.equal(created, true)
  assert.equal(noMatch.ref, 'monorepo')

  // Does NOT let connectionOwner override an explicit status.htmlURL owner mismatch.
  let createdMismatch = false
  const mismatch = await registerExistingCodeRepository({
    listRepositories: async () => [
      {
        metadata: { name: 'other-org-mono' },
        spec: { connectionRef: 'gh', name: 'Monorepo' },
        status: { htmlURL: 'https://github.com/other-org/Monorepo' },
      },
    ],
    createRepository: async manifest => {
      createdMismatch = true
      return manifest
    },
  }, { connectionRef: 'gh', owner: 'acme', repo: 'Monorepo', connectionOwner: 'acme' })
  assert.equal(createdMismatch, true)
  assert.equal(mismatch.ref, 'monorepo')
})
