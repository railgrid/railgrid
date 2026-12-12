<script setup lang="ts">
// Signs a person in to a private app. The app's gate sent the browser to the
// hub, and the hub here: the console holds the person's session. With it the
// hub is asked whether they may open the app, and on a yes the browser goes
// back to the app's own sign-in callback. Without a session the router's
// guard signs them in first and returns here.
import { onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { AlertCircle, Hexagon, Loader2, Lock } from 'lucide-vue-next'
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
  <main class="grid min-h-dvh place-items-center bg-surface px-6 py-20">
    <div class="w-full max-w-sm text-center">
      <div class="mb-8 inline-flex items-center gap-2.5 text-text-primary">
        <Hexagon class="size-7 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
        <span class="type-display text-2xl/none font-bold">RAILGRID</span>
      </div>

      <div v-if="state === 'working'" class="flex flex-col items-center gap-3" role="status">
        <Loader2 class="k-spin size-6 text-text-muted" :stroke-width="1.75" aria-hidden="true" />
        <p class="text-sm text-text-secondary">Signing you in to {{ app || 'the app' }}…</p>
      </div>

      <div v-else-if="state === 'forbidden'" class="space-y-4">
        <Lock class="mx-auto size-8 text-text-muted" :stroke-width="1.75" aria-hidden="true" />
        <h1 class="text-xl font-semibold tracking-tight text-text-primary">You don't have access to {{ app || 'this app' }}</h1>
        <p class="text-sm/5 text-balance text-text-secondary">
          <template v-if="account">You are signed in as <span class="font-medium text-text-primary">{{ account }}</span>. </template>
          Ask someone in the app's workspace to share it with you, or sign in with another account.
        </p>
        <p v-if="message" class="text-sm/5 text-balance text-text-secondary">{{ message }}</p>
        <div class="flex flex-col gap-2">
          <button type="button" class="k-btn k-btn--primary min-h-11 w-full" @click="switchAccount">Sign in with another account</button>
          <router-link to="/" class="k-btn k-btn--text w-full">Go to the console</router-link>
        </div>
      </div>

      <div v-else class="space-y-4">
        <div class="flex items-start gap-2 rounded-md bg-danger-subtle p-3 text-left text-sm text-danger" role="alert">
          <AlertCircle class="mt-0.5 size-4 shrink-0" :stroke-width="1.75" aria-hidden="true" />
          {{ message }}
        </div>
        <router-link to="/" class="k-btn k-btn--text w-full">Go to the console</router-link>
      </div>
    </div>
  </main>
</template>
