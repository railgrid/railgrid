// Sharing, publishing and Railgrid Auth: the calls the Share dialog and the
// Railgrid Auth settings make (virtual-workspaces/apps/sharing), and the
// state helpers v1 kept beside them.
//
// Who may open an app is kcp RBAC. A grant is a ClusterRole allowing get on
// the Instance's access subresource and a ClusterRoleBinding of it to one
// person. The add-on never writes them: a grant verb's POST answers the
// exact objects, and the console writes them here, as the person signed in,
// so kcp's escalation check applies to them and nobody else. Revoking a
// grant is deleting its binding. The bearer is the host's (ctx.fetch), never
// seen here.

import { isKubeAlreadyExists, isKubeError, isKubeNotFound, type KubeObject } from '@portal/portalkit/kube'
import { R, kubeClient, projectVerb } from './api/client'
import type { ProjectPublishing, ProjectPublishingGrant, ProjectPublishingMode, RailgridContext } from './types'


export interface GrantWrite {
  clusterRole: KubeObject
  clusterRoleBinding: KubeObject
}

// GrantPlan is what a grant verb's POST answers.
export interface GrantPlan {
  items: ProjectPublishingGrant[]
  grant: ProjectPublishingGrant
  write: GrantWrite
  // exists: the person already holds the grant; nothing needs writing.
  exists: boolean
}

export interface ProjectAuthentication {
  enabled: boolean
  supported: boolean
  supportReason?: string
  supportMessage?: string
  applicationVerified: boolean
  message: string
  // appId is production's identity, which authentication-grants take.
  appId?: string
  environments: { environment: string; instance: string; runtimeExists?: boolean; configured: boolean; runtimeReady: boolean; reason?: string; message?: string }[]
}

export type GrantChannel = 'publishing-grants' | 'preview-grants' | 'authentication-grants'

export const sharingApi = {
  getPublishing(ctx: RailgridContext | null, name: string): Promise<ProjectPublishing> {
    return projectVerb<ProjectPublishing>(ctx, name, 'publishing')
  },
  publish(ctx: RailgridContext | null, name: string, mode: ProjectPublishingMode): Promise<ProjectPublishing> {
    return projectVerb<ProjectPublishing>(ctx, name, 'publishing', { method: 'POST', input: { mode } })
  },
  unpublish(ctx: RailgridContext | null, name: string): Promise<ProjectPublishing> {
    return projectVerb<ProjectPublishing>(ctx, name, 'publishing', { method: 'DELETE' })
  },
  async listGrants(ctx: RailgridContext | null, name: string, channel: GrantChannel): Promise<ProjectPublishingGrant[]> {
    const res = await projectVerb<{ items?: ProjectPublishingGrant[] }>(ctx, name, channel)
    return res.items ?? []
  },
  planGrant(ctx: RailgridContext | null, name: string, channel: GrantChannel, user: string, appId?: string): Promise<GrantPlan> {
    const input: Record<string, string> = { user }
    if (appId) input.appId = appId
    return projectVerb<GrantPlan>(ctx, name, channel, { method: 'POST', input })
  },
  getAuthentication(ctx: RailgridContext | null, name: string): Promise<ProjectAuthentication> {
    return projectVerb<ProjectAuthentication>(ctx, name, 'authentication')
  },
  configureAuthentication(ctx: RailgridContext | null, name: string, enabled: boolean): Promise<ProjectAuthentication> {
    return projectVerb<ProjectAuthentication>(ctx, name, 'authentication', { method: 'POST', input: { enabled } })
  },
}

// writeGrant writes a plan's objects as the signed-in user: the role first,
// applied (one per Instance, so it is often there already, and brought to
// the shape the add-on answers), then the binding (there already: the person
// holds the grant).
export async function writeGrant(ctx: RailgridContext | null, plan: GrantPlan): Promise<void> {
  if (plan.exists) return
  const kube = kubeClient(ctx)
  await kube.apply(R.clusterroles, plan.write.clusterRole, { fieldManager: 'apps-share', force: true })
  try {
    await kube.create(R.clusterrolebindings, plan.write.clusterRoleBinding)
  } catch (e) {
    if (!isKubeAlreadyExists(e) && !(isKubeError(e) && e.status === 409)) throw e
  }
}

