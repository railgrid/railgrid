import { describe, expect, it } from 'vitest'
import { grantsFor, OWNER_LABEL, type ClusterRole, type ClusterRoleBinding } from './access'

const sa = { kind: 'ServiceAccount', namespace: 'default', name: 'agent-helper-1a2b' }
const use = (names: string[]) => [{ apiGroups: ['ai.railgrid.ai'], resources: ['models'], resourceNames: names, verbs: ['use'] }]

describe('grantsFor', () => {
  it('marks the role and binding an add-on reconciles as managed by it', () => {
    const roles: ClusterRole[] = [
      { metadata: { name: sa.name, labels: { [OWNER_LABEL]: 'agents' } }, rules: use(['gpt']) },
      { metadata: { name: 'ai-use-model-gpt' }, rules: use(['gpt']) },
    ]
    const bindings: ClusterRoleBinding[] = [
      { metadata: { name: sa.name, labels: { [OWNER_LABEL]: 'agents' } }, roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: sa.name }, subjects: [sa] },
      { metadata: { name: 'ai-use-model-gpt' }, roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: 'ai-use-model-gpt' }, subjects: [sa] },
    ]
    const grants = grantsFor(roles, bindings, 'models', 'gpt')
    expect(grants.map(g => [g.binding, g.reconciledBy])).toEqual([['agent-helper-1a2b', 'agents'], ['ai-use-model-gpt', '']])
  })

  it('does not trust a label on the binding alone', () => {
    const roles: ClusterRole[] = [{ metadata: { name: 'hand-made' }, rules: use(['gpt']) }]
    const bindings: ClusterRoleBinding[] = [
      { metadata: { name: 'hand-made', labels: { [OWNER_LABEL]: 'agents' } }, roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: 'hand-made' }, subjects: [sa] },
    ]
    expect(grantsFor(roles, bindings, 'models', 'gpt')[0].reconciledBy).toBe('')
  })
})
