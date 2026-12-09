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
  Workspace Home canvas: floating faded Railgrid Hexagon mark, personalized
  greeting, borderless branch-out links to core workspace experiences (App
  Studio, Documents/Slides/Sheets when bound, plus platform add-ons and MCP),
  and the standard Railgrid chat composer. Submitting hands the prompt straight
  into the full Agent chat view; selecting a supporting add-on opens that
  experience with the Agents side panel expanded. If the Agents side panel is
  open while on Workspace Home, the hero greeting and composer collapse cleanly
  so only one chat input is active at a time.
-->
<script setup lang="ts">
import { computed, nextTick, ref, useId, watch, type Component } from 'vue'
import { useRouter } from 'vue-router'
import {
  ArrowUpRight,
  Boxes,
  FileText,
  GitBranch,
  Hexagon,
  Network,
  PanelsTopLeft,
  Presentation,
  Table,
  Terminal,
} from 'lucide-vue-next'
import AIPrimaryAction from '@/agentkit/AIPrimaryAction.vue'
import { chatHandoffKey, offerChatHandoff } from '@/addons/chatHandoff'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { useAddonsStore } from '@/stores/addons'
import { AGENTS_ADDON, useAgentsOverlayStore } from '@/stores/agentsOverlay'
import { useAuthStore } from '@/stores/auth'

const router = useRouter()
const auth = useAuthStore()
const addons = useAddonsStore()
const overlay = useAgentsOverlayStore()
const { scopePath } = useScopedNavigation()

const markGradientId = `rg-home-mark-${useId()}`
const input = ref<HTMLTextAreaElement | null>(null)
const draft = ref('')
const sending = ref(false)

watch(() => auth.isAuthenticated, authed => {
  if (authed) void auth.fetchSelf()
}, { immediate: true })

watch(() => overlay.scope, () => {
  draft.value = ''
  if (overlay.available) void overlay.loadAgents()
}, { immediate: true })
watch(() => overlay.available, available => { if (available) void overlay.loadAgents() })

function firstNameOf(displayName?: string | null, email?: string | null): string {
  const cleanName = displayName?.trim() ?? ''
  if (cleanName && !cleanName.includes('@')) {
    const first = cleanName.split(/\s+/)[0]
    if (first) return first
  }
  const cleanEmail = email?.trim() ?? ''
  const at = cleanEmail.indexOf('@')
  if (at > 0) {
    const segment = cleanEmail.slice(0, at).split(/[._+-]/)[0]
    if (segment && /[a-zA-Z]/.test(segment)) {
      return segment.charAt(0).toUpperCase() + segment.slice(1)
    }
  }
  return ''
}

const userName = computed(() =>
  firstNameOf(auth.self?.displayName, auth.self?.email || auth.user?.email))

const greeting = computed(() =>
  userName.value ? `Good to see you, ${userName.value}. What's next?` : "Good to see you. What's next?")

const agentsReady = computed(() => overlay.agentsScope === overlay.scope && !overlay.agentsLoading)
// The chosen agent while it exists; else the only one there is.
const agent = computed(() => {
  const chosen = overlay.agent
  if (chosen && overlay.agents.some(a => a.name === chosen)) return chosen
  return overlay.agents.length === 1 ? overlay.agents[0].name : ''
})
const agentLabel = computed(() => overlay.agents.find(a => a.name === agent.value)?.displayName || agent.value || 'Railgrid Agents')
const canSend = computed(() => !!draft.value.trim() && !!agent.value && !sending.value)
const collapsed = computed(() => overlay.available && overlay.open)

interface WorkspaceAction {
  key: string
  addon?: string
  label: string
  path: string
  icon: Component
  priority: 'core' | 'platform'
  expandOverlay?: boolean
}

