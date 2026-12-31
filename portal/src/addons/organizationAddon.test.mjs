import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

const composerSource = await readFile(path.join(here, '../agentkit/composer.ts'), 'utf8')
const composerMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(composerSource, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
}).outputText)(composerMod, composerMod.exports)

const sseStreamSource = await readFile(path.join(here, '../portalkit/sseStream.ts'), 'utf8')
const sseStreamMod = { exports: {} }
new Function('module', 'exports', ts.transpileModule(sseStreamSource, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
}).outputText)(sseStreamMod, sseStreamMod.exports)

const sseSource = await readFile(path.join(here, '../agentkit/thread/sse.ts'), 'utf8')
const sseMod = { exports: {} }
new Function('module', 'exports', 'require', ts.transpileModule(sseSource, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
}).outputText)(sseMod, sseMod.exports, name => {
  if (name === '../../portalkit/sseStream') return sseStreamMod.exports
  throw new Error(`unexpected import ${name}`)
})

const projectImportSource = await readFile(path.join(here, '../agentkit/projectImport.ts'), 'utf8')
const projectImportMod = { exports: {} }
new Function('module', 'exports', 'require', ts.transpileModule(projectImportSource, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
}).outputText)(projectImportMod, projectImportMod.exports, name => {
  if (name === './thread/sse') return sseMod.exports
  throw new Error(`unexpected import ${name}`)
})

const edgeWorkspaceSource = await readFile(path.join(here, '../agentkit/edgeWorkspace.ts'), 'utf8')
const edgeWorkspaceMod = { exports: {} }
new Function('module', 'exports', 'require', ts.transpileModule(edgeWorkspaceSource, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
}).outputText)(edgeWorkspaceMod, edgeWorkspaceMod.exports, name => {
  if (name === './projectImport') return projectImportMod.exports
  throw new Error(`unexpected import ${name}`)
})

async function load(file) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, name => {
    const clean = name.replace(/\.ts$/, '')
    // The API origin the console learned from the hub; in these tests the console's own.
    if (clean.endsWith('/lib/apiOrigin')) return { apiOrigin: () => 'https://console.example' }
    if (clean.endsWith('/agentkit/edgeWorkspace')) return edgeWorkspaceMod.exports
    if (clean.endsWith('/agentkit/composer')) return composerMod.exports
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
  // A script that defines another name fails.
  const wrong = { ...scripts.organizationAddonScript(ORG, ADDON, granted('build 3')) }
  const lying = { ...doc, head: { appendChild: el => el.onload() } }
  await assert.rejects(scripts.loadAddonScript(wrong, lying), /without defining/)
  delete globalThis.customElements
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

test('a new build is loaded, the same one kept, unavailable keeps a shown build, and a refused one is taken down', () => {
  const allowed = digest => ({ access: 'Allowed', digest, script: '/s', author: false, development: false, canApprove: false, message: '' })
  const unavailable = { access: 'Unavailable', digest: '', script: '', author: true, development: true, canApprove: false, message: 'rebuilding' }
  assert.equal(ui.buildChange('', allowed('d1')), 'load')
  assert.equal(ui.buildChange('d1', allowed('d1')), 'keep')
  assert.equal(ui.buildChange('d1', allowed('d2')), 'load')
  assert.equal(ui.buildChange('d1', unavailable), 'unavailable')
  assert.equal(ui.buildChange('', unavailable), 'stop')
  assert.equal(ui.buildChange('d1', { ...allowed('d2'), access: 'ApprovalRequired', script: '' }), 'stop')
  assert.equal(ui.buildChange('d1', { ...allowed('d2'), access: 'AuthorsOnly', script: '' }), 'stop')
  assert.equal(ui.buildChange('d1', { ...allowed('d2'), access: 'Disabled', script: '' }), 'stop')
  assert.equal(ui.buildChange('d1', { ...allowed('d1'), script: '' }), 'stop')
  assert.equal(ui.buildChange('d1', null), 'stop')
  const request = ui.approveAddonUIRequest('sha384-x')
  assert.equal(request.method, 'PATCH')
  assert.deepEqual(JSON.parse(request.body), { spec: { ui: { approvedDigest: 'sha384-x' } } })
})

test('unavailable polling accelerates until escalated or server confirmed stopped', () => {
  assert.equal(ui.UNAVAILABLE_POLL_INTERVAL_MS, 3_000)
  assert.equal(ui.UNAVAILABLE_ESCALATE_MS, 60_000)
  assert.equal(ui.POLL_INTERVAL_MS, 15_000)
  assert.equal(ui.isUnavailableEscalated(null, 100_000), false)
  assert.equal(ui.isUnavailableEscalated(1_000, 60_999), false)
  assert.equal(ui.isUnavailableEscalated(1_000, 61_000), true)
  assert.equal(ui.nextPollIntervalMs('Unavailable', false, false), 3_000)
  assert.equal(ui.nextPollIntervalMs('Unavailable', true, false), 15_000)
  assert.equal(ui.nextPollIntervalMs('Unavailable', false, true), 15_000)
  assert.equal(ui.nextPollIntervalMs('Allowed', false, false), 15_000)
  assert.equal(ui.nextPollIntervalMs(undefined, false, false), 15_000)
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
