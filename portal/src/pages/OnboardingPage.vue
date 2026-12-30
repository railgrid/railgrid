<!--
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
-->

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { Building2, Loader2, User } from 'lucide-vue-next'
import { useRouter } from 'vue-router'
import AuthShell from '@/components/AuthShell.vue'
import { authFetch } from '@/auth/session'
import { listRows, organizationRow, organizationsURL, workspaceRow, workspacesURL, type TenancyObject } from '@/lib/tenancyApi'
import { authSessionRevision } from '@/auth/token'
import { requestIdV7, reusableRequestId } from '@/lib/requestId'
import { readOrganizationWorkspace } from '@/router/landingPreference'
import { preferredWorkspace } from '@/router/workspaceEntry'
import { useAuthStore } from '@/stores/auth'
import { useTenantStore } from '@/stores/tenant'
import { trackEvent } from '@/telemetry/track'

const auth = useAuthStore()
const tenant = useTenantStore()
const router = useRouter()
const session = authSessionRevision()
const draftKey = `railgrid:portal:organization-setup:${auth.user?.userId || ''}`

interface Draft {
  name: string
  requestId: string
  org?: string
}

function readDraft(): Draft | null {
  try {
    const value = JSON.parse(sessionStorage.getItem(draftKey) || 'null')
    return auth.user?.userId && typeof value?.name === 'string' && typeof value.requestId === 'string' ? value : null
  } catch { return null }
}

const draft = ref(readDraft())
const startWith = ref(draft.value ? 'organization' : 'personal')
const name = ref(draft.value?.name || '')
const createdOrg = ref(draft.value?.org || '')
const error = ref('')
const busy = ref(false)
const status = ref('')
const lifetime = new AbortController()

const current = () => !lifetime.signal.aborted && authSessionRevision() === session
onBeforeUnmount(() => lifetime.abort())

function saveDraft(value: Draft | null) {
  draft.value = value
  if (!auth.user?.userId) return
  try {
    if (value) sessionStorage.setItem(draftKey, JSON.stringify(value))
    else sessionStorage.removeItem(draftKey)
  } catch { /* The in-memory draft still supports retry. */ }
}

const valid = computed(() => startWith.value === 'personal' || !!name.value.trim())
const submitLabel = computed(() => startWith.value === 'personal' || createdOrg.value ? 'Continue' : 'Create organization')

const startOptions = [
  {
    value: 'personal' as const,
    label: 'Personal workspace',
    description: 'Start immediately in your own private workspace.',
    icon: User,
  },
  {
    value: 'organization' as const,
    label: 'Create an organization',
    description: 'Set up a shared space for your team and workspaces.',
    icon: Building2,
  },
]

async function readOnboardingList<T>(path: string, message: string, row: (object: TenancyObject) => T): Promise<T[]> {
  const signal = AbortSignal.any([lifetime.signal, AbortSignal.timeout(12_000)])
  try {
    const response = await authFetch(path, { signal })
    if (response.ok) return await listRows(response, row)
  } catch {
    // Keep network and timeout errors actionable on the setup form.
  }
  throw new Error(message)
}

// Every wait on this page shares one budget rather than nesting its own.
async function openWorkspace(org: string, deadline = Date.now() + 60_000) {
  status.value = 'Preparing your workspace…'
  const remembered = readOrganizationWorkspace(auth.user, org)
  while (current() && Date.now() < deadline) {
    const workspaces = await readOnboardingList(
      workspacesURL(org),
      'Unable to load your workspace. Try again.',
      object => workspaceRow(object, org),
    )
    if (!current()) return false
    const workspace = preferredWorkspace(workspaces, remembered)
    if (workspace) {
      const failure = await router.replace({ name: 'dashboard', params: { orgID: org, workspaceID: workspace.uuid } })
      if (failure && current()) throw new Error('Unable to open your workspace. Try again.')
      return !failure
    }
    await delay()
  }
  if (current()) throw new Error('Your workspace is still being prepared. Try again.')
  return false
}

function delay() {
  return new Promise<void>(resolve => setTimeout(resolve, 2_000))
}

async function openPersonalWorkspace(): Promise<boolean> {
  status.value = 'Preparing your personal workspace…'
  const deadline = Date.now() + 60_000
  while (current() && Date.now() < deadline) {
    const organizations = await readOnboardingList(organizationsURL(), 'Unable to load organizations. Try again.', organizationRow)
    if (!current()) return false
    const personal = organizations.find(org => org.personal)
    if (personal) {
      return await openWorkspace(personal.uuid, deadline)
    }
    await delay()
  }
  if (current()) throw new Error('Your personal workspace is still being prepared. Try again.')
  return false
}