// revokeGrant deletes a grant's binding; one already gone is revoked.
export async function revokeGrant(ctx: RailgridContext | null, grantName: string): Promise<void> {
  if (!grantName.startsWith('apps-access-')) throw new Error(`${grantName} is not an app access grant`)
  try {
    await kubeClient(ctx).delete(R.clusterrolebindings, grantName)
  } catch (e) {
    if (!isKubeNotFound(e)) throw e
  }
}

// shareGrant asks the verb for a grant's objects and writes them; it answers
// the grants there are afterwards.
export async function shareGrant(ctx: RailgridContext | null, name: string, channel: GrantChannel, email: string, appId?: string): Promise<ProjectPublishingGrant[]> {
  const plan = await sharingApi.planGrant(ctx, name, channel, email, appId)
  await writeGrant(ctx, plan)
  if (plan.exists) return plan.items
  return [...plan.items.filter((grant) => grant.name !== plan.grant.name), { ...plan.grant, phase: 'Active' }]
}

// ---- state helpers (v1's) -------------------------------------------------------

const EMAIL_RE = /^[^@\s:/\\]+@[^@\s:/\\]+\.[^@\s:/\\]+$/

// validShareEmail is an email a person signs in with.
export function validShareEmail(value: string): boolean {
  return EMAIL_RE.test(value.trim())
}

// grantLabel is who a grant is for, as a person reads it.
export function grantLabel(grant: Pick<ProjectPublishingGrant, 'email' | 'user'>): string {
  return grant.email?.trim() || grant.user.replace(/^railgrid:/, '')
}

export interface SharePreviewAccessDraftState {
  dirty: boolean
  pending: boolean
}

// Preview visibility has three distinct values during an async save: the
// local draft, the API-acknowledged desired mode, and the reconciler's
// convergence flag.
export function sharePreviewAccessDraftState(
  draftMode: ProjectPublishingMode,
  savedMode: ProjectPublishingMode,
  supported: boolean,
  converged: boolean,
): SharePreviewAccessDraftState {
  const dirty = supported && draftMode !== savedMode
  return { dirty, pending: supported && !dirty && !converged }
}

// publishingSelection is the mode the dialog starts with: public when it is,
// else workspace and invited people (a missing publication is invite-only).
export function publishingSelection(state: ProjectPublishing | null | undefined): ProjectPublishingMode {
  return state?.published && state.publication?.mode === 'public' ? 'public' : 'restricted'
}

// shouldPollPublishing: production is being published, or its access is
// being changed, until it serves the access asked for on a URL.
export function shouldPollPublishing(state: ProjectPublishing | null | undefined): boolean {
  return !!state?.publication && !state.publication.ready && !state.publication.error
}

export type ShareStatus = 'Not deployed' | 'Members only' | 'Ready' | 'Pending' | 'Error'
export type StatusTone = 'success' | 'warning' | 'danger' | 'muted'

// productionShareStatus is the badge on the Production card.
export function productionShareStatus(state: ProjectPublishing | null | undefined): { status: ShareStatus; tone: StatusTone } {
  const publication = state?.publication
  if (!publication) return { status: 'Not deployed', tone: 'muted' }
  if (publication.error) return { status: 'Error', tone: 'danger' }
  if (!state?.published) return publication.ready ? { status: 'Members only', tone: 'muted' } : { status: 'Pending', tone: 'warning' }
  return publication.ready ? { status: 'Ready', tone: 'success' } : { status: 'Pending', tone: 'warning' }
}

// audienceSummary says who can open a channel.
export function audienceSummary(mode: ProjectPublishingMode | 'private', grants: readonly ProjectPublishingGrant[]): string {
  if (mode === 'public') return 'Anyone with the link'
  const n = grants.filter((grant) => !grant.revoked).length
  return n === 0 ? 'Workspace members only' : `Workspace members + ${n} invited ${n === 1 ? 'person' : 'people'}`
}

// previewEdgeState reads authorize-development-preview: the preview's URL is
// still being provisioned at the edge (DNS + TLS), or its gate cannot serve.
export function previewEdgeState(preview: { ready?: boolean; reason?: string; message?: string } | null | undefined): { pending: boolean; error: string } {
  if (!preview || preview.ready) return { pending: false, error: '' }
  if (preview.reason === 'preview_access_unavailable') return { pending: false, error: preview.message || 'The preview cannot be served.' }
  return { pending: preview.reason === 'edge_provisioning' || preview.reason === 'preview_access_updating' || preview.reason === 'development_url_not_ready', error: '' }
}
