import { describe, expect, it } from 'vitest'
import { ProjectAPIRequestError } from './api/client'
import {
  MAX_HELD_REFUSALS, applyRefusal, heldMessageDue, initialMessageStep, isNotReadyAnswer, notReadyText, projectModel,
  projectReadiness, projectSetup, readinessPollDelay, refusalHolds, type ProjectCondition, type ProjectReadinessObject,
} from './projectReadiness'

function project(conditions?: ProjectCondition[], extra: { generation?: number; specModel?: string; statusModel?: string } = {}): ProjectReadinessObject {
  return {
    metadata: { generation: extra.generation ?? 1, resourceVersion: '11' },
    spec: extra.specModel ? { model: extra.specModel } : {},
    status: { ...(extra.statusModel ? { model: extra.statusModel } : {}), ...(conditions ? { conditions } : {}) },
  }
}

const T = (type: string, observedGeneration = 1): ProjectCondition => ({ type, status: 'True', reason: 'Ready', observedGeneration })
const F = (type: string, reason: string, message = '', observedGeneration = 1): ProjectCondition => ({ type, status: 'False', reason, message, observedGeneration })

describe('projectReadiness', () => {
  it('is loading without an object', () => {
    expect(projectReadiness(null)).toMatchObject({ ready: false, state: 'loading' })
  })

  it('treats a project with no conditions as not ready: identity first', () => {
    expect(projectReadiness(project())).toMatchObject({ ready: false, state: 'waiting', condition: 'IdentityReady', line: 'Setting up the project’s identity…' })
  })

  it('is ready when Ready is True for this generation', () => {
    expect(projectReadiness(project([T('IdentityReady'), T('ModelAssigned'), T('PermissionsReady'), T('Ready')]))).toEqual({ ready: true, state: 'ready', line: '' })
    expect(projectReadiness(project([T('Ready', 1)], { generation: 2 })).ready).toBe(false)
  })

  it('walks identity, permissions, then the model', () => {
    expect(projectReadiness(project([T('IdentityReady'), T('ModelAssigned'), F('PermissionsReady', 'Pending'), F('Ready', 'NotReady')]))).toMatchObject({ condition: 'PermissionsReady', line: 'Setting up permissions…' })
    expect(projectReadiness(project([T('IdentityReady'), T('PermissionsReady'), { type: 'ModelAssigned', status: 'Unknown' }]))).toMatchObject({ condition: 'ModelAssigned', state: 'waiting' })
    expect(projectReadiness(project([T('IdentityReady'), T('PermissionsReady'), T('ModelAssigned'), F('Ready', 'NotReady')]))).toMatchObject({ condition: 'Ready', line: 'Finishing setup…' })
  })

  it('shows a workspace with no model first, linking to the models page', () => {
    const verdict = projectReadiness(project([F('IdentityReady', 'Pending'), F('ModelAssigned', 'NoModel', 'This workspace has no Ready Model'), F('Ready', 'NotReady')]))
    expect(verdict).toMatchObject({ state: 'blocked', condition: 'ModelAssigned', line: 'This workspace has no Ready Model', fix: 'models', fixLabel: 'Open models' })
  })

  it('sends a person to project settings when their chosen model cannot be assigned', () => {
    const verdict = projectReadiness(project([T('IdentityReady'), F('ModelAssigned', 'NotFound')], { specModel: 'gone' }))
    expect(verdict).toMatchObject({ state: 'blocked', fix: 'settings', line: 'The project’s model “gone” cannot be used.' })
  })

  it('reads the assigned model from status', () => {
    expect(projectModel(project([], { statusModel: ' sonnet ' }))).toBe('sonnet')
    expect(projectModel(null)).toBe('')
  })
})

