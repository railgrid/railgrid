<!-- Canonical shared model connection summary. Credentials and actions remain caller-owned. -->
<script setup lang="ts">
import { Cpu } from 'lucide-vue-next'
import StatusBadge from '../portalkit/StatusBadge.vue'
import { ensureAgentUIStyles } from '../agentkit/styles'
ensureAgentUIStyles()
withDefaults(defineProps<{ name: string; model: string; endpoint?: string; endpointLabel?: string; resourceLabel?: string; configured: boolean; isDefault?: boolean; testState?: string; testTone?: 'success' | 'warning' | 'danger' | 'muted'; busy?: boolean }>(), {
  endpointLabel: 'Endpoint',
  resourceLabel: 'Model',
})
</script>
<template>
  <article class="k-model-connection" :aria-label="`${resourceLabel} ${name}`" :aria-busy="busy">
    <div class="k-model-connection__heading">
      <span class="k-model-connection__icon" aria-hidden="true"><Cpu :stroke-width="1.75" /></span>
      <div class="k-model-connection__identity"><h3><slot name="name">{{ name }}</slot></h3><p :title="model">{{ model }}</p></div>
      <span v-if="isDefault" class="k-badge k-badge--muted k-badge--label">Default</span>
      <slot name="header-actions" />
    </div>
    <dl class="k-model-connection__endpoint"><dt>{{ endpointLabel }}</dt><dd :title="endpoint"><slot name="endpoint">{{ endpoint || 'Provider default' }}</slot></dd></dl>
    <div class="k-model-connection__state">
      <StatusBadge :status="!configured ? 'Needs credential' : (testState || 'Not tested')" :tone="!configured ? 'warning' : (testTone || 'muted')" />
    </div>
    <slot />
    <footer v-if="$slots.actions" class="k-model-connection__actions"><slot name="actions" /></footer>
  </article>
</template>
