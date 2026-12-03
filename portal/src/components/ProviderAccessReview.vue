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
import { computed } from 'vue'
import { ShieldCheck } from 'lucide-vue-next'
import type { HubAccessRequest, ProviderDTO } from '@/stores/providers'
import {
  accessLabel,
  claimKey,
  claimsOf,
  compositionKey,
  compositionsOf,
  hubAdminHint,
  hubKey,
  hubLabel,
  verbsLabel,
  type ClaimOption,
  type CompositionOption,
} from '@/lib/providerAccessReview'

const props = defineProps<{
  provider: ProviderDTO
  orgRole?: string
  workspaceRole?: string
  busy?: boolean
  readonly?: boolean
  accepted?: Record<string, boolean>
  acceptedHub?: Record<string, boolean>
  acceptedComposition?: Record<string, boolean>
}>()

const emit = defineEmits<{
  toggleClaim: [claim: ClaimOption]
  toggleHub: [hub: HubAccessRequest]
  toggleComposition: [composition: CompositionOption]
}>()

const claims = computed(() => claimsOf(props.provider))
const compositions = computed(() => compositionsOf(props.provider))
const hubAccess = computed(() => props.provider.hub?.access ?? [])

function canAcceptComposition(): boolean {
  return props.workspaceRole === 'admin' || props.orgRole === 'admin'
}

function canAcceptHub(h: HubAccessRequest): boolean {
  if (h.scope === 'org') return props.orgRole === 'admin'
  return props.workspaceRole === 'admin' || props.orgRole === 'admin'
}
</script>

