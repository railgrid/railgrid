import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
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
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, name => {
    // The API origin the console learned from the hub; in these tests the console's own.
    if (name.endsWith('/lib/apiOrigin')) return { apiOrigin: () => 'https://console.example' }
    throw new Error(`unexpected import ${name}`)
  })
  return mod.exports
}

const scripts = await load('addonScript.ts')
const fetching = await load('addonFetch.ts')
const ui = await load('organizationAddonUI.ts')
const handoff = await load('chatHandoff.ts')
const events = await load('assistantEvents.ts')

const digestOf = text => 'sha384-' + createHash('sha384').update(text).digest('base64')
const hexOf = text => createHash('sha384').update(text).digest('hex').slice(0, 12)
const ADDON = 'addon-0f3c2a7e-1b2c-4d5e-8f90-1234567890ab'
const ORG = 'org-1'
const granted = (text, grant = 'Zm9vYmFy_-') => ({ script: `/organization-addons/${ORG}/${ADDON}/${grant}/main.js`, digest: digestOf(text) })

test('a core add-on defines railgrid-addon-<name>, as it always did', () => {
  assert.deepEqual(scripts.coreAddonScript('agents'), { addon: 'agents', src: '/addons/agents/main.js', tag: 'railgrid-addon-agents' })
  assert.equal(scripts.isOrganizationAddon('agents'), false)
  assert.equal(scripts.isOrganizationAddon(ADDON), true)
})

test('a core add-on is loaded from an address that names the hub\'s release', () => {
  try {
    scripts.setAddonsRelease('v0.4.9')
    assert.equal(scripts.coreAddonScript('edges').src, '/addons/edges/main.js?v=v0.4.9')
    assert.equal(scripts.coreAddonScript('edges').tag, 'railgrid-addon-edges')
    scripts.setAddonsRelease('v0.5.0-rc.1+build 2')
    assert.equal(scripts.addonScriptURL('edges'), '/addons/edges/main.js?v=v0.5.0-rc.1%2Bbuild%202')
    // An organization's add-on is pinned by its digest, at the address the hub granted.
    assert.equal(scripts.organizationAddonScript(ORG, ADDON, granted('build 1')).src, granted('build 1').script)
    for (const none of ['', '  ', undefined, null]) {
      scripts.setAddonsRelease(none)
      assert.equal(scripts.addonScriptURL('edges'), '/addons/edges/main.js')
    }
  } finally {
    scripts.setAddonsRelease('')
  }
})

test('an organization add-on defines one element per build, named by the console', () => {
  const first = scripts.organizationAddonScript(ORG, ADDON, granted('build 1'))
  assert.equal(first.tag, `railgrid-addon-${ADDON}-${hexOf('build 1')}`)
  assert.equal(first.integrity, digestOf('build 1'))
  assert.equal(first.src, granted('build 1').script)
  const second = scripts.organizationAddonScript(ORG, ADDON, granted('build 2'))
  assert.notEqual(second.tag, first.tag)
  // Another add-on from the same scaffold, the same bytes: another element.
  const other = scripts.organizationAddonScript(ORG, 'addon-other', { ...granted('build 1'), script: `/organization-addons/${ORG}/addon-other/g/main.js` })
  assert.notEqual(other.tag, first.tag)
  for (const tag of [first.tag, second.tag, other.tag]) assert.match(tag, /^[a-z][a-z0-9-]*-[a-z0-9-]*$/)
})

