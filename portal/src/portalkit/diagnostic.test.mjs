import assert from 'node:assert/strict'
import test from 'node:test'
import { redactTechnicalSecrets, sanitizeTechnicalDiagnostic, technicalDiagnosticExcerpt } from './diagnostic.ts'

test('redactTechnicalSecrets covers agent and provider token formats', () => {
  const samples = [
    ['Authorization: Bearer abcdefghijklmnop', 'abcdefghijklmnop'],
    ['Bearer abcdefghijklmnop', 'abcdefghijklmnop'],
    ['Basic dXNlcjpwYXNzMTIzNA==', 'dXNlcjpwYXNzMTIzNA=='],
    ['api_key="super-secret-value-12345"', 'super-secret-value-12345'],
    ["{'access_token': 'my\\'escaped\\'secret'}", 'escaped'],
    ['curl --token very-secret-cli-token https://example.com', 'very-secret-cli-token'],
    ['https://alice:hunter2@api.example.com/v1', 'hunter2'],
    ['sk-ant-api03-1234567890abcdefghijklmnop', '1234567890abcdefghijklmnop'],
    ['sk_live_1234567890abcdef', '1234567890abcdef'],
    ['sk_test_12345678', '12345678'],
    ['rk-live1234567890abcdef', 'live1234567890abcdef'],
    ['rk_live_1234567890abcdef', '1234567890abcdef'],
    ['pk-test1234567890abcdef', 'test1234567890abcdef'],
    ['pk_test_1234567890abcdef', '1234567890abcdef'],
    ['ghp_12345678', '12345678'],
    ['ghp_1234567890abcdefghijklmnop', '1234567890abcdefghijklmnop'],
    ['ghu_1234567890abcdefghijklmnop', '1234567890abcdefghijklmnop'],
    ['ghr_1234567890abcdefghijklmnop', '1234567890abcdefghijklmnop'],
    ['github_pat_1234567890abcdefghijklmnop', '1234567890abcdefghijklmnop'],
    ['xoxb-12345678', '12345678'],
    ['xoxs-1234567890-abcdef123456', '1234567890-abcdef123456'],
    ['AIza12345678', '12345678'],
    ['AIzaSyDummyKey1234567890abcdef', 'DummyKey1234567890abcdef'],
    ['eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signature123', 'eyJhbGciOiJIUzI1NiJ9'],
  ]

  for (const [input, secret] of samples) {
    const out = redactTechnicalSecrets(input)
    assert.ok(!out.includes(secret), `expected "${secret}" to be redacted in "${out}"`)
    assert.match(out, /\[redacted/, `expected redaction marker in "${out}"`)
  }

  for (const safe of ['skill_name', 'package_json', 'dark-mode-toggle', 'disk-usage']) {
    assert.equal(redactTechnicalSecrets(safe), safe, `expected "${safe}" not to be redacted`)
  }
})

test('sanitizeTechnicalDiagnostic and excerpt redact before truncating', () => {
  assert.equal(sanitizeTechnicalDiagnostic(''), '')
  assert.equal(sanitizeTechnicalDiagnostic('   '), '')
  assert.equal(sanitizeTechnicalDiagnostic(null), '')

  const longSecret = `prefix ${'x'.repeat(2100)} sk-1234567890abcdefghijklmnop`
  const sanitized = sanitizeTechnicalDiagnostic(longSecret, 2_000)
  assert.ok(!sanitized.includes('sk-1234567890abcdefghijklmnop'))
  assert.match(sanitized, /… \(truncated\)$/)

  const excerpt = technicalDiagnosticExcerpt('Error sk-1234567890abcdefghijklmnop tail', 12)
  assert.equal(excerpt.truncated, true)
  assert.ok(!excerpt.text.includes('sk-123456'))
})
