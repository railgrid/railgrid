import ts from 'typescript'
import { computed, nextTick, onBeforeUnmount, reactive, ref, useId, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import dialogSource from './ThreadNewFolderDialog.vue?raw'

const dialogScript = dialogSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const compiledDialog = ts.transpileModule(
  dialogScript.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function mountDialog({
  open = false,
  existingFolders = [] as string[],
} = {}) {
  const emitted: Array<{ event: string; args: unknown[] }> = []
  const props = reactive({
    open,
    existingFolders,
    overlayTarget: 'body',
  })

  const state = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'ref', 'useId', 'watch',
    'FolderPlus', 'defineProps', 'withDefaults', 'defineEmits',
    `${compiledDialog}
    return { draft, composing, inputRef, dialogRef, trimmed, duplicate, canSubmit, errorMessage, close, submit, onKeydown }`,
  )(
    computed, nextTick, onBeforeUnmount, ref, useId, watch,
    {},
    () => props,
    () => props,
    () => (event: string, ...args: unknown[]) => emitted.push({ event, args }),
  )

  return { ...state, props, emitted }
}

describe('ThreadNewFolderDialog', () => {
  it('exposes accessible modal markup and PortalKit modal classes', () => {
    expect(dialogSource).toContain('<Teleport :to="overlayTarget">')
    expect(dialogSource).toContain('class="k-modal-overlay"')
    expect(dialogSource).toContain('role="dialog"')
    expect(dialogSource).toContain('aria-modal="true"')
    expect(dialogSource).toContain('data-testid="threads-new-folder-modal"')
    expect(dialogSource).toContain('data-testid="threads-new-folder-input"')
    expect(dialogSource).toContain('data-testid="threads-new-folder-submit"')
  })

  it('validates blank, valid, and case-insensitive duplicate folder names', () => {
    const dlg = mountDialog({ open: true, existingFolders: ['Research', 'Sprint Planning'] })

    expect(dlg.canSubmit.value).toBe(false)
    dlg.draft.value = '   '
    expect(dlg.canSubmit.value).toBe(false)
    dlg.submit()
    expect(dlg.emitted).toHaveLength(0)

    dlg.draft.value = '  research '
    expect(dlg.duplicate.value).toBe(true)
    expect(dlg.errorMessage.value).toBe('A folder with this name already exists.')
    expect(dlg.canSubmit.value).toBe(false)
    dlg.submit()
    expect(dlg.emitted).toHaveLength(0)

    dlg.draft.value = '  Design Docs  '
    expect(dlg.duplicate.value).toBe(false)
    expect(dlg.errorMessage.value).toBe('')
    expect(dlg.canSubmit.value).toBe(true)
    dlg.submit()
    expect(dlg.emitted).toEqual([{ event: 'create', args: ['Design Docs'] }])
  })

  it('respects IME composition, closes on Escape, and resets draft on reopen', async () => {
    const dlg = mountDialog({ open: false })
    dlg.props.open = true
    await nextTick()

    dlg.draft.value = 'Old draft'
    dlg.composing.value = true
    dlg.submit()
    expect(dlg.emitted).toHaveLength(0)

    const preventDefault = vi.fn()
    const stopPropagation = vi.fn()
    dlg.onKeydown({
      key: 'Escape',
      isComposing: false,
      keyCode: 27,
      preventDefault,
      stopPropagation,
    } as unknown as KeyboardEvent)
    expect(dlg.emitted).toHaveLength(0)

    dlg.composing.value = false
    dlg.onKeydown({
      key: 'Escape',
      isComposing: false,
      keyCode: 27,
      preventDefault,
      stopPropagation,
    } as unknown as KeyboardEvent)
    expect(preventDefault).toHaveBeenCalledTimes(1)
    expect(stopPropagation).toHaveBeenCalledTimes(1)
    expect(dlg.emitted).toEqual([{ event: 'close', args: [] }])

    dlg.props.open = false
    await nextTick()
    dlg.props.open = true
    await nextTick()
    expect(dlg.draft.value).toBe('')
  })

  it('registers and cleans up document-level Escape dismissal when open changes', async () => {
    const listeners = new Map<string, Set<(e: KeyboardEvent) => void>>()
    const hadDoc = 'document' in globalThis
    const origDoc = (globalThis as { document?: unknown }).document
    Object.defineProperty(globalThis, 'document', {
      configurable: true,
      value: {
        activeElement: null,
        addEventListener: (type: string, fn: (e: KeyboardEvent) => void) => {
          const set = listeners.get(type) ?? new Set()
          set.add(fn)
          listeners.set(type, set)
        },
        removeEventListener: (type: string, fn: (e: KeyboardEvent) => void) => {
          listeners.get(type)?.delete(fn)
        },
      },
    })
    try {
      const dlg = mountDialog({ open: false })
      expect(listeners.get('keydown')?.size ?? 0).toBe(0)

      dlg.props.open = true
      await nextTick()
      expect(listeners.get('keydown')?.size).toBe(1)

      const preventDefault = vi.fn()
      const stopPropagation = vi.fn()
      for (const fn of listeners.get('keydown') ?? []) {
        fn({ key: 'Escape', isComposing: false, keyCode: 27, preventDefault, stopPropagation } as unknown as KeyboardEvent)
      }
      expect(preventDefault).toHaveBeenCalledTimes(1)
      expect(stopPropagation).toHaveBeenCalledTimes(1)
      expect(dlg.emitted).toEqual([{ event: 'close', args: [] }])

      dlg.props.open = false
      await nextTick()
      expect(listeners.get('keydown')?.size ?? 0).toBe(0)

      // Mounting with open: true registers the Escape listener immediately without throwing
      // when HTMLElement is undefined (Node/SSR environment).
      const dlgInitialOpen = mountDialog({ open: true })
      expect(listeners.get('keydown')?.size).toBe(1)
      dlgInitialOpen.props.open = false
      await nextTick()
      expect(listeners.get('keydown')?.size ?? 0).toBe(0)
    } finally {
      if (!hadDoc) delete (globalThis as { document?: unknown }).document
      else Object.defineProperty(globalThis, 'document', { configurable: true, value: origDoc })
    }
  })
})
