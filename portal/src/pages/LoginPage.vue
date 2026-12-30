<script setup lang="ts">
import { computed, nextTick, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useThemeStore } from '@/stores/theme'
import { consumePortalNext, rememberPortalNext } from '@/auth/portalNext'
import { API_PATHS } from '@/lib/constants'
import { apiUrl } from '@/lib/apiOrigin'
import AuthShell from '@/components/AuthShell.vue'
import { AlertCircle, Eye, EyeOff, Loader2, Monitor, Moon, Sun } from 'lucide-vue-next'

const auth = useAuthStore()
const theme = useThemeStore()
const themeIcon = computed(() => {
  if (theme.mode === 'light') return Sun
  if (theme.mode === 'dark') return Moon
  return Monitor
})
const router = useRouter()
const tokenInput = ref('')
const tokenVisible = ref(false)
const loginError = ref<string | null>(null)
const tokenField = ref<HTMLInputElement | null>(null)
const showTokenForm = ref(false)

const oidcAvailable = computed(
  () => auth.authMode === 'oidc' || auth.authMode === 'both',
)
// Interactive token login exists only when the hub offers it; OIDC-only hubs
// (authMode 'oidc') ask for a username and password at the IdP instead.
const tokenAvailable = computed(
  () => auth.authMode === 'token' || auth.authMode === 'both',
)
const tokenFormVisible = computed(
  () => tokenAvailable.value && (!oidcAvailable.value || showTokenForm.value),
)

function formatLoginError(e: unknown): string {
  const msg = e instanceof Error ? e.message : 'Login failed'
  if (/token login failed:\s*(?:401|403)\b/i.test(msg)) {
    return "That bearer token wasn't accepted. Check the token and try again."
  }
  return msg
}

onMounted(async () => {
  const search = new URLSearchParams(window.location.search)
  const switching = search.get('switch') === '1'
  rememberPortalNext(search.get('returnTo'))
  // Login is public, so the protected-route guard has not checked a cached
  // portal bearer yet. App.vue shares this initialization promise when it
  // starts its own mount-time check.
  await auth.detectAuthMode()
  if (auth.token && !switching) {
    router.replace(consumePortalNext() ?? '/')
    return
  }
  await auth.ensureAuthConfig()
  if (switching && oidcAvailable.value) handleOIDCLogin(true)
})

async function handleTokenLogin() {
  if (!tokenInput.value || auth.loading) return
  loginError.value = null
  try {
    await auth.loginStatic(tokenInput.value)
    router.replace(consumePortalNext() ?? '/')
  } catch (e) {
    loginError.value = formatLoginError(e)
  }
}

