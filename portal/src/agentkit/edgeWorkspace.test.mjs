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
const projectImport = await load('projectImport.ts', { './thread/sse': sse })
const { createClusterEdgeWorkspaceClient } = await load('edgeWorkspace.ts', { './projectImport': projectImport })

function jsonResponse(status, payload) {
  return new Response(JSON.stringify(payload), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

test('edgeWorkspace readFailure extracts verbs.WriteError object messages and never renders [object Object]', async () => {
  const client = createClusterEdgeWorkspaceClient(
    'c1',
    async (url) => {
      if (url.endsWith('/studios/studio')) return jsonResponse(200, { metadata: { name: 'studio' } })
      if (url.includes('discover-monorepo')) {
        return jsonResponse(403, {
          error: { code: 'Forbidden', message: 'repository access denied' },
        })
      }
      if (url.includes('import-repository-list')) {
        return jsonResponse(500, {
          error: { code: 'InternalError' },
        })
      }
      return jsonResponse(400, { error: 'plain string error' })
    },
    async () => {},
  )

  await assert.rejects(
    () => client.discoverMonorepo({ existingRepositoryRef: 'mono' }),
    (err) => {
      assert.equal(err.status, 403)
      assert.equal(err.message, 'repository access denied')
      assert.ok(!err.message.includes('[object Object]'))
      return true
    },
  )

  await assert.rejects(
    () => client.listImportRepositories(),
    (err) => {
      assert.equal(err.status, 500)
      assert.equal(err.message, 'InternalError')
      return true
    },
  )

  await assert.rejects(
    () => client.listCodeConnections(),
    (err) => {
      assert.equal(err.status, 400)
      assert.equal(err.message, 'plain string error')
      return true
    },
  )
})

test('edgeWorkspace uploadHostedProjectFiles reads conflict from error.details.conflict with ownerProject and falls back to error.conflict', async () => {
  let call = 0
  const client = createClusterEdgeWorkspaceClient(
    'c1',
    async () => {
      call += 1
      if (call === 1) {
        return jsonResponse(409, {
          requestID: 'req-1',
          addon: 'apps',
          verb: 'files-upload',
          error: {
            code: 'Conflict',
            message: 'file owned by sibling project',
            details: {
              conflict: {
                code: 'OwnedBySiblingProject',
                path: 'apps/api/main.go',
                ownerProject: 'api-svc',
              },
            },
          },
        })
      }
      return jsonResponse(409, {
        error: {
          code: 'Conflict',
          message: 'target exists',
          conflict: {
            code: 'target_exists',
            path: 'src/index.ts',
            changedFiles: ['src/index.ts'],
          },
        },
      })
    },
    async () => {},
  )

  await assert.rejects(
    () => client.uploadHostedProjectFiles('web-app', [{ name: 'apps/api/main.go', content: 'x' }]),
    (err) => {
      assert.equal(err.status, 409)
      assert.equal(err.message, 'file owned by sibling project')
      assert.deepEqual(err.conflict, {
        code: 'OwnedBySiblingProject',
        path: 'apps/api/main.go',
        ownerProject: 'api-svc',
      })
      return true
    },
  )

  await assert.rejects(
    () => client.uploadHostedProjectFiles('web-app', [{ name: 'src/index.ts', content: 'x' }]),
    (err) => {
      assert.equal(err.status, 409)
      assert.deepEqual(err.conflict, {
        code: 'target_exists',
        path: 'src/index.ts',
        changedFiles: ['src/index.ts'],
      })
      return true
    },
  )
})
