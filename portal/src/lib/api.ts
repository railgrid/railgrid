import { API_PATHS } from './constants'
import type { AuthConfigResponse, LoginResponse } from '@/auth/types'

export async function fetchAuthConfig(): Promise<AuthConfigResponse> {
  const res = await fetch(API_PATHS.authConfig, { signal: AbortSignal.timeout(8000) })
  if (!res.ok) throw new Error(`auth config failed: ${res.status}`)
  return res.json()
}

export async function loginWithToken(token: string): Promise<LoginResponse> {
  const res = await fetch(API_PATHS.tokenLogin, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ token }),
  })
  if (!res.ok) throw new Error(`token login failed: ${res.status}`)
  return res.json()
}
