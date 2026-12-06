import { describe, expect, it } from 'vitest'
import { MAX_MCP_APP_RESPONSE_BYTES, McpAppViewError, fetchMcpAppView, readBoundedText, verifyMcpAppView } from './attended'
import { sha256Text } from './host'
import type { ToolApp } from '../types'

const html = '<!doctype html><main>reviewed</main>'
const result = '{"total":9007199254740993}'
const input = '{"q":"all"}'

async function fixture(): Promise<{ expected: ToolApp; body: Record<string, unknown> }> {
  const resultDigest = (await sha256Text(result))!
  const expected: ToolApp = { itemID: 't-1-c1', seq: 7, connection: 'reports', resourceUri: 'ui://reports/result', resultSha256: resultDigest }
  const body = {
    connection: 'reports', resourceUri: 'ui://reports/result', mimeType: 'text/html;profile=mcp-app',
    html, sha256: await sha256Text(html), result, resultDigest, input, inputDigest: await sha256Text(input),
  }
  return { expected, body }
}

describe('verifyMcpAppView', () => {
  it('takes a view whose every digest is over the exact strings and whose identity is the receipt\'s', async () => {
    const { expected, body } = await fixture()
    expect(await verifyMcpAppView(body, expected)).toEqual({
      connection: 'reports', resourceUri: 'ui://reports/result', html, sha256: body.sha256, result, input,
    })
  })

  it('does not display a view with any mismatch', async () => {
    const { expected, body } = await fixture()
    const cases: Record<string, Record<string, unknown>> = {
      'html changed by one byte': { ...body, html: html.replace('reviewed', 'reviewee') },
      'claimed digest of other html': { ...body, sha256: 'a'.repeat(64) },
      'result changed': { ...body, result: '{"total":9007199254740992}' },
      'result digest not the receipt\'s': { ...body, result: 'other', resultDigest: await sha256Text('other') },
      'input changed': { ...body, input: '{"q":"none"}' },
      'input digest without input': { ...body, input: undefined },
      'another connection': { ...body, connection: 'other' },
      'another resource': { ...body, resourceUri: 'ui://reports/other' },
      'another media type': { ...body, mimeType: 'text/html' },
      'uppercase digest': { ...body, sha256: String(body.sha256).toUpperCase() },
      'oversized html': { ...body, html: 'a'.repeat((1 << 20) + 1) },
    }
    for (const [name, candidate] of Object.entries(cases)) {
      expect(await verifyMcpAppView(candidate, expected), name).toBeNull()
    }
    expect(await verifyMcpAppView(null, expected)).toBeNull()
    expect(await verifyMcpAppView([body], expected)).toBeNull()
  })

  it('takes a view without arguments', async () => {
    const { expected, body } = await fixture()
    const { input: _input, inputDigest: _digest, ...rest } = body
    expect(await verifyMcpAppView(rest, expected)).toMatchObject({ html, result })
  })
})

describe('fetchMcpAppView', () => {
  it('posts the item and returns the verified view', async () => {
    const { expected, body } = await fixture()
    let sent: RequestInit | undefined
    const view = await fetchMcpAppView(async (_path, init) => { sent = init; return new Response(JSON.stringify(body), { status: 200 }) },
      '/clusters/c/apis/agents.ai.railgrid.ai/v1alpha1/agents/helper/mcp-app', { sessionID: 's1', itemID: expected.itemID, seq: expected.seq }, expected)
    expect(view.html).toBe(html)
    expect(sent?.method).toBe('POST')
    expect(JSON.parse(String(sent?.body))).toEqual({ sessionID: 's1', itemID: 't-1-c1', seq: 7 })
  })

  it('reports each refusal with the add-on\'s reason', async () => {
    const { expected } = await fixture()
    for (const reason of ['AppNotReviewed', 'AppDigestNotApproved', 'NotFound', 'ResultChanged']) {
      const answer = new Response(JSON.stringify({ kind: 'Status', reason, message: 'no', code: 403 }), { status: 403 })
      const error = await fetchMcpAppView(async () => answer, '/x', { sessionID: 's', itemID: 'i', seq: 1 }, expected).catch(e => e)
      expect(error).toBeInstanceOf(McpAppViewError)
      expect(error.reason).toBe(reason)
    }
  })

  it('refuses a tampered answer as an integrity mismatch', async () => {
    const { expected, body } = await fixture()
    const tampered = { ...body, html: html + ' ' }
    const error = await fetchMcpAppView(async () => new Response(JSON.stringify(tampered)), '/x', { sessionID: 's', itemID: 'i', seq: 1 }, expected).catch(e => e)
    expect(error).toBeInstanceOf(McpAppViewError)
    expect(error.reason).toBe('IntegrityMismatch')
  })

  it('bounds the answer it reads', async () => {
    const declared = new Response('{}', { headers: { 'content-length': String(MAX_MCP_APP_RESPONSE_BYTES + 1) } })
    await expect(readBoundedText(declared, MAX_MCP_APP_RESPONSE_BYTES)).rejects.toMatchObject({ reason: 'Oversized' })
    const streamed = new Response('x'.repeat(2048))
    await expect(readBoundedText(streamed, 1024)).rejects.toMatchObject({ reason: 'Oversized' })
  })
})
