<!--
  Connecting an edge, in three steps: name it, install its agent, see it
  connect. The edge is an object in the workspace; the add-on answers it with
  a join token, which the page puts into the command that starts the agent.
-->
<script setup lang="ts">
import { computed, nextTick, onUnmounted, ref, watch } from 'vue'
import { ArrowLeft, ArrowRight, Boxes, Loader2, PartyPopper, Server } from 'lucide-vue-next'
import CreateGuidance from '@portal/portalkit/CreateGuidance.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { createEdge, getEdge } from './api'
import { MASKED, agentCommand, loadConfig, type Config } from './config'
import Snippet from './Snippet.vue'
import { KINDS, type EdgeKind, type EdgesContext } from './types'

const props = defineProps<{ ctx: EdgesContext }>()
const emit = defineEmits<{ cancel: []; created: [name: string, kind: EdgeKind] }>()

type Step = 1 | 2 | 3
const step = ref<Step>(1)
const name = ref('')
const kind = ref<EdgeKind>('kubernetes')
const saving = ref(false)
const error = ref('')

const joinToken = ref('')
const tokenError = ref('')
const agentVersion = ref('')
const elapsed = ref(0)
const config = ref<Config | null>(null)
void loadConfig(props.ctx).then(loaded => { config.value = loaded })

let poll: ReturnType<typeof setInterval> | undefined
let clock: ReturnType<typeof setInterval> | undefined
let active = true

function stop() {
  clearInterval(poll)
  clearInterval(clock)
  poll = clock = undefined
}
onUnmounted(() => {
  active = false
  stop()
  joinToken.value = ''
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
  return joinToken.value ? `Waiting for ${trimmed.value} to connect.` : `Generating join token for ${trimmed.value}.`
})
watch(step, async current => {
  if (current === 1) return
  await nextTick()
  if (active) document.getElementById('edge-wizard-step-heading')?.focus()
})

const shown = computed(() => agentCommand(config.value, props.ctx, kind.value, trimmed.value, MASKED))
const copied = computed(() => agentCommand(config.value, props.ctx, kind.value, trimmed.value, joinToken.value))

async function create() {
  if (!canContinue.value) return
  saving.value = true
  error.value = ''
  try {
    await createEdge(props.ctx, kind.value, trimmed.value)
    if (!active) return
    step.value = 2
    watchEdge()
  } catch (e) {
    if (active) error.value = e instanceof Error ? e.message : 'Create failed'
  } finally {
    if (active) saving.value = false
  }
}

// watchEdge follows the new edge: first for its join token, then for its
// agent connecting.
function watchEdge() {
  const edgeName = trimmed.value
  const edgeKind = kind.value
  const started = Date.now()
  elapsed.value = 0
  clock = setInterval(() => {
    elapsed.value = Math.floor((Date.now() - started) / 1000)
    if (elapsed.value >= 30 && !joinToken.value) {
      tokenError.value = 'The edge has no join token yet. The add-on may be busy or down; this page keeps trying.'
    }
  }, 1000)
  poll = setInterval(async () => {
    if (!active || step.value !== 2) return
    try {
      const edge = await getEdge(props.ctx, edgeKind, edgeName)
      if (!active || step.value !== 2 || !edge) return
      if (edge.joinToken) {
        joinToken.value = edge.joinToken
        tokenError.value = ''
      }
      if (edge.connected) {
        agentVersion.value = edge.agentVersion
        stop()
        joinToken.value = ''
        step.value = 3
      }
    } catch {
      // Passing; the next poll asks again.
    }
  }, 2500)
}

function leave(event: 'cancel' | 'created') {
  active = false
  stop()
  joinToken.value = ''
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
      <h1 class="k-create-title">Connect an edge</h1>
      <p class="k-create-description">A Kubernetes cluster or a Linux host that you want to manage from this workspace.</p>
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
          </fieldset>
        </div>
        <CreateGuidance
          title="Before you create"
          :description="kind === 'kubernetes'
            ? 'You will need access to the cluster, and a place in or next to it to run the Railgrid agent.'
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
        <p class="muted">Run the command below on the target. This updates automatically when <b>{{ trimmed }}</b> connects.</p>

        <InlineNotification v-if="tokenError" tone="warning" announce="assertive" :message="tokenError" />
        <div v-else-if="!joinToken" class="muted row"><Loader2 :size="14" class="k-spin" aria-hidden="true" /> Generating join token…</div>

        <Snippet
          v-if="joinToken"
          title="railgrid-agent"
          label="agent command"
          :text="shown"
          :copy-text="copied"
        />
        <p v-if="joinToken" class="muted">The join token is shown masked and is in what you copy. It works once: the agent keeps what it is handed for it.</p>
        <InlineNotification
          v-if="joinToken && config && !config.agentServer"
          tone="warning"
          announce="off"
          message="This installation does not say where agents connect. Replace the --server placeholder with the address of the edges add-on."
        />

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
