import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import { computed, effectScope, nextTick, onScopeDispose, reactive, readonly, ref, watch } from 'vue'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function loadModule(fileName) {
  const source = await readFile(path.join(here, fileName), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.ES2022, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

async function loadUseClipboardFeedback() {
  const [source, clipboardMod] = await Promise.all([
    readFile(path.join(here, 'useClipboardFeedback.ts'), 'utf8'),
    loadModule('clipboard.ts'),
  ])
  const stripped = source
    .replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
    .replace(/^export\s+\{[^}]*\};?$/gm, '')
    .replace(/^export\s+/gm, '')
  const { outputText } = ts.transpileModule(stripped, {
    compilerOptions: { target: ts.ScriptTarget.ES2022 },
  })
  return new Function(
    'onScopeDispose', 'readonly', 'ref', 'watch', 'copyTextToClipboard',
    `${outputText}; return useClipboardFeedback`,
  )(onScopeDispose, readonly, ref, watch, clipboardMod.copyTextToClipboard)
}

async function mountShareDialog(initial = {}) {
  const [source, helpers, useClipboardFeedback] = await Promise.all([
    readFile(path.join(here, 'ShareDialog.vue'), 'utf8'),
    loadModule('share.ts'),
    loadUseClipboardFeedback(),
  ])
  const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const stripped = script
    .replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
    .replace(/^export\s+/gm, '')
  const { outputText } = ts.transpileModule(stripped, {
    compilerOptions: { target: ts.ScriptTarget.ES2022 },
  })
  const emitted = []
  const props = reactive({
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
    loading: initial.loading ?? false,
    accessBusy: initial.accessBusy ?? false,
    accessBusyLabel: initial.accessBusyLabel ?? 'Saving…',
    resetBusy: initial.resetBusy ?? false,
    accessError: initial.accessError ?? '',
    notice: initial.notice ?? null,
    footerStatus: initial.footerStatus ?? null,
    doneLabel: 'Done',
    maxUrlChars: initial.maxUrlChars ?? 38,
    teleportTo: false,
  })
  const scope = effectScope()
  const vm = scope.run(() => new Function(
    'computed', 'nextTick', 'ref', 'useId', 'watch',
    'AlertTriangle', 'Check', 'Copy', 'ExternalLink', 'Globe', 'Info', 'Loader2', 'Lock', 'RotateCw', 'Users', 'X',
    'ModalDialog', 'useClipboardFeedback', 'middleTruncateUrl',
    'defineProps', 'withDefaults', 'defineEmits',
    `${outputText}
    return { isBusy, controlsLocked, pendingOptionValue, pendingResetLinkId, focusedLinkId, copiedField, pendingField, clipboardErrors, liveAnnouncement, displayUrlFor, onInputFocus, onInputBlur, copyLink, onSelectOption, cancelPending, confirmPending, requestResetLink, cancelResetLink, confirmResetLink }`,
  )(
    computed, nextTick, ref, () => 'test-1', watch,
    {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {},
    {}, useClipboardFeedback, helpers.middleTruncateUrl,
    () => props, () => props,
    () => (event, ...args) => emitted.push({ event, args }),
  ))
  return { ...vm, props, emitted, source, stop: () => scope.stop() }
}

test('middleTruncateUrl keeps trailing IDs and query parameters visible', async () => {
  const { middleTruncateUrl } = await loadModule('share.ts')
  const docUrl = 'https://app.railgrid.ai/w/acme/docs?documentUID=doc-9f2a4c81e0b7'
  const short = middleTruncateUrl(docUrl, 34)
  assert.ok(short.includes('…'))
  assert.ok(short.endsWith('doc-9f2a4c81e0b7'))
  assert.ok(short.length <= 34)

  const shortUrl = 'https://todo-app-dev.railgrid.local'
  assert.equal(middleTruncateUrl(shortUrl, 38), shortUrl)
})

test('ShareDialog gates options with confirm before emitting and emits instant options immediately', async () => {
  const vm = await mountShareDialog({ selectedAccess: 'private' })
  try {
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
  } finally {
    vm.stop()
  }
})

test('ShareDialog exposes full untruncated URL for manual copy when disabled, failed, or focused', async () => {
  const longUrl = 'https://portal.example.com/addons/worksuite/slides/decks/q4-roadmap?slide=s-1234abcd'
  const vm = await mountShareDialog({
    links: [{ id: 'slide', label: 'Slide link', url: longUrl, copyDisabled: true }],
  })
  try {
    assert.equal(vm.displayUrlFor(vm.props.links[0]), longUrl)

    vm.props.links = [{ id: 'slide', label: 'Slide link', url: longUrl }]
    assert.ok(vm.displayUrlFor(vm.props.links[0]).includes('…'))

    vm.onInputFocus('slide', { target: null })
    assert.equal(vm.displayUrlFor(vm.props.links[0]), longUrl)
    vm.onInputBlur('slide')
    assert.ok(vm.displayUrlFor(vm.props.links[0]).includes('…'))

    const original = globalThis.navigator
    Object.defineProperty(globalThis, 'navigator', {
      configurable: true,
      value: { clipboard: { writeText: async () => { throw new Error('denied') } } },
    })
    try {
      await vm.copyLink(vm.props.links[0])
      assert.equal(vm.copiedField.value, null)
      assert.match(vm.clipboardErrors.value.slide, /Automatic copy is unavailable/)
      assert.equal(vm.displayUrlFor(vm.props.links[0]), longUrl)
    } finally {
      Object.defineProperty(globalThis, 'navigator', { configurable: true, value: original })
    }
  } finally {
    vm.stop()
  }
})

test('ShareDialog ignores stale clipboard resolution after closing', async () => {
  const vm = await mountShareDialog()
  let resolveWrite
  const original = globalThis.navigator
  Object.defineProperty(globalThis, 'navigator', {
    configurable: true,
    value: { clipboard: { writeText: () => new Promise((resolve) => { resolveWrite = resolve }) } },
  })
  try {
    const copyPromise = vm.copyLink(vm.props.links[0])
    assert.equal(vm.pendingField.value, 'preview')
    vm.props.open = false
    await nextTick()
    resolveWrite()
    await copyPromise
    assert.equal(vm.copiedField.value, null)
    assert.deepEqual(vm.emitted, [])
  } finally {
    Object.defineProperty(globalThis, 'navigator', { configurable: true, value: original })
    vm.stop()
  }
})

test('resettable link opens inline confirmation, emits reset-link on confirm, and clears when URL rotates', async () => {
  const vm = await mountShareDialog({
    links: [{
      id: 'public',
      label: 'Public link',
      url: 'https://console.railgrid.ai/s/worksuite/token-old-1234567890',
      resettable: true,
    }],
  })
  try {
    assert.equal(vm.pendingResetLinkId.value, null)
    vm.requestResetLink(vm.props.links[0])
    assert.equal(vm.pendingResetLinkId.value, 'public')
    assert.deepEqual(vm.emitted, [])

    vm.confirmResetLink(vm.props.links[0])
    assert.deepEqual(vm.emitted, [{ event: 'reset-link', args: [vm.props.links[0]] }])

    vm.props.links = [{
      ...vm.props.links[0],
      url: 'https://console.railgrid.ai/s/worksuite/token-new-9876543210',
    }]
    await nextTick()
    assert.equal(vm.pendingResetLinkId.value, null)
  } finally {
    vm.stop()
  }
})

test('resetBusy locks dialog actions and accessError renders outside selectable block', async () => {
  const vm = await mountShareDialog({ resetBusy: true, accessMode: 'readonly', accessError: 'Load failed' })
  try {
    assert.equal(vm.isBusy.value, true)
    vm.onSelectOption(vm.props.accessOptions[1])
    assert.equal(vm.pendingOptionValue.value, null)
    assert.deepEqual(vm.emitted, [])

    // Error block must appear after the selectable section closes, so readonly mode also displays it.
    const selectableStart = vm.source.indexOf(`v-if="accessMode === 'selectable' && accessOptions.length"`)
    const errorIdx = vm.source.indexOf(`v-if="accessError"`)
    const srOnlyIdx = vm.source.indexOf(`class="k-share-sr-only"`)
    assert.ok(selectableStart > 0 && errorIdx > selectableStart && srOnlyIdx > errorIdx)
    const between = vm.source.slice(selectableStart, errorIdx)
    assert.match(between, /accessBusyLabel/)
    const openDivs = (between.match(/<div\b/g) || []).length
    const closeDivs = (between.match(/<\/div>/g) || []).length
    assert.equal(openDivs, closeDivs, 'accessError must sit outside the selectable <div> subtree')
    assert.match(vm.source, /:busy="isBusy"/)
    assert.equal((vm.source.match(/:disabled="resetBusy"/g) || []).length, 0, 'reset confirm buttons must lock on isBusy')
  } finally {
    vm.stop()
  }
})

test('loading keeps dialog dismissible while locking selection controls', async () => {
  const vm = await mountShareDialog({ loading: true })
  try {
    assert.equal(vm.isBusy.value, false, 'read-only loading must not lock modal close/Escape')
    assert.equal(vm.controlsLocked.value, true)
    vm.onSelectOption(vm.props.accessOptions[1])
    assert.equal(vm.pendingOptionValue.value, null)
    assert.deepEqual(vm.emitted, [])
  } finally {
    vm.stop()
  }
})

test('access and reset confirmation panels are mutually exclusive and re-announce', async () => {
  const vm = await mountShareDialog({
    selectedAccess: 'public',
    links: [{
      id: 'public',
      label: 'Public link',
      url: 'https://console.example.com/s/worksuite/tok',
      resettable: true,
      resetConfirmMessage: 'Reset this link?',
    }],
    accessOptions: [
      { value: 'public', label: 'Anyone with the link' },
      {
        value: 'workspace',
        label: 'Workspace members',
        confirm: { title: 'Restrict link', message: 'Revoke public link?', confirmLabel: 'Restrict' },
      },
    ],
  })
  try {
    vm.requestResetLink(vm.props.links[0])
    assert.equal(vm.pendingResetLinkId.value, 'public')
    await Promise.resolve()
    assert.equal(vm.liveAnnouncement.value, 'Reset this link? Confirmation required.')

    vm.onSelectOption(vm.props.accessOptions[1])
    assert.equal(vm.pendingResetLinkId.value, null, 'selecting an access option must clear pending reset confirmation')
    assert.equal(vm.pendingOptionValue.value, 'workspace')
    await Promise.resolve()
    assert.equal(vm.liveAnnouncement.value, 'Revoke public link? Confirmation required.')

    vm.requestResetLink(vm.props.links[0])
    assert.equal(vm.pendingOptionValue.value, null, 'requesting reset must clear pending access confirmation')
    assert.equal(vm.pendingResetLinkId.value, 'public')
    assert.equal(vm.liveAnnouncement.value, '', 'announce() clears before nextTick so repeat opens re-announce')
    await Promise.resolve()
    assert.equal(vm.liveAnnouncement.value, 'Reset this link? Confirmation required.')

    // Closing before nextTick flushes must cancel the queued live announcement.
    vm.requestResetLink(vm.props.links[0]) // toggle off
    vm.requestResetLink(vm.props.links[0]) // queue announcement
    vm.props.open = false
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(vm.liveAnnouncement.value, '', 'closing dialog must cancel stale pending live announcement')
  } finally {
    vm.stop()
  }
})

test('Precision Flat tokens and core version 77 are defined in stylesheets', async () => {
  const [mainCSS, uiCSS] = await Promise.all([
    readFile(path.join(here, '../assets/main.css'), 'utf8'),
    readFile(path.join(here, '../assets/railgrid-ui.css'), 'utf8'),
  ])
  assert.match(mainCSS, /--color-accent-ink:\s*#c2b2ff/)
  assert.match(mainCSS, /--color-accent-ink:\s*#4d2ec0/)
  assert.match(uiCSS, /--railgrid-ui-core-version:\s*84;/)
  assert.match(uiCSS, /\.k-share-well\s*\{/)
  assert.match(uiCSS, /\.k-share-link__action\s*\{/)
  assert.match(uiCSS, /\.k-share-link__subtext\s*\{/)
  assert.match(uiCSS, /\.k-share-tag\s*\{[\s\S]*?font-size:\s*11px;/)
})