const actionDefinitions: WorkspaceAction[] = [
  { key: 'apps', addon: 'apps', label: 'Build an internal web app in App Studio', path: '/addons/apps/~new', icon: PanelsTopLeft, priority: 'core', expandOverlay: true },
  { key: 'documents', addon: 'documents', label: 'Draft a collaborative document or spec', path: '/addons/documents', icon: FileText, priority: 'core', expandOverlay: true },
  { key: 'slides', addon: 'slides', label: 'Create a slide deck', path: '/addons/slides', icon: Presentation, priority: 'core', expandOverlay: true },
  { key: 'sheets', addon: 'sheets', label: 'Start a live data sheet or tracker', path: '/addons/sheets', icon: Table, priority: 'core', expandOverlay: true },
  { key: 'edges', addon: 'edges', label: 'Connect a Kubernetes cluster or Linux server', path: '/addons/edges/connect', icon: Network, priority: 'platform', expandOverlay: true },
  { key: 'code', addon: 'code', label: 'Browse code repositories', path: '/addons/code/repositories', icon: GitBranch, priority: 'platform', expandOverlay: true },
  { key: 'infrastructure', addon: 'infrastructure', label: 'Browse application templates', path: '/addons/infrastructure/templates', icon: Boxes, priority: 'platform', expandOverlay: true },
  { key: 'mcp', label: 'Connect Claude Code or Codex via MCP', path: '/mcp', icon: Terminal, priority: 'platform' },
]

const MAX_ACTIONS = 4

const actions = computed(() => {
  const bound = new Set(addons.withPages.map(row => row.name))
  const available = actionDefinitions.filter(item => !item.addon || bound.has(item.addon))
  const core = available.filter(item => item.priority === 'core')
  const platform = available.filter(item => item.priority === 'platform')
  // Prioritize core creation experiences (App Studio, Documents, Slides, Sheets);
  // fill remaining slots up to MAX_ACTIONS with bound platform add-ons and MCP.
  const selected = core.length >= MAX_ACTIONS
    ? core.slice(0, MAX_ACTIONS)
    : [...core, ...platform.slice(0, MAX_ACTIONS - core.length)]
  return selected.map(item => ({ ...item, to: scopePath(item.path) }))
})

function choose(event: Event) {
  const name = (event.target as HTMLSelectElement).value
  if (name) overlay.select(name)
}

function onActionClick(action: WorkspaceAction, event: MouseEvent) {
  if (!action.expandOverlay || !overlay.available) return
  if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
  overlay.openOverlay()
}

async function closeOverlay() {
  overlay.close()
  await nextTick()
  input.value?.focus()
}

// send hands the prompt directly into the full Agent chat view.
async function send() {
  const prompt = draft.value.trim()
  const name = agent.value
  if (!prompt || !name || sending.value || !overlay.cluster) return
  sending.value = true
  try {
    overlay.select(name)
    const key = chatHandoffKey(overlay.cluster, auth.user?.userId || auth.user?.email || '', name)
    offerChatHandoff(key, prompt)
    await router.push(scopePath(`/addons/${AGENTS_ADDON}/agents/${encodeURIComponent(name)}/chat`))
    draft.value = ''
  } finally {
    sending.value = false
  }
}

function submitWithEnter(event: KeyboardEvent) {
  if (event.isComposing) return
  event.preventDefault()
  void send()
}
</script>

