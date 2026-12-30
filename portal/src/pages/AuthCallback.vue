<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { consumePortalNext } from '@/auth/portalNext'
import { parseClusterName } from '@/auth/token'
import type { LoginResponse, StoredAuth } from '@/auth/types'
import AuthShell from '@/components/AuthShell.vue'
import StatusEmblem from '@/components/StatusEmblem.vue'
import { AlertCircle, ArrowLeft } from 'lucide-vue-next'

const router = useRouter()
const auth = useAuthStore()
const error = ref<string | null>(null)

onMounted(() => {
  try {
    const params = new URLSearchParams(window.location.search)
    const encoded = params.get('response')
    if (!encoded) {
      error.value = 'Missing response parameter'
      return
    }

    const json = atob(encoded.replace(/-/g, '+').replace(/_/g, '/'))
    const resp: LoginResponse = JSON.parse(json)

    const kubeconfigStr = resp.kubeconfig
      ? atob(typeof resp.kubeconfig === 'string' ? resp.kubeconfig : '')
      : ''
    const clusterName = parseClusterName(kubeconfigStr)

    const stored: StoredAuth = {
      idToken: resp.idToken ?? '',
      refreshToken: resp.refreshToken,
      expiresAt: resp.expiresAt ?? 0,
      issuerUrl: resp.issuerUrl,
      clientId: resp.clientId,
      email: resp.email ?? '',
      userId: resp.userId ?? '',
      clusterName,
    }

    auth.loginFromOIDCResponse(stored)
    sessionStorage.removeItem('oidc_verifier')
    sessionStorage.removeItem('oidc_session')
    const portalNext = consumePortalNext()
    router.replace(resp.firstLogin && (!portalNext || portalNext === '/') ? '/onboarding' : portalNext ?? '/')
  } catch (e) {
    error.value = e instanceof Error ? e.message : 'Failed to process auth callback'
  }
})
</script>

<template>
  <AuthShell v-if="error" :show-brand="true">
    <div
      role="alert"
      aria-live="assertive"
      aria-labelledby="auth-callback-error-title"
      aria-describedby="auth-callback-error-detail"
    >
      <StatusEmblem tone="danger">
        <AlertCircle class="size-[22px]" :stroke-width="1.75" />
      </StatusEmblem>
      <h1 id="auth-callback-error-title" class="text-2xl font-semibold tracking-[-0.025em] text-text-primary">
        Sign-in could not be completed
      </h1>
      <p class="mt-2 text-sm/5 text-balance text-text-secondary">
        The authentication response was missing or expired. Start sign-in again.
      </p>
      <div class="mt-6 flex flex-col gap-4">
        <div class="overflow-hidden rounded-lg border border-border-default bg-surface-raised text-left">
          <div class="flex items-center justify-between gap-3 px-4 py-2.5 text-[13px]">
            <span class="text-xs font-medium text-text-secondary">Detail</span>
            <span id="auth-callback-error-detail" class="max-h-32 overflow-y-auto break-words text-right text-[12.5px] text-text-primary">
              {{ error }}
            </span>
          </div>
        </div>
        <router-link to="/login" class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold">
          <ArrowLeft class="size-4" :stroke-width="1.8" aria-hidden="true" />
          Back to sign-in
        </router-link>
      </div>
    </div>
  </AuthShell>

  <AuthShell v-else :show-brand="false">
    <div class="flex flex-col items-center" role="status" aria-live="polite" aria-busy="true">
      <svg class="auth-hex-loader mb-4 size-9" viewBox="0 0 24 24" fill="none" aria-hidden="true">
        <path
          d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"
          stroke="var(--color-accent)"
          stroke-opacity="0.24"
          stroke-width="2.2"
          stroke-linecap="round"
          stroke-linejoin="round"
        />
        <path
          class="auth-hex-trace"
          d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"
          pathLength="100"
          stroke="var(--color-accent)"
          stroke-width="2.4"
          stroke-linecap="round"
          stroke-linejoin="round"
        />
      </svg>
      <h1 class="text-[15px] font-semibold text-text-primary">Completing sign-in…</h1>
      <p class="mt-1.5 max-w-xs text-[13px] text-text-secondary">Verifying your session and preparing your workspace.</p>
    </div>
  </AuthShell>
</template>

<style scoped>
.auth-hex-trace {
  stroke-dasharray: 32 68;
  stroke-dashoffset: 0;
  animation: auth-hex-trace 1.6s linear infinite;
}
@keyframes auth-hex-trace {
  from { stroke-dashoffset: 0; }
  to { stroke-dashoffset: 100; }
}
@media (prefers-reduced-motion: reduce) {
  .auth-hex-trace {
    animation: none;
    stroke-dasharray: none;
    opacity: 0.85;
  }
}
</style>
