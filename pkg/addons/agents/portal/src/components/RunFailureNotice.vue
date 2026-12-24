<script setup lang="ts">
import { TriangleAlert } from 'lucide-vue-next'
import { computed } from 'vue'
import RunFailureRetryLine from './RunFailureRetryLine.vue'
import TechnicalDetails from './TechnicalDetails.vue'
import {
  runFailurePresentation,
  sanitizeTechnicalDiagnostic,
  type FailureRecoveryTarget,
  type RunFailurePhase,
} from '../failure-presentation'

const props = defineProps<{
  phase: RunFailurePhase
  diagnostic?: string
}>()

const emit = defineEmits<{
  recovery: [target: FailureRecoveryTarget]
}>()

const safeDiagnostic = computed(() => sanitizeTechnicalDiagnostic(props.diagnostic))
const presentation = computed(() => runFailurePresentation(props.phase, safeDiagnostic.value))
</script>

<template>
  <section class="agents-run-state agents-run-state--inspection" :class="`agents-run-state--${phase}`" :role="phase === 'failed' ? 'alert' : 'status'">
    <TriangleAlert class="agents-run-state__icon" :stroke-width="1.9" aria-hidden="true" />
    <div class="agents-run-state__body">
      <h3>{{ presentation.title }}</h3>
      <p>{{ presentation.summary }}</p>
      <RunFailureRetryLine v-if="presentation.retry" :retry="presentation.retry" />
      <button
        v-if="presentation.recovery"
        class="k-btn k-btn--primary agents-run-state__recovery"
        type="button"
        @click="emit('recovery', presentation.recovery.target)"
      >
        {{ presentation.recovery.label }}
      </button>
      <TechnicalDetails class="agents-run-state__details" :diagnostic="safeDiagnostic" compact copyable />
    </div>
  </section>
</template>