<template>
  <section
    class="dashboard-home"
    :class="{ 'dashboard-home--collapsed': collapsed }"
    aria-labelledby="dashboard-agent-heading"
  >
    <!-- Floating Railgrid Hexagon mark + personalized greeting (collapses when Agents panel opens) -->
    <div class="dashboard-home__collapse" :class="{ 'is-collapsed': collapsed }" :inert="collapsed">
      <div class="dashboard-home__hero">
        <svg class="dashboard-home__mark" viewBox="0 0 24 24" fill="none" aria-hidden="true">
          <defs>
            <linearGradient :id="markGradientId" x1="12" y1="2" x2="12" y2="22" gradientUnits="userSpaceOnUse">
              <stop offset="0%" stop-color="var(--color-accent)" stop-opacity="0.9" />
              <stop offset="100%" stop-color="var(--color-accent)" stop-opacity="0.22" />
            </linearGradient>
          </defs>
          <path
            d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"
            fill="none"
            :stroke="`url(#${markGradientId})`"
            stroke-width="2.5"
            stroke-linecap="round"
            stroke-linejoin="round"
          />
        </svg>
        <h1 id="dashboard-agent-heading" class="dashboard-home__heading">{{ greeting }}</h1>
      </div>
    </div>

    <!-- Compact status strip while the docked Agents side panel is open -->
    <div
      v-if="collapsed"
      class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-border-default bg-surface-raised px-3 py-2 text-[12px]"
    >
      <div class="flex min-w-0 items-center gap-2 text-text-secondary">
        <span class="dashboard-home__live-dot h-1.5 w-1.5 shrink-0 rounded-full bg-accent" aria-hidden="true" />
        <span class="truncate">
          Chatting with <strong class="font-medium text-text-primary">{{ agentLabel }}</strong> in side panel
        </span>
      </div>
      <button
        type="button"
        class="shrink-0 text-[12px] font-medium text-accent hover:text-accent-hover hover:underline"
        @click="closeOverlay"
      >
        Close panel
      </button>
    </div>

    <!-- Borderless branch-out rows (always visible; sit directly above the composer) -->
    <nav v-if="actions.length" aria-label="Workspace actions" class="dashboard-home__actions">
      <p v-if="collapsed" class="mb-1.5 px-2.5 font-mono text-[10px] font-semibold uppercase tracking-wider text-text-muted">
        Workspace actions
      </p>
      <ul class="space-y-0.5">
        <li v-for="action in actions" :key="action.key">
          <router-link
            :to="action.to"
            class="k-menu-item dashboard-home__action-link group flex min-h-11 items-center justify-between gap-2 md:min-h-9"
            @click="onActionClick(action, $event)"
          >
            <span class="flex min-w-0 items-center gap-2.5">
              <component :is="action.icon" class="h-4 w-4 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
              <span class="truncate text-[13px] text-text-primary">{{ action.label }}</span>
            </span>
            <ArrowUpRight
              class="h-3.5 w-3.5 shrink-0 text-text-muted opacity-0 transition-opacity group-hover:opacity-100 group-focus-visible:opacity-100"
              :stroke-width="1.75"
              aria-hidden="true"
            />
          </router-link>
        </li>
      </ul>
    </nav>

    <!-- Standard Railgrid chat composer (collapses cleanly when Agents side panel opens) -->
    <div
      v-if="overlay.available"
      class="dashboard-home__collapse dashboard-home__collapse--composer"
      :class="{ 'is-collapsed': collapsed }"
      :inert="collapsed"
    >
      <div class="dashboard-home__composer-wrap">
        <form class="dashboard-composer" @submit.prevent="send">
          <textarea
            id="dashboard-agent-composer"
            ref="input"
            v-model="draft"
            class="dashboard-composer-input min-w-0 resize-none bg-transparent text-[13px] leading-5 text-text-primary outline-none placeholder:text-text-muted [field-sizing:content]"
            :aria-label="agent ? `Message ${agentLabel}` : 'Message an agent'"
            placeholder="Ask about apps, edges, or infrastructure…"
            maxlength="4000"
            rows="2"
            @keydown.enter.exact="submitWithEnter"
          />
          <div class="mt-2 flex items-center justify-between gap-2">
            <span class="flex min-w-0 items-center gap-1.5 text-[12px] text-text-secondary">
              <Hexagon class="h-3.5 w-3.5 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
              <label v-if="overlay.agents.length > 1" class="min-w-0">
                <span class="sr-only">Agent</span>
                <select class="dashboard-composer-agent" :value="agent" @change="choose">
                  <option v-if="!agent" value="" disabled>Choose an agent</option>
                  <option v-for="a in overlay.agents" :key="a.name" :value="a.name">{{ a.displayName }}</option>
                </select>
              </label>
              <span v-else-if="agent" class="truncate font-medium text-text-secondary">{{ agentLabel }}</span>
              <span v-else>Railgrid Agents</span>
            </span>
            <AIPrimaryAction type="submit" :disabled="!canSend" :loading="sending" />
          </div>
        </form>
        <p v-if="overlay.agentsError" role="status" class="mt-2 text-[12px] text-text-secondary">{{ overlay.agentsError }}</p>
        <p v-else-if="agentsReady && !overlay.agents.length" role="status" class="mt-2 text-[12px] text-text-secondary">
          This workspace has no agents yet.
          <router-link :to="scopePath(`/addons/${AGENTS_ADDON}/create/agent`)" class="text-accent hover:text-accent-hover hover:underline">Create one</router-link>
          to chat with it from here.
        </p>
      </div>
    </div>

    <p v-else-if="addons.loaded" class="px-2.5 text-[12px] text-text-muted">
      Bind the <router-link :to="scopePath('/addons')" class="text-accent hover:text-accent-hover hover:underline">Agents add-on</router-link> to chat from workspace home.
    </p>
  </section>
