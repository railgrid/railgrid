<script setup lang="ts">
// Railgrid Auth, v1 App Studio's settings section: the project's apps sign
// their users in with their Railgrid account through the access gate, which
// hands the app a hub-signed identity. Who may sign in is who may open the
// app: workspace members, and the people production is shared with, approved
// here (the same grants as Share's, written as the person signed in).
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { Loader2 } from 'lucide-vue-next'
import AIWorkbenchSection from '@portal/agentkit/AIWorkbenchSection.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@portal/portalkit/LoadingSkeleton.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { grantLabel, revokeGrant, shareGrant, sharingApi as api, validShareEmail, type ProjectAuthentication } from './sharing'
import {
  authenticationSupportKind,
  authenticationSupportIsError,
  authenticationSupportNotice,
  authenticationSupportStatus,
  authenticationSupportTone,
  hasPersistedProductionRuntime,
  shouldLoadAuthenticationGrants,
} from './authenticationState'
import type { RailgridContext, Project, ProjectPublishingGrant } from './types'

const props = defineProps<{ ctx: RailgridContext | null; project: Project }>()

const state = ref<ProjectAuthentication | null>(null)
const grants = ref<ProjectPublishingGrant[]>([])
const user = ref('')
const loading = ref(true)
const grantsLoading = ref(false)
const saving = ref(false)
const error = ref('')
const grantsError = ref('')
const grantsRetry = ref<HTMLButtonElement | null>(null)
const accessSection = ref<HTMLElement | null>(null)
const notice = ref('')
const grantsLoaded = ref(false)
const operation = ref<'enable' | 'disable' | 'approve' | 'revoke' | null>(null)
const operationGrantName = ref('')
const errorSource = ref<'authentication' | 'grants' | 'action' | null>(null)
let generation = 0

const supportNotice = computed(() => authenticationSupportNotice(state.value))
const supportIsError = computed(() => authenticationSupportIsError(state.value))
const supportStatus = computed(() => authenticationSupportStatus(state.value))
const supportTone = computed(() => authenticationSupportTone(state.value))
const authenticationSummary = computed(() => {
  if (loading.value) return 'Checking…'
  return state.value?.enabled ? 'Enabled' : supportStatus.value
})
const productionRuntimeExists = computed(() => hasPersistedProductionRuntime(state.value?.environments))
const productionAppID = computed(() => state.value?.appId || `${props.project.uid}/production`)

function contextKey(): string {
  return JSON.stringify([
    props.project.uid,
    props.project.name,
    props.ctx?.cluster,
    props.ctx?.user?.id,
  ])
}

function isCurrent(current: number, key: string): boolean {
  return current === generation && key === contextKey()
}

function clearFeedback(options: { keepGrantsError?: boolean } = {}) {
  error.value = ''
  errorSource.value = null
  if (!options.keepGrantsError) grantsError.value = ''
  notice.value = ''
}

async function load() {
  const current = ++generation
  const key = contextKey()
  loading.value = true
  state.value = null
  grants.value = []
  grantsLoaded.value = false
  grantsLoading.value = false
  operationGrantName.value = ''
  clearFeedback()
  try {
    const result = await api.getAuthentication(props.ctx, props.project.name)
    if (isCurrent(current, key)) state.value = result
  } catch (e) {
    if (isCurrent(current, key)) {
      error.value = e instanceof Error ? e.message : String(e)
      errorSource.value = 'authentication'
    }
  } finally {
    if (isCurrent(current, key)) loading.value = false
  }
}

