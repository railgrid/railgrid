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
  The workspace home's Agents composer (v1's dashboard composer and its
  "Go to" shortcuts). Shown where the workspace has bound the agents add-on.
  Submitting expands the Agents side panel on Workspace Home and starts a new
  chat with the prompt (falling back to the dedicated chat page through
  addons/chatHandoff.ts if the overlay bundle could not load). Focusing the
  empty composer offers shortcuts to the workspace's add-on pages.
-->
<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { Bot, Boxes, ChevronRight, GitBranch, Hexagon, Network, PanelsTopLeft } from 'lucide-vue-next'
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

const input = ref<HTMLTextAreaElement | null>(null)
const shortcutRoot = ref<HTMLElement | null>(null)
const shortcutNav = ref<HTMLElement | null>(null)
const draft = ref('')
const sending = ref(false)
const shortcutsRequested = ref(false)

watch(() => overlay.scope, () => {
  draft.value = ''
  shortcutsRequested.value = false
  if (overlay.available) void overlay.loadAgents()
}, { immediate: true })
watch(() => overlay.available, available => { if (available) void overlay.loadAgents() })

const agentsReady = computed(() => overlay.agentsScope === overlay.scope && !overlay.agentsLoading)
// The chosen agent while it exists; else the only one there is.
const agent = computed(() => {
  const chosen = overlay.agent
  if (chosen && overlay.agents.some(a => a.name === chosen)) return chosen
  return overlay.agents.length === 1 ? overlay.agents[0].name : ''
})
const agentLabel = computed(() => overlay.agents.find(a => a.name === agent.value)?.displayName || agent.value)
const canSend = computed(() => !!draft.value.trim() && !!agent.value && !sending.value)

const shortcutOptions = [
  { addon: 'apps', label: 'Build an app', path: '~new', icon: PanelsTopLeft },
  { addon: 'code', label: 'Browse code repositories', path: 'repositories', icon: GitBranch },
  { addon: 'agents', label: 'Manage agents', path: '', icon: Bot },
  { addon: 'edges', label: 'Connect an edge', path: 'connect', icon: Network },
  { addon: 'infrastructure', label: 'Browse application templates', path: 'templates', icon: Boxes },
]
const shortcuts = computed(() => shortcutOptions.filter(option => addons.withPages.some(row => row.name === option.addon))
  .map(option => ({ ...option, to: scopePath(`/addons/${option.addon}${option.path ? `/${option.path}` : ''}`) })))
const shortcutsOpen = computed(() => shortcutsRequested.value && !draft.value.trim() && shortcuts.value.length > 0)

watch(shortcutsRequested, (requested, _, onCleanup) => {
  if (!requested) return
  // Shortcut links suppress mousedown's focus change so the drawer is still
  // open when the link receives its click.
  function dismissFromOutside(event: Event) {
    if (event.type === 'focusin' && (event.target === document.body || event.target === document.documentElement)) return
    if (!shortcutRoot.value || !event.composedPath().includes(shortcutRoot.value)) shortcutsRequested.value = false
  }
  document.addEventListener('pointerdown', dismissFromOutside, true)
  document.addEventListener('focusin', dismissFromOutside)
  onCleanup(() => {
    document.removeEventListener('pointerdown', dismissFromOutside, true)
    document.removeEventListener('focusin', dismissFromOutside)
  })
})

function dismissShortcuts(event: KeyboardEvent) {
  if (event.isComposing || !shortcutsOpen.value) return
  event.preventDefault()
  event.stopPropagation()
  input.value?.focus()
  shortcutsRequested.value = false
}

async function focusFirstShortcut(event: KeyboardEvent) {
  if (event.isComposing || draft.value.trim() || !shortcuts.value.length) return
  event.preventDefault()
  shortcutsRequested.value = true
  await nextTick()
  if (shortcutsOpen.value) shortcutNav.value?.querySelector('a')?.focus()
}