describe('the initial message', () => {
  it('waits for the workbench to load, then holds or sends', () => {
    expect(initialMessageStep({ message: 'build a todo app', taken: false, loaded: false, ready: true })).toBe('idle')
    expect(initialMessageStep({ message: '  ', taken: false, loaded: true, ready: true })).toBe('idle')
    expect(initialMessageStep({ message: 'build a todo app', taken: true, loaded: true, ready: true })).toBe('idle')
    expect(initialMessageStep({ message: 'build a todo app', taken: false, loaded: true, ready: false })).toBe('hold')
    expect(initialMessageStep({ message: 'build a todo app', taken: false, loaded: true, ready: true })).toBe('send')
  })

  it('sends a held message once the project is ready and nothing else is sending', () => {
    expect(heldMessageDue({ held: 'build it', ready: false, sending: false, refusals: 0 })).toBe(false)
    expect(heldMessageDue({ held: 'build it', ready: true, sending: true, refusals: 0 })).toBe(false)
    expect(heldMessageDue({ held: 'build it', ready: true, sending: false, refusals: 0 })).toBe(true)
    expect(heldMessageDue({ held: '', ready: true, sending: false, refusals: 0 })).toBe(false)
    // Refused as not ready too often: it stays in the composer instead.
    expect(heldMessageDue({ held: 'build it', ready: true, sending: false, refusals: MAX_HELD_REFUSALS })).toBe(false)
  })
})

describe('the 409 refusal', () => {
  it('tells a not-ready refusal from other conflicts', () => {
    expect(isNotReadyAnswer(new ProjectAPIRequestError('not ready: PermissionsReady is False', 409))).toBe(true)
    expect(isNotReadyAnswer(new ProjectAPIRequestError('project todo is waiting', 409, 'not_ready'))).toBe(true)
    expect(isNotReadyAnswer(new ProjectAPIRequestError('not_ready: ModelAssigned: the workspace has no Ready Model', 409))).toBe(true)
    expect(isNotReadyAnswer(new ProjectAPIRequestError('a turn is already running', 409, 'turn_active'))).toBe(false)
    expect(isNotReadyAnswer(new ProjectAPIRequestError('not ready', 503))).toBe(false)
    expect(notReadyText(new ProjectAPIRequestError('not ready: model', 409))).toBe('not ready: model')
  })

  it('holds a ready-looking project as waiting with the refusal until it changes', () => {
    const ready = projectReadiness(project([T('Ready')]))
    const refusal = { message: 'not ready: permissions', resourceVersion: '11', until: 50 }
    expect(applyRefusal(ready, refusal, '11')).toMatchObject({ ready: false, state: 'waiting', line: 'not ready: permissions' })
    expect(applyRefusal(ready, refusal, '12')).toBe(ready)
    expect(refusalHolds(refusal, '11', 49)).toBe(true)
    expect(refusalHolds(refusal, '11', 50)).toBe(false)
    expect(refusalHolds(refusal, '12', 0)).toBe(false)
  })

  it('backs off its reads', () => {
    expect(readinessPollDelay(0)).toBe(1000)
    expect(readinessPollDelay(100)).toBe(15000)
  })
})

describe('projectSetup', () => {
  it('is quiet without a setup condition, or with them all True', () => {
    expect(projectSetup(null)).toEqual({ state: 'ok', line: '' })
    expect(projectSetup(project([T('SourceSeeded'), T('RepositoryClaimed'), T('DevelopmentSynced')]))).toEqual({ state: 'ok', line: '' })
  })

  it('says a seed is under way', () => {
    expect(projectSetup(project([F('SourceSeeded', 'Seeding', 'Waiting for the repository to be ready')]))).toEqual({ state: 'waiting', condition: 'SourceSeeded', line: 'Waiting for the repository to be ready' })
  })

  it('shows a failure first, with its message', () => {
    const verdict = projectSetup(project([F('SourceSeeded', 'Seeding'), F('RepositoryClaimed', 'ClaimedByAnotherProject', 'Repository "shop" already backs project "other"')]))
    expect(verdict).toEqual({ state: 'failed', condition: 'RepositoryClaimed', line: 'Repository "shop" already backs project "other"' })
    expect(projectSetup(project([F('DevelopmentSynced', 'SyncRefused', 'package.json is not valid JSON')])).state).toBe('failed')
  })

  it('ignores a condition about an older generation', () => {
    expect(projectSetup(project([F('SourceSeeded', 'SeedFailed', 'x', 1)], { generation: 2 })).state).toBe('ok')
  })
})