async function loadGrants(force = false) {
  const currentState = state.value
  if (!currentState?.enabled || saving.value || grantsLoading.value || (grantsLoaded.value && !force)) return
  if (!shouldLoadAuthenticationGrants(currentState.environments)) {
    grantsLoaded.value = true
    return
  }

  const current = generation
  const key = contextKey()
  grantsLoading.value = true
  const retryHadFocus = typeof document !== 'undefined' && grantsRetry.value === document.activeElement
  error.value = ''
  errorSource.value = null
  notice.value = ''
  try {
    const response = await api.listGrants(props.ctx, props.project.name, 'authentication-grants')
    if (isCurrent(current, key) && state.value === currentState) {
      grants.value = response
      grantsLoaded.value = true
      const restoreFocus = retryHadFocus && grantsRetry.value === document.activeElement
      grantsError.value = ''
      if (restoreFocus) {
        await nextTick()
        if (isCurrent(current, key) && document.activeElement === document.body) accessSection.value?.querySelector<HTMLElement>('summary')?.focus()
      }
    }
  } catch (e) {
    if (isCurrent(current, key) && state.value === currentState) {
      grantsError.value = e instanceof Error ? e.message : String(e)
      error.value = grantsError.value
      errorSource.value = 'grants'
    }
  } finally {
    if (isCurrent(current, key) && state.value === currentState) grantsLoading.value = false
  }
}

function onAccessToggle(open: boolean) {
  if (open) void loadGrants()
}

async function configure() {
  const currentState = state.value
  if (!currentState || saving.value) return

  const enable = !currentState.enabled
  if (enable && !currentState.supported) return

  const current = generation
  const key = contextKey()
  const projectName = props.project.name
  if (!enable) {
    const supportKind = authenticationSupportKind(currentState)
    const confirmed = await confirmDialog({
      title: 'Disable Railgrid Auth?',
      message: currentState.supported
        ? 'Turning off Railgrid Auth can stop sign-in and cause protected routes to reject requests. You can turn it back on while this template supports it.'
        : supportKind === 'pending' || supportKind === 'unknown'
          ? 'Turning off Railgrid Auth can stop sign-in and cause protected routes to reject requests. This template’s support check is incomplete, so check again before disabling it if you may need to turn it back on.'
          : 'Turning off Railgrid Auth can stop sign-in and cause protected routes to reject requests. This template does not currently have verified support, so you cannot turn it back on until its Railgrid Auth support is restored.',
      confirmLabel: 'Disable Railgrid Auth',
      danger: true,
    })
    if (!confirmed || !isCurrent(current, key) || state.value !== currentState || props.project.name !== projectName) return
  }
  if (!isCurrent(current, key) || state.value !== currentState) return

  saving.value = true
  operation.value = enable ? 'enable' : 'disable'
  clearFeedback({ keepGrantsError: true })
  try {
    const result = await api.configureAuthentication(props.ctx, props.project.name, enable)
    if (isCurrent(current, key)) {
      state.value = result
      grantsLoading.value = false
      grantsError.value = ''
      notice.value = result.enabled
        ? 'Railgrid Auth is enabled. Set up or review sign-in in your app.'
        : 'Railgrid Auth is disabled. Apps that use it may no longer accept sign-ins.'
      if (!result.enabled) {
        grants.value = []
        grantsLoaded.value = false
      }
    }
  } catch (e) {
    if (isCurrent(current, key)) {
      error.value = e instanceof Error ? e.message : String(e)
      errorSource.value = 'action'
    }
  } finally {
    if (isCurrent(current, key)) {
      saving.value = false
      operation.value = null
    }
  }
}

async function approve() {
  const submittedUser = user.value.trim()
  if (!validShareEmail(submittedUser) || saving.value || grantsLoading.value || !productionRuntimeExists.value) return
  const current = generation
  const key = contextKey()
  saving.value = true
  operation.value = 'approve'
  clearFeedback({ keepGrantsError: true })
  try {
    const result = await shareGrant(props.ctx, props.project.name, 'authentication-grants', submittedUser, productionAppID.value)
    if (isCurrent(current, key)) {
      grants.value = result
      grantsLoaded.value = true
      user.value = ''
      notice.value = 'Production app sign-in approved.'
    }
  } catch (e) {
    if (isCurrent(current, key)) {
      error.value = e instanceof Error ? e.message : String(e)
      errorSource.value = 'action'
    }
  } finally {
    if (isCurrent(current, key)) {
      saving.value = false
      operation.value = null
    }
  }
}

