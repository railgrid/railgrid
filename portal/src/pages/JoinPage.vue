<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { rememberPortalNext, validPortalNext } from '@/auth/portalNext'
import { startOIDCRedirect } from '@/auth/oidc'
import { API_PATHS } from '@/lib/constants'
import { apiUrl } from '@/lib/apiOrigin'
import AuthShell from '@/components/AuthShell.vue'
import StatusEmblem from '@/components/StatusEmblem.vue'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import { AlertCircle, ArrowRight, CheckCircle2, Clock, Loader2 } from 'lucide-vue-next'

interface InviteLookup {
  status: 'pending' | 'accepted' | 'revoked' | 'expired' | 'invalid' | 'rate_limited' | 'unavailable'
  organization?: { uuid: string; name: string }
  workspace?: { uuid: string; name: string }
  inviterName?: string
  email?: string
  role?: 'admin' | 'member'
  targetPath?: string
}

const route = useRoute()
const auth = useAuthStore()
const loading = ref(true)
const lookup = ref<InviteLookup | null>(null)
const errorMessage = ref<string | null>(null)
let lookupSequence = 0
let activeAbort: AbortController | null = null
let disposed = false

const token = computed(() => String(route.params.token ?? ''))

const signedInEmail = computed(() => auth.user?.email?.trim() || auth.self?.email?.trim() || '')
const currentIdentity = computed(() => auth.memberId || 'another account')
const inviteEmail = computed(() => (lookup.value?.email ?? '').trim())
const orgName = computed(() => lookup.value?.organization?.name || 'this organization')
const isLiveInvite = computed(() => lookup.value?.status === 'pending' || lookup.value?.status === 'accepted')
const isSignedInMatch = computed(() => {
  if (!auth.token || !inviteEmail.value) return false
  return signedInEmail.value.toLowerCase() === inviteEmail.value.toLowerCase()
})
const isSignedInMismatch = computed(() => !!auth.token && isLiveInvite.value && !isSignedInMatch.value)

interface AlertState {
  tone: 'danger' | 'warning'
  title: string
  message: string
  retryable: boolean
}

const alertState = computed<AlertState | null>(() => {
  if (errorMessage.value) {
    return {
      tone: 'danger',
      title: 'Could not check invite',
      message: errorMessage.value,
      retryable: true,
    }
  }
  if (lookup.value?.status === 'expired') {
    return {
      tone: 'warning',
      title: 'This invite link expired',
      message: 'Ask an admin of the organization to copy a fresh invite link or resend your invitation.',
      retryable: false,
    }
  }
  if (lookup.value?.status === 'revoked') {
    return {
      tone: 'danger',
      title: 'This invite is no longer active',
      message: 'The invitation may have been revoked or the organization removed. Contact an admin if you still need access.',
      retryable: false,
    }
  }
  if (!lookup.value || (lookup.value.status !== 'pending' && lookup.value.status !== 'accepted')) {
    const rateLimited = lookup.value?.status === 'rate_limited'
    return {
      tone: 'danger',
      title: rateLimited ? 'Too many attempts' : 'Invite link not valid',
      message: rateLimited
        ? 'Please wait a moment and reload this page.'
        : 'Check that you opened the full link, or ask an admin for a new invitation.',
      retryable: rateLimited,
    }
  }
  return null
})

const destinationName = computed(() => lookup.value?.workspace?.name || orgName.value)
const targetPath = computed(() => validPortalNext(lookup.value?.targetPath) ?? '/')
const eyebrowText = computed(() => lookup.value?.inviterName ? `${lookup.value.inviterName} invited you` : 'Organization invite')
const subtitleText = computed(() => {
  const org = lookup.value?.organization?.name
  const ws = lookup.value?.workspace?.name
  const role = lookup.value?.role === 'admin' ? 'an admin' : 'a member'
  if (org && ws) return `You'll join ${ws} in ${org} as ${role}.`
  if (org) return `You'll join ${org} as ${role}.`
  return ''
})

async function loadInvite(): Promise<void> {
  const seq = ++lookupSequence
  activeAbort?.abort()
  const controller = new AbortController()
  activeAbort = controller
  const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(15_000)])

  loading.value = true
  errorMessage.value = null
  lookup.value = null
  try {
    await auth.detectAuthMode()
    if (disposed || seq !== lookupSequence) return
    await auth.ensureAuthConfig()
    if (disposed || seq !== lookupSequence) return
    if (auth.token) {
      await auth.fetchSelf()
      if (disposed || seq !== lookupSequence) return
    }
    const resp = await fetch(apiUrl(API_PATHS.inviteLookup), {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ token: token.value }),
      signal,
    })
    if (disposed || seq !== lookupSequence) return
    const data = await resp.json().catch(() => null) as InviteLookup | null
    if (disposed || seq !== lookupSequence) return
    if (data?.status === 'unavailable' || resp.status >= 500) {
      errorMessage.value = 'Unable to verify this invitation right now. Try again shortly.'
      return
    }
    if (data?.status) {
      lookup.value = data
      return
    }
    if (resp.status === 429) {
      lookup.value = { status: 'rate_limited' }
      return
    }
    errorMessage.value = 'Unable to load this invitation right now. Try again shortly.'
  } catch {
    if (disposed || seq !== lookupSequence) return
    errorMessage.value = 'Unable to reach Railgrid to verify this invitation. Try again shortly.'
  } finally {
    if (!disposed && seq === lookupSequence) {
      activeAbort = null
      loading.value = false
    }
  }
}

