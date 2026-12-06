import { describe, expect, it } from 'vitest'
import {
  MCP_APP_CSP, MCP_APP_PROXY_URL, MCP_APP_SANDBOX, boundedMcpAppInlineHeight, constrainMcpAppHTML, mcpAppConnectionLabel,
  safeMcpAppToolInput, sha256Text, validResourceURI,
} from './host'

describe('MCP App host boundary', () => {
  it('derives a generic attribution from the pinned connection and bounds the inline height', () => {
    expect(mcpAppConnectionLabel('semantic-ai')).toBe('Semantic AI')
    expect(mcpAppConnectionLabel('acme-bi')).toBe('Acme BI')
    expect(mcpAppConnectionLabel('not a validated connection')).toBe('Tool connection')
    expect(boundedMcpAppInlineHeight(32)).toBe(96)
    expect(boundedMcpAppInlineHeight(240)).toBe(240)
    expect(boundedMcpAppInlineHeight(2_000)).toBe(1_600)
    expect(boundedMcpAppInlineHeight(9_000_000)).toBe(1_600)
    expect(boundedMcpAppInlineHeight(Number.POSITIVE_INFINITY)).toBeNull()
    expect(boundedMcpAppInlineHeight(Number.NaN)).toBeNull()
    expect(boundedMcpAppInlineHeight('400')).toBeNull()
  })

  it('constrains app HTML with a policy ahead of its code and no network route', () => {
    const constrained = constrainMcpAppHTML('<!doctype html><script>start()</script><html><head></head><body></body></html>')
    expect(constrained.indexOf('Content-Security-Policy')).toBeLessThan(constrained.indexOf('start()'))
    expect(constrained.match(/<!doctype/gi)).toHaveLength(1)
    expect(constrained).toContain("connect-src 'none'")
    expect(constrained).toContain("frame-src 'none'")
    expect(MCP_APP_CSP).toContain("form-action 'none'")
    expect(MCP_APP_CSP).toContain("base-uri 'none'")
  })

  it('frames only with allow-scripts, from the hub-served proxy document', () => {
    expect(MCP_APP_SANDBOX).toBe('allow-scripts')
    expect(MCP_APP_PROXY_URL).toBe('/services/portal/mcp-app-sandbox.html')
  })

  it('filters credential-like keys from the recorded arguments', () => {
    expect(safeMcpAppToolInput('{"query":"select 1","apiKey":"secret","api_key":"x","Authorization":"y","nested":{"token":"hidden","count":2,"list":[{"password":"p","keep":true}]},"__proto__":{"x":1}}'))
      .toEqual({ query: 'select 1', nested: { count: 2, list: [{ keep: true }] } })
    expect(safeMcpAppToolInput('not-json')).toBeUndefined()
    expect(safeMcpAppToolInput('[1]')).toBeUndefined()
    expect(safeMcpAppToolInput(`{"q":"${'a'.repeat(17 * 1024)}"}`)).toBeUndefined()
  })

  it('accepts only bounded ui:// resource URIs', () => {
    expect(validResourceURI('ui://reports/result')).toBe(true)
    expect(validResourceURI('https://reports.example/app')).toBe(false)
    expect(validResourceURI('ui://reports/re sult')).toBe(false)
    expect(validResourceURI('ui://me@reports/result')).toBe(false)
    expect(validResourceURI(`ui://reports/${'a'.repeat(2048)}`)).toBe(false)
  })

  it('hashes the exact UTF-8 bytes of a string', async () => {
    expect(await sha256Text('ab')).toBe('fb8e20fc2e4c3f248c60c39bd652f3c1347298bb977b8b4d5903b85055620603')
    expect(await sha256Text('é')).not.toBe(await sha256Text('é'))
  })
})
