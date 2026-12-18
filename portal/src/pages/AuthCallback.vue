<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { consumePortalNext } from '@/auth/portalNext'
import { parseClusterName } from '@/auth/token'
import type { LoginResponse, StoredAuth } from '@/auth/types'
import { AlertCircle, ArrowLeft, Loader2 } from 'lucide-vue-next'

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
  <div class="contour-grid relative flex min-h-screen items-center justify-center bg-surface">
    <div
      v-if="error"
      class="k-card relative mx-4 w-full max-w-md p-6 text-center sm:p-8"
      role="alert"
      aria-live="assertive"
      aria-labelledby="auth-callback-error-title"
      aria-describedby="auth-callback-error-detail"
    >
      <div class="mx-auto flex h-10 w-10 items-center justify-center rounded-md border border-danger/20 bg-danger-subtle">
        <AlertCircle class="h-5 w-5 text-danger" :stroke-width="1.75" />
      </div>
      <h1 id="auth-callback-error-title" class="mt-4 text-[15px] font-semibold text-text-primary">
        Sign-in could not be completed
      </h1>
      <p id="auth-callback-error-detail" class="mt-3 max-h-48 overflow-y-auto break-words text-left text-[13px] text-text-secondary">
        {{ error }}
      </p>
      <router-link
        to="/login"
        class="k-btn k-btn--ghost mt-4 inline-flex items-center gap-1.5"
      >
        <ArrowLeft class="h-3.5 w-3.5" :stroke-width="1.75" />
        Back to login
      </router-link>
    </div>

    <div v-else class="relative flex flex-col items-center gap-4" role="status" aria-live="polite" aria-busy="true">
      <Loader2 class="h-7 w-7 animate-spin text-accent" :stroke-width="1.75" aria-hidden="true" />
      <div class="text-center">
        <h1 class="text-[15px] font-semibold text-text-primary">Completing sign in</h1>
        <p class="mt-1 max-w-xs text-[12px] text-text-muted">Verifying your session and preparing your workspace.</p>
      </div>
    </div>
  </div>
</template>
