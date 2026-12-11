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

<!--
  Centered Workspace Home experience when the Agents add-on is not bound.
  Branches cleanly across three real workspace states:
    - bare:     0 add-ons deployed on the cluster yet
    - fresh:    add-ons exist in the catalog, 0 UI add-ons bound yet
    - launcher: other UI add-ons are bound, Agents is not
-->
<script setup lang="ts">
import { computed, ref, useId, watch } from 'vue'
import {
  ArrowRight,
  ArrowUpRight,
  Blocks,
  Loader2,
  Sparkles,
  Terminal,
} from 'lucide-vue-next'
import { authFetch } from '@/auth/session'
import AddonLogo from '@/components/AddonLogo.vue'
import {
  featuredStarterAddons,
  homeEmptyMode,
  missingCatalogRequires,
  resolveBindOrder,
} from '@/components/homeAddonBind'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { addonBindingsURL, bindAddonRequest, type AddonRow } from '@/lib/extensionsApi'
import { statusMessage } from '@/lib/tenancyApi'
import { toast } from '@/portalkit/toast'
import { useAddonsStore } from '@/stores/addons'
import { useTenantStore } from '@/stores/tenant'

const props = defineProps<{
  userName: string
}>()

const addons = useAddonsStore()
const tenant = useTenantStore()
const { scopePath } = useScopedNavigation()

const markGradientId = `rg-home-empty-mark-${useId()}`

const canBind = computed(() => tenant.activeWorkspace?.role === 'admin')
const mode = computed(() => homeEmptyMode(addons.addons, addons.withPages))
const agentsAddon = computed(() => addons.addons.find(a => a.name === 'agents'))
const starters = computed(() => featuredStarterAddons(addons.addons, 3))

const heading = computed(() => {
  if (mode.value === 'fresh') {
    return props.userName ? `Good to see you, ${props.userName}. What's next?` : "Good to see you. What's next?"
  }
  return props.userName ? `Good to see you, ${props.userName}.` : 'Good to see you.'
})

const agentsRequiredSteps = computed(() =>
  agentsAddon.value ? resolveBindOrder(addons.addons, 'agents') : [],
)
const missingAgentsDeps = computed(() =>
  agentsAddon.value ? missingCatalogRequires(addons.addons, 'agents') : [],
)
const agentsBindBlockedReason = computed(() =>
  missingAgentsDeps.value.length
    ? `Requires ${missingAgentsDeps.value.join(', ')} to be deployed first.`
    : '',
)
const agentsRequiredLabels = computed(() => {
  const byName = new Map(addons.addons.map(a => [a.name, a]))
  return agentsRequiredSteps.value
    .filter(name => name !== 'agents')
    .map(name => byName.get(name)?.displayName || name)
})

const agentsPitch = computed(() => {
  if (!agentsRequiredLabels.value.length) {
    return 'Chat with your workspace, build apps, and run automations right here.'
  }
  return `Chat with your workspace, build apps, and run automations right here. Binds Agents along with ${agentsRequiredLabels.value.join(', ')}.`
})

const bindingTarget = ref('')
const bindingSteps = ref<string[]>([])
const bindingIndex = ref(0)
const bindingError = ref('')
let bindSerial = 0

watch(
  () => [tenant.orgUUID, tenant.activeWorkspace?.uuid ?? ''],
  () => {
    bindSerial += 1
    bindingTarget.value = ''
    bindingSteps.value = []
    bindingIndex.value = 0
    bindingError.value = ''
  },
)

function stepDisplayName(name: string): string {
  return addons.addons.find(a => a.name === name)?.displayName || name
}

function starterBlockedReason(addon: AddonRow): string {
  const missing = missingCatalogRequires(addons.addons, addon.name)
  return missing.length ? `Requires ${missing.join(', ')}` : ''
}

