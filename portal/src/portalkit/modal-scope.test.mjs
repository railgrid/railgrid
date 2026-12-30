import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'
import { computed, createSSRApp, h, inject, nextTick, onBeforeUnmount, provide, reactive, ref, toValue, useId, watch } from 'vue'
import { renderToString } from 'vue/server-renderer'

const modalScopeSource = readFileSync(new URL('./modal-scope.ts', import.meta.url), 'utf8')
const modalScopeCompiled = ts.transpileModule(
  modalScopeSource.replace(/^import[\s\S]*?from ['"]vue['"];?$/gm, ''),
  { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 } },
).outputText

const modalScopeMod = { exports: {} }
new Function('module', 'exports', 'inject', 'provide', 'toValue', modalScopeCompiled)(
  modalScopeMod,
  modalScopeMod.exports,
  inject,
  provide,
  toValue,
)
const {
  MODAL_PANEL_CLASS_KEY,
  provideModalPanelClass,
  useInjectedModalPanelClass,
  resolveModalPanelClasses,
} = modalScopeMod.exports

const modalDialogSource = readFileSync(new URL('./ModalDialog.vue', import.meta.url), 'utf8')
const modalDialogScript = modalDialogSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const modalDialogCompiled = ts.transpileModule(
  modalDialogScript
    .replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
    .replace(/^defineOptions\([\s\S]*?\)\s*$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function mountModalDialogState({ panelClass = '', provided } = {}) {
  const props = reactive({
    open: true,
    title: 'Test Dialog',
    description: '',
    role: 'dialog',
    size: 'md',
    panelClass,
    busy: false,
    dismissible: true,
    danger: false,
    ariaLabel: undefined,
    ariaLabelledby: undefined,
    ariaDescribedby: undefined,
    teleportTo: 'body',
    restoreFocusOnClose: true,
  })
  const injected = () => provided
  const res = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'ref', 'useId', 'watch',
    'containModalTab', 'resolveModalPanelClasses', 'useInjectedModalPanelClass',
    'defineProps', 'withDefaults', 'defineEmits', 'defineExpose',
    `${modalDialogCompiled}
    return { sizeClass, effectivePanelClasses }`,
  )(
    computed, nextTick, onBeforeUnmount, ref, useId, watch,
    () => {}, resolveModalPanelClasses, injected,
    () => props, () => props, () => () => {}, () => {},
  )
  return { ...res, props }
}

test('resolveModalPanelClasses handles default, provided-only, explicit-only, and merged inputs', () => {
  assert.deepEqual(resolveModalPanelClasses(undefined, ''), [])
  assert.deepEqual(resolveModalPanelClasses(undefined, '   '), [])
  assert.deepEqual(resolveModalPanelClasses('addon-root', ''), ['addon-root'])
  assert.deepEqual(resolveModalPanelClasses(['addon-root  extra', false, null, 'addon-root'], ''), ['addon-root', 'extra'])
  assert.deepEqual(resolveModalPanelClasses(undefined, 'dialog-one dialog-two'), ['dialog-one', 'dialog-two'])
  assert.deepEqual(
    resolveModalPanelClasses('addon-root shared', 'shared dialog-custom  addon-root'),
    ['addon-root', 'shared', 'dialog-custom'],
  )

  const dynamic = ref('addon-root')
  assert.deepEqual(resolveModalPanelClasses(dynamic, 'dialog-custom'), ['addon-root', 'dialog-custom'])
  dynamic.value = 'addon-root is-compact'
  assert.deepEqual(resolveModalPanelClasses(dynamic, 'dialog-custom'), ['addon-root', 'is-compact', 'dialog-custom'])
  assert.deepEqual(resolveModalPanelClasses(() => 'from-getter', 'dialog-custom'), ['from-getter', 'dialog-custom'])
})

test('provideModalPanelClass and useInjectedModalPanelClass propagate through Vue component trees', async () => {
  const captured = []
  const Consumer = {
    name: 'Consumer',
    setup() {
      const injected = useInjectedModalPanelClass()
      captured.push(resolveModalPanelClasses(injected, 'local-modal'))
      return () => h('div', resolveModalPanelClasses(injected, 'local-modal').join(' '))
    },
  }
  const Provider = {
    name: 'Provider',
    setup() {
      provideModalPanelClass('railgrid-addon-demo')
      return () => h(Consumer)
    },
  }

  const defaultHTML = await renderToString(createSSRApp(Consumer))
  const scopedHTML = await renderToString(createSSRApp(Provider))

  assert.equal(defaultHTML, '<div>local-modal</div>')
  assert.equal(scopedHTML, '<div>railgrid-addon-demo local-modal</div>')
  assert.deepEqual(captured, [
    ['local-modal'],
    ['railgrid-addon-demo', 'local-modal'],
  ])
  assert.equal(typeof MODAL_PANEL_CLASS_KEY, 'symbol')
})

test('nested provideModalPanelClass composes outer and inner classes reactively without duplicates', async () => {
  const outer = ref('railgrid-addon-demo shared')
  const inner = ref('shared sub-scope')
  let injected

  const Consumer = {
    name: 'Consumer',
    setup() {
      injected = useInjectedModalPanelClass()
      return () => h('div', resolveModalPanelClasses(injected, 'dialog-box').join(' '))
    },
  }
  const Inner = {
    name: 'Inner',
    setup() {
      provideModalPanelClass(inner)
      return () => h(Consumer)
    },
  }
  const Outer = {
    name: 'Outer',
    setup() {
      provideModalPanelClass(outer)
      return () => h(Inner)
    },
  }

  const html = await renderToString(createSSRApp(Outer))
  assert.equal(html, '<div>railgrid-addon-demo shared sub-scope dialog-box</div>')

  outer.value = 'railgrid-addon-demo compact'
  inner.value = 'compact sub-scope-v2'
  assert.deepEqual(resolveModalPanelClasses(injected, 'dialog-box'), [
    'railgrid-addon-demo',
    'compact',
    'sub-scope-v2',
    'dialog-box',
  ])
})

test('ModalDialog composes effectivePanelClasses with sizeClass on the teleported panel', () => {
  assert.match(modalDialogSource, /import \{ resolveModalPanelClasses, useInjectedModalPanelClass \} from '\.\/modal-scope'/)
  assert.match(modalDialogSource, /:class="\[sizeClass, \.\.\.effectivePanelClasses, \{ 'k-modal--danger': danger \}\]"/)

  const def = mountModalDialogState()
  assert.deepEqual(def.effectivePanelClasses.value, [])

  const providedOnly = mountModalDialogState({ provided: 'railgrid-addon-worksuite' })
  assert.deepEqual(providedOnly.effectivePanelClasses.value, ['railgrid-addon-worksuite'])

  const explicitOnly = mountModalDialogState({ panelClass: 'ws-create-modal' })
  assert.deepEqual(explicitOnly.effectivePanelClasses.value, ['ws-create-modal'])

  const dynamicScope = ref('railgrid-addon-worksuite')
  const merged = mountModalDialogState({ provided: dynamicScope, panelClass: 'ws-create-modal railgrid-addon-worksuite' })
  assert.deepEqual(merged.effectivePanelClasses.value, ['railgrid-addon-worksuite', 'ws-create-modal'])
  dynamicScope.value = 'railgrid-addon-worksuite is-dense'
  assert.deepEqual(merged.effectivePanelClasses.value, ['railgrid-addon-worksuite', 'is-dense', 'ws-create-modal'])
})

test('Light-mode --addon-tint-sky meets WCAG AA 4.5:1 over all Light surfaces with --addon-tint-sky-bg composited', () => {
  const css = readFileSync(new URL('../assets/main.css', import.meta.url), 'utf8')
  const lightBlock = css.match(/html\.light\s*\{([\s\S]*?)\}/)?.[1] ?? ''
  assert.ok(lightBlock, 'html.light block must exist in main.css')

  const getVar = (name) => lightBlock.match(new RegExp(`${name}:\\s*([^;]+);`))?.[1]?.trim()
  const skyHex = getVar('--addon-tint-sky')
  const skyBg = getVar('--addon-tint-sky-bg')
  const raised = getVar('--color-surface-raised')
  const surface = getVar('--color-surface')
  const overlay = getVar('--color-surface-overlay')
  assert.ok(skyHex && skyBg && raised && surface && overlay)

  const hexToRgb = (hex) => {
    const n = Number.parseInt(hex.slice(1), 16)
    return [(n >> 16) & 255, (n >> 8) & 255, n & 255]
  }
  const bgMatch = skyBg.match(/rgba\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)\s*,\s*([\d.]+)\s*\)/)
  assert.ok(bgMatch, `--addon-tint-sky-bg must be rgba(): got ${skyBg}`)
  const bgRgb = [Number(bgMatch[1]), Number(bgMatch[2]), Number(bgMatch[3])]
  const bgAlpha = Number(bgMatch[4])

  const fgRgb = hexToRgb(skyHex)
  const relLum = (rgb) => {
    const [r, g, b] = rgb.map((c) => {
      const s = c / 255
      return s <= 0.04045 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4
    })
    return 0.2126 * r + 0.7152 * g + 0.0722 * b
  }
  const contrast = (a, b) => {
    const l1 = relLum(a)
    const l2 = relLum(b)
    return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05)
  }

  for (const [name, hex] of [
    ['--color-surface-raised', raised],
    ['--color-surface', surface],
    ['--color-surface-overlay', overlay],
  ]) {
    const base = hexToRgb(hex)
    const composited = bgRgb.map((c, i) => bgAlpha * c + (1 - bgAlpha) * base[i])
    const ratio = contrast(fgRgb, composited)
    assert.ok(ratio >= 4.5, `${skyHex} over ${skyBg} on ${name} (${hex}) contrast ${ratio.toFixed(2)}:1 < 4.5:1`)
  }
})
