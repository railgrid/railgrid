import { describe, expect, it } from 'vitest'
import { extractPlanSummary } from './plan-summary'

describe('extractPlanSummary', () => {
  it('strips markdown formatting, headings, links, inline code, and fenced blocks', () => {
    const md = [
      '## Plan',
      '- Register the `/healthz` handler on [http.ServeMux](https://pkg.go.dev/net/http) returning **200 OK**.',
      '```go',
      'mux.HandleFunc("/healthz", handler)',
      '```',
      '2. Add unit tests using `httptest`.',
    ].join('\n')
    expect(extractPlanSummary(md)).toBe(
      'Plan Register the /healthz handler on http.ServeMux returning 200 OK. Add unit tests using httptest.',
    )
  })

  it('truncates long summaries on a word boundary with an ellipsis', () => {
    const long = Array.from({ length: 60 }, (_, i) => `stepword${i}`).join(' ')
    const got = extractPlanSummary(long, undefined, 80)
    expect(got.length).toBeLessThanOrEqual(80)
    expect(got.endsWith('…')).toBe(true)
  })

  it('falls back to structured ACP steps when markdown is empty', () => {
    const got = extractPlanSummary('', [
      { content: 'Inspect router' },
      { content: 'Add /healthz endpoint' },
      { content: 'Verify with go test' },
    ])
    expect(got).toBe('Inspect router · Add /healthz endpoint · Verify with go test')
  })

  it('returns an empty string when both markdown and steps are empty', () => {
    expect(extractPlanSummary('', [])).toBe('')
    expect(extractPlanSummary('   \n```\ncode\n```  ')).toBe('')
  })

  it('preserves snake_case and backticked __dunder__ identifiers while stripping real emphasis', () => {
    expect(extractPlanSummary('Update `exit_plan_mode`, foo_bar_baz, platform__present_plan, `__init__`, _italic_, __bold__, ___bi___, __bold _italic___, **bold *italic***, 2 * 3 * 4, and ***nested***.')).toBe(
      'Update exit_plan_mode, foo_bar_baz, platform__present_plan, __init__, italic, bold, bi, bold italic, bold italic, 2 * 3 * 4, and nested.',
    )
    expect(extractPlanSummary('Use `x` and literal \u0000RG_CODE_0\u0000')).toBe('Use x and literal \u0000RG_CODE_0\u0000')
  })
})