</template>

<style scoped>
.dashboard-home {
  display: flex;
  flex-direction: column;
  justify-content: center;
  gap: 1rem;
  inline-size: min(100%, 42.5rem);
  min-block-size: max(24rem, calc(100dvh - 10rem));
  margin-inline: auto;
  padding-block: 1.5rem 2.5rem;
}
.dashboard-home--collapsed {
  justify-content: flex-start;
  min-block-size: 0;
  padding-block: 0.5rem 1.5rem;
}
.dashboard-home__collapse {
  display: grid;
  grid-template-rows: 1fr;
  opacity: 1;
  transition: grid-template-rows 220ms cubic-bezier(.16, 1, .3, 1), opacity 160ms ease, margin 220ms cubic-bezier(.16, 1, .3, 1);
}
.dashboard-home__collapse--composer {
  margin: -18px;
}
.dashboard-home__collapse.is-collapsed {
  grid-template-rows: 0fr;
  opacity: 0;
  margin: 0;
  pointer-events: none;
}
.dashboard-home__collapse > * {
  overflow: hidden;
}
.dashboard-home__hero {
  display: flex;
  flex-direction: column;
  align-items: center;
  text-align: center;
  padding-block-end: 2.25rem;
}
.dashboard-home__mark {
  width: 3.25rem;
  height: 3.25rem;
  margin-block-end: 1.125rem;
}
.dashboard-home__heading {
  color: var(--color-text-primary);
  font-size: clamp(1.375rem, 2.8vw, 1.625rem);
  font-weight: 600;
  line-height: 1.25;
  letter-spacing: -0.02em;
  text-wrap: balance;
}
.dashboard-home__live-dot {
  box-shadow: 0 0 8px var(--color-accent-glow);
}
.dashboard-home__action-link:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: -2px;
}
.dashboard-home__composer-wrap {
  padding: 18px;
}
.dashboard-composer {
  display: flex;
  flex-direction: column;
  padding: 0.75rem 0.75rem 0.5rem;
  border: 1px solid var(--color-border-default);
  border-radius: 4px;
  background: var(--color-surface-raised);
  transition: border-color 150ms ease, box-shadow 150ms ease;
}
.dashboard-composer:focus-within {
  border-color: var(--color-accent);
  box-shadow: 0 0 0 1px var(--color-accent), 0 0 16px var(--color-accent-glow);
}
.dashboard-composer-input {
  width: 100%;
  min-block-size: 2.75rem;
  max-block-size: 11rem;
  padding: 0.125rem 0.25rem;
}
.dashboard-composer-agent {
  max-inline-size: 100%;
  min-block-size: 1.75rem;
  border: 0;
  border-radius: 4px;
  background: transparent;
  color: var(--color-text-secondary);
  font: inherit;
  font-weight: 500;
  cursor: pointer;
}
.dashboard-composer-agent:hover {
  color: var(--color-text-primary);
}
.dashboard-composer-agent:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: 2px;
}
@media (prefers-reduced-motion: reduce) {
  .dashboard-home__collapse,
  .dashboard-composer {
    transition: none;
  }
}
</style>