test('an address or digest the console does not load from is refused', () => {
  const ok = granted('build 1')
  assert.equal(scripts.organizationAddonScript(ORG, ADDON, { ...ok, digest: 'sha256-' + createHash('sha256').update('x').digest('base64') }), null)
  assert.equal(scripts.organizationAddonScript(ORG, ADDON, { ...ok, digest: '' }), null)
  assert.equal(scripts.organizationAddonScript('org-2', ADDON, ok), null)
  assert.equal(scripts.organizationAddonScript(ORG, 'agents', ok), null)
  for (const script of [
    `/addons/${ADDON}/main.js`,
    `https://evil.example/organization-addons/${ORG}/${ADDON}/g/main.js`,
    `/organization-addons/${ORG}/${ADDON}/g/../../x/main.js`,
    `/organization-addons/${ORG}/${ADDON}/g/other.js`,
    `/organization-addons/${ORG}/${ADDON}/main.js`,
  ]) assert.equal(scripts.organizationAddonScript(ORG, ADDON, { ...ok, script }), null, script)
  assert.equal(scripts.buildID('sha384-short'), null)
})

test('the script element names the element and pins the bytes', async () => {
  const defined = new Map()
  globalThis.customElements = { get: tag => defined.get(tag) }
  const appended = []
  const doc = {
    createElement: () => ({ dataset: {}, attributes: {}, setAttribute(k, v) { this.attributes[k] = v }, remove() {} }),
    head: { appendChild: el => { appended.push(el); defined.set(el.attributes['data-railgrid-element'], class {}); el.onload() } },
  }
  const spec = scripts.organizationAddonScript(ORG, ADDON, granted('build 1'))
  await scripts.loadAddonScript(spec, doc)
  assert.equal(appended.length, 1)
  assert.equal(appended[0].attributes[scripts.ELEMENT_ATTRIBUTE], spec.tag)
  assert.equal(appended[0].integrity, digestOf('build 1'))
  assert.equal(appended[0].src, spec.src)
  // Loaded once per element.
  await scripts.loadAddonScript(spec, doc)
  assert.equal(appended.length, 1)
  // Force reload appends a fresh grant script and removes superseded script tags even when customElements.get(tag) is already defined.
  const removed = []
  doc.head.querySelectorAll = () => [{ remove() { removed.push(true) } }]
  const rotated = { ...spec, src: `/organization-addons/${ORG}/${ADDON}/g-rotated/main.js` }
  await scripts.loadAddonScript(rotated, doc, true)
  assert.equal(appended.length, 2)
  assert.equal(removed.length, 1)
  assert.equal(appended[1].src, rotated.src)
  // A script that defines another name fails.
  const wrong = { ...scripts.organizationAddonScript(ORG, ADDON, granted('build 3')) }
  const lying = { ...doc, head: { appendChild: el => el.onload() } }
  await assert.rejects(scripts.loadAddonScript(wrong, lying), /without defining/)
  delete globalThis.customElements
})

test('force-reloading an unchanged digest rotates a split bundle slot without redefining its custom element', async () => {
  const registry = new Map()
  const slots = new Map()
  const removed = []
  const appended = []
  globalThis.customElements = {
    get: tag => registry.get(tag),
    define(tag, ctor) {
      if (registry.has(tag)) throw new DOMException(`"${tag}" has already been defined`, 'NotSupportedError')
      registry.set(tag, ctor)
    },
  }
  const runSplitBootstrap = el => {
    const tag = el.attributes[scripts.ELEMENT_ATTRIBUTE]
    const base = el.src.slice(0, el.src.lastIndexOf('/') + 1)
    let slot = slots.get(tag)
    if (!slot) {
      slot = { base }
      slots.set(tag, slot)
    } else if (slot.base !== base) {
      slot.base = base
    }
    if (!globalThis.customElements.get(tag)) {
      const bound = slot
      globalThis.customElements.define(tag, class {
        connectedBase() { return bound.base }
      })
    }
    el.onload()
  }
  const doc = {
    createElement: () => ({ dataset: {}, attributes: {}, setAttribute(k, v) { this.attributes[k] = v }, remove() { removed.push(this.src) } }),
    head: {
      querySelectorAll: selector => appended.filter(el => selector.includes(el.attributes[scripts.ELEMENT_ATTRIBUTE]) && !removed.includes(el.src)),
      appendChild: el => { appended.push(el); runSplitBootstrap(el) },
    },
  }
  try {
    const spec1 = scripts.organizationAddonScript(ORG, ADDON, {
      ...granted('same build'),
      script: `/organization-addons/${ORG}/${ADDON}/grant-1/main.js`,
    })
    const spec2 = scripts.organizationAddonScript(ORG, ADDON, {
      ...granted('same build'),
      script: `/organization-addons/${ORG}/${ADDON}/grant-2/main.js`,
    })
    assert.equal(spec1.tag, spec2.tag)

    await scripts.loadAddonScript(spec1, doc)
    const FirstCtor = registry.get(spec1.tag)
    assert.equal(new FirstCtor().connectedBase(), `/organization-addons/${ORG}/${ADDON}/grant-1/`)

    await scripts.loadAddonScript(spec2, doc, true)
    assert.deepEqual(removed, [spec1.src])
    assert.equal(appended.length, 2)
    assert.equal(registry.get(spec1.tag), FirstCtor)
    assert.equal(new FirstCtor().connectedBase(), `/organization-addons/${ORG}/${ADDON}/grant-2/`)
  } finally {
    delete globalThis.customElements
  }
})

