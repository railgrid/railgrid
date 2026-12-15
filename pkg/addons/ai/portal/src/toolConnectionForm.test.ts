import { describe, expect, it } from 'vitest'
import { buildHeadersPayload, deriveConnectionSlug, deriveToolLabel, parseScopesInput, toHeaderDrafts } from './toolConnectionForm'

describe('toolConnectionForm', () => {
  it('validates and builds plain and secret headers', () => {
    const out = buildHeadersPayload([
      { id: 1, name: 'X-Tenant', value: 'acme', secret: false },
      { id: 2, name: 'X-API-Key', value: 'super-secret', secret: true },
    ])
    expect(out.error).toBeUndefined()
    expect(out.headers).toEqual([
      { name: 'X-Tenant', value: 'acme' },
      { name: 'X-API-Key', secretKey: 'header-x-api-key' },
    ])
    expect(out.secretData).toEqual({ 'header-x-api-key': 'super-secret' })
  })

  it('rejects forbidden and duplicate header names', () => {
    expect(buildHeadersPayload([{ id: 1, name: 'Authorization', value: 'Bearer x', secret: false }], { type: 'mcp', authMode: 'oauth' }).error).toContain('managed by the transport')
    expect(buildHeadersPayload([{ id: 1, name: 'Authorization', value: 'ApiKey x', secret: false }], { type: 'http', authMode: 'none' }).error).toBeUndefined()
    expect(buildHeadersPayload([{ id: 1, name: 'Mcp-Session-Id', value: 'abc', secret: false }], { type: 'mcp', authMode: 'none' }).error).toContain('managed by the transport')
    expect(buildHeadersPayload([{ id: 1, name: 'Host', value: 'evil.com', secret: false }]).error).toContain('managed by the transport')
    expect(buildHeadersPayload([
      { id: 1, name: 'X-Custom', value: 'a', secret: false },
      { id: 2, name: 'x-custom', value: 'b', secret: false },
    ]).error).toContain('more than once')
  })

  it('preserves existing secretKey without overwriting when rotated value is blank', () => {
    let n = 0
    const drafts = toHeaderDrafts([
      { name: 'X-API-Key', secretKey: 'header-x-api-key' },
      { name: 'X-Region', value: 'us-west' },
    ], () => ++n)
    expect(drafts).toEqual([
      { id: 1, name: 'X-API-Key', value: '', secret: true, existingSecretKey: 'header-x-api-key' },
      { id: 2, name: 'X-Region', value: 'us-west', secret: false, existingSecretKey: undefined },
    ])
    const out = buildHeadersPayload(drafts)
    expect(out.error).toBeUndefined()
    expect(out.headers).toEqual([
      { name: 'X-API-Key', secretKey: 'header-x-api-key' },
      { name: 'X-Region', value: 'us-west' },
    ])
    expect(out.secretData).toEqual({})
  })

  it('parses space and comma separated scopes', () => {
    expect(parseScopesInput('calendar.readonly, profile openid')).toEqual(['calendar.readonly', 'profile', 'openid'])
  })

  it('derives friendly tool labels and unique DNS-1123 resource slugs', () => {
    expect(deriveToolLabel('https://mcp.linear.app/mcp')).toBe('Linear')
    expect(deriveToolLabel('https://mcp.notion.com/mcp')).toBe('Notion')
    expect(deriveToolLabel('https://tools.internal.corp/mcp')).toBe('Tools')

    expect(deriveConnectionSlug({ type: 'mcp', url: 'https://mcp.linear.app/mcp', existingNames: [] })).toBe('linear-mcp')
    expect(deriveConnectionSlug({ type: 'mcp', url: 'https://mcp.linear.app/mcp', existingNames: ['linear-mcp'] })).toBe('linear-mcp-2')
    expect(deriveConnectionSlug({ type: 'github', existingNames: ['github'] })).toBe('github-2')
    expect(deriveConnectionSlug({ type: 'http', displayName: 'Billing Service!', existingNames: [] })).toBe('billing-service')
  })
})
