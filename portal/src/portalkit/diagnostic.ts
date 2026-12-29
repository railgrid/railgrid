export const DEFAULT_MAX_DIAGNOSTIC_LENGTH = 4_000

/** Redact common credential forms without truncating the surrounding text. */
export function redactTechnicalSecrets(value: string): string {
  return value
    .replace(/(\b(?:proxy-)?authorization\s*:\s*)(?:bearer|basic)\s+[^\s,;"']+/gi, '$1[redacted]')
    .replace(/(\b(?:bearer|basic)\s+)[A-Za-z0-9._~+\/-]{8,}={0,2}/gi, '$1[redacted]')
    // Consume escaped quotes with their value, including Python-style quoted
    // fields. Otherwise a quote inside a secret can expose the remaining bytes.
    .replace(/(["']?(?:api[_-]?key|token|access[_-]?token|refresh[_-]?token|password|passwd|secret|client[_-]?secret|credential)["']?\s*[:=]\s*)(?:"(?:\\[\s\S]|[^"\\])*(?:"|$)|'(?:\\[\s\S]|[^'\\])*(?:'|$)|[^\s,;&}]+)/gi, '$1[redacted]')
    .replace(/(^|\s)(--(?:api[_-]?key|(?:access[_-]?|refresh[_-]?)?token|password|passwd|secret|client[_-]?secret|credential)[ \t]+)(?:"(?:\\[\s\S]|[^"\\])*(?:"|$)|'(?:\\[\s\S]|[^'\\])*(?:'|$)|[^\s;&|]+)/gi, '$1$2[redacted]')
    .replace(/(https?:\/\/)[^/\s:@]+:[^@\s/]+@/gi, '$1[redacted]@')
    .replace(/\b(?:sk-(?:proj|live|test|ant-[a-z0-9]+)-|sk[-_](?:live_|test_)?)[A-Za-z0-9_-]{8,}\b/gi, '[redacted key]')
    .replace(/\b(?:rk|pk)[-_][A-Za-z0-9_-]{8,}\b/gi, '[redacted key]')
    .replace(/\b(?:gh[pousr]_|github_pat_|xox[baprs]-)[A-Za-z0-9_-]{8,}\b/gi, '[redacted token]')
    .replace(/\bAIza[A-Za-z0-9_-]{8,}\b/g, '[redacted key]')
    .replace(/\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b/g, '[redacted token]')
}

export function sanitizeTechnicalDiagnostic(
  value: string | null | undefined,
  maxLength = DEFAULT_MAX_DIAGNOSTIC_LENGTH,
): string {
  if (!value || !value.trim()) return ''
  let safe = redactTechnicalSecrets(value).trim()
  if (Array.from(safe).length > maxLength) {
    safe = `${Array.from(safe).slice(0, maxLength).join('').trimEnd()}… (truncated)`
  }
  return safe
}

/** Redact before shortening so a preview never exposes a partial credential. */
export function technicalDiagnosticExcerpt(
  value: string | null | undefined,
  limit: number,
  maxLength = DEFAULT_MAX_DIAGNOSTIC_LENGTH,
): { text: string; truncated: boolean } {
  const safe = sanitizeTechnicalDiagnostic(value, maxLength)
  const chars = Array.from(safe)
  const truncated = chars.length > limit
  return { text: truncated ? `${chars.slice(0, limit).join('')}…` : safe, truncated }
}
