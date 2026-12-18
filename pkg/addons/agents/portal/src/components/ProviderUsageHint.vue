<script setup lang="ts">
// The composer's line about the active model's provider, shown only once its
// allowance is nearly used or spent. The wait is counted against the kit's
// shared clock; the usage itself is read once by the chat.
import { TriangleAlert } from 'lucide-vue-next'
import { computed } from 'vue'
import { useReactiveTimestampNow } from '@portal/portalkit/timestampClock'
import { providerUsageHint } from '../provider-usage-hint'
import type { ProviderUsage } from '../types'

const props = defineProps<{
  usage: ProviderUsage
  provider?: string
}>()

const clock = useReactiveTimestampNow()
const hint = computed(() => providerUsageHint(props.usage, clock.value, props.provider))
</script>

<template>
  <p v-if="hint" class="agents-composer-waiting" :class="{ 'is-blocked': hint.spent }" role="status" data-provider-usage-hint>
    <TriangleAlert v-if="hint.spent" :size="14" :stroke-width="1.75" aria-hidden="true" />
    <span>{{ hint.text }}</span>
  </p>
</template>
