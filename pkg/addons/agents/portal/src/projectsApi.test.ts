import { describe, expect, it } from 'vitest'
import { parseVerbResponse } from './projectsApi'

describe('parseVerbResponse conflict envelopes', () => {
  it('extracts conflict metadata with ownerProject from real verbs.WriteError details.conflict envelope', () => {
    const body = JSON.stringify({
      requestID: 'req-1',
      addon: 'apps',
      verb: 'files-upload',
      error: {
        code: 'Conflict',
        message: 'owned by sibling project',
        details: {
          conflict: {
            code: 'OwnedBySiblingProject',
            path: 'apps/api/main.go',
            ownerProject: 'api-svc',
          },
        },
      },
    })

    let caught: (Error & { status?: number; conflict?: Record<string, unknown> }) | undefined
    try {
      parseVerbResponse(409, body)
    } catch (err) {
      caught = err as Error & { status?: number; conflict?: Record<string, unknown> }
    }
    expect(caught).toBeDefined()
    expect(caught?.status).toBe(409)
    expect(caught?.message).toBe('owned by sibling project')
    expect(caught?.conflict).toEqual({
      code: 'OwnedBySiblingProject',
      path: 'apps/api/main.go',
      ownerProject: 'api-svc',
    })
  })

  it('falls back to error.conflict for legacy envelopes', () => {
    const body = JSON.stringify({
      error: {
        code: 'Conflict',
        message: 'target exists',
        conflict: {
          code: 'target_exists',
          path: 'src/app.ts',
          changedFiles: ['src/app.ts'],
        },
      },
    })

    let caught: (Error & { status?: number; conflict?: Record<string, unknown> }) | undefined
    try {
      parseVerbResponse(409, body)
    } catch (err) {
      caught = err as Error & { status?: number; conflict?: Record<string, unknown> }
    }
    expect(caught?.conflict).toEqual({
      code: 'target_exists',
      path: 'src/app.ts',
      changedFiles: ['src/app.ts'],
    })
  })
})
