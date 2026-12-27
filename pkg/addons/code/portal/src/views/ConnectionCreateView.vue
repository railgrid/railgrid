<script setup lang="ts">
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { computed, inject, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { ArrowLeft } from 'lucide-vue-next'
import { api, normalizeResourceName, trackEvent } from '../api'
import { failureReason } from '@portal/portalkit/telemetry'
import { readOAuthResult, type OAuthResult } from '../oauthPopup'
import { contextGenerationKey } from '../context'
import type { Connection, ErrorResponse } from '../types'
import type { ConnectionCreateMethod } from '../routes'
import type { ResourceDeletions } from '../refresh'
import CreateGuidance from '@portal/portalkit/CreateGuidance.vue'
import { toast } from '@portal/portalkit/toast'

const props = defineProps<{
  method: ConnectionCreateMethod
  deletions: ResourceDeletions
}>()
const emit = defineEmits<{
  (e: 'cancel'): void
  (e: 'created', name: string): void
}>()

const connections = ref<Connection[]>([])
const loading = ref(false)
const loaded = ref(false)
const readError = ref<string | null>(null)

const name = ref('')
const owner = ref('')
const token = ref('')
const baseURL = ref('')
const submitting = ref(false)
const formError = ref<string | null>(null)
type ConnectionField = 'name' | 'owner' | 'token'
const fieldErrors = ref<Partial<Record<ConnectionField, string>>>({})
const nameInput = ref<HTMLInputElement | null>(null)
const ownerInput = ref<HTMLInputElement | null>(null)
const tokenInput = ref<HTMLInputElement | null>(null)
const contextGeneration = inject(contextGenerationKey, ref(0))

// GitHub OAuth is deliberately kept on the creation route. The collection
// only chooses the creation method; this page owns the popup and the final
// confirmation so an OAuth credential can never be lost during navigation.
const oauthEnabled = ref(false)
const oauthLoaded = ref(false)
const oauthLoading = ref(false)
const oauthStartURL = ref('')
const oauthConfigError = ref<string | null>(null)
const oauthWarning = ref<HTMLElement | null>(null)
const heading = ref<HTMLElement | null>(null)
const oauthBusy = ref(false)
const oauthAuthorized = ref(false)
const oauthLogin = ref('')
// Set when the OAuth App issues expiring tokens; the add-on renews with it.
const oauthRefreshToken = ref('')
const oauthExpiry = ref('')
let oauthState = ''
let oauthPopup: Window | null = null
let oauthPopupTimer: number | undefined
let mounted = false
let readGeneration = 0
let oauthGeneration = 0
let mutationGeneration = 0
let oauthContextGeneration = 0

const isGitHub = computed(() => props.method === 'github')
const pageTitle = computed(() => isGitHub.value ? 'Connect with GitHub' : 'Add a token connection')

function isDeleting(connection: Pick<Connection, 'name' | 'uid' | 'deletionTimestamp'>): boolean {
  return !!connection.deletionTimestamp || props.deletions.has('connection', connection.name, connection.uid)
}

function errMessage(e: unknown): string {
  const err = e as ErrorResponse
  return err.reason ? `${err.reason}: ${err.message}` : err.message || String(e)
}

function isCurrentRead(generation: number, expectedContext: number): boolean {
  return mounted && generation === readGeneration && contextGeneration.value === expectedContext
}

function isCurrentOAuthRead(generation: number, expectedContext: number): boolean {
  return mounted && generation === oauthGeneration && contextGeneration.value === expectedContext
}

function isCurrentMutation(generation: number, expectedContext: number): boolean {
  return mounted && generation === mutationGeneration && contextGeneration.value === expectedContext
}

function clearFieldError(field: ConnectionField): void {
  if (!fieldErrors.value[field]) return
  const next = { ...fieldErrors.value }
  delete next[field]
  fieldErrors.value = next
}

function focusField(field: ConnectionField): void {
  void nextTick(() => ({ name: nameInput, owner: ownerInput, token: tokenInput })[field].value?.focus?.())
}

function setFieldError(field: ConnectionField, message: string): void {
  fieldErrors.value = { ...fieldErrors.value, [field]: message }
  focusField(field)
}

function validateFields(): boolean {
  const errors: Partial<Record<ConnectionField, string>> = {}
  if (!name.value.trim()) errors.name = 'Enter a connection name.'
  if (!owner.value.trim()) errors.owner = 'Enter a GitHub account or organization.'
  if (!oauthAuthorized.value && !token.value) errors.token = 'Enter a personal access token.'
  fieldErrors.value = errors
  const first = (['name', 'owner', 'token'] as const).find(field => errors[field])
  if (first) focusField(first)
  return !first
}

async function loadConnections(): Promise<void> {
  const generation = ++readGeneration
  const expectedContext = contextGeneration.value
  loading.value = true
  try {
    const next = await api.listConnections()
    if (!isCurrentRead(generation, expectedContext)) return
    connections.value = next
    next
      .filter(item => item.deletionTimestamp)
      .forEach(item => props.deletions.acknowledge('connection', item.name, item.uid))
    props.deletions.reconcile('connection', next)
    loaded.value = true
    readError.value = null
  } catch (e) {
    if (!isCurrentRead(generation, expectedContext)) return
    const err = e as ErrorResponse
    readError.value = err.reason === 'TenantMissing' ? null : errMessage(e)
  } finally {
    if (isCurrentRead(generation, expectedContext)) loading.value = false
  }
}

function randomState(): string {
  const bytes = new Uint8Array(16)
  crypto.getRandomValues(bytes)
  return Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('')
}

function clearOAuthWait(message?: string): void {
  const popup = oauthPopup
  window.clearInterval(oauthPopupTimer)
  oauthPopupTimer = undefined
  oauthBusy.value = false
  oauthPopup = null
  oauthState = ''
  oauthContextGeneration = 0
  if (popup && !popup.closed) popup.close()
  if (message) formError.value = message
}

function cancel(): void {
  if (submitting.value) return
  if (oauthBusy.value) clearOAuthWait()
  emit('cancel')
}

function connectGitHub(): void {
  if (!oauthStartURL.value) {
    formError.value = 'GitHub sign-in is unavailable — contact a platform admin'
    return
  }
  oauthBusy.value = true
  formError.value = null
  oauthContextGeneration = contextGeneration.value
  oauthState = randomState()
  let url: URL
  try {
    // The start is the add-on's, on the console's own origin; the callback
    // is beside it, which is what lets this page read the result.
    url = new URL(oauthStartURL.value, window.location.href)
    if (url.origin !== window.location.origin) throw new Error('the GitHub sign-in is not on the console')
  } catch {
    clearOAuthWait('invalid GitHub OAuth start URL — contact a platform admin')
    return
  }
  url.searchParams.set('state', oauthState)
  oauthPopup = window.open(url.toString(), 'railgrid-github-oauth', 'width=720,height=820')
  if (!oauthPopup) {
    clearOAuthWait('popup blocked — allow popups and retry')
    return
  }
  // The popup goes to GitHub, which this page may not read, and comes back
  // to the add-on's callback on the console, which it may: the result is
  // read out of it there.
  oauthPopupTimer = window.setInterval(() => {
    if (!mounted || contextGeneration.value !== oauthContextGeneration) {
      clearOAuthWait()
      return
    }
    const popup = oauthPopup
    if (!popup || popup.closed) {
      clearOAuthWait('GitHub sign-in window was closed — retry when ready')
      return
    }
    const result = readOAuthResult(popup)
    if (result) onResult(result)
  }, 500)
}

function onResult(data: OAuthResult): void {
  if (!oauthBusy.value) return
  if (data.state !== oauthState) {
    clearOAuthWait('oauth state mismatch — please retry')
    return
  }
  if (data.error || !data.token) {
    clearOAuthWait(data.error || 'no token returned from GitHub')
    return
  }
  clearOAuthWait()
  token.value = data.token
  oauthRefreshToken.value = data.refreshToken ?? ''
  oauthExpiry.value = data.expiry ?? ''
  oauthLogin.value = data.login ?? ''
  owner.value = oauthLogin.value
  name.value = oauthLogin.value ? 'github-' + oauthLogin.value : 'github'
  fieldErrors.value = {}
  oauthAuthorized.value = true
}

async function submit(): Promise<void> {
  if (!mounted || submitting.value) return
  const generation = ++mutationGeneration
  const expectedContext = contextGeneration.value
  formError.value = null
  if (!loaded.value) {
    formError.value = 'Connection list is still loading. Retry the read before creating a connection.'
    return
  }
  if (!validateFields()) return
  const payload = {
    name: name.value,
    owner: owner.value,
    token: token.value,
    refreshToken: oauthAuthorized.value ? oauthRefreshToken.value : '',
    expiry: oauthAuthorized.value ? oauthExpiry.value : '',
    baseURL: baseURL.value || undefined,
    type: isGitHub.value ? 'oauth' as const : 'pat' as const,
  }
  const desiredName = normalizeResourceName(payload.name)
  submitting.value = true
  try {
    // The initial read only makes the form usable. Re-read the complete
    // collection immediately before applying so an active connection with the
    // normalized name can never be silently adopted and have its Secret
    // overwritten by api.connect.
    const currentConnections = await api.listConnections()
    if (!isCurrentMutation(generation, expectedContext)) return
    connections.value = currentConnections
    currentConnections
      .filter(item => item.deletionTimestamp)
      .forEach(item => props.deletions.acknowledge('connection', item.name, item.uid))
    props.deletions.reconcile('connection', currentConnections)
    const existing = currentConnections.find(connection => normalizeResourceName(connection.name) === desiredName)
    if (existing && isDeleting(existing)) {
      setFieldError('name', `Connection "${existing.name}" is still deleting. Wait for it to disappear before reconnecting.`)
      return
    }
    if (existing) {
      setFieldError('name', `Connection "${existing.name}" already exists.`)
      return
    }
    if (props.deletions.has('connection', desiredName)) {
      setFieldError('name', `Connection "${desiredName}" is still deleting. Wait for it to disappear before reconnecting.`)
      return
    }
    if (!isCurrentMutation(generation, expectedContext)) return
    const created = await api.connect(payload)
    trackEvent('code_connection_created', { provider: 'github', auth: payload.type })
    if (!isCurrentMutation(generation, expectedContext)) return
    toast('info', `Connection creation requested for ${created.name}.`)
    emit('created', created.name)
  } catch (e) {
    trackEvent('code_connection_failed', { provider: 'github', auth: payload.type, reason: failureReason(e) })
    if (isCurrentMutation(generation, expectedContext)) formError.value = errMessage(e)
  } finally {
    if (mounted && generation === mutationGeneration) submitting.value = false
  }
}

async function loadOAuthConfig(): Promise<void> {
  const generation = ++oauthGeneration
  const expectedContext = contextGeneration.value
  oauthLoading.value = true
  try {
    const config = await api.oauthConfig()
    if (!isCurrentOAuthRead(generation, expectedContext)) return
    const retryHadFocus = typeof document !== 'undefined' && oauthWarning.value?.contains(document.activeElement)
    oauthConfigError.value = null
    if (retryHadFocus) void nextTick(() => {
      if (isCurrentOAuthRead(generation, expectedContext) && document.activeElement === document.body) {
        heading.value?.focus({ preventScroll: true })
      }
    })
    oauthEnabled.value = config.enabled
    oauthStartURL.value = config.startURL || ''
  } catch (e) {
    if (!isCurrentOAuthRead(generation, expectedContext)) return
    oauthEnabled.value = false
    oauthStartURL.value = ''
    oauthConfigError.value = errMessage(e)
  } finally {
    if (isCurrentOAuthRead(generation, expectedContext)) {
      oauthLoaded.value = true
      oauthLoading.value = false
    }
  }
}

onMounted(() => {
  mounted = true
  void loadConnections()
  if (isGitHub.value) void loadOAuthConfig()
})
onUnmounted(() => {
  mounted = false
  readGeneration += 1
  oauthGeneration += 1
  mutationGeneration += 1
  clearOAuthWait()
})


watch(contextGeneration, () => {
  if (!mounted) return
  oauthLoaded.value = false
  oauthConfigError.value = null
  void loadConnections()
  if (isGitHub.value) void loadOAuthConfig()
})
</script>

<template>
  <section class="page k-create-page">
    <button class="k-btn k-btn--ghost k-back-action" type="button" :disabled="submitting" @click="cancel">
      <ArrowLeft :size="14" aria-hidden="true" /> Connections
    </button>
    <header class="k-create-header">
      <h2 ref="heading" class="k-create-title" tabindex="-1">{{ pageTitle }}</h2>
      <p class="k-create-description">Manage GitHub repositories from this workspace.</p>
    </header>

    <LoadingSkeleton v-if="loading && !loaded" label="Loading connections…" />
    <InlineNotification v-if="readError" tone="error" action-label="Retry connections" action-busy-label="Retrying connections…" :action-busy="loading" @action="loadConnections" :message="readError" />

    <div v-if="isGitHub && !oauthAuthorized" class="k-create-surface k-create-surface--guided">
      <div class="k-create-body k-create-body--guided code-create-body">
        <div class="k-create-fields code-create-fields">
          <span v-if="!oauthLoaded" class="muted" role="status" aria-live="polite">Checking GitHub sign-in…</span>
          <div v-else-if="oauthConfigError" ref="oauthWarning">
            <InlineNotification
              tone="error"
              action-label="Retry GitHub sign-in"
              action-busy-label="Retrying GitHub sign-in…"
              :action-busy="oauthLoading"
              @action="loadOAuthConfig"
            >
              GitHub sign-in configuration could not be loaded: {{ oauthConfigError }}
            </InlineNotification>
          </div>
          <p v-else-if="!oauthEnabled" class="muted">GitHub sign-in is unavailable. Go back to add a token manually.</p>
          <p v-else class="muted">GitHub opens in a new window. Authorize Railgrid there.</p>
          <p v-if="formError" class="error" role="alert">{{ formError }}</p>
        </div>
        <CreateGuidance
          v-if="oauthLoaded && oauthEnabled"
          title="After authorization"
          description="Review the GitHub owner, then create the connection."
        />
      </div>
      <div class="k-create-actions">
        <button class="k-btn k-btn--ghost" type="button" :disabled="submitting" @click="cancel">Cancel</button>
        <button v-if="oauthEnabled" class="k-btn k-btn--primary" :disabled="oauthBusy || !oauthLoaded" type="button" @click="connectGitHub">
          {{ oauthBusy ? 'Waiting for GitHub…' : 'Continue with GitHub' }}
        </button>
      </div>
    </div>

    <form v-if="method === 'token' || oauthAuthorized" class="k-create-surface k-create-surface--guided" :aria-busy="submitting" novalidate @submit.prevent="submit">
      <div class="k-create-body k-create-body--guided code-create-body">
        <div class="k-create-fields code-create-fields">
          <p v-if="oauthAuthorized" class="muted" role="status">
            GitHub authorized<span v-if="oauthLogin"> as <code>{{ oauthLogin }}</code></span>.
          </p>
          <label class="field" for="code-connection-name"><span class="field-label">Name in Railgrid</span><input id="code-connection-name" ref="nameInput" v-model="name" class="k-input" placeholder="my-github" autocomplete="off" required aria-required="true" :aria-invalid="fieldErrors.name ? 'true' : undefined" :aria-describedby="fieldErrors.name ? 'code-connection-name-error' : undefined" @input="clearFieldError('name')" /><span v-if="fieldErrors.name" id="code-connection-name-error" class="error" role="alert">{{ fieldErrors.name }}</span></label>
          <label class="field" for="code-connection-owner"><span class="field-label">GitHub owner (account or organization)</span><input id="code-connection-owner" ref="ownerInput" v-model="owner" class="k-input" placeholder="acme" autocomplete="off" required aria-required="true" :aria-invalid="fieldErrors.owner ? 'true' : undefined" :aria-describedby="fieldErrors.owner ? 'code-connection-owner-error' : undefined" @input="clearFieldError('owner')" /><span v-if="fieldErrors.owner" id="code-connection-owner-error" class="error" role="alert">{{ fieldErrors.owner }}</span></label>
          <label v-if="!oauthAuthorized" class="field" for="code-connection-token"><span class="field-label">Personal access token</span><input id="code-connection-token" ref="tokenInput" v-model="token" class="k-input" type="password" placeholder="ghp_…" autocomplete="new-password" required aria-required="true" :aria-invalid="fieldErrors.token ? 'true' : undefined" :aria-describedby="fieldErrors.token ? 'code-connection-token-error code-connection-token-hint' : 'code-connection-token-hint'" @input="clearFieldError('token')" /><span v-if="fieldErrors.token" id="code-connection-token-error" class="error" role="alert">{{ fieldErrors.token }}</span></label>
          <div v-if="!oauthAuthorized">
            <p id="code-connection-token-hint" class="muted">Use a token with access to the owner and repositories you want to manage.</p>
            <details class="muted">
              <summary>Token permissions</summary>
              <p>For a fine-grained token, select the resource owner and repositories. Grant <strong>Contents: read and write</strong> for code changes, <strong>Administration: read and write</strong> for repository management, and <strong>Workflows: read and write</strong> to edit GitHub Actions workflows.</p>
              <p>For a classic token, grant <code>repo</code>. Add <code>workflow</code> for GitHub Actions and App Studio builds or <code>delete_repo</code> to delete repositories. Viewing packages requires a classic token with <code>read:packages</code>.</p>
              <p>Check your organization’s token policy for approval and SSO requirements. <a href="https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens" target="_blank" rel="noopener noreferrer">GitHub token setup guide (opens in a new tab)</a></p>
            </details>
          </div>
          <label v-if="!oauthAuthorized" class="field"><span class="field-label">GitHub Enterprise Server API URL (optional)</span><input v-model="baseURL" class="k-input" placeholder="https://github.example.com/api/v3" autocomplete="url" /></label>
          <span v-if="formError" class="error" role="alert">{{ formError }}</span>
          <span v-if="submitting" class="sr-only" role="status" aria-live="polite">Creating connection…</span>
        </div>
        <CreateGuidance
          title="After you connect"
          description="Railgrid stores the credential as a workspace Secret. Check the connection page for validation status."
        />
      </div>
      <div class="k-create-actions">
        <button class="k-btn k-btn--ghost" type="button" :disabled="submitting" @click="cancel">Cancel</button>
        <button class="k-btn k-btn--primary" type="submit" :disabled="submitting || !loaded">{{ submitting ? 'Connecting…' : 'Create connection' }}</button>
      </div>
    </form>
  </section>
</template>
