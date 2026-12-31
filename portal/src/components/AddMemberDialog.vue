<script setup lang="ts">
import FormSelect from '@/portalkit/FormSelect.vue'
import ModalDialog from '@/portalkit/ModalDialog.vue'

import { computed, nextTick, onBeforeUnmount, ref, useId, watch } from 'vue'
import type { RouteLocationRaw } from 'vue-router'
import { ArrowRight, Loader2, User as UserIcon } from 'lucide-vue-next'
import type { MemberRow, WorkspaceRow } from '@/stores/tenant'
import { useUserSuggestions, type UserSuggestion } from '@/composables/useUserSuggestions'

const INVITE_EMAIL_RE = /^[^@\s]+@[^@\s]+\.[^@\s]+$/

const props = defineProps<{
  members: MemberRow[]
  workspaces?: WorkspaceRow[]
  scope: 'organization' | 'workspace'
  scopeName: string
  organizationName: string
  organizationSettingsPath?: string
  canManageOrganization?: boolean
  planLimitReached?: boolean
  reviewPlansPath?: RouteLocationRaw
  add: (
    user: string,
    role: 'admin' | 'member',
    options?: { invite?: boolean; workspaces?: string[] },
  ) => Promise<boolean>
  errorMessage?: string | null
}>()
const emit = defineEmits<{ close: [] }>()
const newUser = ref('')
const newRole = ref<'admin' | 'member'>('member')
const selectedWorkspaces = ref<string[]>([])
const busy = ref(false)
const submittingAsInvite = ref(false)
const error = ref('')
const roleOptions = [
  { value: 'member', label: 'Member' },
  { value: 'admin', label: 'Admin' },
] as const
const eligibleWorkspaces = computed(() =>
  props.scope === 'organization'
    ? (props.workspaces ?? []).filter((ws) => ws.type !== 'Addon' && ws.role === 'admin')
    : [],
)
watch(eligibleWorkspaces, (list) => {
  const allowed = new Set(list.map((ws) => ws.uuid))
  const next = selectedWorkspaces.value.filter((uuid) => allowed.has(uuid))
  if (next.length !== selectedWorkspaces.value.length) selectedWorkspaces.value = next
})
const roleHelp = computed(() => {
  if (props.scope === 'organization') {
    return newRole.value === 'admin'
      ? 'Admins manage organization members and settings, and have administrative access to all its workspaces.'
      : eligibleWorkspaces.value.length > 0
        ? 'Members can access the organization and any workspaces selected below.'
        : 'Members can access the organization. Access to each workspace must be granted separately.'
  }
  return newRole.value === 'admin'
    ? 'Admins have full workspace access and can manage its members and settings.'
    : 'Members can edit resources in this workspace.'
})
const id = useId()
let disposed = false

const { suggestions: foundUsers, settled: suggestionsSettled } = useUserSuggestions(newUser)
const trimmedUser = computed(() => newUser.value.trim())
const normalizedUser = computed(() => trimmedUser.value.toLowerCase())
const isEmailInput = computed(() => INVITE_EMAIL_RE.test(trimmedUser.value))
const matchingMember = computed(() => {
  const q = normalizedUser.value
  if (!q) return null
  return props.members.find((member) =>
    member.user.toLowerCase() === q
    || (member.email ?? '').toLowerCase() === q
    || (member.rbacIdentity ?? '').toLowerCase() === q,
  ) ?? null
})
const alreadyMember = computed(() => !!matchingMember.value)
const matchedSuggestion = computed(() => {
  const q = normalizedUser.value
  if (!q) return null
  return foundUsers.value.find((person) =>
    person.user.toLowerCase() === q
    || person.memberId.toLowerCase() === q
    || (person.email ?? '').toLowerCase() === q,
  ) ?? null
})
const matchedActiveSuggestion = computed(() =>
  matchedSuggestion.value && !matchedSuggestion.value.pending ? matchedSuggestion.value : null,
)
const matchedPendingSuggestion = computed(() =>
  matchedSuggestion.value?.pending === true ? matchedSuggestion.value : null,
)
const isConfirmedNewInvite = computed(() =>
  isEmailInput.value && !alreadyMember.value && !matchedSuggestion.value && suggestionsSettled.value,
)
const isInviteAction = computed(() =>
  !alreadyMember.value && (!!matchedPendingSuggestion.value || isConfirmedNewInvite.value),
)
const userHelpText = computed(() => {
  if (matchingMember.value) {
    return matchingMember.value.pending
      ? `Already invited to this ${props.scope}.`
      : `Already a member of this ${props.scope}.`
  }
  if (matchedPendingSuggestion.value) return "Already invited to Railgrid — we'll grant access here and activate it on first SSO sign-in."
  if (matchedActiveSuggestion.value) return 'Existing account — will be added immediately.'
  if (isConfirmedNewInvite.value) return "No account yet — we'll reserve their spot and activate access on first SSO sign-in."
  if (isEmailInput.value) return 'Existing accounts are added right away; new emails reserve a spot until first SSO sign-in.'
  return "Use an existing user's email, a member ID, or invite someone new by email."
})
const dialogTitle = computed(() => (busy.value ? submittingAsInvite.value : isInviteAction.value) ? 'Invite member' : `Add ${props.scope} member`)
const submitLabel = computed(() => {
  if (busy.value) return submittingAsInvite.value ? 'Inviting…' : 'Adding…'
  return isInviteAction.value ? 'Invite member' : 'Add member'
})
const suggestions = computed(() => {
  const existing = new Set(props.members.map((member) => member.user))
  return foundUsers.value.filter((person) => !existing.has(person.user))
})
const suggestionsOpen = ref(false)
const activeSuggestion = ref(-1)
const showSuggestions = computed(() => suggestionsOpen.value && suggestions.value.length > 0)
const listboxId = `${id}-suggestions`
const formId = `${id}-form`
const descriptionText = computed(() => props.scope === 'workspace'
  ? `Workspace: ${props.scopeName} · Organization: ${props.organizationName}`
  : `Organization: ${props.organizationName}`)

