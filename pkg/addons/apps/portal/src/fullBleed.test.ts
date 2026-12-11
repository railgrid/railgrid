import ts from 'typescript'
import { computed, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import source from './App.vue?raw'
import { parseRoute, pathFor } from './routes'
import type { RailgridContext } from './types'

const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const templateStart = source.indexOf('<template>')
const templateEnd = source.lastIndexOf('</template>')
const template = source.slice(templateStart, templateEnd + 11)

const compiled = ts.transpileModule(script.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

function mountSetup(subPath: string, setFullBleed?: RailgridContext['setFullBleed']) {
  let unmountHandler: (() => void) | undefined
  const props = reactive<{ ctx: RailgridContext | null }>({
    ctx: {
      addon: 'apps',
      user: { id: 'u-1', email: 'admin@example.com' },
      cluster: 'c-1',
      orgUUID: 'org-1',
      workspaceUUID: 'ws-1',
      theme: 'dark',
      basePath: '/org-1/ws-1/addons/apps',
      subPath,
      fetch: (async () => new Response('{}', { status: 200 })) as RailgridContext['fetch'],
      navigate: () => {},
      openTerminal: () => {},
      downloadKubeconfig: async () => {},
      ...(setFullBleed ? { setFullBleed } : {}),
    },
  })
  const defineProps = () => props
  const result = new Function(
    'computed', 'ref', 'watch', 'onBeforeUnmount',
    'defineProps', 'parseRoute', 'pathFor', 'resolveConfirm', 'contextFingerprint', 'provideAgentThreadReturn',
    `${compiled}
    return { hasFullBleed, workspaceActive }`,
  )(
    computed, ref, watch, (fn: () => void) => { unmountHandler = fn },
    defineProps, parseRoute, pathFor, () => {}, () => 'c-1:u-1', () => {},
  )
  return { props, unmount: () => unmountHandler?.(), ...result }
}

describe('App Studio full-bleed layout negotiation', () => {
  it('wires full-height flex classes and keeps fallback height class for older hosts', () => {
    expect(template).toContain(":class=\"{ 'flex h-full flex-col': workspaceActive && hasFullBleed }\"")
    expect(template).toContain(":class=\"hasFullBleed ? 'h-full min-h-0 flex-1' : 'app-studio-workspace-surface'\"")
  })

  it('requests full-bleed on project workspace routes and disables it on gallery/create/unmount', () => {
    const setFullBleed = vi.fn()
    const app = mountSetup('my-project', setFullBleed)
    expect(setFullBleed).toHaveBeenLastCalledWith(true)
    expect(app.workspaceActive.value).toBe(true)

    for (const subPath of ['', '~new', '~settings']) {
      app.props.ctx = { ...app.props.ctx!, subPath }
      expect(setFullBleed).toHaveBeenLastCalledWith(false)
      expect(app.workspaceActive.value).toBe(false)
    }

    app.props.ctx = { ...app.props.ctx!, subPath: 'my-project/preview' }
    expect(setFullBleed).toHaveBeenLastCalledWith(true)

    app.unmount()
    expect(setFullBleed).toHaveBeenLastCalledWith(false)
  })
})
