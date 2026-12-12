import ts from 'typescript'
import { computed, nextTick, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import configSource from './AgentConfig.vue?raw'
import { agentModels, agentToolConnections } from '../agent-config'
import { serviceAccountSubject, subjectLabel, useGrantName } from '../access'
import { condition } from '../types'

const identitySection =
  configSource.match(
    /<AgentsWorkbenchSection[^>]*heading-id="domID\('agent-identity-heading'\)"[\s\S]*?<\/AgentsWorkbenchSection>/,
  )?.[0] ?? ''

const modelSection =
  configSource.match(
    /<AgentsWorkbenchSection[^>]*heading-id="domID\('agent-model-heading'\)"[\s\S]*?<\/AgentsWorkbenchSection>/,
  )?.[0] ?? ''

const identityScript =
  configSource.match(/\/\/ ---- identity -+\n([\s\S]*?)^const conditionList/m)?.[1] ?? ''

const compiledIdentity = ts.transpileModule(identityScript, {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

function mountIdentityLogic(options?: {
  workspaceAccessSpec?: boolean
  confirmResult?: boolean
  onConfirm?: () => void
  authorityCurrent?: () => boolean
  revokeUse?: ReturnType<typeof vi.fn>
  revokeEdge?: ReturnType<typeof vi.fn>
  agentAccess?: ReturnType<typeof vi.fn>
  save?: ReturnType<typeof vi.fn>
}) {
  const agent = ref<any>({
    metadata: { name: 'assistant', uid: 'uid-1' },
    spec: {
      workspaceAccess: options?.workspaceAccessSpec,
      runtime: {
        type: 'Harness',
        harness: { edgeRef: { name: 'mac-studio' } },
      },
      model: { name: 'gpt-6-luna' },
      toolConnections: [],
    },
    status: {
      serviceAccount: { namespace: 'default', name: 'agent-assistant' },
      conditions: [],
    },
  })
  const workspaceAccess = computed(() => agent.value?.spec.workspaceAccess !== false)
  const confirmDialog = vi.fn(async () => {
    options?.onConfirm?.()
    return options?.confirmResult ?? true
  })
  const toast = vi.fn()
  const revokeUseApi = options?.revokeUse ?? vi.fn(async () => undefined)
  const revokeEdgeApi = options?.revokeEdge ?? vi.fn(async () => undefined)
  const agentAccessApi = options?.agentAccess ?? vi.fn(async () => ({
    uses: [],
    edge: false,
    edgeManagedBy: 'agents',
    workspaceAccess: true,
  }))
  const save = options?.save ?? vi.fn(async (_section, _patch, _label, onSuccess) => {
    onSuccess?.()
  })
  const authority = {
    api: {
      agentAccess: agentAccessApi,
      revokeUse: revokeUseApi,
      revokeEdge: revokeEdgeApi,
    },
  }

  const bindings = new Function(
    'computed',
    'ref',
    'watch',
    'agent',
    'workspaceAccess',
    'confirmDialog',
    'toast',
    'errorMessage',
    'agentModels',
    'agentToolConnections',
    'condition',
    'captureAuthority',
    'authorityIsCurrent',
    'serviceAccountSubject',
    'subjectLabel',
    'useGrantName',
    'save',
    `${compiledIdentity}
    return {
      access,
      accessError,
      accessLoading,
      revoking,
      loadAccess,
      managedByLabel,
      workspaceAccessBadge,
      revokeUse,
      revokeOwn,
      setWorkspaceAccess,
    }`,
  )(
    computed,
    ref,
    watch,
    agent,
    workspaceAccess,
    confirmDialog,
    toast,
    (e: unknown) => (e instanceof Error ? e.message : String(e)),
    agentModels,
    agentToolConnections,
    condition,
    () => authority,
    () => (options?.authorityCurrent ? options.authorityCurrent() : true),
    serviceAccountSubject,
    subjectLabel,
    useGrantName,
    save,
  )

  return {
    agent,
    confirmDialog,
    toast,
    revokeUseApi,
    revokeEdgeApi,
    agentAccessApi,
    save,
    ...bindings,
  }
}

describe('AgentConfig Identity section', () => {
  it('renders clean Identity markup and styles without legacy k-btn--sm or bound code pill', async () => {
    const fsSpec = ['node', 'fs'].join(':')
    const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }
    const styleSource = readFileSync(new URL('../style.css', import.meta.url), 'utf8')
    expect(identitySection).toContain('<CopyValue :value="`${serviceAccount.namespace}/${serviceAccount.name}`" label="Copy ServiceAccount" select-all />')
    expect(identitySection).toContain('class="agents-permission-table agents-access-table"')
    expect(identitySection).toContain('<StatusBadge status="Managed" tone="success" />')
    expect(identitySection).toContain('<span class="agents-check-copy">')
    expect(identitySection).toContain(':aria-describedby="domID(\'agent-workspace-access-hint\')"')
    expect(identitySection).toContain('saves automatically')
    expect(identitySection).toContain('No named models, tool connections, or machines configured yet.')
    expect(identitySection).not.toContain('<code>bound</code>')
    expect(identitySection).not.toContain('k-btn--sm')
    expect(identitySection).not.toContain('<div class="agents-access" aria-live="polite">')

    expect(styleSource).toContain('railgrid-addon-agents .agents-access-table')
    expect(styleSource).toContain('railgrid-addon-agents .agents-access-revoke')
    expect(styleSource).toContain('railgrid-addon-agents .agents-access-setting')
  })

  it('formats managed-by labels and reflects workspaceAccessBadge states', async () => {
    const logic = mountIdentityLogic({ workspaceAccessSpec: true })
    await nextTick()

    expect(logic.managedByLabel('agents')).toBe('Agents add-on')
    expect(logic.managedByLabel('agents add-on')).toBe('Agents add-on')
    expect(logic.managedByLabel('  ')).toBe('Add-on managed')

    expect(logic.workspaceAccessBadge.value).toEqual({ status: 'Bound', tone: 'success' })

    logic.access.value = { uses: [], edge: false, workspaceAccess: false }
    expect(logic.workspaceAccessBadge.value).toEqual({ status: 'Binding', tone: 'warning' })

    logic.access.value = null
    logic.accessLoading.value = true
    expect(logic.workspaceAccessBadge.value).toEqual({ status: 'Checking', tone: 'muted' })

    logic.accessLoading.value = false
    logic.accessError.value = 'network error'
    expect(logic.workspaceAccessBadge.value).toEqual({ status: 'Unknown', tone: 'muted' })

    logic.accessError.value = ''
    logic.access.value = { uses: [], edge: false, workspaceAccess: true }
    logic.agent.value = {
      ...logic.agent.value,
      spec: { ...logic.agent.value.spec, workspaceAccess: false },
    }
    expect(logic.workspaceAccessBadge.value).toEqual({ status: 'Removing', tone: 'warning' })

    logic.access.value = { uses: [], edge: false, workspaceAccess: false }
    expect(logic.workspaceAccessBadge.value).toEqual({ status: 'Off', tone: 'muted' })
  })

  it('reloads access when workspaceAccess changes externally', async () => {
    const agentAccess = vi.fn(async () => ({
      uses: [],
      edge: false,
      workspaceAccess: true,
    }))
    const logic = mountIdentityLogic({ workspaceAccessSpec: true, agentAccess })
    await nextTick()
    expect(agentAccess).toHaveBeenCalledTimes(1)

    logic.agent.value = {
      ...logic.agent.value,
      spec: { ...logic.agent.value.spec, workspaceAccess: false },
    }
    await nextTick()
    expect(agentAccess).toHaveBeenCalledTimes(2)
  })

  it('confirms revokeUse with broad warning when broad and aborts when cancelled', async () => {
    const cancelled = mountIdentityLogic({ confirmResult: false })
    await nextTick()
    await cancelled.revokeUse('models', 'gpt-6-luna', {
      binding: 'custom-use',
      role: 'ai:use-all-models',
      subject: 'ServiceAccount:default/agent-assistant',
      broad: true,
    })
    expect(cancelled.confirmDialog).toHaveBeenCalledWith(expect.objectContaining({
      title: 'Revoke gpt-6-luna?',
      danger: true,
      message: expect.stringContaining('across every model in the workspace'),
    }))
    expect(cancelled.revokeUseApi).not.toHaveBeenCalled()

    const confirmed = mountIdentityLogic({ confirmResult: true })
    await nextTick()
    await confirmed.revokeUse('tools', 'github', {
      binding: 'github-custom',
      role: 'tools:use',
      subject: 'ServiceAccount:default/agent-assistant',
      broad: false,
    })
    expect(confirmed.confirmDialog).toHaveBeenCalledWith(expect.objectContaining({
      title: 'Revoke github?',
      message: expect.stringContaining('github-custom'),
    }))
    expect(confirmed.revokeUseApi).toHaveBeenCalledTimes(1)
  })

  it('confirms revokeOwn before revoking edge access', async () => {
    const cancelled = mountIdentityLogic({ confirmResult: false })
    await nextTick()
    await cancelled.revokeOwn('edge')
    expect(cancelled.confirmDialog).toHaveBeenCalledWith(expect.objectContaining({
      title: 'Revoke access to mac-studio?',
      danger: true,
    }))
    expect(cancelled.revokeEdgeApi).not.toHaveBeenCalled()

    const confirmed = mountIdentityLogic({ confirmResult: true })
    await nextTick()
    await confirmed.revokeOwn('edge')
    expect(confirmed.revokeEdgeApi).toHaveBeenCalledWith('assistant')
  })

  it('aborts revokeUse and revokeOwn if authority becomes stale while confirmation is open', async () => {
    let current = true
    const staleRevoke = mountIdentityLogic({
      confirmResult: true,
      onConfirm: () => { current = false },
      authorityCurrent: () => current,
    })
    await nextTick()
    await staleRevoke.revokeUse('tools', 'github', {
      binding: 'github-custom',
      role: 'tools:use',
      subject: 'ServiceAccount:default/agent-assistant',
      broad: false,
    })
    expect(staleRevoke.revokeUseApi).not.toHaveBeenCalled()

    current = true
    await staleRevoke.revokeOwn('edge')
    expect(staleRevoke.revokeEdgeApi).not.toHaveBeenCalled()
  })
})

describe('AgentConfig Default model section', () => {
  it('places Manage models in AI in the section #actions slot and wraps empty-state Add a model in agents-form-actions', () => {
    expect(modelSection).toMatch(
      /<template\b[^>]*#actions>\s*<a class="k-btn k-btn--ghost"[^>]*>Manage models in AI<\/a>\s*<\/template>/,
    )
    expect(modelSection).not.toContain('k-dashboard-action')
    expect(modelSection).toMatch(
      /<div v-else class="agents-form-actions">\s*<a class="k-btn k-btn--primary"[^>]*>Add a model /,
    )
  })
})
