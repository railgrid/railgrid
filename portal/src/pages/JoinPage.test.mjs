import assert from 'node:assert/strict'
import fs from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
import { validPortalNext } from '../auth/portalNext.ts'

const source = fs.readFileSync(new URL('./JoinPage.vue', import.meta.url), 'utf8')
const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)[1]
const parsed = ts.createSourceFile('JoinPage.ts', script, ts.ScriptTarget.Latest, true)

function loadComputed(name, context) {
  const stmt = parsed.statements.find((node) =>
    ts.isVariableStatement(node) &&
    node.declarationList.declarations.some((d) => ts.isIdentifier(d.name) && d.name.text === name))
  assert.ok(stmt, `${name} exists in JoinPage.vue`)
  const code = ts.transpileModule(stmt.getText(parsed), {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.None },
  }).outputText
  return runInNewContext(`${code}\n${name}`, { computed: (fn) => fn(), ...context })
}

function loadFunction(name, context) {
  const decl = parsed.statements.find((node) => ts.isFunctionDeclaration(node) && node.name?.text === name)
  assert.ok(decl, `${name} exists in JoinPage.vue`)
  const code = ts.transpileModule(decl.getText(parsed), {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.None },
  }).outputText
  return runInNewContext(`${code}\n${name}`, context)
}

test('validPortalNext rejects /join/<token> so signed invite tokens never leak into returnTo', () => {
  assert.equal(validPortalNext('/join/abc.def'), null)
  assert.equal(validPortalNext('/join'), null)
  assert.equal(validPortalNext('/org-1/workspaces'), '/org-1/workspaces')
  assert.equal(validPortalNext('/org-1/ws-1'), '/org-1/ws-1')
})

test('JoinPage classifies matching vs mismatched signed-in accounts and formats invite copy', () => {
  const base = {
    auth: { token: 'tok', user: { email: 'friend@example.com' }, self: null },
    lookup: {
      value: {
        status: 'pending',
        organization: { uuid: 'org-1', name: 'Acme' },
        workspace: { uuid: 'ws-1', name: 'staging' },
        inviterName: 'Alice',
        email: 'FRIEND@example.com',
        role: 'member',
        targetPath: '/org-1/ws-1',
      },
    },
    signedInEmail: { value: 'friend@example.com' },
    inviteEmail: { value: 'FRIEND@example.com' },
    orgName: { value: 'Acme' },
    isLiveInvite: { value: true },
    validPortalNext,
  }

  assert.equal(loadComputed('isSignedInMatch', base), true)
  assert.equal(loadComputed('isSignedInMismatch', { ...base, isSignedInMatch: { value: true } }), false)
  assert.equal(loadComputed('eyebrowText', base), 'Alice invited you')
  assert.equal(loadComputed('subtitleText', base), "You'll join staging in Acme as a member.")
  assert.equal(loadComputed('destinationName', base), 'staging')
  assert.equal(loadComputed('targetPath', base), '/org-1/ws-1')
  assert.equal(loadComputed('targetPath', { ...base, lookup: { value: { targetPath: '/join/evil' } } }), '/')

  const mismatch = { ...base, signedInEmail: { value: 'other@example.com' } }
  assert.equal(loadComputed('isSignedInMatch', mismatch), false)
  assert.equal(loadComputed('isSignedInMismatch', { ...mismatch, isSignedInMatch: { value: false } }), true)
})

test('JoinPage continueWithSSO stores returnTo and forwards login_hint and force flag', () => {
  const savedNext = []
  const redirects = []
  const continueWithSSO = loadFunction('continueWithSSO', {
    lookup: { value: { email: 'friend@example.com', targetPath: '/org-1/ws-1' } },
    inviteEmail: { value: 'friend@example.com' },
    targetPath: { value: '/org-1/ws-1' },
    rememberPortalNext: (p) => savedNext.push(p),
    startOIDCRedirect: (opts) => redirects.push(JSON.parse(JSON.stringify(opts))),
  })

  continueWithSSO(false)
  continueWithSSO(true)
  assert.deepEqual(savedNext, ['/org-1/ws-1', '/org-1/ws-1'])
  assert.deepEqual(redirects, [
    { force: false, loginHint: 'friend@example.com' },
    { force: true, loginHint: 'friend@example.com' },
  ])
})

test('JoinPage trims each email candidate and derives alertState across lifecycle states', () => {
  assert.equal(
    loadComputed('signedInEmail', {
      auth: { user: { email: '   ' }, self: { email: ' self@example.com ' } },
    }),
    'self@example.com',
  )
  assert.equal(
    loadComputed('alertState', { errorMessage: { value: 'Network down' }, lookup: { value: null } })?.title,
    'Could not check invite',
  )
  assert.equal(
    loadComputed('alertState', { errorMessage: { value: null }, lookup: { value: { status: 'expired' } } })?.tone,
    'warning',
  )
  assert.equal(
    loadComputed('alertState', { errorMessage: { value: null }, lookup: { value: { status: 'revoked' } } })?.title,
    'This invite is no longer active',
  )
  assert.equal(
    loadComputed('alertState', { errorMessage: { value: null }, lookup: { value: { status: 'rate_limited' } } })?.retryable,
    true,
  )
  assert.equal(
    loadComputed('alertState', { errorMessage: { value: null }, lookup: { value: { status: 'invalid' } } })?.retryable,
    false,
  )
  const unknownAlert = loadComputed('alertState', { errorMessage: { value: null }, lookup: { value: { status: 'unexpected_future_status' } } })
  assert.equal(unknownAlert?.title, 'Invite link not valid')
  assert.equal(unknownAlert?.retryable, false)
  assert.equal(
    loadComputed('alertState', { errorMessage: { value: null }, lookup: { value: { status: 'pending' } } }),
    null,
  )
})

test('JoinPage template handles all invite lifecycle states cleanly inside AuthShell', () => {
  assert.match(source, /<AuthShell show-theme-toggle>/)
  assert.match(source, /k-spin/)
  assert.match(source, /aria-busy="true"/)
  assert.match(source, /role="alert"/)
  assert.match(source, /This invite link expired/)
  assert.match(source, /This invite is no longer active/)
  assert.match(source, /Invite link not valid/)
  assert.match(source, /Signed in with a different account/)
  assert.match(source, /Switch account/)
  assert.match(source, /Finish signing in once to activate this invitation/)
})
