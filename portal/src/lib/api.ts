import { API_PATHS } from './constants'
import { apiUrl } from './apiOrigin'
import type { AuthConfigResponse, LoginResponse } from '@/auth/types'

// ConsoleConfig is what the hub serves at /config.json on the console's own
// origin: where kcp's API is, and the hub's release (none for a build that is
// no release). Everything else the console needs is at the API.
export interface ConsoleConfig {
  apiUrl?: string
  release?: string
  telemetry?: boolean
}

export async function fetchConsoleConfig(): Promise<ConsoleConfig> {
  const res = await fetch('/config.json', { signal: AbortSignal.timeout(8000) })
  if (!res.ok) throw new Error(`console config failed: ${res.status}`)
  return res.json()
}

let releasePromise: Promise<string | undefined> | null = null

export function loadConsoleRelease(): Promise<string | undefined> {
  if (!releasePromise) {
    releasePromise = fetch('/config.json', { signal: AbortSignal.timeout(2000) })
      .then(async (res) => {
        if (!res.ok) {
          releasePromise = null
          return undefined
        }
        const cfg = await res.json() as ConsoleConfig
        return typeof cfg.release === 'string' && cfg.release.trim() ? cfg.release.trim() : undefined
      })
      .catch(() => {
        releasePromise = null
        return undefined
      })
  }
  return releasePromise
}

// The sign-in API is kcp's address, like every /services path.
export async function fetchAuthConfig(): Promise<AuthConfigResponse> {
  const res = await fetch(apiUrl(API_PATHS.authConfig), { signal: AbortSignal.timeout(8000) })
  if (!res.ok) throw new Error(`auth config failed: ${res.status}`)
  return res.json()
}

export async function loginWithToken(token: string): Promise<LoginResponse> {
  const res = await fetch(apiUrl(API_PATHS.tokenLogin), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ token }),
  })
  if (!res.ok) throw new Error(`token login failed: ${res.status}`)
  return res.json()
}