async function enableAddon(name: string): Promise<void> {
  const orgUUID = tenant.orgUUID
  const workspaceUUID = tenant.activeWorkspace?.uuid ?? ''
  if (!orgUUID || !workspaceUUID || !canBind.value || bindingTarget.value) return

  const missing = missingCatalogRequires(addons.addons, name)
  if (missing.length) {
    bindingError.value = `Cannot enable ${stepDisplayName(name)}: requires ${missing.join(', ')} to be deployed first.`
    return
  }

  const steps = resolveBindOrder(addons.addons, name)
  if (!steps.length) return

  const serial = ++bindSerial
  const isCurrent = () =>
    serial === bindSerial && tenant.orgUUID === orgUUID && (tenant.activeWorkspace?.uuid ?? '') === workspaceUUID

  bindingTarget.value = name
  bindingSteps.value = steps
  bindingIndex.value = 0
  bindingError.value = ''
  let anyBound = false

  try {
    for (let i = 0; i < steps.length; i++) {
      if (!isCurrent()) return
      bindingIndex.value = i
      const stepName = steps[i]
      const response = await authFetch(
        addonBindingsURL(orgUUID, workspaceUUID),
        bindAddonRequest(stepName),
      )
      if (!response.ok && response.status !== 409) {
        const msg = (await statusMessage(response)) || `Could not bind ${stepDisplayName(stepName)} (HTTP ${response.status}).`
        throw new Error(msg)
      }
      anyBound = true
    }
    if (!isCurrent()) return
    bindingIndex.value = steps.length
    await addons.load(orgUUID, workspaceUUID)
    if (!isCurrent()) return
    toast('ok', `${stepDisplayName(name)} is enabled in this workspace.`)
  } catch (e) {
    if (!isCurrent()) return
    if (anyBound) {
      await addons.load(orgUUID, workspaceUUID).catch(() => {})
      if (!isCurrent()) return
    }
    const msg = e instanceof Error ? e.message : `Could not enable ${stepDisplayName(name)}.`
    bindingError.value = msg
    toast('error', msg)
  } finally {
    if (isCurrent()) {
      bindingTarget.value = ''
      bindingSteps.value = []
      bindingIndex.value = 0
    }
  }
}

function starterCardDescription(addon: AddonRow): string {
  return addon.description?.trim() || `Enable ${addon.displayName} in this workspace.`
}
</script>

