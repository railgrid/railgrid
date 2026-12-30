import assert from 'node:assert/strict'
import test from 'node:test'
import { checkObjectIdentity, createKubeClient } from './kube.ts'

const REF = { group: 'worksuite.railgrid.ai', version: 'v1alpha1', resource: 'documents' }
const UID = '550e8400-e29b-41d4-a716-446655440000'
const OTHER_UID = '6ba7b810-9dad-11d1-80b4-00c04fd430c8'

function mockClient(status, body) {
  return createKubeClient({
    cluster: 'team1',
    fetch: async () => new Response(JSON.stringify(body), {
      status,
      headers: { 'Content-Type': 'application/json' },
    }),
  })
}

test('checkObjectIdentity supports CRD and addon endpoint response shapes', async () => {
  assert.equal(await checkObjectIdentity(mockClient(200, { metadata: { name: 'd1', uid: UID } }), REF, 'd1', UID), 'current')
  assert.equal(await checkObjectIdentity(mockClient(200, { metadata: { name: 'd1', uid: OTHER_UID } }), REF, 'd1', UID), 'replaced')

  assert.equal(await checkObjectIdentity(mockClient(200, { result: { metadata: { name: 'd1', uid: UID } } }), REF, 'd1', UID), 'current')
  assert.equal(await checkObjectIdentity(mockClient(200, { result: { metadata: { name: 'd1', uid: OTHER_UID } } }), REF, 'd1', UID), 'replaced')

  assert.equal(await checkObjectIdentity(mockClient(200, { result: { uid: UID, title: 'Spec' } }), REF, UID, UID), 'current')
  assert.equal(await checkObjectIdentity(mockClient(200, { result: { uid: OTHER_UID, title: 'Other' } }), REF, UID, UID), 'replaced')

  assert.equal(
    await checkObjectIdentity(mockClient(200, { metadata: { uid: UID }, result: { uid: OTHER_UID } }), REF, 'd1', UID),
    'current',
  )
  assert.equal(await checkObjectIdentity(mockClient(200, { result: { title: 'No UID' } }), REF, 'd1', UID), 'replaced')
  assert.equal(await checkObjectIdentity(mockClient(200, { metadata: { name: 'd1', uid: '' } }), REF, 'd1', ''), 'replaced')
  assert.equal(await checkObjectIdentity(mockClient(200, { result: { uid: '' } }), REF, 'd1', ''), 'replaced')
  assert.equal(await checkObjectIdentity(mockClient(200, { metadata: { name: 'd1', uid: UID } }), REF, 'd1', ''), 'replaced')
})

test('checkObjectIdentity maps HTTP errors including addon.Fail envelopes', async () => {
  assert.equal(
    await checkObjectIdentity(mockClient(404, { error: { code: 'NotFound', message: 'missing' } }), REF, 'd1', UID),
    'missing',
  )
  assert.equal(
    await checkObjectIdentity(mockClient(403, { error: { code: 'Forbidden', message: 'denied' } }), REF, 'd1', UID),
    'forbidden',
  )
  assert.equal(
    await checkObjectIdentity(mockClient(500, { error: { code: 'Internal', message: 'boom' } }), REF, 'd1', UID),
    'unknown',
  )
})
