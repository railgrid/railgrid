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

<script setup lang="ts">
import { computed } from 'vue'

const props = withDefaults(defineProps<{
  tone?: 'neutral' | 'success' | 'danger' | 'warning'
}>(), {
  tone: 'neutral',
})

const toneClass = computed(() => {
  switch (props.tone) {
    case 'success':
      return 'border-success-border bg-success-subtle text-success'
    case 'danger':
      return 'border-danger/30 bg-danger-subtle text-danger'
    case 'warning':
      return 'border-warning/30 bg-warning-subtle text-warning'
    default:
      return 'border-border-default bg-surface-raised text-text-secondary'
  }
})
</script>

<template>
  <div
    class="mx-auto mb-[18px] inline-flex size-12 items-center justify-center rounded-lg border"
    :class="toneClass"
    aria-hidden="true"
  >
    <slot />
  </div>
</template>
