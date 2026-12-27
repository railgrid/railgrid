<!--
  Connecting an edge, in three steps: name it, install its agent, see it
  connect. The edge is an object in the workspace; the add-on keeps an
  identity for it, whose credential the page puts into the command that starts
  the agent.
-->
<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { trackAddon } from '@portal/portalkit/telemetry'
import { ArrowLeft, ArrowRight, Boxes, Laptop, Loader2, Monitor, PartyPopper, Server } from 'lucide-vue-next'
import CreateGuidance from '@portal/portalkit/CreateGuidance.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { watchChanges } from '@portal/portalkit/watch'
import { createEdge, edgeWatch, getEdge } from './api'
import { MASKED, agentCommand, agentCredential, helmCommand } from './config'
import Snippet from './Snippet.vue'
import { KINDS, type EdgeKind, type EdgesContext } from './types'

const props = defineProps<{ ctx: EdgesContext }>()
const emit = defineEmits<{ cancel: []; created: [name: string, kind: EdgeKind] }>()

function edgeKindLabel(k: EdgeKind): string {
  switch (k) {
    case 'kubernetes': return 'kubernetes'
    case 'server': return 'linux'
    case 'mac': return 'macos'
    case 'windows': return 'windows'
  }
}

onMounted(() => {
  trackAddon(props.ctx, 'edge_wizard_started')
})

function onCommandCopied() {
  trackAddon(props.ctx, 'edge_command_copied', { kind: edgeKindLabel(kind.value) })
}

type Step = 1 | 2 | 3
const step = ref<Step>(1)
const name = ref('')
const kind = ref<EdgeKind>('kubernetes')
const saving = ref(false)
const error = ref('')

const credential = ref('')
const release = ref('')
const tokenError = ref('')
const agentVersion = ref('')
const elapsed = ref(0)

let poll: ReturnType<typeof setInterval> | undefined
let clock: ReturnType<typeof setInterval> | undefined
let stopWatch: (() => void) | undefined
let active = true

function stop() {
  clearInterval(poll)
  clearInterval(clock)
  stopWatch?.()
  poll = clock = stopWatch = undefined
}
onUnmounted(() => {
  active = false
  stop()
  credential.value = ''
})

const trimmed = computed(() => name.value.trim())
const nameError = computed(() => {
  if (!trimmed.value) return ''
  return trimmed.value.length > 253 || !/^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?(?:\.[a-z0-9](?:[-a-z0-9]*[a-z0-9])?)*$/.test(trimmed.value)
    ? 'Use up to 253 lowercase letters, numbers, hyphens, or dots. Each part must start and end with a letter or number.'
    : ''
})
const canContinue = computed(() => trimmed.value.length > 0 && !nameError.value && !saving.value)
const steps = ['Configure', 'Install agent', 'Connected'] as const
const announcement = computed(() => {
  if (step.value === 1) return 'Step 1 of 3: Configure.'
  if (step.value === 3) return `${trimmed.value} connected.`
  if (tokenError.value) return ''
  return credential.value ? `Waiting for ${trimmed.value} to connect.` : `Preparing the agent credential for ${trimmed.value}.`
})
watch(step, async current => {
  if (current === 1) return
  await nextTick()
  if (active) document.getElementById('edge-wizard-step-heading')?.focus()
})

const shown = computed(() => agentCommand(MASKED, release.value, kind.value))
const copied = computed(() => agentCommand(credential.value, release.value, kind.value))
const helmShown = computed(() => helmCommand(MASKED, release.value))
const helmCopied = computed(() => helmCommand(credential.value, release.value))

async function create() {
  if (!canContinue.value) return
  saving.value = true
  error.value = ''
  try {
    await createEdge(props.ctx, kind.value, trimmed.value)
    trackAddon(props.ctx, 'edge_created', { kind: edgeKindLabel(kind.value) })
    if (!active) return
    step.value = 2
    watchEdge()
  } catch (e) {
    if (active) error.value = e instanceof Error ? e.message : 'Create failed'
  } finally {
    if (active) saving.value = false
  }
}

// watchEdge follows the new edge: first for its agent credential, then for
// its agent connecting.
function watchEdge() {
  const edgeName = trimmed.value
  const edgeKind = kind.value
  const started = Date.now()
  elapsed.value = 0
  clock = setInterval(() => {
    elapsed.value = Math.floor((Date.now() - started) / 1000)
    if (elapsed.value >= 30 && !credential.value) {
      tokenError.value = 'The edge has no agent credential yet. The add-on may be busy or down; this page keeps trying.'
    }
  }, 1000)
  // The credential is a verb's answer, not an object: asked for until issued.
  poll = setInterval(async () => {
    if (!active || step.value !== 2 || credential.value) return
    try {
      const issued = await agentCredential(props.ctx, KINDS[edgeKind].resource, edgeName)
      if (!active || step.value !== 2) return
      if (issued) {
        credential.value = issued.credential
        release.value = issued.release
        tokenError.value = ''
        clearInterval(poll)
        poll = undefined
      }
    } catch {
      // Passing; the next poll asks again.
    }
  }, 2500)
  // The agent connecting is the edge's status: it arrives by watch.
  const source = edgeWatch(props.ctx, edgeKind, edgeName)
  stopWatch = watchChanges(source.fetch, source.targets, () => void checkConnected(edgeKind, edgeName), { debounceMs: 100 })
  void checkConnected(edgeKind, edgeName)
}

