import ts from 'typescript'
import { computed, nextTick, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import workbenchSource from './AgentSkillsWorkbench.vue?raw'

const workbenchScript = workbenchSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const workbenchTemplate = workbenchSource.match(/<template>([\s\S]*)<\/template>/)?.[1] ?? ''
const compiledWorkbench = ts.transpileModule(
  workbenchScript
    .replace(/^import .*$/gm, '')
    .replace('ensureAgentUIStyles()', ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

describe('AgentSkillsWorkbench built-in skills', () => {
  it('treats enabled scope=system skills as enabled, read-only, and inspectable without patching agent.spec.skills', async () => {
    const props = {
      name: 'workspace-assistant',
      active: true,
      requestedSkill: { id: 'addon:worksuite-slides', nonce: 1 },
      store: {
        revision: 1,
        agent: () => ({ metadata: { name: 'workspace-assistant' }, spec: { skills: [] } }),
      },
      api: {
        ctx: {},
        skillCatalog: vi.fn(async () => ({
          catalogDigest: 'd1',
          warnings: [],
          skills: [
            {
              id: 'system:build-app',
              name: 'build-app',
              description: 'Build web apps in Railgrid.',
              scope: 'system',
              packagePath: 'build-app',
              packageName: 'build-app',
              enabled: true,
              editable: false,
            },
            {
              id: 'addon:worksuite-slides',
              name: 'worksuite-slides',
              description: 'Author decks.',
              scope: 'addon',
              packagePath: 'worksuite/worksuite-slides',
              packageName: 'worksuite-slides',
              enabled: true,
              editable: false,
            },
            {
              id: 'workspace:deploy',
              name: 'deploy',
              description: 'Deploy safely.',
              scope: 'workspace',
              packagePath: 'deploy',
              packageName: 'deploy',
              enabled: false,
              editable: true,
            },
          ],
        })),
        skillDetail: vi.fn(async () => ({
          id: 'system:build-app',
          name: 'build-app',
          description: 'Build web apps in Railgrid.',
          scope: 'system',
          packagePath: 'build-app',
          packageName: 'build-app',
          enabled: true,
          editable: false,
          instructions: 'Use simple-webapp or application.',
          resources: [{ path: 'templates.md', size: 120, content: '# Templates' }],
        })),
        patchAgent: vi.fn(),
      },
    }

    const emit = vi.fn()
    const result = new Function(
      'computed', 'nextTick', 'ref', 'watch',
      'LoadingSkeleton', 'InlineNotification', 'ResourceSectionCard', 'StatusBadge', 'Tabs', 'AIWorkbenchPane',
      'filterAssistantSkills', 'toast', 'ArrowLeft', 'Loader2', 'Search', 'Sparkles', 'TriangleAlert', 'X',
      'aiPageHref', 'followAddonLink', 'ConfigSaveFeedback', 'mutate', 'useAuthorityGuard', 'useStoreRevision',
      'withDefaults', 'defineProps', 'defineEmits',
      `${compiledWorkbench}
      return { catalog, enabledCount, availableSkills, isEnabled, openSkill, selected, detail, load }`,
    )(
      computed, nextTick, ref, watch,
      {}, {}, {}, {}, {}, {},
      (items: unknown[]) => items, () => {}, {}, {}, {}, {}, {}, {},
      () => '#', () => {}, {}, async () => {},
      () => ({ captureAuthority: () => ({ store: props.store, api: props.api }), authorityIsCurrent: () => true }),
      () => ref(1),
      <T,>(p: T) => p,
      () => props,
      () => emit,
    )

    await new Promise(resolve => setTimeout(resolve, 0))
    expect(result.selected.value?.id).toBe('addon:worksuite-slides')
    expect(emit).toHaveBeenCalledWith('requested-skill-handled', 1)
    expect(result.enabledCount.value).toBe(2)
    expect(result.availableSkills.value.map((s: { id: string }) => s.id)).toEqual(['workspace:deploy'])
    expect(result.isEnabled(result.catalog.value.skills[0])).toBe(true)
    expect(result.isEnabled(result.catalog.value.skills[1])).toBe(true)
    expect(result.isEnabled(result.catalog.value.skills[2])).toBe(false)

    result.openSkill(result.catalog.value.skills[0])
    await new Promise(resolve => setTimeout(resolve, 0))
    expect(props.api.skillDetail).toHaveBeenCalledWith('workspace-assistant', 'system:build-app')
    expect(result.detail.value?.instructions).toContain('simple-webapp')
    expect(workbenchTemplate).toContain('v-if="skill.scope === \'system\'"')
    expect(workbenchTemplate).toContain('v-else-if="skill.scope === \'addon\'"')
    expect(workbenchTemplate).toContain('v-if="selected.scope === \'system\'"')
    expect(workbenchTemplate).toContain("'Add-on skill'")
    expect(workbenchTemplate).toContain("'Built-in skill'")
    expect(workbenchTemplate).toContain('Build skill')
    expect(workbenchTemplate).toContain("emit('build-skill')")
  })

  it('defers requested-skill completion when the catalog is incomplete until retry finds the skill', async () => {
    const emit = vi.fn()
    const skillCatalog = vi.fn()
      .mockResolvedValueOnce({
        catalogDigest: 'd-partial',
        warnings: ['catalog partial'],
        skills: [
          {
            id: 'system:build-app',
            name: 'build-app',
            description: 'Build web apps in Railgrid.',
            scope: 'system',
            packagePath: 'build-app',
            packageName: 'build-app',
            enabled: true,
            editable: false,
          },
        ],
      })
      .mockResolvedValueOnce({
        catalogDigest: 'd-full',
        warnings: [],
        skills: [
          {
            id: 'addon:worksuite-slides',
            name: 'worksuite-slides',
            description: 'Author decks.',
            scope: 'addon',
            packagePath: 'worksuite/worksuite-slides',
            packageName: 'worksuite-slides',
            enabled: true,
            editable: false,
          },
        ],
      })

    const props = {
      name: 'workspace-assistant',
      active: true,
      requestedSkill: { id: 'addon:worksuite-slides', nonce: 2 },
      store: {
        revision: 1,
        agent: () => ({ metadata: { name: 'workspace-assistant' }, spec: { skills: [] } }),
      },
      api: {
        ctx: {},
        skillCatalog,
        skillDetail: vi.fn(async () => ({
          id: 'addon:worksuite-slides',
          name: 'worksuite-slides',
          description: 'Author decks.',
          scope: 'addon',
          packagePath: 'worksuite/worksuite-slides',
          packageName: 'worksuite-slides',
          enabled: true,
          editable: false,
          instructions: 'Deck instructions.',
          resources: [],
        })),
        patchAgent: vi.fn(),
      },
    }

    const result = new Function(
      'computed', 'nextTick', 'ref', 'watch',
      'LoadingSkeleton', 'InlineNotification', 'ResourceSectionCard', 'StatusBadge', 'Tabs', 'AIWorkbenchPane',
      'filterAssistantSkills', 'toast', 'ArrowLeft', 'Loader2', 'Search', 'Sparkles', 'TriangleAlert', 'X',
      'aiPageHref', 'followAddonLink', 'ConfigSaveFeedback', 'mutate', 'useAuthorityGuard', 'useStoreRevision',
      'withDefaults', 'defineProps', 'defineEmits',
      `${compiledWorkbench}
      return { selected, load }`,
    )(
      computed, nextTick, ref, watch,
      {}, {}, {}, {}, {}, {},
      (items: unknown[]) => items, () => {}, {}, {}, {}, {}, {}, {},
      () => '#', () => {}, {}, async () => {},
      () => ({ captureAuthority: () => ({ store: props.store, api: props.api }), authorityIsCurrent: () => true }),
      () => ref(1),
      <T,>(p: T) => p,
      () => props,
      () => emit,
    )

    await new Promise(resolve => setTimeout(resolve, 0))
    expect(result.selected.value).toBeNull()
    expect(emit).not.toHaveBeenCalled()

    await result.load()
    await new Promise(resolve => setTimeout(resolve, 0))
    expect(result.selected.value?.id).toBe('addon:worksuite-slides')
    expect(emit).toHaveBeenCalledWith('requested-skill-handled', 2)
  })
})
