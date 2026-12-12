import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)
async function load(file) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  new Function('module', 'exports', outputText)(mod, mod.exports)
  return mod.exports
}
const { resolveAddonTarget, legacyAppsRedirectPath } = await load('addonNavigation.ts')
const { addonTargetHref, followAddonTarget, isPlainClick } = await load('addonLinks.ts')

const bound = name => ['ai', 'agents', 'edges', 'code'].includes(name)
const resolve = target => resolveAddonTarget(target, bound)

test('a bound add-on resolves to its page below the workspace', () => {
  assert.deepEqual(resolve({ addon: 'ai' }), { path: '/addons/ai', query: {}, hash: '' })
  assert.deepEqual(resolve({ addon: 'ai', path: 'models' }), { path: '/addons/ai/models', query: {}, hash: '' })
  assert.deepEqual(resolve({ addon: 'ai', path: '/create/model' }), { path: '/addons/ai/create/model', query: {}, hash: '' })
  assert.deepEqual(resolve({ addon: 'agents', path: 'agents/a1/config?tab=tools&x=1#models' }), {
    path: '/addons/agents/agents/a1/config', query: { tab: 'tools', x: '1' }, hash: '#models',
  })
  assert.deepEqual(resolve({ addon: 'edges', path: 'schedule:daily/a%20b' }), { path: '/addons/edges/schedule:daily/a%20b', query: {}, hash: '' })
})

test('the console pages are a closed set', () => {
  assert.deepEqual(resolve({ console: 'home' }), { path: '/', query: {}, hash: '' })
  assert.deepEqual(resolve({ console: 'mcp' }), { path: '/mcp', query: {}, hash: '' })
  for (const page of ['settings', 'management', '/', '../x', 'toString', '__proto__', 'constructor', '']) {
    assert.equal(resolve({ console: page }), null, page)
  }
  assert.equal(resolve({ console: 'home', addon: 'ai' }), null)
})

test('an add-on the workspace has not bound leads to the catalog, which says so', () => {
  assert.deepEqual(resolve({ addon: 'apps', path: 'projects/p1' }), { path: '/addons', query: { addon: 'apps' }, hash: '', missing: 'apps' })
})

test('nothing leaves the workspace', () => {
  for (const target of [
    null, undefined, 'ai', ['ai'], {},
    { addon: '' }, { addon: 'AI' }, { addon: '../ai' }, { addon: 'ai/models' }, { addon: '-ai' }, { addon: 'a'.repeat(64) },
    { addon: 'ai', path: '../agents' },
    { addon: 'ai', path: 'models/../../agents' },
    { addon: 'ai', path: '%2e%2e/agents' },
    { addon: 'ai', path: '.' },
    { addon: 'ai', path: 'a//b' },
    { addon: 'ai', path: '//evil.example/x' },
    { addon: 'ai', path: 'a%2Fb' },
    { addon: 'ai', path: 'a%5Cb' },
    { addon: 'ai', path: 'a\\b' },
    { addon: 'ai', path: 'a b' },
    { addon: 'ai', path: 'a\nb' },
    { addon: 'ai', path: 'https://evil.example' },
    { addon: 'ai', path: 'a/<script>' },
    { addon: 'ai', path: 'a"b' },
    { addon: 'ai', path: '%zz' },
    { addon: 'ai', path: 42 },
    { addon: 'ai', path: 'x'.repeat(2049) },
    { addon: 'ai', href: '/elsewhere' },
  ]) {
    assert.equal(resolve(target), null, JSON.stringify(target))
  }
})

test('a scheme-looking first segment stays a segment below the add-on', () => {
  // "https:" is a legal segment; it can only ever be below /addons/ai.
  assert.deepEqual(resolve({ addon: 'ai', path: 'https:' }), { path: '/addons/ai/https:', query: {}, hash: '' })
})

