// Endpoint checks ported from v1's ProviderConnectionEditor.vue.

export function isValidEndpoint(value: string): boolean {
  try {
    const url = new URL(value)
    return ['https:', 'http:'].includes(url.protocol) && !url.username && !url.password && !url.search && !url.hash
  } catch {
    return false
  }
}

export function isValidOAuthEndpoint(value: string): boolean {
  try {
    const url = new URL(value)
    return ['https:', 'http:'].includes(url.protocol) && !url.username && !url.password && !url.hash
  } catch {
    return false
  }
}

// endpointInputError says what is wrong with a base URL as typed, or ''. The
// commonest mistake is pasting the chat endpoint instead of the API root.
export function endpointInputError(value: string): string {
  const trimmed = value.trim()
  if (!trimmed) return ''
  if (!isValidEndpoint(trimmed)) return 'Enter a valid HTTP or HTTPS API endpoint without credentials, a query, or a fragment.'
  const url = new URL(trimmed)
  const path = url.pathname.replace(/\/+$/, '')
  const suffix = ['/chat/completions', '/responses', '/messages', '/models'].find(part => path.toLowerCase().endsWith(part))
  if (!suffix) return ''
  return `Enter the API base URL, not the ${suffix} endpoint. Use ${url.origin}${path.slice(0, -suffix.length)}; Railgrid selects the model endpoint automatically.`
}