function suggestionId(index: number): string {
  return `${listboxId}-option-${index}`
}

function pickSuggestion(person: UserSuggestion) {
  newUser.value = person.memberId
  suggestionsOpen.value = false
  activeSuggestion.value = -1
}

function toggleWorkspace(uuid: string, checked: boolean) {
  if (checked) {
    if (!selectedWorkspaces.value.includes(uuid)) selectedWorkspaces.value = [...selectedWorkspaces.value, uuid]
  } else {
    selectedWorkspaces.value = selectedWorkspaces.value.filter((item) => item !== uuid)
  }
}

function onUserKeydown(event: KeyboardEvent) {
  if (event.key === 'Escape' && showSuggestions.value) {
    event.preventDefault()
    event.stopPropagation()
    suggestionsOpen.value = false
    activeSuggestion.value = -1
    return
  }
  if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
    if (!suggestions.value.length) return
    event.preventDefault()
    suggestionsOpen.value = true
    const count = suggestions.value.length
    activeSuggestion.value = activeSuggestion.value < 0
      ? (event.key === 'ArrowDown' ? 0 : count - 1)
      : (activeSuggestion.value + (event.key === 'ArrowDown' ? 1 : -1) + count) % count
  } else if (event.key === 'Enter' && showSuggestions.value && activeSuggestion.value >= 0) {
    event.preventDefault()
    const person = suggestions.value[activeSuggestion.value]
    if (person) pickSuggestion(person)
  }
}

function close() {
  if (busy.value || disposed) return
  emit('close')
}

async function submit() {
  const user = trimmedUser.value
  if (!user || alreadyMember.value || busy.value || disposed) return
  suggestionsOpen.value = false
  submittingAsInvite.value = isInviteAction.value
  busy.value = true
  error.value = ''
  try {
    const eligibleIDs = new Set(eligibleWorkspaces.value.map((ws) => ws.uuid))
    const workspaces = props.scope === 'organization' && newRole.value === 'member'
      ? selectedWorkspaces.value.filter((uuid) => eligibleIDs.has(uuid))
      : []
    const ok = await props.add(user, newRole.value, {
      invite: isEmailInput.value,
      workspaces,
    })
    await nextTick()
    if (disposed) return
    busy.value = false
    if (ok) close()
    else error.value = props.errorMessage || 'Unable to add this member. Check their email or member ID and try again.'
  } catch (cause) {
    if (disposed) return
    error.value = cause instanceof Error ? cause.message : 'Unable to add this member. Try again.'
  } finally {
    if (!disposed) busy.value = false
  }
}

onBeforeUnmount(() => {
  disposed = true
})
</script>

