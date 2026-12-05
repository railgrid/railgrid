// Ported from v1's model-probe-result.ts: a provider diagnostic is supporting
// detail, never the headline or toast. The headline says what to check; what
// the add-on said goes under "Technical details".

import type { ProbeResult } from './types'

const MAX_DIAGNOSTIC_LENGTH = 2000

// A diagnostic is the add-on's own message, which never quotes a key; this
// is belt and braces against a key a person pasted into the wrong field and
// an error that echoed the field back.
export function sanitizeTechnicalDiagnostic(value: string | null | undefined): string {
  if (!value || !value.trim()) return ''
  let safe = value
    .replace(/\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{8,}/gi, '$1 [redacted]')
    .replace(/\b(sk|rk|pk|ghp|gho|ghs|github_pat|xox[abpr]|AIza)[-_A-Za-z0-9]{8,}/g, '[redacted]')
    .trim()
  if (Array.from(safe).length > MAX_DIAGNOSTIC_LENGTH) safe = `${Array.from(safe).slice(0, MAX_DIAGNOSTIC_LENGTH).join('').trimEnd()}… (truncated)`
  return safe
}

export function presentModelProbeResult(result: ProbeResult, operation: 'test' | 'discover' = 'discover'): ProbeResult {
  if (result.ok) return result
  return {
    ...result,
    error: operation === 'discover'
      ? 'Could not load the model catalog. Check the provider endpoint and credential, then try again.'
      : 'The provider connection did not pass verification. Review the endpoint and credential before testing again.',
    technicalDiagnostic: sanitizeTechnicalDiagnostic(result.technicalDiagnostic || result.error),
  }
}

export function failedProbe(error: unknown): ProbeResult {
  const message = error instanceof Error ? error.message : String(error)
  return { ok: false, models: [], error: message, technicalDiagnostic: message }
}
