<script setup lang="ts">
// Shared organization/workspace roster. Creation lives in AddMemberDialog;
// the parent owns mutations and authoritative read state.

import { computed, nextTick, onBeforeUnmount, ref } from 'vue'
import { Check, Clock, Link2, Mail, User as UserIcon } from 'lucide-vue-next'
import type { MemberRow } from '@/stores/tenant'
import FormSelect from '@/portalkit/FormSelect.vue'
import ResourceTable from '@/portalkit/ResourceTable.vue'
import ResourceTableActionButton from '@/portalkit/ResourceTableActionButton.vue'
import ResourceTableDeleteButton from '@/portalkit/ResourceTableDeleteButton.vue'
import { toast } from '@/portalkit/toast'
import { useClipboardFeedback } from '@/portalkit/useClipboardFeedback'
import type { TableFilterDefinition, TableSelectionKey } from '@/portalkit/table'

const props = withDefaults(defineProps<{
  members: MemberRow[]
  loading: boolean
  // Omitted loaded preserves ResourceTable's loading-only contract for
  // callers that do not track the first authoritative read separately.
  loaded?: boolean | null
  error?: string | null
  stale?: boolean
  retryable?: boolean
  // Per-user in-flight flags owned by the page.
  busy: Record<string, boolean>
  // What an added member gains, e.g. "this organization" / "this workspace".
  // Rendered in the empty state so it never just says "No members." with no
  // hint about what adding one means.
  scopeLabel: string
  // Scope-specific accessible name for the shared roster table.
  tableLabel: string
  // Optional async minter returning a fresh /join/<token> URL when copying from a pending row.
  copyInviteLink?: (user: string) => Promise<string | null>
  // When true, pending invite rows show a Resend invite button.
  canResendInvite?: boolean
  // Per-user in-flight resend flags owned by the page.
  resendBusy?: Record<string, boolean>
  // readonly renders the roster without mutation affordances — roles as
  // static badges, no remove. Set for non-admin viewers,
  // whose writes would only 403 server-side; showing dead buttons and
  // letting the server reject them reads as a bug, not as permissions.
  readonly?: boolean
  // Selection stays opt-in so existing roster callers retain their current UI.
  selectable?: boolean
  selectedKeys?: TableSelectionKey[]
  selectionDisabled?: boolean
  selectionClearDisabled?: boolean | null
  rowSelectable?: (row: Record<string, unknown>) => boolean
  rowSelectionDisabledReason?: (row: Record<string, unknown>) => string
  selectionLabel?: (row: Record<string, unknown>) => string
  // Locks row mutations and selection while a bulk operation is in flight.
  bulkBusy?: boolean
}>(), {
  loaded: null,
  error: null,
  stale: false,
  retryable: false,
  canResendInvite: false,
  selectable: false,
  selectionDisabled: false,
  selectionClearDisabled: null,
  bulkBusy: false,
})

const emit = defineEmits<{
  changeRole: [user: string, role: 'admin' | 'member']
  remove: [user: string]
  resendInvite: [user: string]
  retry: []
  'update:selectedKeys': [keys: TableSelectionKey[]]
}>()

const { copiedField, errors: copyErrors, copy } = useClipboardFeedback(() => '')
const copyingUser = ref<string | null>(null)
const copyAnnouncement = ref('')
let copyGeneration = 0
let disposed = false

onBeforeUnmount(() => {
  disposed = true
  copyGeneration++
  copyingUser.value = null
  copyAnnouncement.value = ''
})

const rosterRef = ref<HTMLElement | null>(null)
const query = ref('')
const tableRevision = ref(0)

// A deliberate success action may reveal a new member even when the saved
// search or role facet excludes them. Ordinary refreshes retain table state.
async function reveal(user: string) {
  query.value = user
  tableRevision.value++
  await nextTick()
  rosterRef.value?.scrollIntoView({ block: 'nearest' })
}

defineExpose({ reveal })

const memberColumns = computed(() => [
  { key: 'user', label: 'User', primary: true, fullValue: memberPrimaryValue },
  { key: 'role', label: 'Role' },
  ...(!props.readonly ? [{ key: 'actions', label: '', ariaLabel: 'Actions' }] : []),
])

