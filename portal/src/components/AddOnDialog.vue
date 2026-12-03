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
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { Check, ChevronRight, Copy, Loader2, X } from 'lucide-vue-next'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import ConsentSummary from '@/components/ConsentSummary.vue'
import ProviderAccessReview from '@/components/ProviderAccessReview.vue'
import type { ProviderDTO } from '@/stores/providers'

const props = defineProps<{
  target: ProviderDTO | null
  plan: ProviderDTO[]
  workspaceName: string
  canAdd: boolean
  blockedReason?: string | null
  pending?: boolean
  progress?: string
  error?: string | null
  succeededNames?: string[]
  failedName?: string | null
  orgRole?: string
  workspaceRole?: string
}>()

const emit = defineEmits<{
  cancel: []
  confirm: []
}>()

const dialogRef = ref<HTMLElement | null>(null)
const closeButton = ref<HTMLButtonElement | null>(null)
const copied = ref(false)
let copyTimer: ReturnType<typeof setTimeout> | null = null
let previousFocus: HTMLElement | null = null

const dependencies = computed(() =>
  props.target ? props.plan.filter((p) => p.name !== props.target!.name) : [],
)

const displayNameByName = computed(() => {
  const map = new Map<string, string>()
  for (const p of props.plan) map.set(p.name, p.displayName)
  return map
})

const succeededLabels = computed(() =>
  (props.succeededNames ?? []).map((name) => displayNameByName.value.get(name) ?? name),
)

const failedLabel = computed(() =>
  props.failedName ? (displayNameByName.value.get(props.failedName) ?? props.failedName) : null,
)

const hasPartialFailure = computed(() => Boolean(props.error && (props.succeededNames?.length ?? 0) > 0))

const sharedFootnote = computed(() =>
  props.plan.find((p) => p.consent?.footnote)?.consent?.footnote ?? '',
)

const totalPermissions = computed(() =>
  props.plan.reduce((sum, p) => {
    if (p.consent) return sum + p.consent.technicalCount
    const reqCount = (p.requires ?? []).reduce((s, r) => s + (r.resources?.length ?? 0), 0)
    const hubCount = p.hub?.access?.length ?? 0
    return sum + reqCount + hubCount
  }, 0),
)

const requestMessage = computed(() => {
  if (!props.target) return ''
  const required = props.plan.map((p) => p.displayName).join(', ')
  return `I’d like to add ${props.target.displayName} in ${props.workspaceName}. Required: ${required}.`
})

async function copyRequest(): Promise<void> {
  if (!requestMessage.value) return
  try {
    await navigator.clipboard.writeText(requestMessage.value)
    copied.value = true
    if (copyTimer) clearTimeout(copyTimer)
    copyTimer = setTimeout(() => { copied.value = false }, 2000)
  } catch {
    // Clipboard can be unavailable in non-secure contexts; textarea remains selectable.
  }
}

