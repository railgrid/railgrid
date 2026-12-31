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
  // Whether the hub dispatches outbound member.invited notification webhooks.
  inviteEmailDelivery?: boolean
  issuerUrl?: string
  clientId?: string
  // apiUrl is kcp's public address: the origin every API request goes to
  // (lib/apiOrigin.ts). Absent, the API is on the console's own origin.
  apiUrl?: string
}
