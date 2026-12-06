import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  audienceSummary,
  grantLabel,
  previewEdgeState,
  productionShareStatus,
  publishingSelection,
  revokeGrant,
  shareGrant,
  sharePreviewAccessDraftState,
  shouldPollPublishing,
  validShareEmail,
  writeGrant,
  type GrantPlan,
} from './sharing'
import {
  authenticationSupportKind,
  authenticationSupportStatus,
  hasPersistedProductionRuntime,
  shouldLoadAuthenticationGrants,
} from './authenticationState'
import type { ProjectPublishing, RailgridContext } from './types'

const SECRET = 'bearer-that-must-not-leak'

interface Call { method: string; path: string; body: unknown }

// ctxWith is a context whose fetch is the host's: it holds the bearer the
// way the console does, and answers from routes.
function ctxWith(routes: (call: Call) => [number, unknown]): { ctx: RailgridContext; calls: Call[] } {
  const calls: Call[] = []
  const fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'https://console.example.test')
    const headers = new Headers(init?.headers)
    headers.set('Authorization', `Bearer ${SECRET}`)
    const body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
    const call = { method: init?.method ?? 'GET', path: url.pathname, body }
    calls.push(call)
    const [status, answer] = routes(call)
    return new Response(JSON.stringify(answer), { status, headers: { 'Content-Type': 'application/json' } })
  }
  return { ctx: { cluster: 'ws1', fetch } as unknown as RailgridContext, calls }
}

const env = (verb: string, result: unknown) => ({ requestID: 'r', addon: 'apps', verb, resourceRef: { apiVersion: 'apps.ai.railgrid.ai/v1alpha1', kind: 'Project', resource: 'projects', name: 'shop' }, result })
const status = (code: number, reason: string) => ({ kind: 'Status', apiVersion: 'v1', status: 'Failure', reason, code, message: reason })

function plan(exists = false): GrantPlan {
  return {
    items: [],
    exists,
    grant: { name: 'apps-access-shop-prod-abc', user: 'railgrid:bob@example.com', email: 'bob@example.com', publication: 'shop-prod', revoked: false, phase: 'Pending' },
    write: {
      clusterRole: { apiVersion: 'rbac.authorization.k8s.io/v1', kind: 'ClusterRole', metadata: { name: 'apps-access-shop-prod' } },
      clusterRoleBinding: { apiVersion: 'rbac.authorization.k8s.io/v1', kind: 'ClusterRoleBinding', metadata: { name: 'apps-access-shop-prod-abc' } },
    },
  }
}

afterEach(() => vi.restoreAllMocks())

describe('writeGrant', () => {
  it('applies the role, then creates the binding, in the workspace, as the signed-in user', async () => {
    const { ctx, calls } = ctxWith((c) => [201, c.body ?? {}])
    await writeGrant(ctx, plan())
    expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual([
      'PATCH /clusters/ws1/apis/rbac.authorization.k8s.io/v1/clusterroles/apps-access-shop-prod',
      'POST /clusters/ws1/apis/rbac.authorization.k8s.io/v1/clusterrolebindings',
    ])
    expect((calls[1].body as { metadata: { name: string } }).metadata.name).toBe('apps-access-shop-prod-abc')
  })

  it('takes a binding that is there already', async () => {
    const { ctx, calls } = ctxWith((c) => (c.method === 'PATCH' ? [200, {}] : [409, status(409, 'AlreadyExists')]))
    await expect(writeGrant(ctx, plan())).resolves.toBeUndefined()
    expect(calls).toHaveLength(2)
  })

  it('writes nothing for a grant the person holds', async () => {
    const { ctx, calls } = ctxWith(() => [500, {}])
    await writeGrant(ctx, plan(true))
    expect(calls).toHaveLength(0)
  })

  it('stops on a refusal (kcp escalation check) and never logs the bearer', async () => {
    const logged: unknown[] = []
    for (const level of ['log', 'info', 'warn', 'error', 'debug'] as const) vi.spyOn(console, level).mockImplementation((...args) => { logged.push(...args) })
    const { ctx, calls } = ctxWith((c) => (c.path.includes('/clusterroles/') ? [403, status(403, 'Forbidden')] : [201, {}]))
    const failure = await writeGrant(ctx, plan()).catch((e: unknown) => e)
    expect(failure).toBeInstanceOf(Error)
    expect(calls).toHaveLength(1)
    expect(JSON.stringify([logged, String(failure), (failure as Error).stack])).not.toContain(SECRET)
  })
})

describe('revokeGrant', () => {
  it('deletes the binding, and takes one already gone', async () => {
    const { ctx, calls } = ctxWith(() => (calls.length > 1 ? [404, status(404, 'NotFound')] : [200, { kind: 'Status', status: 'Success' }]))
    await revokeGrant(ctx, 'apps-access-shop-prod-abc')
    await revokeGrant(ctx, 'apps-access-shop-prod-abc')
    expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual([
      'DELETE /clusters/ws1/apis/rbac.authorization.k8s.io/v1/clusterrolebindings/apps-access-shop-prod-abc',
      'DELETE /clusters/ws1/apis/rbac.authorization.k8s.io/v1/clusterrolebindings/apps-access-shop-prod-abc',
    ])
  })

  it('deletes nothing that is not an app access grant', async () => {
    const { ctx, calls } = ctxWith(() => [200, {}])
    await expect(revokeGrant(ctx, 'railgrid-user-admin-x')).rejects.toThrow()
    expect(calls).toHaveLength(0)
  })
})

