import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import { computed, nextTick, ref, watch } from 'vue'

const here = path.resolve(new URL('.', import.meta.url).pathname)

function mountFormSelect({
  modelValue = 'a',
  options = [{ value: 'a', label: 'Alpha' }, { value: 'b', label: 'Beta' }],
  placeholder = 'Select an option',
  disabled = false,
  required = false,
  invalid = false,
  errorMessage = '',
  describedby = undefined,
  labelledby = undefined,
  ariaLabel = undefined,
  compact = false,
  name = undefined,
  id = undefined,
  size = 'md',
  overFullscreen = false,
}, source) {
  const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const stripped = script
    .replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
    .replace(/^export\s+/gm, '')
  const { outputText } = ts.transpileModule(stripped, {
    compilerOptions: { target: ts.ScriptTarget.ES2022 },
  })
  const runnable = outputText.replace(/^\s*export\s*\{\s*\};?\s*$/gm, '')
  const props = {
    modelValue, options, placeholder, disabled, required, invalid, errorMessage,
    describedby, labelledby, ariaLabel, compact, name, id, size, overFullscreen,
  }
  let seq = 0
  return new Function(
    'usePopupHosting', 'Check', 'ChevronDown',
    'computed', 'nextTick', 'onBeforeUnmount', 'onDeactivated', 'onMounted', 'ref', 'useId', 'watch',
    'withDefaults', 'defineProps', 'defineEmits', 'defineExpose',
    `${runnable}
    return { trigger, openSelect, closeSelect, open, isOverFullscreen, activeIndex }`,
  )(
    () => ({ host: ref('body'), modalPopover: ref(false), reset: () => {}, promote: () => true }),
    {}, {},
    computed,
    nextTick,
    () => {},
    () => {},
    () => {},
    ref,
    () => `id-${++seq}`,
    watch,
    () => props,
    () => props,
    () => () => {},
    () => {},
  )
}

function makeTrigger(closestSelectorMatch = null) {
  const calls = []
  return {
    calls,
    labels: [],
    focus() {},
    getBoundingClientRect: () => ({ top: 10, bottom: 38, left: 10, width: 120 }),
    closest(selector) {
      calls.push(selector)
      return closestSelectorMatch && selector.includes(closestSelectorMatch) ? {} : null
    },
  }
}

test('FormSelect elevates teleported panel over fullscreen containers and explicit opt-in', async () => {
  const [source, css] = await Promise.all([
    readFile(path.join(here, 'FormSelect.vue'), 'utf8'),
    readFile(path.join(here, '../assets/railgrid-ui.css'), 'utf8'),
  ])
  assert.match(source, /:class="\{[^}]*'k-portal--over-fullscreen':\s*isOverFullscreen/)
  assert.match(css, /\.k-form-select__panel\.k-form-select__portal\.k-portal--over-fullscreen\s*\{[^}]*z-index:\s*calc\(var\(--k-layer-fullscreen,\s*2000\)\s*\+\s*10\)/)

  // Normal context stays below fullscreen layer.
  const regular = mountFormSelect({}, source)
  regular.trigger.value = makeTrigger(null)
  await regular.openSelect()
  assert.equal(regular.open.value, true)
  assert.equal(regular.isOverFullscreen.value, false)
  assert.match(regular.trigger.value.calls[0], /\.k-fullscreen/)
  assert.match(regular.trigger.value.calls[0], /:fullscreen/)
  assert.match(regular.trigger.value.calls[0], /\[data-k-portal-layer="fullscreen"\]/)

  // Inside .k-fullscreen container promotes panel stacking.
  const inFullscreenClass = mountFormSelect({}, source)
  inFullscreenClass.trigger.value = makeTrigger('.k-fullscreen')
  await inFullscreenClass.openSelect()
  assert.equal(inFullscreenClass.isOverFullscreen.value, true)

  // Inside native :fullscreen container promotes panel stacking.
  const inPseudoFullscreen = mountFormSelect({}, source)
  inPseudoFullscreen.trigger.value = makeTrigger(':fullscreen')
  await inPseudoFullscreen.openSelect()
  assert.equal(inPseudoFullscreen.isOverFullscreen.value, true)

  // Inside custom surface marked with data-k-portal-layer="fullscreen".
  const inPortalLayer = mountFormSelect({}, source)
  inPortalLayer.trigger.value = makeTrigger('[data-k-portal-layer="fullscreen"]')
  await inPortalLayer.openSelect()
  assert.equal(inPortalLayer.isOverFullscreen.value, true)

  // Explicit opt-in prop promotes panel regardless of DOM ancestors.
  const optedIn = mountFormSelect({ overFullscreen: true }, source)
  optedIn.trigger.value = makeTrigger(null)
  await optedIn.openSelect()
  assert.equal(optedIn.isOverFullscreen.value, true)
})
