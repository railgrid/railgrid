import ts from 'typescript'
import { computed, nextTick, reactive, ref, useId, watch } from 'vue'
import { describe, expect, it } from 'vitest'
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
    'computed', 'nextTick', 'ref', 'useId', 'watch',
    'FolderPlus', 'ModalDialog', 'defineProps', 'withDefaults', 'defineEmits',
    `${compiledDialog}
    return { draft, composing, inputRef, trimmed, duplicate, canSubmit, errorMessage, close, submit }`,
  )(
    computed, nextTick, ref, useId, watch,
    {}, {},
    () => props,
    () => props,
    () => (event: string, ...args: unknown[]) => emitted.push({ event, args }),
  )

  return { ...state, props, emitted }
}

describe('ThreadNewFolderDialog', () => {
  it('delegates modal shell and accessibility to PortalKit ModalDialog', () => {
    expect(dialogSource).toContain("import ModalDialog from '@portal/portalkit/ModalDialog.vue'")
    expect(dialogSource).toContain('<ModalDialog')
    expect(dialogSource).toContain(':teleport-to="overlayTarget"')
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

  it('respects IME composition and resets draft on reopen', async () => {
    const dlg = mountDialog({ open: false })
    dlg.props.open = true
    await nextTick()

    dlg.draft.value = 'Old draft'
    dlg.composing.value = true
    dlg.submit()
    dlg.close()
    expect(dlg.emitted).toHaveLength(0)

    dlg.composing.value = false
    dlg.close()
    expect(dlg.emitted).toEqual([{ event: 'close', args: [] }])

    dlg.props.open = false
    await nextTick()
    dlg.props.open = true
    await nextTick()
    expect(dlg.draft.value).toBe('')
  })
})