function continueWithSSO(force = false): void {
  if (!lookup.value) return
  rememberPortalNext(targetPath.value)
  startOIDCRedirect({ force, loginHint: inviteEmail.value || undefined })
}

watch(token, () => {
  void loadInvite()
}, { immediate: true })

watch(() => auth.token, (nextToken) => {
  if (nextToken && !auth.self) {
    void auth.fetchSelf()
  }
})

onBeforeUnmount(() => {
  disposed = true
  lookupSequence++
  activeAbort?.abort()
  activeAbort = null
})
</script>

<template>
  <AuthShell show-theme-toggle>
    <div v-if="loading" class="flex flex-col items-center py-6" role="status" aria-live="polite" aria-busy="true">
      <Loader2 class="k-spin size-6 text-accent" aria-hidden="true" />
      <p class="mt-3 text-sm text-text-secondary">Checking your invitation…</p>
    </div>

    <div v-else-if="alertState" role="alert">
      <StatusEmblem :tone="alertState.tone">
        <Clock v-if="alertState.tone === 'warning'" class="size-[22px]" :stroke-width="1.75" />
        <AlertCircle v-else class="size-[22px]" :stroke-width="1.75" />
      </StatusEmblem>
      <h1 class="text-2xl font-semibold tracking-[-0.025em] text-text-primary">{{ alertState.title }}</h1>
      <p class="mt-2 text-sm/5 text-balance text-text-secondary">{{ alertState.message }}</p>
      <div class="mt-6 flex flex-col gap-2.5">
        <button
          v-if="alertState.retryable"
          type="button"
          class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold"
          @click="loadInvite"
        >
          Try again
        </button>
        <router-link
          :to="auth.token ? '/' : '/login'"
          :class="alertState.retryable
            ? 'k-btn k-btn--ghost min-h-10 w-full text-sm'
            : 'k-btn k-btn--primary min-h-11 w-full text-sm font-semibold'"
        >
          {{ auth.token ? 'Open Railgrid' : 'Go to sign-in' }}
        </router-link>
      </div>
    </div>

    <div v-else-if="lookup">
      <StatusEmblem v-if="isSignedInMatch && lookup.status === 'accepted'" tone="success">
        <CheckCircle2 class="size-[22px]" :stroke-width="1.75" />
      </StatusEmblem>
      <p v-else class="mb-2 text-xs font-medium text-text-muted">{{ eyebrowText }}</p>

      <h1 class="text-2xl font-semibold tracking-[-0.025em] text-balance text-text-primary">
        {{ isSignedInMatch && lookup.status === 'accepted'
          ? `You're in ${orgName}`
          : `Join ${orgName}` }}
      </h1>
      <p v-if="subtitleText" class="mt-2 text-sm/5 text-balance text-text-secondary">{{ subtitleText }}</p>

      <div class="mt-6 flex flex-col gap-3">
        <template v-if="isSignedInMatch && lookup.status === 'accepted'">
          <router-link :to="targetPath" class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold">
            Open {{ destinationName }}
            <ArrowRight class="size-4" :stroke-width="1.8" aria-hidden="true" />
          </router-link>
        </template>

        <template v-else-if="isSignedInMatch && lookup.status === 'pending'">
          <button
            v-if="auth.oidcAvailable"
            type="button"
            class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold"
            @click="continueWithSSO(false)"
          >
            Continue with SSO as {{ inviteEmail }}
          </button>
          <router-link v-else :to="targetPath" class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold">
            Open {{ destinationName }}
            <ArrowRight class="size-4" :stroke-width="1.8" aria-hidden="true" />
          </router-link>
          <p v-if="auth.oidcAvailable" class="text-xs text-text-muted">
            Finish signing in once to activate this invitation.
          </p>
        </template>

        <template v-else-if="isSignedInMismatch">
          <InlineNotification
            tone="warning"
            class="text-left"
            title="Signed in with a different account"
            :message="inviteEmail
              ? `You're signed in as ${currentIdentity}, but this invite is for ${inviteEmail}.`
              : `You're signed in as ${currentIdentity}, which does not match this invitation.`"
            announce="polite"
          />
          <button
            v-if="auth.oidcAvailable"
            type="button"
            class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold"
            @click="continueWithSSO(true)"
          >
            Switch account
          </button>
          <router-link
            v-else
            :to="{ path: '/login', query: { returnTo: targetPath, switch: '1' } }"
            class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold"
          >
            Switch account
          </router-link>
          <router-link to="/" class="k-btn k-btn--ghost min-h-10 w-full text-sm">
            Back to Railgrid
          </router-link>
        </template>

        <template v-else>
          <button
            v-if="auth.oidcAvailable"
            type="button"
            class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold"
            @click="continueWithSSO(false)"
          >
            Continue with SSO{{ inviteEmail ? ` as ${inviteEmail}` : '' }}
          </button>
          <router-link
            v-else
            :to="{ path: '/login', query: { returnTo: targetPath } }"
            class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold"
          >
            Sign in to accept
          </router-link>
          <p v-if="inviteEmail" class="text-xs text-text-muted">
            Sign in with {{ inviteEmail }} to activate access immediately.
          </p>
        </template>
      </div>
    </div>
  </AuthShell>
</template>
