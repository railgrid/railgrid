import ts from 'typescript'
import { computed, nextTick, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import configSource from './AgentConfig.vue?raw'
import toolsConsoleSource from './AgentToolsConsole.vue?raw'
import configComposableSource from '../vue/useAgentConfig.ts?raw'
import { isUserScopedOAuth, toolAuthNote } from '../vue/useAgentConfig'
import { agentModels, agentToolConnections } from '../agent-config'
import { APP_BUILDER_ROLE } from '../api'
import { serviceAccountSubject, subjectLabel, useGrantName } from '../access'
import { condition, type ToolConnection } from '../types'

const identitySection =
  configSource.match(
    /<AgentsWorkbenchSection[^>]*heading-id="domID\('agent-identity-heading'\)"[\s\S]*?<\/AgentsWorkbenchSection>/,
  )?.[0] ?? ''

const modelSection =
  configSource.match(
    /<AgentsWorkbenchSection[^>]*heading-id="domID\('agent-model-heading'\)"[\s\S]*?<\/AgentsWorkbenchSection>/,
  )?.[0] ?? ''

const identityScript =
  configComposableSource.match(/\/\/ ---- identity -+\n([\s\S]*?)^\s*const conditionList/m)?.[1] ?? ''

const compiledIdentity = ts.transpileModule(identityScript, {
  compilerOptions: { target: ts.ScriptTarget.ES2020 },
}).outputText

function mountIdentityLogic(options?: {
  workspacePermissionsSpec?: 'None' | 'Read' | 'Write'
  confirmResult?: boolean
  onConfirm?: () => void
  authorityCurrent?: () => boolean
  revokeUse?: ReturnType<typeof vi.fn>
  revokeEdge?: ReturnType<typeof vi.fn>
  grantWorkspaceRole?: ReturnType<typeof vi.fn>
  revokeWorkspaceRole?: ReturnType<typeof vi.fn>
  agentAccess?: ReturnType<typeof vi.fn>
  save?: ReturnType<typeof vi.fn>
}) {
  const agent = ref<any>({
    metadata: { name: 'assistant', uid: 'uid-1' },
    spec: {
      workspacePermissions: options?.workspacePermissionsSpec,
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
  const workspacePermissions = computed(() => agent.value?.spec.workspacePermissions || 'Write')
  const confirmDialog = vi.fn(async () => {
    options?.onConfirm?.()
    return options?.confirmResult ?? true
  })
  const toast = vi.fn()
  const revokeUseApi = options?.revokeUse ?? vi.fn(async () => undefined)
  const revokeEdgeApi = options?.revokeEdge ?? vi.fn(async () => undefined)
  const grantWorkspaceRoleApi = options?.grantWorkspaceRole ?? vi.fn(async () => undefined)
  const revokeWorkspaceRoleApi = options?.revokeWorkspaceRole ?? vi.fn(async () => undefined)
  const agentAccessApi = options?.agentAccess ?? vi.fn(async () => ({
    uses: [],
    edge: false,
    edgeManagedBy: 'agents',
    workspaceAccess: false,
    workspaceTools: true,
    appBuilder: false,
    appBuilderBindings: [],
  }))
  const save = options?.save ?? vi.fn(async (_section, _patch, _label, onSuccess) => {
    onSuccess?.()
  })
  const authority = {
    api: {
      agentAccess: agentAccessApi,
      revokeUse: revokeUseApi,
      revokeEdge: revokeEdgeApi,
      grantWorkspaceRole: grantWorkspaceRoleApi,
      revokeWorkspaceRole: revokeWorkspaceRoleApi,
    },
  }

  const bindings = new Function(
    'computed',
    'reactive',
    'ref',
    'watch',
    'agent',
    'workspacePermissions',
    'APP_BUILDER_ROLE',
    'confirmDialog',
    'toast',
    'errorMessage',
    'agentModels',
    'agentToolConnections',
    'condition',
    'captureAuthority',
    'authorityIsCurrent',
    'options',
    'scopeGeneration',
    'isCurrentScope',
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
      roleUpdating,
      roleFeedback,
      loadAccess,
      managedByLabel,
      workspaceAccessBadge,
      appBuilderBadge,
      revokeUse,
      revokeOwn,
      setWorkspacePermissions,
      setAppBuilder,
    }`,
  )(
    computed,
    reactive,
    ref,
    watch,
    agent,
    workspacePermissions,
    APP_BUILDER_ROLE,
    confirmDialog,
    toast,
    (e: unknown) => (e instanceof Error ? e.message : String(e)),
    agentModels,
    agentToolConnections,
    condition,
    () => authority,
    () => (options?.authorityCurrent ? options.authorityCurrent() : true),
    { name: () => agent.value?.metadata.name || '' },
    0,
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
    grantWorkspaceRoleApi,
    revokeWorkspaceRoleApi,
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
    expect(identitySection).toContain(':disabled="Boolean(roleUpdating) || !access"')
    expect(identitySection).not.toContain('<code>bound</code>')
    expect(identitySection).not.toContain('k-btn--sm')
    expect(identitySection).not.toContain('<div class="agents-access" aria-live="polite">')

    expect(styleSource).toContain('railgrid-addon-agents .agents-access-table')
    expect(styleSource).toContain('railgrid-addon-agents .agents-access-revoke')
    expect(styleSource).toContain('railgrid-addon-agents .agents-access-setting')
  })

  it('keeps permission and access table column widths balanced without crushing Access to 1%', async () => {
    const fsSpec = ['node', 'fs'].join(':')
    const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }
    const styleSource = readFileSync(new URL('../style.css', import.meta.url), 'utf8')

    // Tool connections (.agents-permission-table): reset primary width/max-width so
    // fixed-layout columns do not exceed 100%.
    expect(styleSource).toMatch(
      /railgrid-addon-agents \.agents-permission-table thead th\.k-table__heading--primary,\s*railgrid-addon-agents \.agents-permission-table tbody td\.k-table__cell--primary\s*\{[^}]*width:\s*auto;[^}]*max-width:\s*none;/,
    )

    // Access table (.agents-access-table): apply fixed layout on .k-table__table with
    // balanced 55% / 45% widths, do not crush :last-child to 1%, and prevent badges
    // from wrapping character-by-character.
    expect(styleSource).toMatch(
      /railgrid-addon-agents \.agents-access-table \.k-table__table\s*\{[^}]*table-layout:\s*fixed;[^}]*width:\s*100%;/,
    )
    expect(styleSource).toMatch(
      /railgrid-addon-agents \.agents-access-table thead th\.k-table__heading--primary,\s*railgrid-addon-agents \.agents-access-table tbody td\.k-table__cell--primary\s*\{[^}]*width:\s*55%;[^}]*max-width:\s*none;/,
    )
    expect(styleSource).toMatch(
      /railgrid-addon-agents \.agents-access-table thead th:not\(:first-child\),\s*railgrid-addon-agents \.agents-access-table tbody td:not\(:first-child\)\s*\{[^}]*width:\s*45%;/,
    )
    expect(styleSource).not.toMatch(
      /railgrid-addon-agents \.agents-access-table thead th:last-child,\s*railgrid-addon-agents \.agents-access-table tbody td:last-child\s*\{[^}]*width:\s*1%;/,
    )
    expect(styleSource).toMatch(
      /railgrid-addon-agents \.agents-access-table \.k-badge\s*\{[^}]*white-space:\s*nowrap;/,
    )
  })

  it('formats managed-by labels and reflects workspaceAccessBadge states', async () => {
    const logic = mountIdentityLogic()
    await nextTick()

    expect(logic.managedByLabel('agents')).toBe('Agents add-on')
    expect(logic.managedByLabel('agents add-on')).toBe('Agents add-on')
    expect(logic.managedByLabel('  ')).toBe('Add-on managed')

    // Unset is Write: the tools role bound is Bound.
    expect(logic.workspaceAccessBadge.value).toEqual({ status: 'Bound', tone: 'success' })

    // Write with only the read role still bound is on its way.
    logic.access.value = { uses: [], edge: false, workspaceAccess: true, workspaceTools: false }
    expect(logic.workspaceAccessBadge.value).toEqual({ status: 'Binding', tone: 'warning' })

    logic.access.value = null
    logic.accessLoading.value = true
    expect(logic.workspaceAccessBadge.value).toEqual({ status: 'Checking', tone: 'muted' })

    logic.accessLoading.value = false
    logic.accessError.value = 'network error'
    expect(logic.workspaceAccessBadge.value).toEqual({ status: 'Unknown', tone: 'muted' })

    // Read wants the access role and not the tools role.
    logic.accessError.value = ''
    logic.agent.value = { ...logic.agent.value, spec: { ...logic.agent.value.spec, workspacePermissions: 'Read' } }
    logic.access.value = { uses: [], edge: false, workspaceAccess: true, workspaceTools: true }
    expect(logic.workspaceAccessBadge.value).toEqual({ status: 'Binding', tone: 'warning' })
    logic.access.value = { uses: [], edge: false, workspaceAccess: true, workspaceTools: false }
    expect(logic.workspaceAccessBadge.value).toEqual({ status: 'Bound', tone: 'success' })

    logic.agent.value = { ...logic.agent.value, spec: { ...logic.agent.value.spec, workspacePermissions: 'None' } }
    expect(logic.workspaceAccessBadge.value).toEqual({ status: 'Removing', tone: 'warning' })

    logic.access.value = { uses: [], edge: false, workspaceAccess: false, workspaceTools: false }
    expect(logic.workspaceAccessBadge.value).toEqual({ status: 'Off', tone: 'muted' })
  })

  it('reloads access when workspacePermissions changes externally', async () => {
    const agentAccess = vi.fn(async () => ({
      uses: [],
      edge: false,
      workspaceAccess: false,
      workspaceTools: true,
    }))
    const logic = mountIdentityLogic({ agentAccess })
    await nextTick()
    expect(agentAccess).toHaveBeenCalledTimes(1)

    logic.agent.value = {
      ...logic.agent.value,
      spec: { ...logic.agent.value.spec, workspacePermissions: 'Read' },
    }
    await nextTick()
    expect(agentAccess).toHaveBeenCalledTimes(2)
  })

  it('writes spec.workspacePermissions and skips a no-op', async () => {
    const logic = mountIdentityLogic()
    await nextTick()
    await logic.setWorkspacePermissions('Write')
    expect(logic.save).not.toHaveBeenCalled()
    await logic.setWorkspacePermissions('Read')
    expect(logic.save).toHaveBeenCalledWith('identity', { workspacePermissions: 'Read' }, 'workspace access', expect.any(Function))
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

  it('grants and revokes the app-builder role', async () => {
    const logic = mountIdentityLogic({ confirmResult: true })
    await nextTick()
    expect(logic.appBuilderBadge.value).toEqual({ status: 'Off', tone: 'muted' })

    // Enabling app-builder grants immediately without confirmation.
    await logic.setAppBuilder(true)
    expect(logic.confirmDialog).not.toHaveBeenCalled()
    expect(logic.grantWorkspaceRoleApi).toHaveBeenCalledWith(logic.agent.value, APP_BUILDER_ROLE)

    // Revoking app-builder confirms first and passes all detected binding names.
    logic.access.value = {
      uses: [],
      edge: false,
      workspaceAccess: false,
      workspaceTools: true,
      appBuilder: true,
      appBuilderBindings: ['agent-assistant-app-builder', 'team-app-builders'],
    }
    expect(logic.appBuilderBadge.value).toEqual({ status: 'Bound', tone: 'success' })

    await logic.setAppBuilder(false)
    expect(logic.confirmDialog).toHaveBeenCalledWith(expect.objectContaining({ title: 'Revoke app building access?' }))
    expect(logic.revokeWorkspaceRoleApi).toHaveBeenCalledWith(
      logic.agent.value,
      APP_BUILDER_ROLE,
      ['agent-assistant-app-builder', 'team-app-builders'],
    )
  })

  it('reverts checkbox checked state when confirmation is canceled or update fails', async () => {
    const cancelled = mountIdentityLogic({ confirmResult: false })
    await nextTick()
    cancelled.access.value = { uses: [], edge: false, workspaceAccess: false, workspaceTools: true, appBuilder: true, appBuilderBindings: ['agent-assistant-app-builder'] }
    const revokeInput = { checked: false } as unknown as HTMLInputElement
    await cancelled.setAppBuilder(false, revokeInput)
    expect(revokeInput.checked).toBe(true)
    expect(cancelled.revokeWorkspaceRoleApi).not.toHaveBeenCalled()

    const failing = mountIdentityLogic({
      confirmResult: true,
      grantWorkspaceRole: vi.fn(async () => { throw new Error('forbidden') }),
    })
    await nextTick()
    const appInput = { checked: true } as unknown as HTMLInputElement
    await failing.setAppBuilder(true, appInput)
    expect(appInput.checked).toBe(false)
    expect(failing.roleFeedback[APP_BUILDER_ROLE].status).toBe('error')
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

describe('AgentConfig Tool connections OAuth permissions', () => {
  it('labels OAuth scopes and disables background grant for per-user OAuth connections', () => {
    for (const source of [configSource, toolsConsoleSource]) {
      expect(source).toContain('isUserScopedOAuth(connection) && !toolEnabled(agent, connection.metadata.name, true)')
      expect(source).toContain('toolAuthNote(connection)')
      expect(source).toContain('Configure in AI')
    }

    const userOAuth: ToolConnection = { metadata: { name: 'gcal' }, spec: { type: 'mcp', auth: { mode: 'oauth', oauth: { scope: 'user' } } } }
    const wsOAuth: ToolConnection = { metadata: { name: 'linear' }, spec: { type: 'mcp', auth: { mode: 'oauth', oauth: { scope: 'workspace' } } } }
    const bearer: ToolConnection = { metadata: { name: 'gh' }, spec: { type: 'github', auth: { mode: 'bearer' } } }

    expect(isUserScopedOAuth(userOAuth)).toBe(true)
    expect(isUserScopedOAuth(wsOAuth)).toBe(false)
    expect(isUserScopedOAuth(bearer)).toBe(false)
    expect(toolAuthNote(userOAuth)).toBe('mcp · per-user OAuth')
    expect(toolAuthNote(wsOAuth)).toBe('mcp · workspace OAuth')
    expect(toolAuthNote(bearer)).toBe('github')
  })
})