function handleOIDCLogin(force = false) {
  const array = new Uint8Array(32)
  crypto.getRandomValues(array)
  const codeVerifier = btoa(String.fromCharCode(...array))
    .replace(/\+/g, '-')
    .replace(/\//g, '_')
    .replace(/=+$/, '')

  const sessionId = crypto.randomUUID()

  sessionStorage.setItem('oidc_verifier', codeVerifier)
  sessionStorage.setItem('oidc_session', sessionId)

  const callbackUrl = `${window.location.origin}${import.meta.env.BASE_URL}auth/callback`
  const params = new URLSearchParams({
    redirect_uri: callbackUrl,
    s: sessionId,
    v: codeVerifier,
  })
  if (force) params.set('force', '1')

  // The sign-in is kcp's address; it comes back to this origin's callback.
  window.location.href = `${apiUrl(API_PATHS.authorize)}?${params.toString()}`
}

function startOIDCLogin() {
  handleOIDCLogin(false)
}

async function revealTokenForm() {
  showTokenForm.value = true
  await nextTick()
  tokenField.value?.focus()
}
</script>

<template>
  <AuthShell>
    <template #chrome>
      <button
        type="button"
        class="inline-flex size-9 items-center justify-center rounded-md border border-border-default bg-surface-raised text-text-secondary transition-colors hover:bg-surface-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
        :aria-label="`Toggle theme (current: ${theme.mode})`"
        :title="`Toggle theme (current: ${theme.mode})`"
        @click="theme.toggle()"
      >
        <component :is="themeIcon" class="size-4" :stroke-width="1.75" aria-hidden="true" />
      </button>
    </template>

    <h1 class="text-2xl font-semibold tracking-[-0.025em] text-text-primary">Sign in to Railgrid</h1>
    <p class="mt-2 text-sm/5 text-balance text-text-secondary">
      Build apps, run AI agents, and work with connected data and infrastructure.
    </p>

    <div class="mt-6 flex flex-col gap-4">
      <div
        v-if="loginError || auth.error"
        id="login-error"
        class="flex items-start gap-2.5 rounded-md border border-danger/30 bg-danger-subtle px-3 py-2.5 text-left text-[13px] font-medium text-danger"
        role="alert"
      >
        <AlertCircle class="mt-0.5 size-4 shrink-0" :stroke-width="1.75" aria-hidden="true" />
        <span>{{ loginError || auth.error }}</span>
      </div>

      <div v-if="oidcAvailable" class="flex flex-col gap-2.5">
        <button
          type="button"
          class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold"
          data-track="sign_in"
          data-track-method="oidc"
          @click="startOIDCLogin"
        >
          Sign in with SSO
        </button>

        <button
          v-if="tokenAvailable && !showTokenForm"
          type="button"
          class="k-btn k-btn--ghost min-h-11 w-full text-sm font-medium"
          @click="revealTokenForm"
        >
          Use bearer token instead
        </button>
      </div>

      <div v-if="oidcAvailable && tokenFormVisible" class="flex items-center gap-3 text-xs text-text-muted">
        <span class="h-px flex-1 bg-border-default" aria-hidden="true" />
        or
        <span class="h-px flex-1 bg-border-default" aria-hidden="true" />
      </div>

      <form v-if="tokenFormVisible" class="flex flex-col gap-4 text-left" @submit.prevent="handleTokenLogin">
        <div class="flex flex-col gap-1.5">
          <label for="token" class="block text-xs font-medium text-text-secondary">Bearer token</label>
          <div class="relative flex items-center">
            <input
              id="token"
              ref="tokenField"
              v-model="tokenInput"
              :type="tokenVisible ? 'text' : 'password'"
              placeholder="Paste token here"
              class="k-input min-h-11 w-full pr-10 font-mono text-[13px]"
              :class="loginError ? 'border-danger' : undefined"
              :aria-describedby="loginError ? 'login-error' : undefined"
              :aria-invalid="loginError ? 'true' : undefined"
            />
            <button
              type="button"
              class="absolute right-1.5 inline-flex size-8 items-center justify-center rounded-sm text-text-muted transition-colors hover:text-text-primary focus-visible:outline-2 focus-visible:outline-accent"
              :aria-label="tokenVisible ? 'Hide token' : 'Show token'"
              :aria-pressed="tokenVisible"
              @click="tokenVisible = !tokenVisible"
            >
              <EyeOff v-if="tokenVisible" class="size-4" :stroke-width="1.75" aria-hidden="true" />
              <Eye v-else class="size-4" :stroke-width="1.75" aria-hidden="true" />
            </button>
          </div>
        </div>
        <button
          type="submit"
          class="k-btn min-h-11 w-full text-sm"
          :class="oidcAvailable ? 'k-btn--ghost font-medium' : 'k-btn--primary font-semibold'"
          data-track="sign_in"
          data-track-method="token"
          :disabled="!tokenInput"
          :aria-disabled="auth.loading || undefined"
          :aria-busy="auth.loading || undefined"
        >
          <Loader2 v-if="auth.loading" class="k-spin size-4" :stroke-width="1.75" aria-hidden="true" />
          {{ auth.loading ? 'Signing in…' : 'Sign in with token' }}
        </button>
      </form>
    </div>
  </AuthShell>
</template>