const memberFilters: TableFilterDefinition[] = [
  {
    key: 'status',
    label: 'Status',
    allLabel: 'All statuses',
    options: [
      { value: 'pending', label: 'Pending' },
      { value: 'active', label: 'Active' },
    ],
  },
  {
    key: 'role',
    label: 'Role',
    allLabel: 'All roles',
    options: [
      { value: 'member', label: 'Member' },
      { value: 'admin', label: 'Admin' },
    ],
  },
]

// ResourceTable intentionally accepts record-shaped rows so it can remain a
// reusable table. Copy the typed store rows at this
// boundary; the parent still owns the canonical MemberRow values and all
// mutations continue to use the original user key.
const memberRows = computed<Record<string, unknown>[]>(() =>
  props.members.map((member) => ({
    ...member,
    status: member.pending ? 'pending' : 'active',
  })),
)

const resourceSelectionDisabled = computed(() =>
  props.selectionDisabled || props.bulkBusy || !!props.readonly,
)
const resourceSelectionClearDisabled = computed(() =>
  !!props.bulkBusy || !!props.readonly || (props.selectionClearDisabled ?? resourceSelectionDisabled.value),
)

const memberEmptyText = computed(() => props.readonly
  ? 'No members yet.'
  : `No members yet. Anyone you add gains access to ${props.scopeLabel}.`)

function memberUser(row: Record<string, unknown>): string {
  return String(row.user ?? '')
}

function memberRole(row: Record<string, unknown>): 'admin' | 'member' {
  return row.role === 'admin' ? 'admin' : 'member'
}

function memberPending(row: Record<string, unknown>): boolean {
  return row.pending === true
}

function memberEmail(row: Record<string, unknown>): string {
  return String(row.email ?? '')
}

function memberLabel(row: Record<string, unknown>): string {
  return memberEmail(row) || memberUser(row)
}

function memberDisplayName(row: Record<string, unknown>): string {
  return String(row.userDisplayName ?? '')
}

function memberPrimaryValue(row: Record<string, unknown>): string {
  const email = memberEmail(row)
  const displayName = memberDisplayName(row)
  if (memberPending(row)) return email || displayName || memberUser(row)
  return email && displayName ? `${email} · ${displayName}` : email || displayName || memberUser(row)
}

async function handleCopyInviteLink(row: Record<string, unknown>): Promise<void> {
  const user = memberUser(row)
  if (!user || !props.copyInviteLink || copyingUser.value !== null) return
  const gen = ++copyGeneration
  copyingUser.value = user
  copyAnnouncement.value = ''
  try {
    let url = ''
    try {
      url = (await props.copyInviteLink(user)) ?? ''
    } catch {
      if (!disposed && gen === copyGeneration) toast('error', 'Could not create invite link.')
      return
    }
    if (disposed || gen !== copyGeneration || !url) return
    const ok = await copy(url, user, 'Could not copy invite link.')
    if (disposed || gen !== copyGeneration) return
    if (ok) {
      copyAnnouncement.value = `Copied invite link for ${memberLabel(row)}.`
    } else if (copyErrors.value[user]) {
      toast('error', copyErrors.value[user])
    }
  } finally {
    if (!disposed && gen === copyGeneration && copyingUser.value === user) {
      copyingUser.value = null
    }
  }
}

</script>

