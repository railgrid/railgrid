import ts from 'typescript'
import { computed, reactive } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import navSource from './WorkspaceActionsNav.vue?raw'
import zeroSource from './ThreadsZeroAgentsState.vue?raw'
import chatSource from '../views/AgentChat.vue?raw'
import { addonTargetHref, followAddonTarget } from '@portal/addons/addonLinks'
import { isAddonTargetBound, selectWorkspaceActions } from '@portal/agentkit/workspaceActions'

const navScript = navSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const compiledNav = ts.transpileModule(
  navScript.replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function mountNav(boundAddons = ['ai', 'agents', 'edges', 'code']) {
  const navigated: Array<{ target: unknown; options?: unknown }> = []
  const props = reactive({
    ctx: {
      addon: 'agents',
      basePath: '/org/ws/addons/agents',
      hrefFor: (target: { addon?: string; path?: string; console?: string }) => {
        if (target.console === 'mcp') return '/org/ws/mcp'
        if (!target.addon) return null
        if (!boundAddons.includes(target.addon)) return `/org/ws/addons?addon=${encodeURIComponent(target.addon)}`
        return target.path ? `/org/ws/addons/${target.addon}/${target.path}` : `/org/ws/addons/${target.addon}`
      },
      navigateTo: (target: unknown, options?: unknown) => {
        navigated.push({ target, options })
        return true
      },
    },
  })

  const state = new Function(
    'computed',
    'ArrowUpRight', 'Bot', 'Boxes', 'FileText', 'GitBranch', 'Network', 'PanelsTopLeft', 'Presentation', 'Table', 'Terminal',
    'addonTargetHref', 'followAddonTarget', 'isAddonTargetBound', 'selectWorkspaceActions',
    'defineProps',
    `${compiledNav}
    return { workspaceActions, onWorkspaceActionClick }`,
  )(
    computed,
    {}, {}, {}, {}, {}, {}, {}, {}, {}, {},
    addonTargetHref, followAddonTarget, isAddonTargetBound, selectWorkspaceActions,
    () => props,
  )

  return { ...state, navigated }
}

describe('WorkspaceActionsNav', () => {
  it('selects up to 4 bound workspace actions matching home priority and navigates via followAddonTarget', () => {
    const view = mountNav(['agents', 'documents', 'edges', 'code', 'infrastructure'])
    expect(view.workspaceActions.value.map((a: { key: string }) => a.key)).toEqual([
      'apps',
      'agents',
      'documents',
      'edges',
    ])
    expect(view.workspaceActions.value.map((a: { href: string }) => a.href)).toEqual([
      '/org/ws/addons/agents/projects',
      '/org/ws/addons/agents',
      '/org/ws/addons/documents',
      '/org/ws/addons/edges/connect',
    ])

    const minimal = mountNav(['agents'])
    expect(minimal.workspaceActions.value.map((a: { key: string }) => a.key)).toEqual([
      'apps',
      'agents',
      'mcp',
    ])

    const preventDefault = vi.fn()
    view.onWorkspaceActionClick(view.workspaceActions.value[2], {
      defaultPrevented: false,
      button: 0,
      metaKey: false,
      ctrlKey: false,
      shiftKey: false,
      altKey: false,
      currentTarget: {},
      preventDefault,
    })
    expect(preventDefault).toHaveBeenCalledTimes(1)
    expect(view.navigated).toEqual([{ target: { addon: 'documents' }, options: undefined }])
  })

  it('is shared between zero-agent Threads and populated empty AgentChat threads', () => {
    expect(navSource).toContain('aria-label="Workspace actions"')
    expect(zeroSource).toContain('<WorkspaceActionsNav :ctx="liveCtx" />')
    expect(chatSource).toContain('<WorkspaceActionsNav :ctx="liveCtx" />')
  })
})