<template>
  <section class="home-empty" aria-labelledby="dashboard-agent-heading">
    <div class="contour-grid contour-grid-fade home-empty__contour" aria-hidden="true" />

    <div class="home-empty__stack">
      <div class="home-empty__hero">
        <svg class="home-empty__mark" viewBox="0 0 24 24" fill="none" aria-hidden="true">
          <defs>
            <linearGradient :id="markGradientId" x1="12" y1="2" x2="12" y2="22" gradientUnits="userSpaceOnUse">
              <stop offset="0%" stop-color="var(--color-accent)" stop-opacity="0.95" />
              <stop offset="100%" stop-color="var(--color-accent)" stop-opacity="0.24" />
            </linearGradient>
          </defs>
          <path
            d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"
            fill="none"
            :stroke="`url(#${markGradientId})`"
            stroke-width="2.25"
            stroke-linecap="round"
            stroke-linejoin="round"
          />
        </svg>

        <h1 id="dashboard-agent-heading" class="home-empty__heading">{{ heading }}</h1>

        <p v-if="mode === 'bare'" class="home-empty__subtitle">
          This cluster doesn't have any add-ons deployed yet. Install add-ons to bring capabilities into your workspace, or connect an external client right away.
        </p>
        <p v-else-if="mode === 'fresh'" class="home-empty__meta font-mono">
          New workspace · {{ addons.addons.length }} {{ addons.addons.length === 1 ? 'add-on' : 'add-ons' }} available in catalog
        </p>
        <p v-else class="home-empty__subtitle">
          Pick up where you left off across your bound workspace tools.
        </p>
      </div>

      <!-- State A: Bare Cluster (0 add-ons deployed) -->
      <div v-if="mode === 'bare'" class="home-empty__grid home-empty__grid--two">
        <div class="k-card k-card--flat home-empty__card">
          <div class="home-empty__card-body">
            <div class="home-empty__card-top">
              <span class="home-empty__icon-box home-empty__icon-box--muted" aria-hidden="true">
                <Blocks class="h-4 w-4" :stroke-width="1.75" />
              </span>
              <span class="home-empty__tag home-empty__tag--muted">0 deployed</span>
            </div>
            <h2 class="home-empty__card-title">Add-ons</h2>
            <p class="home-empty__card-desc">
              Deploy Railgrid core add-ons onto your cluster or register a custom add-on.
            </p>
          </div>
          <router-link :to="scopePath('/addons')" class="k-btn k-btn--primary home-empty__card-cta">
            <span>Open Add-ons</span>
            <ArrowRight class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
          </router-link>
        </div>

        <div class="k-card k-card--flat home-empty__card">
          <div class="home-empty__card-body">
            <div class="home-empty__card-top">
              <span class="home-empty__icon-box home-empty__icon-box--accent" aria-hidden="true">
                <Terminal class="h-4 w-4" :stroke-width="1.75" />
              </span>
              <span class="home-empty__tag home-empty__tag--success">Ready now</span>
            </div>
            <h2 class="home-empty__card-title">Connect via MCP</h2>
            <p class="home-empty__card-desc">
              Connect Claude Code or Codex directly to this workspace over MCP.
            </p>
          </div>
          <router-link :to="scopePath('/mcp')" class="k-btn k-btn--ghost home-empty__card-cta">
            <span>Set up MCP</span>
            <ArrowRight class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
          </router-link>
        </div>
      </div>

      <!-- State B: Fresh Workspace (catalog populated, 0 UI add-ons bound) -->
      <template v-else-if="mode === 'fresh'">
        <div v-if="agentsAddon" class="k-card k-card--flat home-empty__focal">
          <div class="home-empty__focal-inner">
            <span class="home-empty__icon-box home-empty__icon-box--accent" aria-hidden="true">
              <Sparkles class="h-4 w-4" :stroke-width="1.75" />
            </span>
            <div class="home-empty__focal-copy">
              <div class="home-empty__focal-head">
                <h2 class="home-empty__card-title">Enable Agents for workspace home</h2>
                <span class="home-empty__tag home-empty__tag--accent">Recommended</span>
              </div>
              <p class="home-empty__card-desc">{{ agentsPitch }}</p>

              <div v-if="bindingTarget === 'agents'" class="home-empty__progress" role="status" aria-live="polite">
                <span
                  v-for="(step, idx) in bindingSteps"
                  :key="step"
                  class="home-empty__tag"
                  :class="idx < bindingIndex ? 'home-empty__tag--success' : idx === bindingIndex ? 'home-empty__tag--accent' : 'home-empty__tag--muted'"
                >
                  {{ idx < bindingIndex ? '✓ ' : idx === bindingIndex ? '… ' : '' }}{{ step }}
                </span>
              </div>
              <div v-else class="home-empty__focal-actions">
                <button
                  v-if="canBind"
                  type="button"
                  class="k-btn k-btn--primary"
                  :disabled="Boolean(bindingTarget) || Boolean(agentsBindBlockedReason)"
                  :title="agentsBindBlockedReason || undefined"
                  @click="enableAddon('agents')"
                >
                  <Sparkles class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                  <span>Enable Agents</span>
                </button>
                <router-link v-else :to="scopePath('/addons')" class="k-btn k-btn--primary">
                  <span>Open Add-ons</span>
                  <ArrowRight class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
                </router-link>
                <router-link :to="scopePath('/addons')" class="k-btn k-btn--ghost">
                  Browse all {{ addons.addons.length }} add-ons
                </router-link>
                <span v-if="canBind && agentsBindBlockedReason" class="text-[12px] text-text-muted">{{ agentsBindBlockedReason }}</span>
                <span v-else-if="!canBind" class="text-[12px] text-text-muted">Ask a workspace admin to enable add-ons.</span>
              </div>
            </div>
          </div>
        </div>

        <div class="home-empty__starters">
          <p class="k-eyebrow home-empty__eyebrow">Or start with</p>
          <div class="home-empty__grid home-empty__grid--two">
            <template v-for="starter in starters" :key="starter.name">
              <button
                v-if="canBind"
                type="button"
                class="k-card k-card--flat home-empty__starter-card"
                :disabled="Boolean(bindingTarget) || Boolean(starterBlockedReason(starter))"
                :title="starterBlockedReason(starter) || undefined"
                @click="enableAddon(starter.name)"
              >
                <span class="home-empty__starter-left">
                  <AddonLogo :logo="starter.logo" />
                  <span class="home-empty__starter-text">
                    <span class="home-empty__starter-title">{{ starter.displayName }}</span>
                    <span class="home-empty__starter-desc">{{ starterBlockedReason(starter) || starterCardDescription(starter) }}</span>
                  </span>
                </span>
                <span v-if="bindingTarget === starter.name" class="home-empty__tag home-empty__tag--accent inline-flex items-center gap-1">
                  <Loader2 class="h-3 w-3 animate-spin" aria-hidden="true" />
                  Binding
                </span>
                <span v-else class="home-empty__tag home-empty__tag--muted">Available</span>
              </button>

              <router-link
                v-else
                :to="scopePath('/addons')"
                class="k-card k-card--flat home-empty__starter-card"
              >
                <span class="home-empty__starter-left">
                  <AddonLogo :logo="starter.logo" />
                  <span class="home-empty__starter-text">
                    <span class="home-empty__starter-title">{{ starter.displayName }}</span>
                    <span class="home-empty__starter-desc">{{ starterCardDescription(starter) }}</span>
                  </span>
                </span>
                <span class="home-empty__tag home-empty__tag--muted">Available</span>
              </router-link>
            </template>

            <router-link :to="scopePath('/mcp')" class="k-card k-card--flat home-empty__starter-card">
              <span class="home-empty__starter-left">
                <span class="home-empty__icon-box home-empty__icon-box--accent" aria-hidden="true">
                  <Terminal class="h-4 w-4" :stroke-width="1.75" />
                </span>
                <span class="home-empty__starter-text">
                  <span class="home-empty__starter-title">MCP Clients</span>
                  <span class="home-empty__starter-desc">Claude Code &amp; Codex</span>
                </span>
              </span>
              <span class="home-empty__tag home-empty__tag--success">Ready</span>
            </router-link>
          </div>
        </div>
      </template>

      <!-- State C: Non-Agents Launcher (other add-ons bound, Agents not bound) -->
      <template v-else>
        <div class="home-empty__grid home-empty__grid--two">
          <router-link
            v-for="addon in addons.withPages"
            :key="addon.name"
            :to="scopePath(`/addons/${encodeURIComponent(addon.name)}`)"
            class="k-card k-card--flat home-empty__launcher-card group"
          >
            <div class="home-empty__launcher-left">
              <AddonLogo :logo="addon.logo" active />
              <div class="home-empty__starter-text">
                <div class="home-empty__starter-title">{{ addon.displayName }}</div>
                <div v-if="addon.description" class="home-empty__launcher-desc">{{ addon.description }}</div>
              </div>
            </div>
            <ArrowUpRight
              class="h-3.5 w-3.5 shrink-0 text-text-muted opacity-60 transition-opacity group-hover:opacity-100"
              :stroke-width="1.75"
              aria-hidden="true"
            />
          </router-link>
        </div>

        <router-link :to="scopePath('/mcp')" class="k-card k-card--flat home-empty__mcp-row group">
          <span class="flex min-w-0 items-center gap-2.5">
            <Terminal class="h-4 w-4 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
            <span class="truncate text-[12px] font-medium text-text-primary">Connect Claude Code or Codex via MCP</span>
          </span>
          <ArrowUpRight
            class="h-3.5 w-3.5 shrink-0 text-text-muted opacity-60 transition-opacity group-hover:opacity-100"
            :stroke-width="1.75"
            aria-hidden="true"
          />
        </router-link>

        <div class="home-empty__footer">
          <div v-if="agentsAddon" class="home-empty__footer-lead">
            <span>Want AI chat directly on workspace home?</span>
            <button
              v-if="canBind"
              type="button"
              class="home-empty__footer-action"
              :disabled="Boolean(bindingTarget) || Boolean(agentsBindBlockedReason)"
              :title="agentsBindBlockedReason || undefined"
              @click="enableAddon('agents')"
            >
              <Loader2 v-if="bindingTarget === 'agents'" class="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
              <span>{{ bindingTarget === 'agents' ? 'Enabling Agents…' : (agentsBindBlockedReason || 'Enable Agents') }}</span>
              <ArrowRight v-if="bindingTarget !== 'agents' && !agentsBindBlockedReason" class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
            </button>
            <router-link v-else :to="scopePath('/addons')" class="home-empty__footer-action">
              <span>Enable in Add-ons</span>
              <ArrowRight class="h-3.5 w-3.5" :stroke-width="1.75" aria-hidden="true" />
            </router-link>
          </div>
          <router-link :to="scopePath('/addons')" class="text-[12px] text-text-muted hover:text-text-primary hover:underline">
            Manage add-ons
          </router-link>
        </div>
      </template>

      <p v-if="bindingError" role="alert" class="home-empty__error">{{ bindingError }}</p>
    </div>
  </section>
