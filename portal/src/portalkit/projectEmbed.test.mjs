import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)
async function loadModule() {
  const source = await readFile(path.join(here, 'projectEmbed.ts'), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  new Function('module', 'exports', outputText)(mod, mod.exports)
  return mod.exports
}

const {
  EMBED_PROTOCOL,
  MAX_EMBED_HEIGHT,
  MAX_PROPOSAL_BYTES,
  MAX_PROPS_BYTES,
  MIN_EMBED_HEIGHT,
  clampEmbedHeight,
  fetchEmbeddableProjects,
  fetchProjectEmbed,
  parseIncomingEmbedMessage,
  resolveEmbedIframeURL,
  validateRelativeRoute,
} = await loadModule()

test('resolveEmbedIframeURL handles widgets, custom routes, and fail-closed states', () => {
  const base = {
    projectName: 'pricing',
    projectUID: 'uid-1',
    displayName: 'Pricing',
    promoted: true,
    ready: true,
    accessAllowed: true,
    url: 'https://pricing.apps.example.com/',
    origin: 'https://pricing.apps.example.com',
    widgets: [
      { id: 'margin', title: 'Margin', route: '/margin-model', defaultHeight: 420 },
    ],
  }

  assert.deepEqual(resolveEmbedIframeURL(base, {}), {
    url: 'https://pricing.apps.example.com/',
    origin: 'https://pricing.apps.example.com',
  })

  const widgetRes = resolveEmbedIframeURL(base, { widgetId: 'margin' })
  assert.equal(widgetRes.url, 'https://pricing.apps.example.com/margin-model')
  assert.equal(widgetRes.widget.id, 'margin')

  const customRes = resolveEmbedIframeURL(base, { route: '/reports/q4' })
  assert.equal(customRes.url, 'https://pricing.apps.example.com/reports/q4')

  assert.ok(resolveEmbedIframeURL(base, { widgetId: 'missing' }).error)
  assert.ok(resolveEmbedIframeURL(base, { route: '//evil.example/x' }).error)
  assert.ok(resolveEmbedIframeURL(base, { route: '/foo/../secret' }).error)
  assert.ok(resolveEmbedIframeURL({ ...base, accessAllowed: false }, {}).error)
  assert.ok(resolveEmbedIframeURL({ ...base, promoted: false }, {}).error)
})

test('parseIncomingEmbedMessage enforces origin/source, height clamp, and payload bounds', () => {
  const expectedOrigin = 'https://pricing.apps.example.com'
  const iframeWin = { id: 'iframe-win' }

  // Wrong origin or source must be rejected.
  assert.equal(
    parseIncomingEmbedMessage(
      { origin: 'https://evil.example', source: iframeWin, data: { protocol: EMBED_PROTOCOL, type: 'embed:ready' } },
      expectedOrigin,
      iframeWin,
    ),
    null,
  )
  assert.equal(
    parseIncomingEmbedMessage(
      { origin: expectedOrigin, source: { id: 'other' }, data: { protocol: EMBED_PROTOCOL, type: 'embed:ready' } },
      expectedOrigin,
      iframeWin,
    ),
    null,
  )

  // Height clamping.
  assert.equal(clampEmbedHeight(50), MIN_EMBED_HEIGHT)
  assert.equal(clampEmbedHeight(9999), MAX_EMBED_HEIGHT)
  const resize = parseIncomingEmbedMessage(
    { origin: expectedOrigin, source: iframeWin, data: { protocol: EMBED_PROTOCOL, type: 'embed:resize', payload: { height: 2500 } } },
    expectedOrigin,
    iframeWin,
  )
  assert.deepEqual(resize, { type: 'embed:resize', height: MAX_EMBED_HEIGHT })

  // Oversized props & proposal rejection.
  assert.equal(
    parseIncomingEmbedMessage(
      { origin: expectedOrigin, source: iframeWin, data: { protocol: EMBED_PROTOCOL, type: 'embed:props-update', payload: { props: { big: 'a'.repeat(MAX_PROPS_BYTES) } } } },
      expectedOrigin,
      iframeWin,
    ),
    null,
  )
  assert.equal(
    parseIncomingEmbedMessage(
      { origin: expectedOrigin, source: iframeWin, data: { protocol: EMBED_PROTOCOL, type: 'embed:propose-summary', payload: { markdown: 'x'.repeat(MAX_PROPOSAL_BYTES + 1) } } },
      expectedOrigin,
      iframeWin,
    ),
    null,
  )

  const validProposal = parseIncomingEmbedMessage(
    { origin: expectedOrigin, source: iframeWin, data: { protocol: EMBED_PROTOCOL, type: 'embed:propose-summary', payload: { markdown: 'ARR $4.22M', title: 'Summary' } } },
    expectedOrigin,
    iframeWin,
  )
  assert.deepEqual(validProposal, {
    type: 'embed:propose-summary',
    proposal: { markdown: 'ARR $4.22M', title: 'Summary' },
  })
})

test('fetchProjectEmbed and fetchEmbeddableProjects unwrap verb envelopes', async () => {
  const ctx = {
    cluster: 'ws-1',
    fetch: async (url) => {
      if (url.includes('/projects/pricing/embed')) {
        return new Response(JSON.stringify({
          result: { projectName: 'pricing', projectUID: 'u1', displayName: 'Pricing', promoted: true, ready: true, accessAllowed: true },
        }), { status: 200 })
      }
      if (url.includes('/studios/default/embeddable-projects')) {
        return new Response(JSON.stringify({
          result: { items: [{ projectName: 'pricing', projectUID: 'u1', displayName: 'Pricing', promoted: true, ready: true, accessAllowed: true, widgetCount: 0 }] },
        }), { status: 200 })
      }
      return new Response(JSON.stringify({ error: { code: 'uid_mismatch', message: 'stale uid' } }), { status: 409 })
    },
  }

  const embed = await fetchProjectEmbed(ctx, 'pricing', 'u1')
  assert.equal(embed.projectName, 'pricing')

  const list = await fetchEmbeddableProjects(ctx)
  assert.equal(list.length, 1)

  await assert.rejects(() => fetchProjectEmbed(ctx, 'other', 'bad'), /stale uid/)
})

test('validateRelativeRoute rejects encoded traversal and malformed percent escapes', () => {
  assert.equal(validateRelativeRoute('/app/%2e%2e/secret'), null)
  assert.equal(validateRelativeRoute('/%2f/evil'), null)
  assert.equal(validateRelativeRoute('/%3fquery'), null)
  assert.equal(validateRelativeRoute('/%ZZ'), null)
  assert.equal(validateRelativeRoute('/widgets/margin%20v1'), null)
  assert.equal(validateRelativeRoute('/app"evil'), null)
  assert.equal(validateRelativeRoute("/app'evil"), null)
  assert.equal(validateRelativeRoute('/%22evil'), null)
  assert.equal(validateRelativeRoute('/widgets/margin-v1'), '/widgets/margin-v1')
})

test('resolveEmbedIframeURL and parseIncomingEmbedMessage harden scheme, origin, source, and JSON errors', () => {
  const originMismatch = resolveEmbedIframeURL(
    {
      projectName: 'pricing',
      projectUID: 'u1',
      displayName: 'Pricing',
      promoted: true,
      ready: true,
      accessAllowed: true,
      url: 'https://evil.example.com',
      origin: 'https://pricing.apps.example.com',
    },
    { route: '/' },
  )
  assert.equal(originMismatch.url, '')
  assert.ok(originMismatch.error)

  const jsScheme = resolveEmbedIframeURL(
    {
      projectName: 'pricing',
      projectUID: 'u1',
      displayName: 'Pricing',
      promoted: true,
      ready: true,
      accessAllowed: true,
      url: 'javascript:alert(1)',
      origin: 'https://pricing.apps.example.com',
    },
    { route: '/' },
  )
  assert.equal(jsScheme.url, '')
  assert.ok(jsScheme.error)

  const frameWin = { id: 'win' }
  assert.equal(
    parseIncomingEmbedMessage(
      { origin: 'https://pricing.apps.example.com', source: null, data: { protocol: EMBED_PROTOCOL, type: 'embed:ready' } },
      'https://pricing.apps.example.com',
      null,
    ),
    null,
  )

  const circular = {}
  circular.self = circular
  assert.equal(
    parseIncomingEmbedMessage(
      { origin: 'https://pricing.apps.example.com', source: frameWin, data: { protocol: EMBED_PROTOCOL, type: 'embed:props-update', payload: { props: circular } } },
      'https://pricing.apps.example.com',
      frameWin,
    ),
    null,
  )
  assert.equal(
    parseIncomingEmbedMessage(
      { origin: 'https://pricing.apps.example.com', source: frameWin, data: { protocol: EMBED_PROTOCOL, type: 'embed:props-update', payload: { props: { big: 1n } } } },
      'https://pricing.apps.example.com',
      frameWin,
    ),
    null,
  )
})
