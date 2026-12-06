import { describe, expect, it } from 'vitest'
import {
  ProjectFileRequestError,
  api,
  createStreamInitialState,
  fileContentBody,
  projectFileError,
  reduceCreateStream,
} from './index'
import type { RailgridContext } from '../types'

const envelope = (verb: string, body: Record<string, unknown>) => JSON.stringify({ requestID: 'r', addon: 'apps', verb, resourceRef: {}, ...body })

function recordingCtx(answer: (url: string, init?: RequestInit) => Response) {
  const calls: Array<{ url: string; init?: RequestInit }> = []
  const fetch = (async (url: RequestInfo | URL, init?: RequestInit) => {
    calls.push({ url: String(url), init })
    return answer(String(url), init)
  }) as RailgridContext['fetch']
  return { ctx: { cluster: 'c1', fetch } as unknown as RailgridContext, calls }
}

describe('the creation stream reducer', () => {
  it('collects steps, then the project', () => {
    let state = createStreamInitialState()
    state = reduceCreateStream(state, 'status', '{"message":"Configuring repository"}')
    state = reduceCreateStream(state, 'status', '{"message":"Attaching scaffold to web"}')
    state = reduceCreateStream(state, 'created', '{"name":"shop","displayName":"Shop","createdAt":"x"}')
    expect(state.statuses).toEqual(['Configuring repository', 'Attaching scaffold to web'])
    expect(state.created?.name).toBe('shop')
    expect(state.failure).toBeNull()
  })

  it('stops at the first error and ignores what follows', () => {
    let state = reduceCreateStream(createStreamInitialState(), 'error', '{"message":"templateName is required"}')
    state = reduceCreateStream(state, 'created', '{"name":"late"}')
    expect(state.failure).toBe('templateName is required')
    expect(state.created).toBeNull()
  })

  it('ignores frames that are not JSON or carry no message', () => {
    let state = reduceCreateStream(createStreamInitialState(), 'status', 'not json')
    state = reduceCreateStream(state, 'status', '{}')
    state = reduceCreateStream(state, 'message', '{"message":"x"}')
    expect(state.statuses).toEqual([])
  })

  it('reports the planning step of a request without a template first', () => {
    let state = reduceCreateStream(createStreamInitialState(), 'status', '{"message":"Planning project"}')
    expect(state.lastStatus).toBe('Planning project')
    state = reduceCreateStream(state, 'status', '{"message":"Preparing project"}')
    state = reduceCreateStream(state, 'created', '{"name":"feedback-tracker","displayName":"Feedback Tracker"}')
    expect(state.statuses).toEqual(['Planning project', 'Preparing project'])
    expect(state.created?.displayName).toBe('Feedback Tracker')
  })

  it('stops at a planning failure with its reason', () => {
    let state = reduceCreateStream(createStreamInitialState(), 'status', '{"message":"Planning project"}')
    state = reduceCreateStream(state, 'error', '{"message":"Project planning needs a Model, and this workspace has none Ready."}')
    state = reduceCreateStream(state, 'status', '{"message":"Preparing project"}')
    expect(state.statuses).toEqual(['Planning project'])
    expect(state.failure).toMatch(/needs a Model/)
    expect(state.created).toBeNull()
  })

  it('refuses a created event that is not a project', () => {
    expect(reduceCreateStream(createStreamInitialState(), 'created', '{"nope":1}').failure).toMatch(/invalid project/)
  })
})

describe('file conflicts', () => {
  const body = (code: string, message: string) => envelope('files-content', { error: { code, message } })

  it('a replaced file that changed is "changed" (412 on If-Match)', () => {
    const err = projectFileError(412, body('PreconditionFailed', 'file changed since it was read'), { ifMatch: 'v1' }) as ProjectFileRequestError
    expect(err).toBeInstanceOf(ProjectFileRequestError)
    expect(err.reason).toBe('changed')
    expect(err.code).toBe('PreconditionFailed')
  })

  it('a create-only write on an existing path is "exists"', () => {
    const err = projectFileError(412, body('PreconditionFailed', 'file already exists'), { createOnly: true }) as ProjectFileRequestError
    expect(err.reason).toBe('exists')
  })

  it('an upload onto an existing file is "exists"', () => {
    const err = projectFileError(409, envelope('files-upload', { error: { code: 'Conflict', message: 'file already exists; read its version before replacing it' } }), { upload: true }) as ProjectFileRequestError
    expect(err.reason).toBe('exists')
  })

  it('a replacing upload whose file moved on is "changed", with the paths the server named', () => {
    const err = projectFileError(409, envelope('files-upload', {
      error: { code: 'Conflict', message: 'file was removed since it was read', details: { conflict: { code: 'target_not_found', path: 'a.txt', changedFiles: ['a.txt'] } } },
    }), { expectedVersions: { 'a.txt': 'v1', 'b.txt': 'v2' } }) as ProjectFileRequestError
    expect(err.reason).toBe('changed')
    expect(err.changedFiles).toEqual(['a.txt'])
  })

  it('classifies by the conflict code the server carries, not the wording', () => {
    const withConflict = (status: number, code: string, conflict: string) =>
      projectFileError(status, envelope('files-content', { error: { code, message: 'refused', details: { conflict: { code: conflict, changedFiles: ['src/app.js'] } } } }), { ifMatch: 'v1' }) as ProjectFileRequestError
    expect(withConflict(412, 'PreconditionFailed', 'target_exists').reason).toBe('exists')
    expect(withConflict(412, 'PreconditionFailed', 'stale_source').reason).toBe('changed')
    const stale = withConflict(409, 'Conflict', 'workspace_conflict')
    expect(stale.reason).toBe('changed')
    expect(stale.changedFiles).toEqual(['src/app.js'])
    expect(stale.details?.conflict?.code).toBe('workspace_conflict')
  })

  it('a missing file is "not-found"', () => {
    expect((projectFileError(404, body('NotFound', 'file not found'), {}) as ProjectFileRequestError).reason).toBe('not-found')
  })
})

