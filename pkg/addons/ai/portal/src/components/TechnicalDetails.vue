<!-- Ported from v1's providers/agents/portal/src/components/TechnicalDetails.vue:
     a diagnostic is supporting detail behind a disclosure, never the headline. -->
<script setup lang="ts">
import { computed } from 'vue'
import { ChevronDown } from 'lucide-vue-next'
import { sanitizeTechnicalDiagnostic } from '../model-probe-result'

const props = defineProps<{ diagnostic?: string; compact?: boolean }>()
const safeDiagnostic = computed(() => sanitizeTechnicalDiagnostic(props.diagnostic))
</script>

<template>
  <details v-if="safeDiagnostic" class="k-resource-technical" :class="{ 'k-resource-technical--compact': compact }">
    <summary class="k-resource-technical__summary">
      <span class="k-resource-technical__summary-label">Technical details</span>
      <ChevronDown class="k-resource-technical__chevron" :size="14" :stroke-width="1.75" aria-hidden="true" />
    </summary>
    <div class="k-resource-technical__body">
      <pre class="k-resource-technical__pre" tabindex="0" aria-label="Technical error details">{{ safeDiagnostic }}</pre>
    </div>
  </details>
</template>
