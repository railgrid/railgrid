import { describe, expect, it } from 'vitest'
import { grantsFor, parseServiceAccount, ruleGrantsUse, useGrantName, useRole, withSubject, withoutSubject, type ClusterRole, type ClusterRoleBinding } from './access'

const role = (name: string, rules: ClusterRole['rules']): ClusterRole => ({ metadata: { name }, rules })
const binding = (name: string, roleName: string, subjects: ClusterRoleBinding['subjects']): ClusterRoleBinding => ({
  metadata: { name }, roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: roleName }, subjects,
})

describe('ruleGrantsUse', () => {
  it('needs the verb, the group and the resource, and the name when it names any', () => {
    expect(ruleGrantsUse({ apiGroups: ['ai.railgrid.ai'], resources: ['models'], resourceNames: ['gpt'], verbs: ['use'] }, 'models', 'gpt')).toEqual({ grants: true, broad: false })
    expect(ruleGrantsUse({ apiGroups: ['ai.railgrid.ai'], resources: ['models'], resourceNames: ['other'], verbs: ['use'] }, 'models', 'gpt').grants).toBe(false)
    expect(ruleGrantsUse({ apiGroups: ['*'], resources: ['*'], verbs: ['*'] }, 'models', 'gpt')).toEqual({ grants: true, broad: true })
    expect(ruleGrantsUse({ apiGroups: ['ai.railgrid.ai'], resources: ['models'], verbs: ['get', 'list'] }, 'models', 'gpt').grants).toBe(false)
    expect(ruleGrantsUse({ apiGroups: ['ai.railgrid.ai'], resources: ['toolconnections'], verbs: ['use'] }, 'models', 'gpt').grants).toBe(false)
  })
})

describe('grantsFor', () => {
  it('lists the subjects of every binding of a role granting use', () => {
    const roles = [useRole('models', 'gpt'), role('admin', [{ apiGroups: ['*'], resources: ['*'], verbs: ['*'] }]), role('reader', [{ apiGroups: ['ai.railgrid.ai'], resources: ['models'], verbs: ['get'] }])]
    const bindings = [
      binding(useGrantName('models', 'gpt'), useGrantName('models', 'gpt'), [{ kind: 'ServiceAccount', namespace: 'default', name: 'agent-a' }]),
      binding('admins', 'admin', [{ kind: 'Group', apiGroup: 'rbac.authorization.k8s.io', name: 'org-admins' }]),
      binding('readers', 'reader', [{ kind: 'User', name: 'bob' }]),
    ]
    const grants = grantsFor(roles, bindings, 'models', 'gpt')
    expect(grants.map(g => [g.subject.name, g.managed, g.broad, g.reconciledBy])).toEqual([['agent-a', true, false, ''], ['org-admins', false, true, '']])
  })

  it("names the add-on that keeps an agent's or project's own role", () => {
    const own = { ...role('agent-helper-1a2b', [{ apiGroups: ['ai.railgrid.ai'], resources: ['models'], resourceNames: ['gpt'], verbs: ['use'] }]) }
    own.metadata.labels = { 'railgrid.ai/owner': 'agents' }
    const ownBinding = binding('agent-helper-1a2b', 'agent-helper-1a2b', [{ kind: 'ServiceAccount', namespace: 'default', name: 'agent-helper-1a2b' }])
    ownBinding.metadata.labels = { 'railgrid.ai/owner': 'agents' }
    // A binding of the same role nobody labelled is a person's: revocable.
    const handBinding = binding('by-hand', 'agent-helper-1a2b', [{ kind: 'User', name: 'bob' }])
    const grants = grantsFor([own], [ownBinding, handBinding], 'models', 'gpt')
    expect(grants.map(g => [g.subject.name, g.reconciledBy])).toEqual([['bob', ''], ['agent-helper-1a2b', 'agents']])
  })
})

describe('subjects', () => {
  it('adds once and removes by identity', () => {
    const a = { kind: 'ServiceAccount', namespace: 'default', name: 'a' }
    expect(withSubject([a], { ...a })).toHaveLength(1)
    expect(withSubject([], a)).toEqual([a])
    expect(withoutSubject([a, { ...a, name: 'b' }], a)).toEqual([{ ...a, name: 'b' }])
  })

  it('parses a ServiceAccount reference', () => {
    expect(parseServiceAccount('agent-x')).toEqual({ kind: 'ServiceAccount', namespace: 'default', name: 'agent-x' })
    expect(parseServiceAccount('team/agent-x')).toEqual({ kind: 'ServiceAccount', namespace: 'team', name: 'agent-x' })
    expect(parseServiceAccount('Bad Name')).toBeNull()
    expect(parseServiceAccount('a/b/c')).toBeNull()
  })

  it('names the grant within a DNS subdomain', () => {
    expect(useGrantName('models', 'gpt-5')).toBe('ai-use-model-gpt-5')
    const long = useGrantName('toolconnections', 'x'.repeat(300))
    expect(long.length).toBeLessThanOrEqual(253)
    expect(long).not.toBe(useGrantName('toolconnections', 'x'.repeat(301)))
  })
})