describe('shareGrant', () => {
  it('asks the verb with the email, writes its objects and lists the grant', async () => {
    const { ctx, calls } = ctxWith((c) => (c.path.endsWith('/publishing-grants') ? [200, env('publishing-grants', plan())] : [201, {}]))
    const grants = await shareGrant(ctx, 'shop', 'publishing-grants', 'bob@example.com')
    expect(calls[0]).toMatchObject({ method: 'POST', path: '/clusters/ws1/apis/apps.ai.railgrid.ai/v1alpha1/projects/shop/publishing-grants', body: { input: { user: 'bob@example.com' } } })
    expect(calls).toHaveLength(3)
    expect(grants).toEqual([expect.objectContaining({ name: 'apps-access-shop-prod-abc', phase: 'Active' })])
  })

  it('sends the app id for an authentication grant', async () => {
    const { ctx, calls } = ctxWith((c) => (c.path.endsWith('/authentication-grants') ? [200, env('authentication-grants', plan(true))] : [201, {}]))
    await shareGrant(ctx, 'shop', 'authentication-grants', 'bob@example.com', 'uid/production')
    expect(calls[0].body).toEqual({ input: { user: 'bob@example.com', appId: 'uid/production' } })
    expect(calls).toHaveLength(1)
  })
})

describe('sharing state', () => {
  it('validates emails', () => {
    expect(validShareEmail(' bob@example.com ')).toBe(true)
    for (const bad of ['bob', 'bob@localhost', 'railgrid:bob@example.com', 'a b@example.com', '']) expect(validShareEmail(bad)).toBe(false)
  })

  it('labels a grant by email', () => {
    expect(grantLabel({ user: 'railgrid:bob@example.com', email: 'bob@example.com' })).toBe('bob@example.com')
    expect(grantLabel({ user: 'railgrid:static:abc' })).toBe('static:abc')
  })

  it('tells a draft from a pending preview mode', () => {
    expect(sharePreviewAccessDraftState('public', 'restricted', true, true)).toEqual({ dirty: true, pending: false })
    expect(sharePreviewAccessDraftState('public', 'public', true, false)).toEqual({ dirty: false, pending: true })
    expect(sharePreviewAccessDraftState('public', 'restricted', false, false)).toEqual({ dirty: false, pending: false })
  })

  const publication = (over: Partial<NonNullable<ProjectPublishing['publication']>> = {}) => ({
    name: 'shop-prod', uid: 'u', mode: 'restricted' as const, ready: true, url: 'https://shop.example.test',
    target: { apiVersion: 'infrastructure.railgrid.ai/v1alpha1', kind: 'Instance', resource: 'instances', name: 'shop-prod', uid: 'u' }, ...over,
  })

  it('reads production', () => {
    expect(productionShareStatus(null)).toEqual({ status: 'Not deployed', tone: 'muted' })
    expect(productionShareStatus({ published: false, publication: publication({ mode: 'private' }) })).toEqual({ status: 'Members only', tone: 'muted' })
    expect(productionShareStatus({ published: true, publication: publication({ ready: false }) })).toEqual({ status: 'Pending', tone: 'warning' })
    expect(productionShareStatus({ published: true, publication: publication({ ready: false, error: 'no sign-in' }) })).toEqual({ status: 'Error', tone: 'danger' })
    expect(publishingSelection({ published: true, publication: publication({ mode: 'public' }) })).toBe('public')
    expect(publishingSelection({ published: false })).toBe('restricted')
    expect(shouldPollPublishing({ published: true, publication: publication({ ready: false }) })).toBe(true)
    expect(shouldPollPublishing({ published: true, publication: publication({ ready: false, error: 'x' }) })).toBe(false)
    expect(audienceSummary('restricted', [{ name: 'a', user: 'u', publication: 'p', revoked: false }])).toBe('Workspace members + 1 invited person')
    expect(audienceSummary('public', [])).toBe('Anyone with the link')
  })

  it('reads the preview edge', () => {
    expect(previewEdgeState({ ready: false, reason: 'edge_provisioning' })).toEqual({ pending: true, error: '' })
    expect(previewEdgeState({ ready: false, reason: 'preview_access_unavailable', message: 'no hub' })).toEqual({ pending: false, error: 'no hub' })
    expect(previewEdgeState({ ready: true })).toEqual({ pending: false, error: '' })
  })
})

describe('Railgrid Auth state', () => {
  it('reads support and the production runtime', () => {
    expect(authenticationSupportKind({ enabled: false, supported: false, supportReason: 'not_declared' })).toBe('unavailable')
    expect(authenticationSupportStatus({ enabled: false, supported: true })).toBe('Not enabled')
    expect(hasPersistedProductionRuntime([{ environment: 'production', runtimeExists: true }])).toBe(true)
    expect(shouldLoadAuthenticationGrants([{ environment: 'development', runtimeExists: true }])).toBe(false)
  })
})