function click(overrides = {}) {
  let prevented = false
  return {
    button: 0, metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, defaultPrevented: false, currentTarget: null,
    preventDefault() { prevented = true; this.defaultPrevented = true },
    get prevented() { return prevented },
    ...overrides,
  }
}

test('links: the host resolves, a plain click navigates, other clicks are the browser\'s', () => {
  const went = []
  const ctx = {
    basePath: '/services/portal/o/w/addons/agents',
    hrefFor: target => ('addon' in target && target.addon === 'nope' ? null : `/href/${JSON.stringify(target)}`),
    navigateTo: (target, options) => { went.push([target, options]); return true },
  }
  assert.equal(addonTargetHref(ctx, { addon: 'ai', path: 'models' }), '/href/{"addon":"ai","path":"models"}')
  assert.equal(addonTargetHref(ctx, { addon: 'nope' }), undefined)
  assert.equal(addonTargetHref(null, { addon: 'ai' }), undefined)

  const plain = click()
  followAddonTarget(ctx, { addon: 'ai', path: 'models' }, plain)
  assert.equal(plain.prevented, true)
  assert.deepEqual(went, [[{ addon: 'ai', path: 'models' }, undefined]])

  for (const modifier of [{ button: 1 }, { metaKey: true }, { ctrlKey: true }, { shiftKey: true }, { altKey: true }, { defaultPrevented: true }]) {
    const event = click(modifier)
    assert.equal(isPlainClick(event), false)
    followAddonTarget(ctx, { addon: 'ai' }, event)
    assert.equal(went.length, 1, JSON.stringify(modifier))
  }
})

test('links on an older host: an href from basePath, and an ordinary click', () => {
  const ctx = { basePath: '/services/portal/o/w/addons/agents/' }
  assert.equal(addonTargetHref(ctx, { addon: 'ai', path: 'models' }), '/services/portal/o/w/addons/ai/models')
  assert.equal(addonTargetHref(ctx, { addon: 'edges' }), '/services/portal/o/w/addons/edges')
  assert.equal(addonTargetHref(ctx, { console: 'mcp' }), '/services/portal/o/w/mcp')
  assert.equal(addonTargetHref(ctx, { console: 'home' }), '/services/portal/o/w')
  assert.equal(addonTargetHref({ basePath: '' }, { addon: 'ai' }), undefined)
  const event = click()
  followAddonTarget(ctx, { addon: 'ai' }, event)
  assert.equal(event.prevented, false)
})

test('a link that opens in a new tab is left to open there', () => {
  let went = 0
  const ctx = { basePath: '/p/o/w/addons/agents', hrefFor: () => '/x', navigateTo: () => { went++; return true } }
  const event = click({ currentTarget: { target: '_blank' } })
  followAddonTarget(ctx, { addon: 'ai' }, event)
  assert.equal(event.prevented, false)
  assert.equal(went, 0)
  followAddonTarget(ctx, { addon: 'ai' }, click({ currentTarget: { target: '' } }))
  assert.equal(went, 1)
})

test('legacy /addons/apps paths redirect to /addons/agents/projects when agents is bound', () => {
  assert.equal(legacyAppsRedirectPath('apps', '', true), '/addons/agents/projects')
  assert.equal(legacyAppsRedirectPath('apps', '~projects', true), '/addons/agents/projects')
  assert.equal(legacyAppsRedirectPath('apps', '~projects/metric-desk', true), '/addons/agents/projects/metric-desk')
  assert.equal(legacyAppsRedirectPath('apps', 'metric-desk', true), '/addons/agents/projects/metric-desk')
  assert.equal(legacyAppsRedirectPath('apps', 'metric-desk/settings', true), '/addons/agents/projects/metric-desk')
  assert.equal(legacyAppsRedirectPath('apps', '~other', true), '/addons/agents/projects')
  assert.equal(legacyAppsRedirectPath('apps', '../bad', true), '/addons/agents/projects')
  assert.equal(legacyAppsRedirectPath('apps', '', false), null)
  assert.equal(legacyAppsRedirectPath('agents', 'projects', true), null)
})