function onKeydown(event: KeyboardEvent): void {
  if (!props.target) return
  if (event.key === 'Escape') {
    if (props.pending) return
    event.preventDefault()
    emit('cancel')
    return
  }
  if (event.key !== 'Tab') return
  const focusable = Array.from(dialogRef.value?.querySelectorAll<HTMLElement>(
    'button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), summary, a[href], [tabindex]:not([tabindex="-1"])',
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
  () => !!props.target,
  (open) => {
    copied.value = false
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

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeydown)
  if (copyTimer) clearTimeout(copyTimer)
})
</script>

<template>
  <Teleport to="body">
    <div
      v-if="target"
      class="k-modal-overlay"
      @click.self="!pending && emit('cancel')"
    >
    <div
      ref="dialogRef"
      class="k-modal w-full max-w-lg p-0"
      role="dialog"
      aria-modal="true"
      tabindex="-1"
      aria-labelledby="addon-dialog-title"
      aria-describedby="addon-dialog-description"
      :aria-busy="pending"
    >
      <div class="flex items-start justify-between gap-3 border-b border-border-subtle px-4 py-3">
        <div class="min-w-0">
          <h2 id="addon-dialog-title" class="text-sm font-semibold text-text-primary">
            Add {{ target.displayName }} to “{{ workspaceName }}”
          </h2>
          <p id="addon-dialog-description" class="mt-0.5 text-[11px] text-text-muted">
            {{ target.description || 'Review what this add-on needs before adding it to your workspace.' }}
          </p>
          <p v-if="dependencies.length" class="mt-1 text-[11px] font-medium text-text-secondary">
            Also adds what it needs: {{ dependencies.map((d) => d.displayName).join(' · ') }}
          </p>
        </div>
        <button
          ref="closeButton"
          type="button"
          class="k-btn k-btn--ghost p-1 text-text-muted hover:text-text-primary"
          :disabled="pending"
          aria-label="Close add-on dialog"
          @click="emit('cancel')"
        >
          <X class="h-4 w-4" :stroke-width="1.75" />
        </button>
      </div>

      <div class="max-h-[60vh] space-y-3 overflow-y-auto px-4 py-3">
        <InlineNotification
          v-if="blockedReason"
          tone="warning"
          :message="blockedReason"
        />

        <InlineNotification
          v-if="error"
          tone="error"
          :title="failedLabel ? `Could not add ${failedLabel}` : 'Could not add add-on'"
          :message="error"
        />

        <div
          v-if="hasPartialFailure"
          class="rounded-md border border-border-subtle bg-surface-overlay/40 px-3 py-2 text-[11px] text-text-secondary"
          role="status"
        >
          <p>
            <strong class="font-medium text-text-primary">Already added:</strong>
            {{ succeededLabels.join(', ') }}. These stay added in {{ workspaceName }}.
          </p>
        </div>

        <div v-if="target.consent" class="space-y-3">
          <ConsentSummary
            :provider-name="target.displayName"
            :consent="target.consent"
          />

          <ConsentSummary
            v-for="dep in dependencies"
            :key="dep.name"
            :provider-name="dep.displayName"
            :consent="dep.consent"
            :condensed="true"
          />

          <p v-if="sharedFootnote" class="text-[11px] text-text-muted">
            {{ sharedFootnote }}
          </p>
        </div>

        <details class="group rounded-md border border-border-subtle bg-surface-raised/60">
          <summary class="flex cursor-pointer list-none items-center gap-1.5 px-3 py-2 text-[11px] font-medium text-text-secondary hover:bg-surface-overlay/40 hover:text-text-primary">
            <ChevronRight class="h-3.5 w-3.5 text-text-muted transition-transform group-open:rotate-90" :stroke-width="2" />
            Technical details · {{ totalPermissions }} {{ totalPermissions === 1 ? 'permission' : 'permissions' }} from {{ plan.length }} {{ plan.length === 1 ? 'add-on' : 'add-ons' }}
          </summary>
          <div class="space-y-3 border-t border-border-subtle px-3 py-2.5">
            <div v-for="p in plan" :key="p.name" class="space-y-1.5">
              <div class="flex items-center justify-between gap-2">
                <p class="text-[11px] font-semibold text-text-primary">{{ p.displayName }}</p>
                <span
                  v-if="succeededNames?.includes(p.name)"
                  class="inline-flex items-center gap-1 text-[10px] font-medium text-success"
                >
                  <Check class="h-3 w-3" :stroke-width="2" />
                  Added
                </span>
              </div>
              <ProviderAccessReview
                :provider="p"
                :org-role="orgRole"
                :workspace-role="workspaceRole"
                :readonly="true"
              />
            </div>
          </div>
        </details>

        <div v-if="!canAdd" class="rounded-md border border-border-subtle bg-surface-overlay/40 p-3">
          <p class="mb-1.5 text-[11px] font-medium text-text-primary">
            Ask a workspace admin to add this
          </p>
          <textarea
            class="k-input w-full resize-none text-xs"
            readonly
            rows="3"
            aria-label="Request message for workspace admin"
            :value="requestMessage"
          />
          <div class="mt-2 flex justify-end">
            <button
              type="button"
              class="k-btn k-btn--ghost text-[11px]"
              @click="copyRequest"
            >
              <Check v-if="copied" class="h-3 w-3 text-success" :stroke-width="2" />
              <Copy v-else class="h-3 w-3" :stroke-width="1.75" />
              {{ copied ? 'Copied' : 'Copy request' }}
            </button>
          </div>
        </div>
      </div>

      <div class="flex items-center justify-end gap-2 border-t border-border-subtle px-4 py-3">
        <button
          type="button"
          class="k-btn k-btn--ghost px-3 py-1 text-[11px] text-text-muted hover:text-text-primary"
          :disabled="pending"
          @click="emit('cancel')"
        >
          {{ canAdd ? 'Cancel' : 'Close' }}
        </button>
        <button
          v-if="canAdd"
          type="button"
          class="k-btn k-btn--primary px-3 py-1 text-[11px] disabled:cursor-not-allowed disabled:opacity-60"
          :disabled="pending || !!blockedReason"
          @click="emit('confirm')"
        >
          <Loader2 v-if="pending" class="h-3 w-3 animate-spin" :stroke-width="2" />
          {{ pending ? (progress || `Adding ${target.displayName}…`) : error ? 'Try again' : `Add ${target.displayName}` }}
        </button>
      </div>
    </div>
    </div>
  </Teleport>
</template>