<template>
  <div ref="rosterRef">
    <span class="sr-only" role="status" aria-live="polite" aria-atomic="true">{{ copyAnnouncement }}</span>
    <ResourceTable
      :key="tableRevision"
      v-model:query="query"
      :columns="memberColumns"
      :rows="memberRows"
      :aria-label="tableLabel"
      row-key="user"
      :interactive="false"
      :loading="loading"
      :loaded="loaded"
      :error="error"
      :stale="stale"
      :retryable="retryable"
      :empty-text="memberEmptyText"
      searchable
      search-placeholder="Search members…"
      :search-keys="['user', 'email', 'userDisplayName', 'rbacIdentity']"
      :filters="memberFilters"
      paginated
      search-empty-text="No members match your search."
      filter-empty-text="No members match these filters."
      combined-filter-empty-text="No members match your search and selected filters."
      :selectable="selectable"
      :selected-keys="selectedKeys"
      :selection-disabled="resourceSelectionDisabled"
      :selection-clear-disabled="resourceSelectionClearDisabled"
      :row-selectable="rowSelectable"
      :row-selection-disabled-reason="rowSelectionDisabledReason"
      :selection-label="selectionLabel"
      @retry="emit('retry')"
      @update:selected-keys="emit('update:selectedKeys', $event)"
    >
      <template #selection-actions="slotProps">
        <slot name="selection-actions" v-bind="slotProps" />
      </template>
      <!-- Lead with the person (email, falling back to display name), keep
           the CR name as a small mono sublabel — it is what API calls and
           RBAC are keyed on, so it stays visible/copyable. -->
      <template #user="{ row }">
        <div class="flex items-start gap-2">
          <Clock v-if="memberPending(row)" class="mt-0.5 h-3.5 w-3.5 shrink-0 text-warning" :stroke-width="1.75" aria-hidden="true" />
          <UserIcon v-else class="mt-0.5 h-3.5 w-3.5 shrink-0 text-text-muted/70" :stroke-width="1.75" aria-hidden="true" />
          <div class="min-w-0">
            <template v-if="memberEmail(row) || memberDisplayName(row)">
              <div class="flex flex-wrap items-center gap-1.5 text-[12px] text-text-primary">
                <span class="truncate">
                  {{ memberEmail(row) || memberDisplayName(row) }}
                  <span
                    v-if="memberDisplayName(row) && memberEmail(row) && !memberPending(row)"
                    class="text-text-muted"
                  > · {{ memberDisplayName(row) }}</span>
                </span>
                <span v-if="memberPending(row)" class="k-badge k-badge--warning k-badge--label">Pending</span>
              </div>
              <div class="truncate text-[10px] text-text-muted">
                {{ memberPending(row) ? 'Invited · awaiting sign-in' : memberUser(row) }}
              </div>
            </template>
            <span v-else class="text-[12px] text-text-secondary">{{ memberUser(row) }}</span>
          </div>
        </div>
      </template>
      <template #role="{ row }">
        <span
          v-if="readonly"
          class="k-badge k-badge--muted k-badge--label"
        >{{ memberRole(row) }}</span>
        <FormSelect
          v-else
          compact
          :aria-label="`Role for ${memberPending(row) ? memberLabel(row) : memberUser(row)} in ${scopeLabel}`"
          :model-value="memberRole(row)"
          :options="[{ value: 'member', label: 'member' }, { value: 'admin', label: 'admin' }]"
          :disabled="bulkBusy || !!busy[memberUser(row)]"
          @update:model-value="emit('changeRole', memberUser(row), $event as 'admin' | 'member')"
        />
      </template>
      <template #actions="{ row }">
        <div class="flex items-center justify-end gap-1">
          <ResourceTableActionButton
            v-if="memberPending(row) && canResendInvite"
            :icon="Mail"
            :label="`Resend invite to ${memberLabel(row)}`"
            :busy-label="`Resending invite to ${memberLabel(row)}…`"
            :busy="!!resendBusy?.[memberUser(row)]"
            :disabled="bulkBusy || !!busy[memberUser(row)] || copyingUser === memberUser(row)"
            @click="emit('resendInvite', memberUser(row))"
          />
          <ResourceTableActionButton
            v-if="memberPending(row) && copyInviteLink"
            :icon="copiedField === memberUser(row) ? Check : Link2"
            :tone="copiedField === memberUser(row) ? 'accent' : 'neutral'"
            :label="copiedField === memberUser(row) ? `Copied invite link for ${memberLabel(row)}` : `Copy invite link for ${memberLabel(row)}`"
            :busy-label="`Creating invite link for ${memberLabel(row)}…`"
            :busy="copyingUser === memberUser(row)"
            :disabled="bulkBusy || !!busy[memberUser(row)] || (copyingUser !== null && copyingUser !== memberUser(row)) || !!resendBusy?.[memberUser(row)]"
            @click="handleCopyInviteLink(row)"
          />
          <ResourceTableDeleteButton
            :label="memberPending(row) ? `Revoke invite for ${memberLabel(row)}` : `Remove ${memberUser(row)} from ${scopeLabel}`"
            :busy-label="memberPending(row) ? `Revoking invite for ${memberLabel(row)}…` : `Removing ${memberUser(row)}…`"
            :busy="!!busy[memberUser(row)]"
            :disabled="bulkBusy || !!resendBusy?.[memberUser(row)] || copyingUser === memberUser(row)"
            @click="emit('remove', memberUser(row))"
          />
        </div>
      </template>
    </ResourceTable>
  </div>
</template>