</template>

<style scoped>
.home-empty {
  position: relative;
  display: flex;
  align-items: center;
  justify-content: center;
  inline-size: 100%;
  min-block-size: 100%;
  padding: 2.5rem 1rem;
  overflow-x: hidden;
}
.home-empty__contour {
  position: absolute;
  inset-inline: 0;
  inset-block-start: 0;
  block-size: 18rem;
  pointer-events: none;
}
.home-empty__stack {
  position: relative;
  z-index: 1;
  display: flex;
  flex-direction: column;
  align-items: center;
  inline-size: 100%;
  max-inline-size: 40rem;
}
.home-empty__hero {
  display: flex;
  flex-direction: column;
  align-items: center;
  text-align: center;
}
.home-empty__mark {
  width: 3rem;
  height: 3rem;
  margin-block-end: 0.875rem;
}
.home-empty__heading {
  color: var(--color-text-primary);
  font-size: clamp(1.375rem, 2.6vw, 1.625rem);
  font-weight: 600;
  line-height: 1.25;
  letter-spacing: -0.02em;
  text-wrap: balance;
}
.home-empty__subtitle {
  margin-top: 0.5rem;
  max-inline-size: 30rem;
  font-size: 0.8125rem;
  line-height: 1.55;
  color: var(--color-text-secondary);
}
.home-empty__meta {
  margin-top: 0.4375rem;
  font-size: 0.75rem;
  color: var(--color-text-muted);
}
.home-empty__grid {
  display: grid;
  gap: 0.75rem;
  inline-size: 100%;
  margin-top: 1.75rem;
}
.home-empty__grid--two {
  grid-template-columns: 1fr;
}
@media (min-width: 640px) {
  .home-empty__grid--two {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
.home-empty__card {
  display: flex;
  flex-direction: column;
  justify-content: space-between;
  gap: 1rem;
  padding: 1rem;
  text-align: left;
}
.home-empty__card-body {
  display: flex;
  flex-direction: column;
  gap: 0.5rem;
}
.home-empty__card-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 0.5rem;
}
.home-empty__card-title {
  font-size: 0.875rem;
  font-weight: 600;
  color: var(--color-text-primary);
}
.home-empty__card-desc {
  font-size: 0.75rem;
  line-height: 1.5;
  color: var(--color-text-secondary);
}
.home-empty__card-cta {
  align-self: flex-start;
}
.home-empty__icon-box {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 2rem;
  height: 2rem;
  flex-shrink: 0;
  border-radius: 4px;
  border: 1px solid var(--color-border-default);
}
.home-empty__icon-box--muted {
  background: var(--color-surface-overlay);
  color: var(--color-text-secondary);
}
.home-empty__icon-box--accent {
  background: var(--color-accent-subtle);
  border-color: color-mix(in srgb, var(--color-accent) 26%, transparent);
  color: var(--color-accent);
}
.home-empty__tag {
  display: inline-flex;
  align-items: center;
  padding: 2px 6px;
  border-radius: 3px;
  border: 1px solid var(--color-border-default);
  font-family: var(--font-mono);
  font-size: 0.75rem;
  line-height: 1.25;
  flex-shrink: 0;
}
.home-empty__tag--muted {
  background: var(--color-surface-overlay);
  color: var(--color-text-muted);
}
.home-empty__tag--accent {
  background: var(--color-accent-subtle);
  border-color: color-mix(in srgb, var(--color-accent) 25%, transparent);
  color: var(--color-accent);
}
.home-empty__tag--success {
  background: var(--color-success-subtle);
  border-color: var(--color-success-border);
  color: var(--color-success);
}
.home-empty__focal {
  inline-size: 100%;
  margin-top: 1.5rem;
  padding: 1rem 1.125rem;
  text-align: left;
  border-color: color-mix(in srgb, var(--color-accent) 32%, var(--color-border-default));
  box-shadow: 0 2px 12px var(--color-accent-glow);
}
.home-empty__focal-inner {
  display: flex;
  flex-direction: column;
  gap: 0.875rem;
}
@media (min-width: 640px) {
  .home-empty__focal-inner {
    flex-direction: row;
    align-items: flex-start;
  }
}
.home-empty__focal-copy {
  flex: 1 1 auto;
  min-inline-size: 0;
}
.home-empty__focal-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.5rem;
  margin-bottom: 0.25rem;
}
.home-empty__focal-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.5rem;
  margin-top: 1rem;
}
.home-empty__progress {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.375rem;
  margin-top: 0.875rem;
}
.home-empty__starters {
  inline-size: 100%;
  margin-top: 1.25rem;
  text-align: left;
}
.home-empty__eyebrow {
  padding-inline: 2px;
  margin-bottom: 0.5rem;
}
.home-empty__starters .home-empty__grid {
  margin-top: 0;
  gap: 0.625rem;
}
.home-empty__starter-card {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 0.625rem;
  padding: 0.625rem 0.75rem;
  text-align: left;
  transition: border-color 140ms ease, background-color 140ms ease;
}
.home-empty__starter-card:hover:not(:disabled) {
  border-color: var(--color-accent);
}
.home-empty__starter-card:disabled {
  opacity: 0.7;
  cursor: wait;
}
.home-empty__starter-left {
  display: flex;
  align-items: center;
  gap: 0.625rem;
  min-inline-size: 0;
}
.home-empty__starter-text {
  min-inline-size: 0;
}
.home-empty__starter-title {
  display: block;
  font-size: 0.8125rem;
  font-weight: 600;
  color: var(--color-text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.home-empty__starter-desc {
  display: block;
  font-size: 0.75rem;
  color: var(--color-text-secondary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.home-empty__launcher-card {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 0.75rem;
  padding: 0.875rem;
  text-align: left;
  transition: border-color 140ms ease, background-color 140ms ease;
}
.home-empty__launcher-card:hover {
  border-color: var(--color-accent);
}
.home-empty__launcher-left {
  display: flex;
  align-items: flex-start;
  gap: 0.75rem;
  min-inline-size: 0;
}
.home-empty__launcher-desc {
  margin-top: 0.125rem;
  font-size: 0.75rem;
  line-height: 1.4;
  color: var(--color-text-secondary);
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}
.home-empty__mcp-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 0.5rem;
  inline-size: 100%;
  margin-top: 0.75rem;
  padding: 0.625rem 0.875rem;
  text-align: left;
  transition: border-color 140ms ease;
}
.home-empty__mcp-row:hover {
  border-color: var(--color-accent);
}
.home-empty__footer {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 0.5rem;
  inline-size: 100%;
  margin-top: 1.25rem;
  padding-top: 1rem;
  border-top: 1px solid var(--color-border-subtle);
  font-size: 0.75rem;
  color: var(--color-text-secondary);
}
.home-empty__footer-lead {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.375rem;
}
.home-empty__footer-action {
  display: inline-flex;
  align-items: center;
  gap: 0.25rem;
  font-weight: 500;
  color: var(--color-accent);
}
.home-empty__footer-action:hover:not(:disabled) {
  color: var(--color-accent-hover);
  text-decoration: underline;
}
.home-empty__footer-action:disabled {
  opacity: 0.65;
  cursor: not-allowed;
}
.home-empty__error {
  inline-size: 100%;
  margin-top: 0.75rem;
  text-align: left;
  font-size: 0.75rem;
  color: var(--color-danger);
}
</style>
