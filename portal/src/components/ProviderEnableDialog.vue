<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { X, Loader2, ChevronRight } from 'lucide-vue-next'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import ConsentSummary from '@/components/ConsentSummary.vue'
import ProviderAccessReview from '@/components/ProviderAccessReview.vue'
import type { ProviderDTO, AcceptedClaim, HubAccessRequest, AcceptedHubAccess, AcceptedComposition } from '@/stores/providers'
import {
  claimKey,
  claimsOf,
  compositionKey,
  compositionsOf,
  hubKey,
  type ClaimOption,
  type CompositionOption,
} from '@/lib/providerAccessReview'

const props = defineProps<{
  provider: ProviderDTO | null
  orgRole?: string
  workspaceRole?: string
  busy?: boolean
  error?: string | null
}>()

const emit = defineEmits<{
  cancel: []
  confirm: [accept: AcceptedClaim[], acceptHubAccess: AcceptedHubAccess[], acceptCompositions: AcceptedComposition[]]
}>()

const accepted = ref<Record<string, boolean>>({})
const acceptedHub = ref<Record<string, boolean>>({})
const acceptedComposition = ref<Record<string, boolean>>({})
const dialogRef = ref<HTMLElement | null>(null)
const closeButton = ref<HTMLButtonElement | null>(null)
let previousFocus: HTMLElement | null = null

const dismissLabel = computed(() => props.busy
  ? 'Dismiss provider access dialog; request continues'
  : 'Close provider access dialog')
const dismissTitle = computed(() => props.busy
  ? 'Dismiss dialog; request continues'
  : 'Close dialog')

function canAcceptComposition(): boolean {
  return props.workspaceRole === 'admin' || props.orgRole === 'admin'
}

function canAcceptHub(h: HubAccessRequest): boolean {
  if (h.scope === 'org') return props.orgRole === 'admin'
  return props.workspaceRole === 'admin' || props.orgRole === 'admin'
}

watch(
  () => props.provider,
  (p) => {
    if (!p) return
    const next: Record<string, boolean> = {}
    for (const c of claimsOf(p)) {
      next[claimKey(c)] = true
    }
    accepted.value = next
    const nextHub: Record<string, boolean> = {}
    for (const h of p.hub?.access ?? []) {
      nextHub[hubKey(h)] = canAcceptHub(h)
    }
    acceptedHub.value = nextHub
    const nextComposition: Record<string, boolean> = {}
    for (const c of compositionsOf(p)) {
      nextComposition[compositionKey(c)] = canAcceptComposition()
    }
    acceptedComposition.value = nextComposition
  },
  { immediate: true },
)

const hubAccess = computed(() => props.provider?.hub?.access ?? [])
const claims = computed(() => claimsOf(props.provider))
const compositions = computed(() => compositionsOf(props.provider))

function toggleComposition(c: CompositionOption) {
  if (props.busy || !canAcceptComposition()) return
  const k = compositionKey(c)
  acceptedComposition.value = { ...acceptedComposition.value, [k]: !acceptedComposition.value[k] }
}

function toggleHub(h: HubAccessRequest) {
  if (props.busy || !canAcceptHub(h)) return
  const k = hubKey(h)
  acceptedHub.value = { ...acceptedHub.value, [k]: !acceptedHub.value[k] }
}

function toggle(c: ClaimOption) {
  if (props.busy) return
  const k = claimKey(c)
  accepted.value = { ...accepted.value, [k]: !accepted.value[k] }
}

function onConfirm() {
  if (!props.provider || props.busy) return
  const accept = claims.value
    .filter((c) => accepted.value[claimKey(c)])
    .map((c) => ({ group: c.group, resource: c.resource }))
  const acceptHub = hubAccess.value
    .filter((h) => canAcceptHub(h) && acceptedHub.value[hubKey(h)])
    .map((h) => ({ capability: h.capability, scope: h.scope }))
  const acceptCompositions = canAcceptComposition()
    ? compositions.value
        .filter((c) => acceptedComposition.value[compositionKey(c)])
        .map((c) => ({ provider: c.provider, group: c.group, resource: c.resource }))
    : []
  emit('confirm', accept, acceptHub, acceptCompositions)
}

