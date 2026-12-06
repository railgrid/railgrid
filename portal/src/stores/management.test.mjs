import assert from 'node:assert/strict'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import test from 'node:test'
import { createServer } from 'vite'
import { createPinia, setActivePinia } from 'pinia'

const values = new Map()
globalThis.localStorage = {
  getItem: (key) => values.get(key) ?? null,
  setItem: (key, value) => values.set(key, String(value)),
  removeItem: (key) => values.delete(key),
  clear: () => values.clear(),
}

const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-management-store'),
  configFile: false,
  optimizeDeps: { noDiscovery: true },
  root: new URL('../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})
const { useManagementStore } = await vite.ssrLoadModule('/src/stores/management.ts')
const { useAuthStore } = await vite.ssrLoadModule('/src/stores/auth.ts')
test.after(() => vite.close())

// signIn stores a session the way a login does, then builds fresh stores.
function signIn(email = 'alice@example.test') {
  values.clear()
  values.set('railgrid-auth', JSON.stringify({ idToken: 'bearer-1', expiresAt: 0, email, userId: email, clusterName: '' }))
  setActivePinia(createPinia())
  return { auth: useAuthStore(), management: useManagementStore() }
}

// hub answers every request with the given statuses in turn, and records them.
function hub(...statuses) {
  const calls = []
  globalThis.fetch = async (url, init) => {
    calls.push({ url: String(url), authorization: new Headers(init?.headers).get('Authorization') })
    const status = statuses[Math.min(calls.length, statuses.length) - 1]
    return new Response(status === 200 ? JSON.stringify({ user: 'alice' }) : '', { status })
  }
  return calls
}

test('a 200 from the access endpoint makes the caller a manager, asked once with the bearer', async () => {
  const { management } = signIn()
  const calls = hub(200)
  assert.equal(management.isManager, null, 'unknown until asked')
  const [first, second] = await Promise.all([management.checkAccess(), management.checkAccess()])
  assert.equal(first, true)
  assert.equal(second, true)
  assert.equal(management.isManager, true)
  assert.equal(await management.checkAccess(), true)
  assert.deepEqual(calls, [{ url: '/services/management/access', authorization: 'Bearer bearer-1' }],
    'concurrent and later callers share the one probe')
})

test('a 403 leaves the caller a non-manager, quietly', async () => {
  const { management } = signIn()
  const calls = hub(403)
  assert.equal(await management.checkAccess(), false)
  assert.equal(management.isManager, false)
  assert.equal(calls.length, 1)
})

test('any other answer, or no answer, is a no', async () => {
  for (const status of [204, 404, 500]) {
    const { management } = signIn()
    hub(status)
    assert.equal(await management.checkAccess(), false, `HTTP ${status}`)
    assert.equal(management.isManager, false)
  }
  const { management } = signIn()
  globalThis.fetch = async () => { throw new TypeError('network down') }
  assert.equal(await management.checkAccess(), false)
  assert.equal(management.isManager, false)
})

test('logout and an account change forget the answer, and a stale probe cannot restore it', async () => {
  const { auth, management } = signIn()
  hub(200)
  assert.equal(await management.checkAccess(), true)
  auth.logout()
  assert.equal(management.isManager, null, 'cleared synchronously on logout')

  const next = signIn('bob@example.test')
  let release
  globalThis.fetch = () => new Promise(resolve => { release = () => resolve(new Response('{}', { status: 200 })) })
  const stale = next.management.checkAccess()
  await new Promise(resolve => setTimeout(resolve, 0))
  next.auth.user = { email: 'carol@example.test', userId: 'carol' }
  assert.equal(next.management.isManager, null)
  release()
  assert.equal(await stale, false, 'the previous identity\'s answer is discarded')
  assert.equal(next.management.isManager, null)

  const calls = hub(403)
  assert.equal(await next.management.checkAccess(), false, 'the new identity is asked again')
  assert.equal(calls.length, 1)
})
