export interface LoginResponse {
  kubeconfig?: string
  expiresAt?: number
  email?: string
  userId?: string
  firstLogin?: boolean
  idToken?: string
  refreshToken?: string
  issuerUrl?: string
  clientId?: string
}

export interface StoredAuth {
  idToken: string
  refreshToken?: string
  expiresAt: number
  issuerUrl?: string
  clientId?: string
  email: string
  userId: string
  clusterName: string
}

export type AuthMode = 'oidc' | 'token' | 'both'

// GET /services/authentication/config (unauthenticated).
export interface AuthConfigResponse {
  oidc: boolean
  // Whether the hub offers interactive static-token login.
  tokenLogin: boolean
  issuerUrl?: string
  clientId?: string
}
