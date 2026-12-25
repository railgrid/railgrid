import { describe, expect, it } from 'vitest'
import appSource from './App.vue?raw'
import skillsLibrarySource from './views/SkillsLibrary.vue?raw'
import { buildNewSkillDraft, customizeReadOnlySkillDraft, improveWorkspaceSkillDraft } from './skill-assistant'

describe('skill-assistant drafts', () => {
  it('builds a starter prompt for creating a new workspace skill', () => {
    expect(buildNewSkillDraft()).toBe(
      'Use the system:build-skill skill to help me design and create a new workspace skill.',
    )
  })

  it('builds an improvement prompt for a workspace skill with or without distinct display name', () => {
    expect(improveWorkspaceSkillDraft('deploy-check', 'Deploy Check')).toBe(
      'Use the system:build-skill skill to review and improve the workspace skill workspace:deploy-check (Deploy Check).',
    )
    expect(improveWorkspaceSkillDraft('deploy-check', 'deploy-check')).toBe(
      'Use the system:build-skill skill to review and improve the workspace skill workspace:deploy-check.',
    )
  })

  it('builds a fork prompt for read-only platform or add-on skills', () => {
    expect(customizeReadOnlySkillDraft('system:grill-me', 'grill-me')).toBe(
      'Use the system:build-skill skill to create a customized workspace copy of system:grill-me (grill-me).',
    )
    expect(customizeReadOnlySkillDraft('addon:code/pr-review')).toBe(
      'Use the system:build-skill skill to create a customized workspace copy of addon:code/pr-review.',
    )
  })
})

describe('skill-assistant portal wiring', () => {
  it('guards Customize copy with Agent against workspace skills lacking object RBAC', () => {
    expect(skillsLibrarySource).toContain(`v-if="selected.skill || (assistantAvailable && selected.source !== 'user')" #actions`)
    expect(skillsLibrarySource).toContain(`v-if="assistantAvailable && selected.skill"`)
    expect(skillsLibrarySource).toContain(`v-else-if="assistantAvailable && selected.source !== 'user'"`)
  })

  it('wires assistant events and avoids transient null viewState clears inside skills section', () => {
    expect(appSource).toContain(`if (event.type !== 'resource' || event.resource !== 'skills') return false`)
    expect(appSource).toContain(`ctx.viewStateSkillTags ? { skillTags: ['planning', 'writing'] } : {}`)
    expect(appSource).toContain('onBeforeUnmount')
    expect(appSource).not.toContain('ctx.publishViewState?.(null)\n    })')
  })
})
