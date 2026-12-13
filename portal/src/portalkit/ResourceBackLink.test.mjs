import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import { computed, ref, watch } from 'vue'

const here = path.resolve(new URL('.', import.meta.url).pathname)

function mountResourceBackLink({
  href = '/org/ws/addons/worksuite/documents',
  disabled = false,
  iconOnly = false,
  beforeThreadReturn = undefined,
  attrs = {},
  initialThreadReturn = undefined,
}, source) {
  const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const stripped = script
    .replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
    .replace(/defineOptions\([\s\S]*?\)\n?/, '')
  const { outputText } = ts.transpileModule(stripped, {
    compilerOptions: { target: ts.ScriptTarget.ES2022 },
  })
  const props = { href, disabled, iconOnly, beforeThreadReturn }
  const providedThreadReturn = ref(initialThreadReturn)
  const emitted = []
  const unmountHooks = []

  const bindings = new Function(
    'computed', 'onBeforeUnmount', 'useAttrs', 'watch',
    'ArrowLeft', 'useProvidedAgentThreadReturn',
    'withDefaults', 'defineProps', 'defineEmits',
    `${outputText}
    return { threadReturn, threadReturnAttrs, threadReturnAriaLabel, threadReturnTitle, handleClick }`,
  )(
    computed,
    (fn) => unmountHooks.push(fn),
    () => attrs,
    watch,
    {},
    () => providedThreadReturn,
    () => props,
    () => props,
    () => (event, arg) => emitted.push({ event, arg }),
  )

  return { ...bindings, providedThreadReturn, emitted, unmountHooks }
}

const plainMouseEvent = () => {
  let prevented = false
  return {
    event: {
      button: 0,
      metaKey: false,
      ctrlKey: false,
      shiftKey: false,
      altKey: false,
      preventDefault: () => { prevented = true },
    },
    isPrevented: () => prevented,
  }
}

test('ResourceBackLink overrides caller aria-label, title, click attrs and supports reactive claims + guards', async () => {
  const source = await readFile(path.join(here, 'ResourceBackLink.vue'), 'utf8')
  assert.match(source, /defineOptions\(\{\s*inheritAttrs:\s*false\s*\}\)/)
  assert.match(source, /<a[\s\S]*?v-if="threadReturn"[\s\S]*?v-bind="threadReturnAttrs"/)
  assert.match(source, /<a[\s\S]*?v-else[\s\S]*?v-bind="attrs"/)

  let claimed1 = 0
  let released1 = 0
  let navigated1 = 0
  let claimed2 = 0
  let released2 = 0
  let navigated2 = 0

  const view = mountResourceBackLink({
    attrs: {
      class: 'documents-workspace-navigation__back',
      'aria-label': 'Back to documents',
      title: 'Back to documents',
      onClick: () => { throw new Error('caller onClick must not leak') },
      onAuxclick: () => { throw new Error('caller onAuxclick must not leak') },
      'data-documents-back': '',
    },
    initialThreadReturn: {
      href: '/org/ws/addons/agents/threads/ws-assistant/chat-1',
      navigate: () => { navigated1++ },
      claim: () => {
        claimed1++
        return () => { released1++ }
      },
    },
  }, source)

  assert.equal(claimed1, 1)
  assert.equal(released1, 0)
  assert.equal(view.threadReturnAriaLabel.value, 'Back to agent thread')
  assert.equal(view.threadReturnTitle.value, 'Back to agent thread')
  assert.deepEqual(view.threadReturnAttrs.value, {
    class: 'documents-workspace-navigation__back',
    'data-documents-back': '',
  })

  const click1 = plainMouseEvent()
  view.handleClick(click1.event)
  assert.equal(click1.isPrevented(), true)
  assert.equal(navigated1, 1)
  assert.deepEqual(view.emitted, [])

  // Reactive swap: releases first claim, acquires second claim.
  view.providedThreadReturn.value = {
    href: '/org/ws/addons/agents/threads/ws-assistant/chat-2',
    navigate: () => { navigated2++ },
    claim: () => {
      claimed2++
      return () => { released2++ }
    },
  }
  assert.equal(released1, 1)
  assert.equal(claimed2, 1)
  assert.equal(released2, 0)

  const click2 = plainMouseEvent()
  view.handleClick(click2.event)
  assert.equal(navigated2, 1)

  // Clearing threadReturn releases second claim.
  view.providedThreadReturn.value = undefined
  assert.equal(released2, 1)

  for (const fn of view.unmountHooks) fn()

  // Disabled suppresses threadReturn navigation.
  let disabledNav = 0
  const disabledView = mountResourceBackLink({
    disabled: true,
    initialThreadReturn: {
      href: '/org/ws/addons/agents/threads/ws-assistant/chat-1',
      navigate: () => { disabledNav++ },
      claim: () => undefined,
    },
  }, source)
  const clickDisabled = plainMouseEvent()
  disabledView.handleClick(clickDisabled.event)
  assert.equal(clickDisabled.isPrevented(), true)
  assert.equal(disabledNav, 0)

  // beforeThreadReturn guard can block or allow navigation and ignores duplicate clicks while pending.
  let guardedNav = 0
  let resolveGuard
  let guardCalls = 0
  const guardedView = mountResourceBackLink({
    beforeThreadReturn: () => {
      guardCalls++
      return new Promise((resolve) => { resolveGuard = resolve })
    },
    initialThreadReturn: {
      href: '/org/ws/addons/agents/threads/ws-assistant/chat-1',
      navigate: () => { guardedNav++ },
      claim: () => undefined,
    },
  }, source)
  guardedView.handleClick(plainMouseEvent().event)
  guardedView.handleClick(plainMouseEvent().event)
  assert.equal(guardCalls, 1)
  assert.equal(guardedNav, 0)
  resolveGuard(false)
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(guardedNav, 0)

  guardedView.handleClick(plainMouseEvent().event)
  assert.equal(guardCalls, 2)
  resolveGuard(true)
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(guardedNav, 1)

  const iconOnlyNoAttrs = mountResourceBackLink({
    iconOnly: true,
    attrs: {},
    initialThreadReturn: {
      href: '/org/ws/addons/agents/threads/ws-assistant/chat-1',
      navigate: () => {},
      claim: () => undefined,
    },
  }, source)
  assert.equal(iconOnlyNoAttrs.threadReturnAriaLabel.value, 'Back to agent thread')
  assert.equal(iconOnlyNoAttrs.threadReturnTitle.value, 'Back to agent thread')

  const visibleNoAttrs = mountResourceBackLink({
    iconOnly: false,
    attrs: { 'data-back': '' },
    initialThreadReturn: {
      href: '/org/ws/addons/agents/threads/ws-assistant/chat-1',
      navigate: () => {},
      claim: () => undefined,
    },
  }, source)
  assert.equal(visibleNoAttrs.threadReturnAriaLabel.value, undefined)
  assert.equal(visibleNoAttrs.threadReturnTitle.value, undefined)
})
