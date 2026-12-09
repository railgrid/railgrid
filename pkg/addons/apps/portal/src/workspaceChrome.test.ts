import { describe, expect, it } from 'vitest'
import appSource from './App.vue?raw'
import createProjectSource from './views/CreateProject.vue?raw'
import projectListSource from './views/ProjectList.vue?raw'
import projectWorkspaceSource from './views/ProjectWorkspace.vue?raw'
import assistantWorkbenchSource from './assistant/AssistantWorkbench.vue?raw'

type NodeProcess = { getBuiltinModule?: (name: string) => { readFileSync: (path: URL, encoding: string) => string } }
const nodeFs = (globalThis as { process?: NodeProcess }).process?.getBuiltinModule?.('node:fs')
const styleSource = nodeFs ? nodeFs.readFileSync(new URL('./style.css', import.meta.url), 'utf8') : ''
const agentUICssSource = nodeFs ? nodeFs.readFileSync(new URL('../../../../../portal/src/agentkit/agent-ui.css', import.meta.url), 'utf8') : ''

describe('App Studio workspace chrome and entry wiring', () => {
  it('defines responsive starter prompts grid and overlay root rules in style.css', () => {
    expect(styleSource).toContain('.app-studio-starter-prompts')
    expect(styleSource).toMatch(/\.app-studio-starter-prompts\s*\{[\s\S]*grid-template-columns:\s*repeat\(auto-fit,\s*minmax\(min\(100%,\s*220px\),\s*1fr\)\)/)
    expect(styleSource).toMatch(/\.app-studio-assistant-overlay[\s\S]*display:\s*contents/)
  })

  it('wires thread rail toggle, active thread title rename, layout width, and assistantBusy guards in ProjectWorkspace.vue', () => {
    expect(projectWorkspaceSource).toContain('data-app-studio-thread-rail-toggle')
    expect(projectWorkspaceSource).toContain('data-app-studio-thread-title-rename')
    expect(projectWorkspaceSource).toContain('assistantRef?.toggleThreadPanel()')
    expect(projectWorkspaceSource).toContain('assistantRef?.renameActiveThread()')
    expect(projectWorkspaceSource).toContain('CONVERSATION_BASE_MIN_WIDTH + (assistantRef.value?.threadRailLayoutWidth ?? 0)')
    expect(projectWorkspaceSource).toContain('<HistoryPane :ctx="ctx" :project="project" :assistant-busy="assistantBusy"')
    expect(projectWorkspaceSource).toContain('<ProjectSettingsPane :ctx="ctx" :project="project" :project-object="projectObject" :assistant-busy="assistantBusy"')
    expect(projectWorkspaceSource).toContain('@reload-object="readProjectObject"')
  })

  it('wires threadRailRef, user-scoped storage, focus restoration, and async selectingThreadID clearing in AssistantWorkbench.vue', () => {
    expect(assistantWorkbenchSource).toContain('ref="threadRailRef"')
    expect(assistantWorkbenchSource).toContain('const userScope = computed(() => props.ctx?.user?.id || props.ctx?.user?.email || \'anon\')')
    expect(assistantWorkbenchSource).toContain('const scopeKey = computed(() => `${props.ctx?.cluster ?? \'\'}/${userScope.value}/${props.project}`)')
    expect(assistantWorkbenchSource).toContain('threadRailRef.value?.focusThread?.(')
    expect(assistantWorkbenchSource).toContain('watch([loaded, activeSessionID, loadError]')
    expect(assistantWorkbenchSource).toContain('defineExpose({')
    const selectThreadBody = assistantWorkbenchSource.match(/function selectThread[\s\S]*?\n\}/)?.[0] ?? ''
    expect(selectThreadBody).toContain('selectingThreadID.value = id')
    expect(selectThreadBody).not.toContain("selectingThreadID.value = ''")

    const layoutCloseIdx = assistantWorkbenchSource.indexOf('</AIConversationLayout>')
    const overlayIdx = assistantWorkbenchSource.indexOf('<div :id="overlayID"')
    expect(layoutCloseIdx).toBeGreaterThan(-1)
    expect(overlayIdx).toBeGreaterThan(layoutCloseIdx)
    expect(agentUICssSource).toMatch(/\.k-ai-conversation-rail\s*\{[\s\S]*?z-index:\s*calc\(var\(--k-layer-menu,\s*1000\)\s*-\s*10\)/)
    expect(agentUICssSource).toMatch(/\.k-ai-conversation-rail__context-menu\s*\{[^}]*z-index:\s*calc\(var\(--k-layer-menu,\s*1000\)\s*\+\s*1\)/)
  })

  it('wires hasProjects and upfront LLM readiness in App.vue, ProjectList.vue, and CreateProject.vue', () => {
    expect(projectListSource).toContain("loaded: [count: number]")
    expect(appSource).toContain(':has-projects="hasProjects"')
    expect(createProjectSource).toContain('v-if="props.hasProjects !== false"')
    expect(createProjectSource).toContain('api.listModels(props.ctx)')
    expect(createProjectSource).toContain(':setup-items="setupItems"')
    expect(createProjectSource).toContain('@setup-action="onWizardSetupAction"')
    expect(createProjectSource).toContain('No ready model configured')
  })
})
