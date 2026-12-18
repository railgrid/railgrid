<script setup lang="ts">
// When a failed run's provider takes the request again, as one plain line.
// The wait is counted against the kit's shared clock, so it stays current
// without asking anything again; only a failure that names a time mounts this.
import { computed } from 'vue'
import { useReactiveTimestampNow } from '@portal/portalkit/timestampClock'
import { retryAfterLine, type RunFailureRetry } from '../failure-presentation'

const props = defineProps<{ retry: RunFailureRetry }>()

const clock = useReactiveTimestampNow()
const line = computed(() => retryAfterLine(props.retry, clock.value))
</script>

<template>
  <p v-if="line" data-run-failure-retry>{{ line }}</p>
</template>