async function submit() {
  if (busy.value || !valid.value) return
  const organizationName = name.value.trim()
  const start = startWith.value === 'personal' ? 'personal' : 'organization'
  busy.value = true
  error.value = ''
  trackEvent('onboarding_started', { start })
  try {
    if (startWith.value === 'personal') {
      const opened = await openPersonalWorkspace()
      if (opened && authSessionRevision() === session) trackEvent('onboarding_completed', { start })
      return
    }
    if (!createdOrg.value) {
      status.value = 'Creating your organization…'
      // A request that was already sent may have created the organization
      // even if its response never arrived, so its key is kept for the whole
      // attempt and the name stays locked (see the template) until Start over.
      const requestId = reusableRequestId(draft.value?.requestId) || requestIdV7()
      saveDraft({ name: organizationName, requestId })
      const org = await tenant.createOrg(organizationName, requestId)
      if (!current()) return
      if (!org) throw new Error(tenant.error || 'Unable to create your organization.')
      createdOrg.value = org.uuid
      saveDraft({ name: organizationName, requestId, org: org.uuid })
    }
    const opened = await openWorkspace(createdOrg.value)
    if (opened && authSessionRevision() === session) {
      saveDraft(null)
      trackEvent('onboarding_completed', { start })
    }
  } catch (err) {
    if (!current()) return
    trackEvent('onboarding_failed', { start })
    error.value = err instanceof Error ? err.message : 'Unable to continue. Try again.'
    if (createdOrg.value && !(await draftOrgUsable(createdOrg.value)) && current()) {
      startOver('That organization is no longer available. Start again to create a new one.')
    }
  } finally {
    if (current()) {
      status.value = ''
      busy.value = false
    }
  }
}

// A recorded organization locks the form only while it is still usable: it
// may have been deleted elsewhere, or its creator may no longer administer it.
async function draftOrgUsable(org: string): Promise<boolean> {
  try {
    const response = await authFetch(organizationsURL(org), {
      signal: AbortSignal.any([lifetime.signal, AbortSignal.timeout(12_000)]),
    })
    if (response.status === 403 || response.status === 404) return false
    if (!response.ok) return true
    const row = organizationRow(await response.json())
    return row.uuid === org && row.role === 'admin'
  } catch {
    // Unknown is not gone: keep the draft and let the user retry.
    return true
  }
}

function startOver(message = '') {
  saveDraft(null)
  createdOrg.value = ''
  error.value = message
}

onMounted(() => {
  if (!createdOrg.value) return
  const org = createdOrg.value
  void draftOrgUsable(org).then(usable => {
    if (!usable && current() && createdOrg.value === org) startOver('That organization is no longer available. Start again to create a new one.')
  })
})
</script>

<template>
  <AuthShell>
    <section aria-labelledby="onboarding-heading">
      <h1 id="onboarding-heading" class="text-2xl font-semibold tracking-[-0.025em] text-text-primary">
        Where do you want to start?
      </h1>
      <p class="mt-2 text-sm/5 text-balance text-text-secondary">
        You can create or join more organizations anytime.
      </p>

      <form class="mt-6 flex flex-col gap-4" @submit.prevent="submit">
        <div class="flex flex-col gap-2.5 text-left" role="radiogroup" aria-label="Start with">
          <button
            v-for="option in startOptions"
            :key="option.value"
            type="button"
            role="radio"
            :aria-checked="startWith === option.value"
            :disabled="busy || !!createdOrg"
            class="flex w-full items-start gap-3 rounded-lg border px-4 py-3.5 text-left transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:opacity-60"
            :class="startWith === option.value
              ? 'border-accent bg-accent-subtle/40 shadow-[0_0_0_3px_var(--color-accent-subtle)]'
              : 'border-border-default bg-surface-raised hover:bg-surface-hover'"
            @click="startWith = option.value"
          >
            <span
              class="inline-flex size-[34px] shrink-0 items-center justify-center rounded-md"
              :class="startWith === option.value ? 'bg-accent-subtle text-accent' : 'bg-surface-overlay text-text-secondary'"
              aria-hidden="true"
            >
              <component :is="option.icon" class="size-[17px]" :stroke-width="1.75" />
            </span>
            <span class="min-w-0 flex-1">
              <span class="block text-sm font-semibold leading-snug text-text-primary">{{ option.label }}</span>
              <span class="mt-0.5 block text-[12.5px] leading-snug text-text-secondary">{{ option.description }}</span>
            </span>
            <span
              class="mt-0.5 inline-flex size-[18px] shrink-0 items-center justify-center rounded-full border-[1.5px]"
              :class="startWith === option.value ? 'border-accent' : 'border-border-default'"
              aria-hidden="true"
            >
              <span v-if="startWith === option.value" class="size-2 rounded-full bg-accent" />
            </span>
          </button>
        </div>

        <label v-if="startWith === 'organization'" class="flex flex-col gap-1.5 text-left">
          <span class="text-xs font-medium text-text-secondary">Organization name</span>
          <input
            v-model="name"
            class="k-input min-h-11 w-full"
            placeholder="e.g. Acme Platform"
            required
            :readonly="!!createdOrg || !!draft"
            :disabled="busy"
          />
        </label>

        <p role="status" class="sr-only">{{ status }}</p>
        <p v-if="error" role="alert" class="rounded-md border border-danger/30 bg-danger-subtle px-3 py-2 text-left text-[13px] font-medium text-danger">
          {{ error }}
        </p>

        <div class="flex flex-col gap-2.5">
          <button
            type="submit"
            class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold"
            :disabled="busy || !valid"
            :aria-busy="busy"
          >
            <Loader2 v-if="busy" class="size-4 animate-spin" aria-hidden="true" />
            {{ status || submitLabel }}
          </button>
          <button
            v-if="(createdOrg || draft) && error && !busy"
            type="button"
            class="k-btn k-btn--ghost min-h-11 w-full text-sm font-medium"
            data-track="onboarding_reset"
            @click="startOver()"
          >
            Start over
          </button>
        </div>
      </form>
    </section>
  </AuthShell>
</template>
