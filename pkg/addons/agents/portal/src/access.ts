// Who may use a Model or a ToolConnection: the ai add-on's grant model
// (pkg/addons/ai/portal/src/access.ts), kept the same here so the ai pages and
// this one write and read the same objects. A grant is one ClusterRole and one
// ClusterRoleBinding per object, both named useGrantName(resource, name): the
// role allows "use" on that one object, the binding lists who has it. Neither
// is owned by an agent: the binding is shared by everyone granted the object,
// so granting adds a subject and revoking removes one, and the ai page's
// revoke and this one's do the same thing. Keep the two files in step.

//
// An add-on keeps a role and binding of its own for each agent or project,
// granting its ServiceAccount the use of what it names
// (sdk/workloadidentity): labelled railgrid.ai/owner: <add-on>. Those are
// listed as managed by that add-on and are not revoked: the add-on would
// write them straight back. Changing what the agent names is how such a
// grant goes.

export const AI_GROUP = 'ai.railgrid.ai'
export const USE_GRANT_LABEL = 'ai.railgrid.ai/use-grant'
// OWNER_LABEL marks the role and binding an add-on keeps for one of its
// objects' ServiceAccounts; the value is the add-on.
export const OWNER_LABEL = 'railgrid.ai/owner'

export type UseResource = 'models' | 'toolconnections'

export interface PolicyRule {
  apiGroups?: string[]
  resources?: string[]
  resourceNames?: string[]
  verbs?: string[]
}

export interface ClusterRole {
  metadata: { name: string; uid?: string; resourceVersion?: string; labels?: Record<string, string> }
  rules?: PolicyRule[]
}

export interface Subject {
  kind: string
  name: string
  namespace?: string
  apiGroup?: string
}

export interface ClusterRoleBinding {
  metadata: { name: string; uid?: string; resourceVersion?: string; labels?: Record<string, string> }
  roleRef: { apiGroup: string; kind: string; name: string }
  subjects?: Subject[]
}

export interface Grant {
  subject: Subject
  binding: string
  role: string
  // managed: the binding is the one this page writes for the object.
  managed: boolean
  // broad: the role allows use on every object of the kind, not this one.
  broad: boolean
  // reconciledBy is the add-on that keeps this role and binding for one of
  // its objects, which a revoke would not undo; '' for any other.
  reconciledBy: string
}

function has(list: string[] | undefined, value: string): boolean {
  return !!list && (list.includes(value) || list.includes('*'))
}

// ruleGrantsUse reports whether rule allows "use" on resource/name, and
// whether only because it names no object (broad).
export function ruleGrantsUse(rule: PolicyRule, resource: UseResource, name: string): { grants: boolean; broad: boolean } {
  if (!has(rule.verbs, 'use') || !has(rule.apiGroups, AI_GROUP) || !has(rule.resources, resource)) return { grants: false, broad: false }
  if (!rule.resourceNames?.length) return { grants: true, broad: true }
  return { grants: rule.resourceNames.includes(name), broad: false }
}

// grantsFor lists who may use resource/name through the workspace's
// ClusterRoles and ClusterRoleBindings.
export function grantsFor(roles: ClusterRole[], bindings: ClusterRoleBinding[], resource: UseResource, name: string): Grant[] {
  const granting = new Map<string, boolean>()
  const owners = new Map<string, string>()
  for (const role of roles) {
    owners.set(role.metadata.name, role.metadata.labels?.[OWNER_LABEL] ?? '')
    let narrow = false
    let broad = false
    for (const rule of role.rules ?? []) {
      const verdict = ruleGrantsUse(rule, resource, name)
      if (verdict.grants && verdict.broad) broad = true
      else if (verdict.grants) narrow = true
    }
    if (narrow || broad) granting.set(role.metadata.name, broad && !narrow)
  }
  const managedName = useGrantName(resource, name)
  const grants: Grant[] = []
  for (const binding of bindings) {
    if (binding.roleRef.kind !== 'ClusterRole' || !granting.has(binding.roleRef.name)) continue
    for (const subject of binding.subjects ?? []) {
      const owner = owners.get(binding.roleRef.name) ?? ''
      const reconciledBy = owner && binding.metadata.labels?.[OWNER_LABEL] === owner ? owner : ''
      grants.push({ subject, binding: binding.metadata.name, role: binding.roleRef.name, managed: binding.metadata.name === managedName, broad: granting.get(binding.roleRef.name)!, reconciledBy })
    }
  }
  return grants.sort((a, b) => subjectLabel(a.subject).localeCompare(subjectLabel(b.subject)) || a.binding.localeCompare(b.binding))
}

// useGrantName is the role and binding this page writes for one object: a
// DNS subdomain, kept unique by a hash when the object's name is too long.
export function useGrantName(resource: UseResource, name: string): string {
  const kind = resource === 'models' ? 'model' : 'toolconnection'
  const full = `ai-use-${kind}-${name}`
  if (full.length <= 253) return full
  let hash = 2166136261
  for (const char of name) hash = Math.imul(hash ^ char.charCodeAt(0), 16777619)
  const suffix = (hash >>> 0).toString(36)
  return `${full.slice(0, 253 - suffix.length - 1).replace(/[.-]+$/, '')}-${suffix}`
}

export function useRole(resource: UseResource, name: string): ClusterRole & { apiVersion: string; kind: string } {
  return {
    apiVersion: 'rbac.authorization.k8s.io/v1',
    kind: 'ClusterRole',
    metadata: { name: useGrantName(resource, name), labels: { [USE_GRANT_LABEL]: 'true' } },
    rules: [{ apiGroups: [AI_GROUP], resources: [resource], resourceNames: [name], verbs: ['use'] }],
  }
}

export function serviceAccountSubject(namespace: string, name: string): Subject {
  return { kind: 'ServiceAccount', namespace, name }
}

export function sameSubject(a: Subject, b: Subject): boolean {
  return a.kind === b.kind && a.name === b.name && (a.namespace ?? '') === (b.namespace ?? '')
}

export function withSubject(subjects: Subject[] | undefined, subject: Subject): Subject[] {
  const list = subjects ?? []
  return list.some(item => sameSubject(item, subject)) ? list : [...list, subject]
}

export function withoutSubject(subjects: Subject[] | undefined, subject: Subject): Subject[] {
  return (subjects ?? []).filter(item => !sameSubject(item, subject))
}

export function subjectLabel(subject: Subject): string {
  return subject.kind === 'ServiceAccount' ? `${subject.namespace || 'default'}/${subject.name}` : subject.name
}

// parseServiceAccount reads "name" or "namespace/name"; a bare name is in
// default, where every add-on keeps its workload identities.
export function parseServiceAccount(value: string): Subject | null {
  const parts = value.trim().split('/')
  const valid = (part: string) => /^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$/.test(part) && part.length <= 253
  if (parts.length === 1 && valid(parts[0])) return serviceAccountSubject('default', parts[0])
  if (parts.length === 2 && valid(parts[0]) && valid(parts[1])) return serviceAccountSubject(parts[0], parts[1])
  return null
}