async function checkConnected(edgeKind: EdgeKind, edgeName: string) {
  try {
    const edge = await getEdge(props.ctx, edgeKind, edgeName)
    if (!active || step.value !== 2 || !edge) return
    if (edge.connected) {
      agentVersion.value = edge.agentVersion
      trackAddon(props.ctx, 'edge_connected', { kind: edgeKindLabel(edgeKind) })
      stop()
      credential.value = ''
      step.value = 3
    }
  } catch {
    // Passing; the next change asks again.
  }
}

function leave(event: 'cancel' | 'created') {
  active = false
  stop()
  credential.value = ''
  if (event === 'cancel') emit('cancel')
  else emit('created', trimmed.value, kind.value)
}

function duration(seconds: number) {
  return seconds < 60 ? `${seconds}s` : `${Math.floor(seconds / 60)}m ${seconds % 60}s`
}
</script>

<template>
  <div class="wiz k-create-page">
    <button type="button" class="k-btn k-btn--ghost k-back-action" :disabled="saving" @click="leave(step === 1 ? 'cancel' : 'created')">
      <ArrowLeft :size="14" aria-hidden="true" /> {{ step === 1 ? 'Back to edges' : `Go to ${trimmed}` }}
    </button>
    <header class="k-create-header">
      <h2 class="k-create-title">Connect an edge</h2>
      <p class="k-create-description">A Kubernetes cluster, a Linux host, a Mac, or a Windows host that you want to manage from this workspace.</p>
    </header>

    <ol class="wiz-steps k-wizard-steps" aria-label="Edge connection progress">
      <li v-for="(label, index) in steps" :key="label" :aria-current="step === index + 1 ? 'step' : undefined">{{ label }}</li>
    </ol>
    <span class="wiz-sr-only" role="status" aria-live="polite" aria-atomic="true">{{ announcement }}</span>

    <InlineNotification v-if="error" tone="error" :message="error" />

    <!-- Step 1 -->
    <form v-if="step === 1" class="k-create-surface k-create-surface--guided" :aria-busy="saving" @submit.prevent="create">
      <div class="k-create-body k-create-body--guided">
        <div class="k-create-fields">
          <label for="edge-name" class="lbl">Edge name</label>
          <input
            id="edge-name"
            v-model="name"
            class="k-input"
            placeholder="e.g. prod-us-east-1"
            required
            maxlength="253"
            autocomplete="off"
            spellcheck="false"
            :aria-invalid="nameError ? 'true' : undefined"
            :aria-describedby="nameError ? 'edge-name-error' : 'edge-name-help'"
            :disabled="saving"
          />
          <p v-if="nameError" id="edge-name-error" class="field-error" role="alert">{{ nameError }}</p>
          <p v-else id="edge-name-help" class="muted">Use a unique name with lowercase letters, numbers, hyphens, or dots. Each part must start and end with a letter or number.</p>

          <fieldset class="types">
            <legend class="lbl">Type</legend>
            <label class="type" :class="{ sel: kind === 'kubernetes' }" for="edge-type-kubernetes">
              <input id="edge-type-kubernetes" v-model="kind" class="type-radio" name="edge-type" type="radio" value="kubernetes" :disabled="saving" />
              <Boxes :size="15" aria-hidden="true" /> <span><b>Kubernetes</b><small>Existing K8s cluster</small></span>
            </label>
            <label class="type" :class="{ sel: kind === 'server' }" for="edge-type-server">
              <input id="edge-type-server" v-model="kind" class="type-radio" name="edge-type" type="radio" value="server" :disabled="saving" />
              <Server :size="15" aria-hidden="true" /> <span><b>Linux</b><small>Bare-metal or VM, reached over SSH</small></span>
            </label>
            <label class="type" :class="{ sel: kind === 'mac' }" for="edge-type-mac">
              <input id="edge-type-mac" v-model="kind" class="type-radio" name="edge-type" type="radio" value="mac" :disabled="saving" />
              <Laptop :size="15" aria-hidden="true" /> <span><b>macOS</b><small>A Mac running coding harnesses</small></span>
            </label>
            <label class="type" :class="{ sel: kind === 'windows' }" for="edge-type-windows">
              <input id="edge-type-windows" v-model="kind" class="type-radio" name="edge-type" type="radio" value="windows" :disabled="saving" />
              <Monitor :size="15" aria-hidden="true" /> <span><b>Windows</b><small>Windows 11+ or Windows Server</small></span>
            </label>
          </fieldset>
        </div>
        <CreateGuidance
          title="Before you create"
          :description="kind === 'kubernetes'
            ? 'You will need access to the cluster, and a place in or next to it to run the Railgrid agent.'
            : kind === 'mac'
              ? 'You will need a terminal on this Mac, as the user whose Claude Code, Codex, or Antigravity it should offer. A shell in the browser also needs Remote Login on.'
              : kind === 'windows'
                ? 'You will need PowerShell on this Windows host as a standard non-elevated user account (or a Windows Service under one). Browser terminal access also needs OpenSSH Server running.'
                : 'You will need access to this host to run the Railgrid agent on it.'"
        />
      </div>
      <div class="k-create-actions">
        <button type="button" class="k-btn k-btn--ghost" :disabled="saving" @click="leave('cancel')">Cancel</button>
        <button type="submit" class="k-btn k-btn--primary" :disabled="!canContinue">
          <Loader2 v-if="saving" :size="14" class="k-spin" aria-hidden="true" />
          {{ saving ? 'Creating…' : 'Create & continue' }}
          <ArrowRight v-if="!saving" :size="14" aria-hidden="true" />
        </button>
      </div>
    </form>

    <!-- Step 2 -->
    <div v-else-if="step === 2" class="k-create-surface">
      <div class="wiz-card">
        <h3 id="edge-wizard-step-heading" tabindex="-1">Install the agent on your {{ KINDS[kind].target }}</h3>
        <p v-if="kind === 'kubernetes'" class="muted">
          Install the agent into the cluster with Helm, or run it anywhere with a kubeconfig for the cluster. This updates
          automatically when <b>{{ trimmed }}</b> connects.
        </p>
        <p v-else class="muted">Run the command below on the target. This updates automatically when <b>{{ trimmed }}</b> connects.</p>
        <p v-if="kind === 'mac'" class="muted">
          On a Mac, run it in a terminal as yourself, not with sudo, with the darwin build of <code>railgrid-agent</code>: its
          coding harnesses run as the user the agent runs as. It keeps running while the terminal is open.
        </p>
        <p v-else-if="kind === 'windows'" class="muted">
          On Windows 11+ or Windows Server, run it in PowerShell as a standard non-elevated user (or install it as a
          Windows Service under that account) with the Windows build of <code>railgrid-agent.exe</code>: its coding
          harnesses run as that account.
        </p>

        <InlineNotification v-if="tokenError" tone="warning" announce="assertive" :message="tokenError" />
        <div v-else-if="!credential" class="muted row"><Loader2 :size="14" class="k-spin" aria-hidden="true" /> Preparing the agent credential…</div>

        <template v-if="credential && kind === 'kubernetes'">
          <Snippet title="Helm: in the cluster" label="Helm install command" :text="helmShown" :copy-text="helmCopied" @copied="onCommandCopied" />
          <p class="muted">The agent acts in the cluster as cluster-admin; set <code>rbac.clusterRole</code> to bind less.</p>
          <Snippet title="railgrid-agent: outside the cluster" label="agent command" :text="`${shown} [--kubeconfig <path>]`" :copy-text="copied" @copied="onCommandCopied" />
        </template>
        <Snippet
          v-else-if="credential"
          title="railgrid-agent"
          label="agent command"
          :text="shown"
          :copy-text="copied"
          @copied="onCommandCopied"
        />
        <p v-if="credential" class="muted">The credential is shown masked and is in what you copy. It is this edge's own and stops working when the edge is deleted.</p>

        <div class="waiting"><Loader2 :size="14" class="k-spin" aria-hidden="true" /> Waiting for <b>{{ trimmed }}</b> to connect… <span class="muted">({{ duration(elapsed) }})</span></div>
      </div>
      <div class="k-create-actions">
        <button type="button" class="k-btn k-btn--ghost" @click="leave('created')">Skip waiting — continue</button>
      </div>
    </div>

    <!-- Step 3 -->
    <div v-else class="k-create-surface">
      <div class="wiz-card center">
        <PartyPopper :size="30" aria-hidden="true" />
        <h3 id="edge-wizard-step-heading" tabindex="-1"><b>{{ trimmed }}</b> is online</h3>
        <p class="muted">Agent {{ agentVersion || '—' }} · connected after {{ duration(elapsed) }}</p>
      </div>
      <div class="k-create-actions">
        <button type="button" class="k-btn k-btn--primary" @click="leave('created')">Continue <ArrowRight :size="14" aria-hidden="true" /></button>
      </div>
    </div>
  </div>
</template>