async function revoke(grant: ProjectPublishingGrant) {
  if (saving.value) return
  const current = generation
  const key = contextKey()
  saving.value = true
  operation.value = 'revoke'
  operationGrantName.value = grant.name
  clearFeedback({ keepGrantsError: true })
  try {
    await revokeGrant(props.ctx, grant.name)
    if (isCurrent(current, key)) {
      grants.value = grants.value.filter((g) => g.name !== grant.name)
      grantsLoaded.value = true
      notice.value = 'Sign-in approval removed: they can no longer open Production either. Existing sessions expire within 15 minutes.'
    }
  } catch (e) {
    if (isCurrent(current, key)) {
      error.value = e instanceof Error ? e.message : String(e)
      errorSource.value = 'action'
    }
  } finally {
    if (isCurrent(current, key)) {
      saving.value = false
      operation.value = null
      operationGrantName.value = ''
    }
  }
}

function retry() {
  if (errorSource.value === 'grants') void loadGrants(true)
  else void load()
}

watch(
  contextKey,
  () => {
    saving.value = false
    operation.value = null
    operationGrantName.value = ''
    user.value = ''
    void load()
  },
  { immediate: true },
)
onBeforeUnmount(() => { generation++ })
</script>

<template>
  <AIWorkbenchSection
    title="Railgrid Auth"
    heading-id="project-auth-heading"
    description="Let people sign in to your app with their Railgrid account."
    disclosure
    :summary="authenticationSummary"
    :aria-busy="loading || saving || grantsLoading"
  >

    <LoadingSkeleton v-if="loading" label="Checking Railgrid Auth…" compact />

    <template v-else-if="state">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <StatusBadge :status="state.enabled ? 'Enabled' : supportStatus" :tone="state.enabled ? 'success' : supportTone" />
        <button
          v-if="state.enabled"
          type="button"
          class="k-btn"
          :disabled="saving"
          @click="configure"
        >
          <Loader2 v-if="operation === 'disable'" class="h-4 w-4 k-spin" aria-hidden="true" />
          {{ operation === 'disable' ? 'Disabling Railgrid Auth…' : 'Disable Railgrid Auth' }}
        </button>
        <button
          v-else-if="state.supported"
          type="button"
          class="k-btn k-btn--primary"
          :disabled="saving"
          @click="configure"
        >
          <Loader2 v-if="operation === 'enable'" class="h-4 w-4 k-spin" aria-hidden="true" />
          {{ operation === 'enable' ? 'Enabling Railgrid Auth…' : 'Enable Railgrid Auth' }}
        </button>
      </div>

      <template v-if="!state.enabled && !state.supported">
        <p
          v-if="supportNotice"
          :role="supportIsError ? 'alert' : 'status'"
          class="max-w-[70ch] text-[12px] leading-5"
          :class="supportIsError ? 'text-danger' : 'text-text-muted'"
        >{{ supportNotice }}</p>
        <button
          v-if="supportStatus === 'Checking support' || supportStatus === 'Support status unavailable'"
          type="button"
          class="k-btn justify-self-start"
          :disabled="loading || saving"
          @click="load"
        >
          Check again
        </button>
      </template>

      <template v-else-if="!state.enabled && state.supported">
        <p class="max-w-[70ch] text-[12px] leading-5 text-text-muted">This project’s development template supports Railgrid Auth.</p>
        <div class="grid gap-2 border-t border-border-subtle pt-3">
          <h4 class="text-[13px] font-semibold text-text-primary">Enabling auth is the first step</h4>
          <p class="max-w-[70ch] text-[12px] leading-5 text-text-muted">Set up or review sign-in and access checks in your app after enabling Railgrid Auth.</p>
        </div>
      </template>

      <p
        v-if="state.enabled && supportNotice"
        :role="supportIsError ? 'alert' : 'status'"
        class="max-w-[70ch] text-[12px] leading-5"
        :class="supportIsError ? 'text-danger' : 'text-text-muted'"
      >{{ supportNotice }}</p>

      <template v-if="state.enabled">
        <div class="grid gap-2 border-t border-border-subtle pt-4">
          <div>
            <h4 class="text-[13px] font-semibold text-text-primary">Set up or review sign-in</h4>
            <p class="mt-1 max-w-[70ch] text-[12px] leading-5 text-text-muted">Enabling Railgrid Auth does not add a sign-in screen or access checks to your app.</p>
          </div>
          <p class="max-w-[70ch] text-[12px] leading-5 text-text-muted">Ask the project's assistant to add sign-in with the railgrid-auth skill: a sign-in link, an <code>/api/me</code> route, and ownership checks keyed by the signed user ID.</p>
        </div>

        <div ref="accessSection">
        <AIWorkbenchSection title="Who can sign in" disclosure @update:open="onAccessToggle">
            <p class="max-w-[70ch] text-[12px] leading-5 text-text-muted">Workspace members can sign in. Approve other people for the Production app by the email they sign in to Railgrid with; it does not add them to the workspace, and they can open Production too. The development preview signs in workspace members only.</p>

            <ul v-if="state.environments.length" class="grid gap-1 text-[11px] text-text-secondary" aria-label="Railgrid Auth runtime status">
              <li v-for="env in state.environments" :key="env.environment" class="flex flex-wrap items-center gap-x-2">
                <span>{{ env.environment === 'development' ? 'Development' : env.environment === 'production' ? 'Production' : env.environment }}:</span>
                <span class="font-mono text-[10px] text-text-muted">{{ env.runtimeReady ? 'Runtime configured' : env.message ? 'Gate not ready' : env.configured ? 'Runtime starting' : 'Configuration pending' }}</span>
                <span v-if="env.message" class="basis-full text-[11px] text-warning">{{ env.message }}</span>
              </li>
            </ul>

            <p v-if="!productionRuntimeExists" class="text-[12px] leading-5 text-text-muted">Deploy Production before approving additional app users.</p>
            <form v-else class="flex flex-wrap items-end gap-2" @submit.prevent="approve">
              <label class="grid min-w-0 flex-1 gap-1.5">
                <span class="text-[12px] font-medium text-text-secondary">Email</span>
                <input v-model="user" type="email" class="k-input" autocomplete="off" placeholder="name@company.com" :disabled="saving" />
              </label>
              <button type="submit" class="k-btn" :disabled="saving || grantsLoading || !validShareEmail(user)">
                <Loader2 v-if="operation === 'approve'" class="h-4 w-4 k-spin" aria-hidden="true" />
                {{ operation === 'approve' ? 'Approving…' : 'Approve sign-in' }}
              </button>
            </form>

            <LoadingSkeleton v-if="grantsLoading && !grantsError" label="Loading sign-in approvals…" compact />
            <div v-else-if="grantsError" class="grid justify-items-start gap-2" role="alert">
              <p class="text-[12px] leading-5 text-danger">Could not load Production sign-in approvals: {{ grantsError }}</p>
              <button ref="grantsRetry" type="button" class="k-btn" :aria-disabled="grantsLoading || saving" @click="loadGrants(true)">{{ grantsLoading ? 'Retrying…' : 'Retry' }}</button>
              <span v-if="grantsLoading" role="status" class="text-[12px] text-text-muted">Retrying sign-in approvals…</span>
            </div>
            <ul v-else-if="grants.length" class="grid gap-2" aria-label="Users approved to sign in to the Production app">
              <li v-for="grant in grants" :key="grant.name" class="flex flex-wrap items-center justify-between gap-3 text-[12px]">
                <span class="min-w-0 break-all text-text-secondary" :title="grant.user">{{ grantLabel(grant) }}</span>
                <button type="button" class="k-btn shrink-0" :disabled="saving" @click="revoke(grant)">
                  <Loader2 v-if="operation === 'revoke' && operationGrantName === grant.name" class="h-4 w-4 k-spin" aria-hidden="true" />
                  {{ operation === 'revoke' && operationGrantName === grant.name ? 'Removing…' : 'Remove approval' }}
                </button>
              </li>
            </ul>
            <p v-else-if="grantsLoaded && productionRuntimeExists" role="status" class="text-[12px] leading-5 text-text-muted">No additional users are approved to sign in to the Production app.</p>
        </AIWorkbenchSection>
        </div>
      </template>
    </template>

    <InlineNotification v-if="error && errorSource !== 'grants'" tone="error" :message="error" />
    <InlineNotification v-else-if="notice" tone="success" :message="notice" />
    <button v-if="errorSource === 'authentication'" type="button" class="k-btn justify-self-start" :disabled="loading || saving" @click="retry">Retry</button>
  </AIWorkbenchSection>
</template>