function onKeydown(event: KeyboardEvent) {
  if (!props.provider) return
  if (event.key === 'Escape') {
    event.preventDefault()
    emit('cancel')
    return
  }
  if (event.key !== 'Tab') return
  const focusable = Array.from(dialogRef.value?.querySelectorAll<HTMLElement>(
    'button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])',
  ) ?? [])
  if (!focusable.length) {
    event.preventDefault()
    dialogRef.value?.focus()
    return
  }
  const first = focusable[0]
  const last = focusable[focusable.length - 1]
  const activeIndex = focusable.indexOf(document.activeElement as HTMLElement)
  if (event.shiftKey && activeIndex <= 0) {
    event.preventDefault()
    last.focus()
  } else if (!event.shiftKey && (activeIndex < 0 || activeIndex >= focusable.length - 1)) {
    event.preventDefault()
    first.focus()
  }
}

watch(
  () => !!props.provider,
  (open) => {
    if (open) {
      previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
      window.addEventListener('keydown', onKeydown)
      nextTick(() => closeButton.value?.focus())
    } else {
      window.removeEventListener('keydown', onKeydown)
      const target = previousFocus
      previousFocus = null
      nextTick(() => target?.isConnected && target.focus())
    }
  },
  { immediate: true },
)

onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))
</script>

<template>
  <Teleport to="body">
    <div
      v-if="provider"
      class="k-modal-overlay"
      @click.self="!busy && $emit('cancel')"
    >
    <div
      ref="dialogRef"
      class="k-modal w-full max-w-lg p-0"
      role="dialog"
      aria-modal="true"
      tabindex="-1"
      aria-labelledby="provider-enable-title"
      :aria-describedby="error ? 'provider-enable-description provider-enable-error' : 'provider-enable-description'"
      :aria-busy="busy"
    >
      <div class="flex items-center justify-between border-b border-border-subtle px-4 py-3">
        <div>
          <h2 id="provider-enable-title" class="text-sm font-semibold text-text-primary">Enable {{ provider.displayName }}</h2>
          <p id="provider-enable-description" class="mt-0.5 text-[11px] text-text-muted">
            Review the access this Provider requests before enabling it.
          </p>
        </div>
        <button ref="closeButton" type="button" class="k-btn k-btn--ghost p-1 text-text-muted hover:text-text-primary" :aria-label="dismissLabel" :title="dismissTitle" @click="$emit('cancel')">
          <X class="h-4 w-4" :stroke-width="1.75" />
        </button>
      </div>

      <div class="max-h-[60vh] overflow-y-auto px-4 py-3">
        <InlineNotification
          v-if="error"
          id="provider-enable-error"
          class="mb-3"
          tone="error"
          :message="error"
        />

        <ConsentSummary
          v-if="provider.consent"
          class="mb-3"
          :provider-name="provider.displayName"
          :consent="provider.consent"
          :show-footnote="true"
        />

        <details :open="!provider.consent || undefined" class="group rounded-md border border-border-subtle bg-surface-raised/60">
          <summary class="flex cursor-pointer list-none items-center gap-1.5 px-3 py-2 text-[11px] font-medium text-text-secondary hover:bg-surface-overlay/40 hover:text-text-primary">
            <ChevronRight class="h-3.5 w-3.5 text-text-muted transition-transform group-open:rotate-90" :stroke-width="2" />
            Technical details
          </summary>
          <div class="border-t border-border-subtle px-3 py-2.5">
            <ProviderAccessReview
              :provider="provider"
              :org-role="orgRole"
              :workspace-role="workspaceRole"
              :busy="busy"
              :accepted="accepted"
              :accepted-hub="acceptedHub"
              :accepted-composition="acceptedComposition"
              @toggle-claim="toggle"
              @toggle-hub="toggleHub"
              @toggle-composition="toggleComposition"
            />
          </div>
        </details>
      </div>

      <div class="flex items-center justify-end gap-2 border-t border-border-subtle px-4 py-3">
        <button
          type="button"
          class="k-btn k-btn--ghost px-3 py-1 text-[11px] text-text-muted transition-colors hover:text-text-primary"
          :disabled="busy"
          @click="$emit('cancel')"
        >
          Cancel
        </button>
        <button
          type="button"
          class="k-btn k-btn--primary px-3 py-1 text-[11px] disabled:cursor-not-allowed disabled:opacity-60"
          data-track="enable_provider"
          :data-track-provider="provider?.scope === 'global' ? provider.name : 'org-provider'"
          :disabled="busy"
          @click="onConfirm"
        >
          <Loader2 v-if="busy" class="h-3 w-3 animate-spin" :stroke-width="2" />
          {{ busy ? 'Enabling provider…' : 'Enable provider' }}
        </button>
      </div>
    </div>
    </div>
  </Teleport>
</template>