<template>
  <ModalDialog
    :open="true"
    :title="dialogTitle"
    :description="descriptionText"
    :busy="busy"
    :dismissible="!busy"
    @close="close"
  >
    <form :id="formId" @submit.prevent="submit">
      <div>
        <label :for="`${id}-user`" class="mb-2 block text-sm font-medium text-text-primary">Email or member ID</label>
        <div class="relative">
          <input
            :id="`${id}-user`"
            v-model="newUser"
            class="k-input"
            placeholder="e.g. person@example.com"
            role="combobox"
            aria-autocomplete="list"
            :aria-expanded="showSuggestions"
            :aria-controls="listboxId"
            :aria-activedescendant="showSuggestions && activeSuggestion >= 0 ? suggestionId(activeSuggestion) : undefined"
            :aria-describedby="`${id}-user-help`"
            :aria-invalid="alreadyMember ? 'true' : undefined"
            autocomplete="off"
            autofocus
            required
            :disabled="busy"
            @input="suggestionsOpen = true; activeSuggestion = -1"
            @keydown="onUserKeydown"
            @blur="suggestionsOpen = false"
          />
          <div
            v-show="showSuggestions"
            :id="listboxId"
            role="listbox"
            aria-label="Matching people"
            class="k-menu absolute left-0 right-0 top-full z-20 mt-1"
          >
            <div
              v-for="(person, index) in suggestions"
              :id="suggestionId(index)"
              :key="person.user"
              role="option"
              :aria-selected="index === activeSuggestion"
              class="k-menu-item cursor-pointer"
              :class="{ 'is-selected': index === activeSuggestion }"
              @mousedown.prevent="pickSuggestion(person)"
            >
              <UserIcon class="h-3.5 w-3.5 shrink-0 text-text-muted" :stroke-width="1.75" aria-hidden="true" />
              <span class="min-w-0 truncate text-sm text-text-primary">{{ person.memberId }}</span>
              <span v-if="person.displayName && person.displayName !== person.memberId && !person.pending" class="min-w-0 truncate text-xs text-text-muted">{{ person.displayName }}</span>
              <span v-if="person.pending" class="k-badge k-badge--warning k-badge--label ml-auto shrink-0">Pending</span>
            </div>
          </div>
        </div>
        <p
          :id="`${id}-user-help`"
          class="mt-2 text-xs"
          :class="alreadyMember ? 'text-danger' : 'text-text-secondary'"
        >{{ userHelpText }}</p>
      </div>

      <div class="mt-4">
        <label :id="`${id}-role-label`" :for="`${id}-role`" class="mb-2 block text-sm font-medium text-text-primary">Role</label>
        <FormSelect
          :id="`${id}-role`"
          v-model="newRole"
          :options="roleOptions"
          :disabled="busy"
          :labelledby="`${id}-role-label`"
          :describedby="`${id}-role-help`"
        />
        <p :id="`${id}-role-help`" class="mt-2 text-xs text-text-secondary">{{ roleHelp }}</p>
      </div>

      <fieldset
        v-if="scope === 'organization' && newRole === 'member' && eligibleWorkspaces.length > 0"
        class="mt-4 border-0 p-0"
      >
        <legend class="mb-2 flex w-full items-baseline justify-between gap-2 text-sm font-medium text-text-primary">
          <span>Workspaces</span>
          <span class="text-xs font-normal text-text-muted">Optional</span>
        </legend>
        <div class="flex flex-wrap items-center gap-x-4 gap-y-2 rounded-md border border-border-subtle bg-surface px-3 py-2.5">
          <label
            v-for="ws in eligibleWorkspaces"
            :key="ws.uuid"
            class="inline-flex cursor-pointer items-center gap-2 text-xs text-text-primary"
          >
            <input
              type="checkbox"
              class="h-3.5 w-3.5 rounded-sm accent-accent"
              :checked="selectedWorkspaces.includes(ws.uuid)"
              :disabled="busy"
              @change="toggleWorkspace(ws.uuid, ($event.target as HTMLInputElement).checked)"
            />
            <span>{{ ws.displayName || ws.uuid }}</span>
          </label>
        </div>
      </fieldset>

      <div v-if="scope === 'workspace'" class="mt-4 text-sm text-text-secondary">
        <p>
          Adding someone here grants access to this workspace only. To add them to the organization, add them in
          <RouterLink v-if="organizationSettingsPath && !busy" :to="organizationSettingsPath" class="text-accent underline underline-offset-2" @click="close">Organization settings</RouterLink>
          <span v-else>Organization settings</span> first.
        </p>
        <p v-if="!canManageOrganization" class="mt-2">Only organization admins can add organization members.</p>
      </div>

      <p v-if="error" role="alert" class="mt-4 text-sm text-danger">{{ error }}</p>
      <div v-if="planLimitReached && !busy" class="mt-3">
        <RouterLink
          v-if="canManageOrganization && reviewPlansPath"
          :to="reviewPlansPath"
          class="k-btn k-btn--ghost"
          @click="close"
        >
          Review plans
          <ArrowRight class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
        </RouterLink>
        <p v-else-if="!canManageOrganization" class="text-xs text-text-secondary">
          An organization admin can move {{ organizationName }} to a larger plan.
        </p>
      </div>
    </form>

    <template #footer>
      <button type="button" class="k-btn k-btn--ghost" :disabled="busy" @click="close">Cancel</button>
      <button type="submit" :form="formId" class="k-btn k-btn--primary" :disabled="busy || !trimmedUser || alreadyMember">
        <Loader2 v-if="busy" class="h-4 w-4 animate-spin" aria-hidden="true" />
        {{ submitLabel }}
      </button>
    </template>
  </ModalDialog>
</template>