function choose(event: Event) {
  const name = (event.target as HTMLSelectElement).value
  if (name) overlay.select(name)
}

// send expands the Agents side panel on the workspace home and sends the
// message in a new chat; falls back to the dedicated chat page if the overlay
// bundle could not load.
async function send() {
  const prompt = draft.value.trim()
  const name = agent.value
  if (!prompt || !name || sending.value || !overlay.cluster) return
  sending.value = true
  try {
    if (overlay.sendFromDashboard(name, prompt, input.value)) {
      shortcutsRequested.value = false
      draft.value = ''
      return
    }
    const key = chatHandoffKey(overlay.cluster, auth.user?.userId || auth.user?.email || '', name)
    offerChatHandoff(key, prompt)
    shortcutsRequested.value = false
    await router.push(scopePath(`/addons/${AGENTS_ADDON}/agents/${encodeURIComponent(name)}/chat`))
    draft.value = ''
  } finally {
    sending.value = false
  }
}

function onComposerFocus(event: FocusEvent) {
  const target = event.currentTarget as HTMLElement | null
  if (target?.dataset.suppressShortcuts === 'true') {
    delete target.dataset.suppressShortcuts
    return
  }
  shortcutsRequested.value = true
}

function submitWithEnter(event: KeyboardEvent) {
  if (event.isComposing) return
  event.preventDefault()
  void send()
}
</script>

<template>
  <section v-if="overlay.available" class="dashboard-agent-composer" aria-labelledby="dashboard-agent-heading">
    <h2 id="dashboard-agent-heading" class="dashboard-composer-heading">What should we work on together?</h2>
    <div ref="shortcutRoot" class="relative" @keydown.esc="dismissShortcuts">
      <form class="dashboard-composer" @submit.prevent="send">
        <span class="dashboard-composer-frame" aria-hidden="true"></span>
        <span class="dashboard-composer-label flex min-w-0 items-center gap-2 text-xs text-text-secondary">
          <Hexagon class="size-4 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
          <label v-if="overlay.agents.length > 1" class="min-w-0">
            <span class="sr-only">Agent</span>
            <select class="dashboard-composer-agent" :value="agent" @change="choose">
              <option v-if="!agent" value="" disabled>Choose an agent</option>
              <option v-for="a in overlay.agents" :key="a.name" :value="a.name">{{ a.displayName }}</option>
            </select>
          </label>
          <span v-else-if="agent" class="truncate">{{ agentLabel }}</span>
          <span v-else>Railgrid Agents</span>
        </span>
        <textarea
          id="dashboard-agent-composer"
          ref="input"
          v-model="draft"
          class="dashboard-composer-input min-w-0 resize-none bg-transparent text-text-primary outline-none placeholder:text-text-muted [field-sizing:content]"
          :aria-label="agent ? `Message ${agentLabel}` : 'Message an agent'"
          placeholder="Ask about apps, edges, or infrastructure…"
          maxlength="4000"
          rows="2"
          :aria-controls="shortcuts.length ? 'dashboard-workspace-shortcuts' : undefined"
          @focus="onComposerFocus"
          @click="shortcutsRequested = true"
          @keydown.down.exact="focusFirstShortcut"
          @keydown.enter.exact="submitWithEnter"
        />
        <AIPrimaryAction class="dashboard-composer-send" type="submit" :disabled="!canSend" :loading="sending" />
      </form>
      <nav
        v-if="shortcuts.length"
        id="dashboard-workspace-shortcuts"
        ref="shortcutNav"
        aria-label="Workspace shortcuts"
        class="dashboard-shortcuts rounded-md border border-border-default bg-surface-raised p-1"
        :class="{ 'dashboard-shortcuts--open': shortcutsOpen }"
        :inert="!shortcutsOpen"
      >
        <p class="px-2 py-1 text-xs font-medium text-text-secondary">Go to</p>
        <router-link
          v-for="shortcut in shortcuts"
          :key="shortcut.addon"
          :to="shortcut.to"
          class="k-menu-item min-h-11 md:min-h-9"
          @mousedown.left.prevent
        >
          <component :is="shortcut.icon" class="size-4 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
          <span class="grow">{{ shortcut.label }}</span>
          <ChevronRight class="size-4 shrink-0" :stroke-width="1.75" aria-hidden="true" />
        </router-link>
      </nav>
    </div>
    <p v-if="overlay.agentsError" role="status" class="text-sm text-text-secondary">{{ overlay.agentsError }}</p>
    <p v-else-if="agentsReady && !overlay.agents.length" role="status" class="text-sm text-text-secondary">
      This workspace has no agents yet.
      <router-link :to="scopePath(`/addons/${AGENTS_ADDON}/create/agent`)" class="text-accent hover:text-accent-hover">Create one</router-link>
      to chat with it from here.
    </p>
  </section>
