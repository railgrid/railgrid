import { describe, expect, it } from 'vitest'
import { instantiateTemplate, parameterValues, TemplateInputError, type AgentTemplate, type TemplateInputs } from './agent-template'
import { fixtures } from './agent-template.fixtures'

interface Fixture {
  template: AgentTemplate
  inputs: TemplateInputs
  agent: { name: string; spec: unknown }
  schedules: { name: string; spec: unknown }[]
}

// prune drops what JSON-marshalled Go leaves as zero values and the console
// leaves out: empty objects, null, undefined.
function prune(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(prune)
  if (value && typeof value === 'object') {
    const out: Record<string, unknown> = {}
    for (const [key, item] of Object.entries(value)) {
      const pruned = prune(item)
      if (pruned === undefined || pruned === null) continue
      if (typeof pruned === 'object' && !Array.isArray(pruned) && !Object.keys(pruned as object).length) continue
      out[key] = pruned
    }
    return out
  }
  return value
}

describe('instantiateTemplate', () => {
  for (const fixture of fixtures as unknown as Fixture[]) {
    it(`makes what the Go instantiator makes of ${fixture.template.metadata.name}`, () => {
      const instance = instantiateTemplate(fixture.template, fixture.inputs)
      expect(instance.agent.metadata.name).toBe(fixture.agent.name)
      expect(prune(instance.agent.spec)).toEqual(prune(fixture.agent.spec))
      expect(instance.schedules.map(s => ({ name: s.metadata.name, spec: prune(s.spec) })))
        .toEqual(fixture.schedules.map(s => ({ name: s.name, spec: prune(s.spec) })))
    })
  }

  it('reports missing parameters and wiring, and undeclared keys', () => {
    const reviewer = (fixtures as unknown as Fixture[]).find(f => f.template.metadata.name === 'code-reviewer')!.template
    try {
      instantiateTemplate(reviewer, { name: 'cr', parameters: { nope: 'x' }, wiring: { edge: 'LinuxServer/box' } })
      expect.unreachable()
    } catch (e) {
      expect(e).toBeInstanceOf(TemplateInputError)
      expect((e as TemplateInputError).problems).toEqual([
        'parameter "repositories" (Repositories to review) is required',
        'parameter "nope" is not declared by template "code-reviewer"',
        'wiring "harnessModel" (harnessModel) is required',
        'wiring "githubConnection" (githubConnection) is required',
      ])
    }
    expect(() => instantiateTemplate(reviewer, { name: 'cr', parameters: { repositories: 'a/b' }, wiring: { edge: 'KubernetesCluster/k', harnessModel: 'c', githubConnection: 'g' } }))
      .toThrow(/a harness runs on a LinuxServer, a MacOSServer, or a WindowsServer/)
    const onAMac = instantiateTemplate(reviewer, { name: 'cr', parameters: { repositories: 'a/b' }, wiring: { edge: 'MacOSServer/m', harnessModel: 'c', githubConnection: 'g' } })
    expect((onAMac.agent.spec.runtime as { harness?: { edgeRef?: unknown } }).harness?.edgeRef).toEqual({ kind: 'MacOSServer', name: 'm' })
    const onWindows = instantiateTemplate(reviewer, { name: 'cr', parameters: { repositories: 'a/b' }, wiring: { edge: 'WindowsServer/w', harnessModel: 'c', githubConnection: 'g' } })
    expect((onWindows.agent.spec.runtime as { harness?: { edgeRef?: unknown } }).harness?.edgeRef).toEqual({ kind: 'WindowsServer', name: 'w' })
    expect(() => instantiateTemplate(reviewer, { name: 'Bad Name' })).toThrow(/lowercase/)
  })

  it('renders list parameters as bullets and falls back to defaults', () => {
    const news = (fixtures as unknown as Fixture[]).find(f => f.template.metadata.name === 'news-reporter')!.template
    const { values, missing } = parameterValues(news, { topics: ' a \n\n b ' })
    expect(missing).toEqual([])
    expect(values.topics).toBe('- a\n- b')
    expect(values.digestTime).toBe('0 8 * * 1-5')
  })
})
