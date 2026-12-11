import ts from 'typescript'
import { computed, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import historySource from './ProjectHistoryPane.vue?raw'
import integrationsSource from './ProjectIntegrationsPane.vue?raw'
import publishingSource from './ProjectPublishingPane.vue?raw'
import settingsSource from './ProjectSettingsPane.vue?raw'

const historyScript = historySource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const compiledHistory = ts.transpileModule(
  historyScript.replace(/^import[\s\S]*?from\s+['"][^'"]+['"]\s*;?\n?/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

describe('Project workbench panes redesign', () => {
  it('ProjectHistoryPane loads real commits from getProjectView().repository.commits and orders newest first', async () => {
    const props = reactive({
      api: { ctx: {} },
      projectName: 'simple-todo',
      active: true,
      refreshTick: 0,
    })

    const getProjectView = vi.fn(async () => ({
      name: 'simple-todo',
      displayName: 'Simple Todo',
      createdAt: '',
      sourceRevision: 4,
      repository: {
        ref: 'repo-simple-todo',
        commits: [
          {
            commitSHA: '1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
            branch: 'main',
            message: 'Initial scaffold',
            completedAt: '2026-12-10T20:00:00Z',
          },
          {
            commitSHA: '6c61f8cbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
            branch: 'main',
            message: 'Build todo UI',
            completedAt: '2026-12-10T23:35:00Z',
          },
        ],
      },
    }))
    const restoreProjectCheckpoint = vi.fn(async () => ({}))

    const state = new Function(
      'computed', 'ref', 'watch',
      'ExternalLink', 'GitBranch', 'Loader2', 'RefreshCw', 'RotateCcw',
      'AITimestamp', 'AIWorkbenchPane', 'InlineNotification', 'StatusBadge',
      'confirmDialog', 'toast', 'AgentsWorkbenchSection',
      'getProjectView', 'restoreProjectCheckpoint',
      'defineProps', 'defineEmits',
      `${compiledHistory}
      return { commits, error, sourceRevision, repoRef, repoBranch }`,
    )(
      computed, ref, watch,
      {}, {}, {}, {}, {},
      {}, {}, {}, {},
      async () => true, () => {}, {},
      getProjectView, restoreProjectCheckpoint,
      () => props, () => vi.fn(),
    )

    await new Promise(r => setTimeout(r, 0))
    expect(getProjectView).toHaveBeenCalledTimes(1)
    expect(state.repoRef.value).toBe('repo-simple-todo')
    expect(state.repoBranch.value).toBe('main')
    expect(state.error.value).toBe('')
    expect(state.sourceRevision.value).toBe(4)
    expect(state.commits.value.map((c: { commitSHA?: string }) => c.commitSHA?.slice(0, 7))).toEqual([
      '6c61f8c',
      '1111111',
    ])
    expect(historySource).not.toContain('getProjectCheckpoints')
    expect(historySource).not.toContain('repository?.branch')
    expect(historySource).toContain('<AITimestamp')
    expect(historySource).toContain('<AIWorkbenchPane')
    expect(historySource).toContain('<AgentsWorkbenchSection')
    expect(historySource).not.toContain('k-btn--secondary')
  })

  it('ProjectHistoryPane surfaces repository.commitsError instead of empty state', async () => {
    const props = reactive({
      api: { ctx: {} },
      projectName: 'simple-todo',
      active: true,
      refreshTick: 0,
    })

    const getProjectView = vi.fn(async () => ({
      name: 'simple-todo',
      displayName: 'Simple Todo',
      createdAt: '',
      sourceRevision: 4,
      repository: {
        ref: 'repo-simple-todo',
        commitsError: 'Git commit history is temporarily unavailable.',
      },
    }))

    const state = new Function(
      'computed', 'ref', 'watch',
      'ExternalLink', 'GitBranch', 'Loader2', 'RefreshCw', 'RotateCcw',
      'AITimestamp', 'AIWorkbenchPane', 'InlineNotification', 'StatusBadge',
      'confirmDialog', 'toast', 'AgentsWorkbenchSection',
      'getProjectView', 'restoreProjectCheckpoint',
      'defineProps', 'defineEmits',
      `${compiledHistory}
      return { commits, error, sourceRevision, repoRef, repoBranch }`,
    )(
      computed, ref, watch,
      {}, {}, {}, {}, {},
      {}, {}, {}, {},
      async () => true, () => {}, {},
      getProjectView, vi.fn(async () => ({})),
      () => props, () => vi.fn(),
    )

    await new Promise(r => setTimeout(r, 0))
    expect(getProjectView).toHaveBeenCalledTimes(1)
    expect(state.commits.value).toEqual([])
    expect(state.repoBranch.value).toBe('')
    expect(state.error.value).toBe('Git commit history is temporarily unavailable.')
  })

  it('uses canonical AIWorkbenchPane, AgentsWorkbenchSection, and valid button/input classes across Project panes', () => {
    for (const [name, src] of [
      ['ProjectSettingsPane', settingsSource],
      ['ProjectPublishingPane', publishingSource],
      ['ProjectIntegrationsPane', integrationsSource],
      ['ProjectHistoryPane', historySource],
    ] as const) {
      expect(src, `${name} should use AIWorkbenchPane`).toContain('<AIWorkbenchPane')
      expect(src, `${name} should use AgentsWorkbenchSection`).toContain('<AgentsWorkbenchSection')
      expect(src, `${name} must not use invalid k-btn--secondary`).not.toContain('k-btn--secondary')
    }

    expect(settingsSource).toContain('class="k-input"')
    expect(settingsSource).toContain('getProjectView')
    expect(publishingSource).toContain('agents-release-list')
    expect(integrationsSource).toContain('getProjectView')
  })
})