test('the fetch reaches the organization add-on\'s files, not a core add-on\'s or another organization\'s', () => {
  const origin = 'https://console.example'
  assert.deepEqual(fetching.addonFetchPrefixes(ADDON, 'c1', ORG),
    ['/clusters/c1/', `/organization-addons/${ORG}/${ADDON}/`])
  assert.deepEqual(fetching.addonFetchPrefixes('agents', 'c1'), ['/clusters/c1/', '/addons/agents/'])
  const allowed = p => fetching.isAddonFetchAllowed(new URL(p, origin), origin, ADDON, 'c1', ORG)
  assert.equal(allowed(granted('x').script), true)
  assert.equal(allowed('/clusters/c1/apis/x/v1/things'), true)
  assert.equal(allowed(`/addons/${ADDON}/main.js`), false)
  assert.equal(allowed(`/organization-addons/org-2/${ADDON}/g/main.js`), false)
  assert.equal(allowed(`/organization-addons/${ORG}/addon-other/g/main.js`), false)
  assert.equal(allowed(`/organization-addons/${ORG}/${ADDON}/../addon-other/g/main.js`), false)
})

test('status.ui is read strictly', () => {
  const status = ui.addonUIStatus({ status: { ui: { access: 'Allowed', digest: 'd', script: 's', author: true, canApprove: 'yes' } } })
  assert.deepEqual(status, { access: 'Allowed', digest: 'd', script: 's', author: true, development: false, canApprove: false, message: '' })
  assert.equal(ui.addonUIStatus({ status: { ui: { access: 'Sure' } } }), null)
  assert.equal(ui.addonUIStatus({ status: {} }), null)
  assert.equal(ui.addonUIStatus(null), null)
})

test('a new build is loaded, the same one kept, a refused one taken down', () => {
  const allowed = digest => ({ access: 'Allowed', digest, script: '/s', author: false, development: false, canApprove: false, message: '' })
  assert.equal(ui.buildChange('', allowed('d1')), 'load')
  assert.equal(ui.buildChange('d1', allowed('d1')), 'keep')
  assert.equal(ui.buildChange('d1', allowed('d2')), 'load')
  assert.equal(ui.buildChange('d1', { ...allowed('d2'), access: 'ApprovalRequired', script: '' }), 'stop')
  assert.equal(ui.buildChange('d1', { ...allowed('d1'), script: '' }), 'stop')
  assert.equal(ui.buildChange('d1', null), 'stop')
  const request = ui.approveAddonUIRequest('sha384-x')
  assert.equal(request.method, 'PATCH')
  assert.deepEqual(JSON.parse(request.body), { spec: { ui: { approvedDigest: 'sha384-x' } } })
})