<template>
  <div v-if="claims.length === 0 && compositions.length === 0 && hubAccess.length === 0" class="rounded-lg border border-border-subtle bg-surface-overlay/50 px-3 py-4 text-center text-xs text-text-muted">
    This provider requests no additional access to tools or resources in this workspace.
    {{ readonly ? 'Adding makes it available here.' : 'Enabling makes it available here.' }}
  </div>

  <div v-else-if="claims.length">
    <p class="mb-1.5 text-[11px] font-medium text-text-primary">Tools and resources in this workspace</p>
    <p v-if="!readonly" class="mb-2 text-[10px] text-text-muted">Declining access may limit features that rely on it.</p>
    <ul class="space-y-2">
      <li
        v-for="c in claims"
        :key="claimKey(c)"
        class="rounded-lg border border-border-subtle bg-surface-overlay/30 px-3 py-2"
      >
        <component
          :is="readonly ? 'div' : 'label'"
          :class="readonly ? 'flex items-start gap-3' : 'k-checkbox-hit flex cursor-pointer items-start gap-3'"
        >
          <input
            v-if="!readonly"
            type="checkbox"
            class="k-checkbox mt-1"
            :checked="!!accepted?.[claimKey(c)]"
            :disabled="busy"
            @change="emit('toggleClaim', c)"
          />
          <div class="min-w-0 flex-1">
            <div class="flex items-center gap-2">
              <ShieldCheck class="h-3.5 w-3.5 text-success" :stroke-width="2" />
              <span class="text-[11px] text-text-primary">{{ accessLabel(c.resource, c.verbs) }}</span>
            </div>
            <p class="mt-0.5 font-mono text-[10px] text-text-muted">
              {{ c.group ? `${c.group}/` : '' }}{{ c.resource }}
            </p>
            <p v-if="c.verbs.length" class="mt-0.5 text-[10px] text-text-muted">
              Technical verbs: <span class="font-mono">{{ verbsLabel(c) }}</span>
            </p>
            <p v-if="c.selector?.matchLabels && Object.keys(c.selector.matchLabels).length" class="mt-1 text-[11px] text-text-secondary">
              Only resources with labels:
              <span v-for="(value, label) in c.selector.matchLabels" :key="label" class="font-mono"> {{ label }}={{ value }} </span>
            </p>
          </div>
        </component>
      </li>
    </ul>
  </div>

  <div v-if="compositions.length" class="mt-3">
    <p class="mb-1.5 text-[11px] font-medium text-text-primary">Access to other providers</p>
    <p class="mb-2 text-[10px] text-text-muted">
      {{ provider.displayName }} requests access to tools or resources owned by other providers in this workspace.
      <template v-if="!readonly">Declining access may limit features that rely on it.</template>
    </p>
    <ul class="space-y-2">
      <li
        v-for="c in compositions"
        :key="compositionKey(c)"
        class="rounded-lg border border-border-subtle bg-surface-overlay/30 px-3 py-2"
      >
        <component
          :is="readonly ? 'div' : 'label'"
          :class="readonly ? 'flex items-start gap-3' : ['k-checkbox-hit flex items-start gap-3', canAcceptComposition() ? 'cursor-pointer' : 'cursor-not-allowed opacity-70']"
        >
          <input
            v-if="!readonly"
            type="checkbox"
            class="k-checkbox mt-1"
            :checked="!!acceptedComposition?.[compositionKey(c)]"
            :disabled="busy || !canAcceptComposition()"
            @change="emit('toggleComposition', c)"
          />
          <div class="min-w-0 flex-1">
            <span class="text-[11px] text-text-primary">{{ accessLabel(c.resource, c.verbs) }}</span>
            <p class="mt-0.5 font-mono text-[10px] text-text-muted">{{ c.provider }} · {{ c.group }}/{{ c.resource }}</p>
            <p v-if="c.selector?.matchLabels && Object.keys(c.selector.matchLabels).length" class="mt-1 text-[11px] text-text-secondary">
              Only resources with labels:
              <span v-for="(value, label) in c.selector.matchLabels" :key="label" class="font-mono"> {{ label }}={{ value }} </span>
            </p>
            <p v-if="c.verbs.length" class="mt-0.5 text-[10px] text-text-muted">
              Technical verbs: <span class="font-mono">{{ verbsLabel(c) }}</span>
            </p>
            <p v-if="!readonly && !canAcceptComposition()" class="mt-1 text-[10px] text-warning">
              You can enable this Provider, but existing access choices stay unchanged. A workspace or organization admin can change them.
            </p>
          </div>
        </component>
      </li>
    </ul>
  </div>

  <div v-if="hubAccess.length" class="mt-3">
    <p class="mb-1.5 text-[11px] font-medium text-text-primary">Railgrid access</p>
    <p class="mb-2 text-[10px] text-text-muted">
      These requests let {{ provider.displayName }} use the listed Railgrid actions at the organization or workspace shown for each one.
      <template v-if="!readonly">Declining access may limit features that rely on it.</template>
    </p>
    <ul class="space-y-2">
      <li
        v-for="h in hubAccess"
        :key="hubKey(h)"
        class="rounded-lg border border-border-subtle bg-surface-overlay/30 px-3 py-2"
      >
        <component
          :is="readonly ? 'div' : 'label'"
          :class="readonly ? 'flex items-start gap-3' : ['k-checkbox-hit flex items-start gap-3', canAcceptHub(h) ? 'cursor-pointer' : 'cursor-not-allowed opacity-70']"
        >
          <input
            v-if="!readonly"
            type="checkbox"
            class="k-checkbox mt-1"
            :checked="!!acceptedHub?.[hubKey(h)]"
            :disabled="busy || !canAcceptHub(h)"
            @change="emit('toggleHub', h)"
          />
          <div class="min-w-0 flex-1">
            <span class="text-[11px] text-text-primary">{{ hubLabel(h) }}</span>
            <p class="mt-0.5 font-mono text-[10px] text-text-muted">{{ h.capability }} / {{ h.scope }}</p>
            <p class="mt-0.5 text-[10px] text-text-muted">{{ h.reason }}</p>
            <p v-if="h.capability === 'memberships.invite'" class="mt-0.5 text-[10px] text-text-muted">
              Only as members, never as admins.
            </p>
            <p v-if="!readonly && !canAcceptHub(h)" class="mt-1 text-[10px] text-warning">
              {{ hubAdminHint(h) }}
            </p>
          </div>
        </component>
      </li>
    </ul>
  </div>
</template>
