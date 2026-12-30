<script setup lang="ts">
// Signs a person in to a private app. The app's gate sent the browser to the
// hub, and the hub here: the console holds the person's session. With it the
// hub is asked whether they may open the app, and on a yes the browser goes
// back to the app's own sign-in callback. Without a session the router's
// guard signs them in first and returns here.
import { onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { AlertCircle, Lock } from 'lucide-vue-next'
import AuthShell from '@/components/AuthShell.vue'
import StatusEmblem from '@/components/StatusEmblem.vue'
import { useAuthStore } from '@/stores/auth'
import { rememberPortalNext } from '@/auth/portalNext'
import { AUTHENTICATION_API } from '@/lib/constants'
import { apiUrl } from '@/lib/apiOrigin'

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()

type State = 'working' | 'forbidden' | 'failed'
const state = ref<State>('working')
const message = ref('')
const account = ref('')
const app = ref(typeof route.query.name === 'string' ? route.query.name : '')

const CALLBACK_PATH = '/__railgrid/auth/callback'
// The app's own sign-in of its users (Railgrid Auth) comes back to the
// gate's identity callback, with the app's identity and a PKCE challenge.
const IDENTITY_CALLBACK_PATH = '/__railgrid/auth/identity/callback'
const FIELDS = ['cluster', 'group', 'resource', 'name', 'redirect_uri', 'state'] as const
const IDENTITY_FIELDS = ['app_id', 'code_challenge', 'code_challenge_method'] as const

function fail(text: string) {
  state.value = 'failed'
  message.value = text
}

// signInAgain sends a person whose session the hub did not accept through
// the login once; a second refusal is an error, not another round.
function signInAgain(): boolean {
  if (route.query.retried) return false
  const next = router.resolve({ path: route.path, query: { ...route.query, retried: '1' } }).fullPath
  rememberPortalNext(next)
  auth.logout()
  void router.replace({ name: 'login', query: { returnTo: next } })
  return true
}

function switchAccount() {
  const next = router.resolve({ path: route.path, query: { ...route.query, retried: undefined } }).fullPath
  rememberPortalNext(next)
  void router.replace({ name: 'login', query: { returnTo: next, switch: '1' } })
}

onMounted(async () => {
  const body: Record<string, string> = {}
  for (const field of FIELDS) {
    const value = route.query[field]
    if (typeof value !== 'string' || !value) return fail('This sign-in link is not valid. Open the app again.')
    body[field] = value
  }
  for (const field of IDENTITY_FIELDS) {
    const value = route.query[field]
    if (typeof value === 'string' && value) body[field] = value
  }
  let token: string
  try {
    token = await auth.getValidToken()
  } catch {
    if (!signInAgain()) fail('Your console session could not be used. Sign in again, then open the app again.')
    return
  }
  let response: Response
  try {
    response = await fetch(apiUrl(`${AUTHENTICATION_API}/apps/grant`), {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` },
      body: JSON.stringify(body),
    })
  } catch {
    return fail('The platform could not be reached. Try again shortly.')
  }
  const answer = await response.json().catch(() => ({})) as { location?: string, user?: string, message?: string }
  if (response.status === 401) {
    if (!signInAgain()) fail('Your console session could not be used. Sign in again, then open the app again.')
    return
  }
  if (response.status === 403) {
    state.value = 'forbidden'
    account.value = answer.user ?? auth.user?.email ?? ''
    // The app's own sign-in says why: a preview for members alone, say.
    if (body.app_id && answer.message) message.value = `${answer.message[0]?.toUpperCase()}${answer.message.slice(1)}.`
    return
  }
  if (!response.ok || !answer.location) return fail(answer.message ? `${answer.message[0]?.toUpperCase()}${answer.message.slice(1)}.` : 'The sign-in could not be completed.')
  // Only ever back to the callback of the app that asked.
  try {
    const target = new URL(answer.location)
    const asked = new URL(body.redirect_uri)
    if (target.protocol !== 'https:' || target.host !== asked.host || target.pathname !== asked.pathname ||
      (target.pathname !== CALLBACK_PATH && target.pathname !== IDENTITY_CALLBACK_PATH)) throw new Error('unexpected target')
    window.location.replace(target.toString())
  } catch {
    fail('The sign-in could not be completed.')
  }
})
</script>

<template>
  <AuthShell>
    <div v-if="state === 'working'" class="flex flex-col items-center" role="status" aria-live="polite" aria-busy="true">
      <svg class="mb-4 size-9" viewBox="0 0 24 24" fill="none" aria-hidden="true">
        <path
          d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"
          stroke="var(--color-accent)"
          stroke-opacity="0.24"
          stroke-width="2.2"
          stroke-linecap="round"
          stroke-linejoin="round"
        />
        <path
          class="app-access-trace"
          d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"
          pathLength="100"
          stroke="var(--color-accent)"
          stroke-width="2.4"
          stroke-linecap="round"
          stroke-linejoin="round"
        />
      </svg>
      <p class="text-[15px] font-semibold text-text-primary">Signing in to {{ app || 'the app' }}…</p>
      <p class="mt-1.5 text-[13px] text-text-secondary">Checking your workspace access.</p>
    </div>

    <div v-else-if="state === 'forbidden'">
      <StatusEmblem>
        <Lock class="size-[22px]" :stroke-width="1.75" />
      </StatusEmblem>
      <h1 class="text-2xl font-semibold tracking-[-0.025em] text-text-primary">
        No access to {{ app || 'this app' }}
      </h1>
      <p class="mt-2 text-sm/5 text-balance text-text-secondary">
        Ask a workspace member to share this app with you, or switch to another account.
      </p>
      <p v-if="message" class="mt-2 text-sm/5 text-balance text-text-secondary">{{ message }}</p>

      <div class="mt-6 flex flex-col gap-4">
        <div v-if="account" class="overflow-hidden rounded-lg border border-border-default bg-surface-raised text-left">
          <div class="flex items-center justify-between gap-3 px-4 py-2.5 text-[13px]">
            <span class="text-xs font-medium text-text-secondary">Signed in as</span>
            <span class="truncate font-medium text-text-primary">{{ account }}</span>
          </div>
        </div>

        <div class="flex flex-col gap-2.5">
          <button type="button" class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold" @click="switchAccount">
            Sign in with another account
          </button>
          <router-link to="/" class="k-btn k-btn--ghost min-h-11 w-full text-sm font-medium">
            Go to console
          </router-link>
        </div>
      </div>
    </div>

    <div v-else role="alert">
      <StatusEmblem tone="danger">
        <AlertCircle class="size-[22px]" :stroke-width="1.75" />
      </StatusEmblem>
      <h1 class="text-2xl font-semibold tracking-[-0.025em] text-text-primary">Invalid app sign-in link</h1>
      <p class="mt-2 text-sm/5 text-balance text-text-secondary">{{ message }}</p>
      <div class="mt-6">
        <router-link to="/" class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold">
          Go to console
        </router-link>
      </div>
    </div>
  </AuthShell>
</template>

<style scoped>
.app-access-trace {
  stroke-dasharray: 32 68;
  stroke-dashoffset: 0;
  animation: app-access-trace 1.6s linear infinite;
}
@keyframes app-access-trace {
  from { stroke-dashoffset: 0; }
  to { stroke-dashoffset: 100; }
}
@media (prefers-reduced-motion: reduce) {
  .app-access-trace {
    animation: none;
    stroke-dasharray: none;
    opacity: 0.85;
  }
}
</style>
