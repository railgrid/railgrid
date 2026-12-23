import ts from 'typescript'
import { computed, createSSRApp, h, nextTick, reactive, ref, useId, watch } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { describe, expect, it } from 'vitest'
import ThreadNewFolderDialog from './ThreadNewFolderDialog.vue'
import ModalDialog from '@portal/portalkit/ModalDialog.vue'
import dialogSource from './ThreadNewFolderDialog.vue?raw'
import modalDialogSource from '@portal/portalkit/ModalDialog.vue?raw'
import localProjectModalSource from '@portal/agentkit/LocalProjectModal.vue?raw'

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
    expect(modalDialogSource).toMatch(/defineOptions\(\{\s*inheritAttrs:\s*false\s*\}\)/)
    expect(modalDialogSource).toContain('v-bind="$attrs"')
    expect(modalDialogSource).toContain('<slot name="header" :title-id="effectiveTitleID" :desc-id="effectiveDescID">')
    expect(localProjectModalSource).toContain('<template #header="{ titleId }">')
    expect(localProjectModalSource).toContain('<h2 :id="titleId" class="k-modal__title">')
  })

  it('forwards data-testid onto the rendered dialog and links custom header titleId', async () => {
    const ctx: { teleports?: Record<string, string> } = {}
    await renderToString(createSSRApp({
      render: () => h(ThreadNewFolderDialog, {
        open: true,
        existingFolders: [],
        overlayTarget: 'body',
      }),
    }), ctx)
    const teleported = ctx.teleports?.body ?? ''
    expect(teleported).toMatch(/<dialog[^>]*data-testid="threads-new-folder-modal"/)

    const modalCtx: { teleports?: Record<string, string> } = {}
    await renderToString(createSSRApp({
      render: () => h(
        ModalDialog,
        { open: true, title: 'Custom Title', teleportTo: 'body' },
        { header: ({ titleId }: { titleId?: string }) => h('h2', { id: titleId }, 'Custom Title') },
      ),
    }), modalCtx)
    const modalHTML = modalCtx.teleports?.body ?? ''
    const labelledBy = modalHTML.match(/<dialog[^>]*aria-labelledby="([^"]+)"/)?.[1]
    expect(labelledBy).toBeTruthy()
    expect(modalHTML).toContain(`<h2 id="${labelledBy}">Custom Title</h2>`)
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
