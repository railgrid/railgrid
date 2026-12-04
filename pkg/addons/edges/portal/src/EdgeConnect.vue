<!--
  Connecting an edge starts by naming it: the edge is an object in the
  workspace, and the add-on answers it with a join token for its agent.
-->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { ArrowLeft, Boxes, Loader2, Server } from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { createEdge } from './api'
import { follow, href } from './links'
import { edgePath } from './routes'
import { KINDS, type EdgeKind, type EdgesContext } from './types'

const props = defineProps<{ ctx: EdgesContext }>()

const kind = ref<EdgeKind>('kubernetes')
const name = ref('')
const busy = ref(false)
const failure = ref('')
const touched = ref(false)

// A Kubernetes object name: what kcp would refuse is said here first.
const NAME = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/
const nameError = computed(() => {
  const value = name.value.trim()
  if (!value) return 'Give the edge a name.'
  if (!NAME.test(value)) return 'Use lowercase letters, digits and hyphens, starting and ending with a letter or digit (63 at most).'
  return ''
})

async function submit() {
  touched.value = true
  if (nameError.value || busy.value) return
  busy.value = true
  failure.value = ''
  try {
    const edge = await createEdge(props.ctx, kind.value, name.value.trim())
    props.ctx.navigate(edgePath(edge.kind, edge.name), { replace: true })
  } catch (e) {
    failure.value = e instanceof Error ? e.message : 'The edge could not be created.'
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <a class="edges-back" :href="href(ctx, '')" @click="follow(ctx, '', $event)">
    <ArrowLeft :size="14" aria-hidden="true" /> Edges
  </a>
  <header class="edges-header">
    <div>
      <h1>Connect an edge</h1>
      <p>Name the edge. You then get a join token for the agent that runs on it.</p>
    </div>
  </header>

  <form class="k-card edges-form" novalidate @submit.prevent="submit">
    <fieldset class="edges-kinds">
      <legend class="k-eyebrow">What are you connecting?</legend>
      <label v-for="(info, key) in KINDS" :key="key" class="edges-kind" :class="{ 'is-selected': kind === key }">
        <input v-model="kind" type="radio" name="edge-kind" :value="key" :disabled="busy" />
        <component :is="key === 'server' ? Server : Boxes" :size="18" aria-hidden="true" />
        <span>
          <strong>{{ info.label }}</strong>
          <small>{{ key === 'server' ? 'A host you reach over SSH.' : 'A cluster you reach with kubectl.' }}</small>
        </span>
      </label>
    </fieldset>

    <div class="edges-field">
      <label class="k-eyebrow" for="edges-connect-name">Name</label>
      <input
        id="edges-connect-name"
        v-model="name"
        class="k-input"
        type="text"
        autocomplete="off"
        spellcheck="false"
        placeholder="e.g. prod-eu-1"
        :disabled="busy"
        :aria-invalid="touched && !!nameError || undefined"
        aria-describedby="edges-connect-name-help"
        @blur="touched = true"
      />
      <p id="edges-connect-name-help" class="edges-help" :class="{ 'is-error': touched && nameError }">
        {{ touched && nameError ? nameError : 'How the edge is addressed in this workspace. It cannot be changed later.' }}
      </p>
    </div>

    <InlineNotification v-if="failure" tone="error" title="Could not create the edge" :message="failure" />

    <div class="edges-form-actions">
      <a class="k-btn k-btn--ghost" :href="href(ctx, '')" @click="follow(ctx, '', $event)">Cancel</a>
      <button type="submit" class="k-btn k-btn--primary" :disabled="busy">
        <Loader2 v-if="busy" :size="14" class="k-spin" aria-hidden="true" />
        {{ busy ? 'Creating…' : 'Create edge' }}
      </button>
    </div>
  </form>
</template>