describe('file writes', () => {
  it('keeps UTF-8 text as it is and base64s binary', async () => {
    expect(await fileContentBody('hello')).toEqual({ content: 'hello' })
    expect(await fileContentBody(new Blob(['plain text']))).toEqual({ content: 'plain text' })
    expect(await fileContentBody(new Blob([new Uint8Array([0xff, 0x00, 0x01])]))).toEqual({ content: '/wAB', encoding: 'base64' })
  })

  it('replaces a file with If-Match and reports created', async () => {
    const { ctx, calls } = recordingCtx(() => new Response(envelope('files-content', { result: { path: 'a.txt', size: 2, version: 'v2', binary: false, created: false } }), { status: 200 }))
    const result = await api.putProjectFile(ctx, 'p', 'a.txt', 'hi', { ifMatch: 'v1' })
    expect(result).toEqual({ path: 'a.txt', size: 2, version: 'v2', binary: false, created: false })
    expect(calls[0].init?.method).toBe('PUT')
    expect((calls[0].init?.headers as Record<string, string>)['If-Match']).toBe('v1')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ input: { content: 'hi' } })
    expect(calls[0].url).toContain('/projects/p/files-content?path=a.txt')
  })

  it('creates with If-None-Match: * when no version is given', async () => {
    const { ctx, calls } = recordingCtx(() => new Response(envelope('files-content', { result: { path: 'n.txt', created: true } }), { status: 200 }))
    const result = await api.putProjectFile(ctx, 'p', 'n.txt', '', { createOnly: true })
    expect(result.created).toBe(true)
    expect((calls[0].init?.headers as Record<string, string>)['If-None-Match']).toBe('*')
  })

  it('refuses a replacement without an exact version', async () => {
    const { ctx } = recordingCtx(() => new Response('', { status: 200 }))
    await expect(api.putProjectFile(ctx, 'p', 'a', 'x', { ifMatch: 'W/"weak"' })).rejects.toThrow(/exact version/)
  })

  it('uploads files as base64 JSON', async () => {
    const { ctx, calls } = recordingCtx(() => new Response(envelope('files-upload', { result: { files: [{ path: 'docs/a.bin', size: 3, version: 'v' }] } }), { status: 200 }))
    const file = new File([new Uint8Array([1, 2, 3])], 'a.bin')
    const result = await api.uploadProjectFiles(ctx, 'p', [file], { dir: 'docs' })
    expect(result).toEqual([{ path: 'docs/a.bin', size: 3, version: 'v' }])
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ input: { dir: 'docs', files: [{ name: 'a.bin', content: 'AQID', encoding: 'base64' }] } })
  })

  it('throws a file error for a refused upload', async () => {
    const { ctx } = recordingCtx(() => new Response(envelope('files-upload', { error: { code: 'Conflict', message: 'file already exists; read its version before replacing it' } }), { status: 409 }))
    await expect(api.uploadProjectFiles(ctx, 'p', [new File(['x'], 'a')])).rejects.toMatchObject({ reason: 'exists', status: 409 })
  })
})

describe('the creation stream', () => {
  it('reports each step and resolves with the project', async () => {
    const sse = 'event: status\ndata: {"message":"one"}\n\nevent: status\ndata: {"message":"two"}\n\nevent: created\ndata: {"name":"p","displayName":"P","createdAt":"t"}\n\n'
    const { ctx, calls } = recordingCtx((url) => url.endsWith('/studios/studio')
      ? new Response('{}', { status: 200 })
      : new Response(sse, { status: 200, headers: { 'Content-Type': 'text/event-stream' } }))
    const steps: string[] = []
    const project = await api.createProjectStream(ctx, { prompt: 'x', templateName: 't' }, (message) => steps.push(message))
    expect(project.name).toBe('p')
    expect(steps).toEqual(['one', 'two'])
    const post = calls.find((call) => call.url.endsWith('create-project-stream'))
    expect(JSON.parse(String(post?.init?.body))).toEqual({ input: { prompt: 'x', templateName: 't' } })
  })
})

describe('planning a project', () => {
  it('posts the request to the Studio plan verb and answers the plan', async () => {
    const plan = { displayName: 'Feedback Tracker', repositoryName: 'feedback-tracker', template: 'web', availableTemplates: [] }
    const { ctx, calls } = recordingCtx((url) => url.endsWith('/studios/studio')
      ? new Response('{}', { status: 200 })
      : new Response(envelope('plan', { result: plan }), { status: 200 }))
    await expect(api.planProject(ctx, { prompt: 'a feedback tracker' })).resolves.toEqual(plan)
    const post = calls.find((call) => call.url.endsWith('/studios/studio/plan'))
    expect(post?.init?.method).toBe('POST')
    expect(JSON.parse(String(post?.init?.body))).toEqual({ input: { prompt: 'a feedback tracker' } })
  })

  it('throws the reason a plan was refused', async () => {
    const { ctx } = recordingCtx((url) => url.endsWith('/studios/studio')
      ? new Response('{}', { status: 200 })
      : new Response(envelope('plan', { error: { code: 'Conflict', message: 'Project planning needs a Model, and this workspace has none Ready.' } }), { status: 409 }))
    await expect(api.planProject(ctx, { prompt: 'x' })).rejects.toThrow(/needs a Model/)
  })
})
