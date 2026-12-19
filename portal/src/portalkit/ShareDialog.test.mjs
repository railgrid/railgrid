import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import { nextTick, ref, watch } from 'vue'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function loadShareHelpers() {
  const source = await readFile(path.join(here, 'share.ts'), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.ES2022, target: ts.ScriptTarget.ES2022 },
  })
  const mod = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
  return mod
}

async function mountShareDialog(initial = {}) {
  const [source, helpers] = await Promise.all([
    readFile(path.join(here, 'ShareDialog.vue'), 'utf8'),
    loadShareHelpers(),
  ])
  const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const stripped = script
    .replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
    .replace(/^export\s+/gm, '')
  const { outputText } = ts.transpileModule(stripped, {
    compilerOptions: { target: ts.ScriptTarget.ES2022 },
  })
  const emitted = []
  const props = {
    open: initial.open ?? true,
    title: initial.title ?? 'Share',
    links: initial.links ?? [{ id: 'preview', label: 'Preview URL', url: 'https://todo-app-dev.railgrid.local' }],
    accessMode: initial.accessMode ?? 'selectable',
    accessHeading: initial.accessHeading ?? 'Preview access',
    accessSummary: initial.accessSummary ?? null,
    accessOptions: initial.accessOptions ?? [
      { value: 'private', title: 'Workspace members', description: 'SSO', icon: 'lock' },
      {
        value: 'public',
        title: 'Anyone with the link',
        description: 'Public',
        icon: 'globe',
        confirm: { message: 'Bypass SSO?', confirmLabel: 'Make preview public' },
      },
    ],
    selectedAccess: initial.selectedAccess ?? 'private',
    accessBusy: initial.accessBusy ?? false,
    accessError: initial.accessError ?? '',
    notice: initial.notice ?? null,
    footerStatus: initial.footerStatus ?? null,
    doneLabel: 'Done',
    maxUrlChars: 34,
    teleportTo: false,
  }
  const vm = new Function(
    'nextTick', 'onBeforeUnmount', 'ref', 'useId', 'watch',
    'AlertTriangle', 'Check', 'Copy', 'ExternalLink', 'Globe', 'Info', 'Loader2', 'Lock', 'Users', 'X',
    'ModalDialog', 'middleTruncateUrl',
    'defineProps', 'withDefaults', 'defineEmits',
    `${outputText}
    return { pendingOptionValue, copiedById, copyErrorsById, liveAnnouncement, copyLink, onSelectOption, cancelPending, confirmPending }`,
  )(
    nextTick, () => {}, ref, () => 'test-1', watch,
    {}, {}, {}, {}, {}, {}, {}, {}, {}, {},
    {}, helpers.middleTruncateUrl,
    () => props, () => props,
    () => (event, ...args) => emitted.push({ event, args }),
  )
  return { ...vm, props, emitted, source }
}

test('middleTruncateUrl keeps trailing IDs and query parameters visible', async () => {
  const { middleTruncateUrl } = await loadShareHelpers()
  const docUrl = 'https://app.railgrid.ai/w/acme/docs?documentUID=doc-9f2a4c81e0b7'
  const short = middleTruncateUrl(docUrl, 34)
  assert.ok(short.includes('…'))
  assert.ok(short.endsWith('doc-9f2a4c81e0b7'))
  assert.ok(short.length <= 34)

  const shortUrl = 'https://todo-app.railgrid.app'
  assert.equal(middleTruncateUrl(shortUrl, 34), shortUrl)
})

test('ShareDialog gates options with confirm before emitting and emits instant options immediately', async () => {
  const vm = await mountShareDialog({ selectedAccess: 'private' })
  const [ws, pub] = vm.props.accessOptions

  vm.onSelectOption(pub)
  assert.equal(vm.pendingOptionValue.value, 'public')
  assert.deepEqual(vm.emitted, [])

  vm.cancelPending()
  assert.equal(vm.pendingOptionValue.value, null)
  assert.deepEqual(vm.emitted, [])

  vm.onSelectOption(pub)
  vm.confirmPending()
  assert.deepEqual(vm.emitted, [{ event: 'select-access', args: ['public'] }])

  vm.props.selectedAccess = 'public'
  vm.emitted.length = 0
  vm.onSelectOption(ws)
  assert.equal(vm.pendingOptionValue.value, null)
  assert.deepEqual(vm.emitted, [{ event: 'select-access', args: ['private'] }])
})

test('ShareDialog reports honest error when clipboard API fails', async () => {
  const vm = await mountShareDialog()
  const original = globalThis.navigator
  Object.defineProperty(globalThis, 'navigator', {
    configurable: true,
    value: { clipboard: { writeText: async () => { throw new Error('denied') } } },
  })
  try {
    await vm.copyLink(vm.props.links[0])
    assert.equal(vm.copiedById.value.preview, undefined)
    assert.match(vm.copyErrorsById.value.preview, /Automatic copy is unavailable/)
  } finally {
    Object.defineProperty(globalThis, 'navigator', { configurable: true, value: original })
  }
})

test('Precision Flat tokens and core version 73 are defined in stylesheets', async () => {
  const [mainCSS, uiCSS] = await Promise.all([
    readFile(path.join(here, '../assets/main.css'), 'utf8'),
    readFile(path.join(here, '../assets/railgrid-ui.css'), 'utf8'),
  ])
  assert.match(mainCSS, /--color-accent-ink:\s*#c2b2ff/)
  assert.match(mainCSS, /--color-accent-ink:\s*#4d2ec0/)
  assert.match(uiCSS, /--railgrid-ui-core-version:\s*73;/)
  assert.match(uiCSS, /\.k-share-well\s*\{/)
  assert.match(uiCSS, /\.k-share-tag\s*\{[\s\S]*?font-size:\s*11px;/)
})