test('remembered org add-on UI status is cached until expiry or removal and cleared wholesale', () => {
  ui.clearRememberedAddonUI()
  const status = { access: 'Allowed', digest: 'sha384-abc', script: '/organization-addons/o1/addon-1/g1/main.js', author: true, development: false, canApprove: false, message: '' }
  ui.rememberAddonUI('u1:o1:ws-1:addon-1', status, 1_000)
  assert.deepEqual(ui.rememberedAddonUI('u1:o1:ws-1:addon-1', 1_000 + ui.REMEMBERED_UI_TTL_MS - 1), status)
  assert.equal(ui.rememberedAddonUI('u1:o1:ws-1:addon-1', 1_000 + ui.REMEMBERED_UI_TTL_MS), null)

  // Non-Allowed entries are never cached and clear existing entries.
  ui.rememberAddonUI('u1:o1:ws-1:addon-1', status, 2_000)
  ui.rememberAddonUI('u1:o1:ws-1:addon-1', { ...status, access: 'ApprovalRequired' }, 2_001)
  assert.equal(ui.rememberedAddonUI('u1:o1:ws-1:addon-1', 2_002), null)

  ui.rememberAddonUI('u1:o1:ws-1:addon-1', status, 3_000)
  ui.forgetAddonUI('u1:o1:ws-1:addon-1')
  assert.equal(ui.rememberedAddonUI('u1:o1:ws-1:addon-1', 3_001), null)

  ui.rememberAddonUI('u1:o1:ws-1:addon-1', status, 4_000)
  ui.rememberAddonUI('u2:o1:ws-1:addon-1', status, 4_000)
  ui.clearRememberedAddonUI()
  assert.equal(ui.rememberedAddonUI('u1:o1:ws-1:addon-1', 4_001), null)
  assert.equal(ui.rememberedAddonUI('u2:o1:ws-1:addon-1', 4_001), null)
})

test('a page\'s draft for the assistant is the overlay\'s, taken once, and no agent page\'s', () => {
  handoff.clearChatHandoff()
  const overlayKey = handoff.assistantDraftKey('c1', 'u1')
  handoff.offerChatHandoff(overlayKey, 'Explain this', 1000)
  assert.equal(handoff.takeChatHandoff(handoff.chatHandoffKey('c1', 'u1', 'helper'), 1001), undefined)
  assert.equal(handoff.takeChatHandoff(handoff.assistantDraftKey('c2', 'u1'), 1001), undefined)
  assert.equal(handoff.takeChatHandoff(handoff.assistantDraftKey('c1', 'u2'), 1001), undefined)
  assert.equal(handoff.takeChatHandoff(overlayKey, 1002), 'Explain this')
  assert.equal(handoff.takeChatHandoff(overlayKey, 1003), undefined)
  handoff.offerChatHandoff(overlayKey, 'Late', 1000)
  assert.equal(handoff.takeChatHandoff(overlayKey, 1000 + 30_001), undefined)
})

test('the page in view hears of its own objects opened from the assistant', () => {
  const handlers = new events.AssistantHandlers()
  const seen = []
  const off = handlers.add(event => { seen.push(event); return true })
  handlers.add(() => { throw new Error('a bundle bug') })
  const hide = events.showAssistantPage(ADDON, event => handlers.deliver(event))
  const event = { type: 'resource', resource: 'widgets', name: 'w1', path: 'widgets/w1' }
  assert.equal(events.offerAssistantEvent('agents', event), false)
  assert.equal(events.offerAssistantEvent(ADDON, event), true)
  assert.deepEqual(seen, [event])
  off()
  assert.equal(events.offerAssistantEvent(ADDON, event), false)
  // A page that went away hears nothing; one that replaced it is not undone.
  const hideNext = events.showAssistantPage('addon-next', () => true)
  hide()
  assert.equal(events.offerAssistantEvent('addon-next', event), true)
  hideNext()
  assert.equal(events.offerAssistantEvent('addon-next', event), false)
})