</template>

<style scoped>
.dashboard-agent-composer {
  display: grid;
  gap: 1.25rem;
  inline-size: min(100%, 56rem);
  margin-inline: auto;
  padding-block: 2rem;
}
.dashboard-composer-heading {
  color: var(--color-text-primary);
  font-size: clamp(1.75rem, 4.5vw, 2.75rem);
  font-weight: 600;
  line-height: 1.15;
  letter-spacing: -0.025em;
  text-align: center;
  text-wrap: balance;
}
.dashboard-composer {
  position: relative;
  display: grid;
  grid-template-areas: 'input input' 'label send';
  grid-template-columns: minmax(0, 1fr) auto;
  align-items: center;
  gap: 0.5rem;
  padding: 1rem;
  border-radius: 6px;
}
.dashboard-composer-frame {
  position: absolute;
  inset: -1px;
  pointer-events: none;
  border: 1px solid color-mix(in srgb, var(--color-accent) 45%, var(--color-border-default));
  border-radius: inherit;
  background: var(--color-surface-raised);
}
.dashboard-composer > :not(.dashboard-composer-frame) { position: relative; }
.dashboard-composer-label { grid-area: label; padding-inline-start: 0.25rem; }
.dashboard-composer-agent {
  max-inline-size: 100%;
  min-block-size: 2rem;
  border: 0;
  background: transparent;
  color: var(--color-text-secondary);
  font: inherit;
  cursor: pointer;
}
.dashboard-composer-agent:focus-visible { outline: 2px solid var(--color-accent); outline-offset: 2px; border-radius: 4px; }
.dashboard-composer-input {
  grid-area: input;
  min-block-size: 5.5rem;
  max-block-size: 12rem;
  padding: 0.25rem;
  font-size: 1.125rem;
}
.dashboard-composer-send { grid-area: send; }
.dashboard-composer:focus-within .dashboard-composer-frame { border-color: var(--color-accent); }
.dashboard-composer:has(textarea:focus-visible) .dashboard-composer-frame {
  outline: 2px solid var(--color-accent);
  outline-offset: -2px;
}
.dashboard-shortcuts {
  position: absolute;
  inset-block-start: 100%;
  inset-inline: 0;
  z-index: calc(var(--k-layer-menu, 1000) - 10);
  margin-block-start: 4px;
  max-block-size: min(22rem, 52dvh);
  overflow-y: auto;
  overscroll-behavior: contain;
  box-shadow: 0 8px 24px color-mix(in srgb, var(--color-text-primary) 10%, transparent);
  visibility: hidden;
  pointer-events: none;
  opacity: 0;
  transform: translateY(-4px);
}
.dashboard-shortcuts--open {
  visibility: visible;
  pointer-events: auto;
  opacity: 1;
  transform: translateY(0);
  transition: transform 180ms cubic-bezier(.16, 1, .3, 1), opacity 140ms ease;
}
@media (prefers-reduced-motion: reduce) {
  .dashboard-shortcuts { transition: none; }
}
</style>
