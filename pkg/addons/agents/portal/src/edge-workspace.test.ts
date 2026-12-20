import { describe, expect, it } from 'vitest'
import {
  createDefaultAgentWorkbenchState,
  isEdgeWorkspaceTab,
  openAgentWorkbenchTab,
  stripEdgeWorkspaceTabs,
} from './agent-workbench'
import { edgeFolderCatalogForAgent } from './agent-config'
import type { AppStore } from './store'
import type { Agent, EdgeServer } from './types'

describe('edge workspace workbench tab', () => {
  it('opens and strips changes tab cleanly', () => {
    const base = createDefaultAgentWorkbenchState()
    const opened = openAgentWorkbenchTab(base, 'changes')
    expect(opened.activeTabID).toBe('changes')
    expect(opened.tabs.some(t => isEdgeWorkspaceTab(t.kind))).toBe(true)

    const stripped = stripEdgeWorkspaceTabs(opened)
    expect(stripped.tabs.some(t => isEdgeWorkspaceTab(t.kind))).toBe(false)
  })

  it('builds folder catalog with only ready folders and valid folder sets', () => {
    const edge: EdgeServer = {
      kind: 'LinuxServer',
      metadata: { name: 'dev-server' },
      spec: {
        folders: [
          { id: 'railgrid', displayName: 'Railgrid', path: '/repos/railgrid', allowDirect: true },
          { id: 'providers', displayName: 'Providers', path: '/repos/providers' },
          { id: 'blocked', path: '/etc' },
        ],
        folderSets: [
          { id: 'valid-set', displayName: 'Valid', primaryFolderId: 'railgrid', additionalFolderIds: ['providers'] },
          { id: 'invalid-set', primaryFolderId: 'railgrid', additionalFolderIds: ['blocked'] },
        ],
      },
      status: {
        folders: [
          { id: 'railgrid', path: '/repos/railgrid', ready: true, isGitRepo: true, currentBranch: 'main', allowDirect: true },
          { id: 'providers', path: '/repos/providers', ready: true, isGitRepo: true, currentBranch: 'dev' },
          { id: 'blocked', path: '/etc', ready: false, reason: 'outside allowed roots' },
        ],
      },
    }
    const agent = {
      metadata: { name: 'codex' },
      spec: {
        displayName: 'Codex',
        runtime: {
          type: 'Harness',
          harness: { edgeRef: { kind: 'LinuxServer', name: 'dev-server' }, modelRef: { name: 'gpt' } },
        },
      },
    } as Agent
    const store = { edges: { data: [edge] } } as unknown as AppStore
    const catalog = edgeFolderCatalogForAgent(store, agent)
    expect(catalog?.folders.map(f => f.id)).toEqual(['railgrid', 'providers'])
    expect(catalog?.folders[0].displayName).toBe('Railgrid')
    expect(catalog?.folderSets.map(s => s.id)).toEqual(['valid-set'])
  })
})
