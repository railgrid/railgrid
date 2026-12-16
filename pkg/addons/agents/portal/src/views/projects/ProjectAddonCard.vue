<script setup lang="ts">
import { computed } from 'vue'
import { Blocks } from 'lucide-vue-next'
import { addonTargetHref, followAddonTarget, isPlainClick } from '@portal/addons/addonLinks'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import type { DevelopmentProcess, ProjectDevelopmentAddon } from '../../projectsApi'
import type { RailgridContext } from '../../types'
import { addonPreviewStatus, canRequestDevelopmentAddon, developmentAddonTarget, isAddonBound } from './addonPreview'

const props = defineProps<{
  ctx: RailgridContext
  addon: ProjectDevelopmentAddon
  server?: DevelopmentProcess | null
  templateName?: string
  loading?: boolean
  requesting?: boolean
  requestError?: string
  showThreadAction?: boolean
  modal?: boolean
}>()

const emit = defineEmits<{
  refresh: []
  'request-addon': []
  'open-thread': []
  'opened-addon': []
}>()

const bound = computed(() => isAddonBound(props.addon))
const canRequest = computed(() => canRequestDevelopmentAddon(props.addon))
const requestLabel = computed(() => {
  if (props.requesting) return 'Requesting…'
  return props.addon.phase === 'Failed' || Boolean(props.addon.problem)
    ? 'Retry development add-on'
    : 'Request development add-on'
})
const target = computed(() => developmentAddonTarget(props.addon))
const href = computed(() => addonTargetHref(props.ctx, target.value))
const status = computed(() => addonPreviewStatus(props.addon, props.server))
// serverLog is shown when the server is not running: its last lines say why.
const serverLog = computed(() =>
  !bound.value && props.server?.configured && !props.server.running ? (props.server.logTail || '').trim() : '',
)

function openAddon(event: MouseEvent): void {
  const plain = isPlainClick(event)
  followAddonTarget(props.ctx, target.value, event)
  if (plain) emit('opened-addon')
}
</script>

<template>
  <component
    :is="modal ? 'div' : 'section'"
    :class="modal ? 'agents-addon-preview__card agents-addon-preview__card--modal' : 'agents-addon-preview__card'"
    :aria-labelledby="modal ? undefined : 'agents-addon-preview-title'"
  >
    <div v-if="!modal" class="agents-addon-preview__header">
      <div class="agents-addon-preview__title">
        <Blocks :size="18" :stroke-width="1.75" aria-hidden="true" />
        <h3 id="agents-addon-preview-title">{{ addon.displayName }}</h3>
      </div>
      <StatusBadge :status="status.label" :tone="status.tone" />
    </div>

    <p class="agents-addon-preview__desc">
      Add-on projects run as native Railgrid add-ons inside the Console rather than a standalone browser preview.
      {{ status.detail }}
    </p>

    <InlineNotification
      v-if="requestError"
      tone="warning"
      title="Could not request development add-on"
      :message="requestError"
    />

    <InlineNotification
      v-if="addon.problem || (!bound && addon.phase === 'Failed')"
      tone="warning"
      title="Development add-on needs attention"
      :message="addon.problem || addon.message || 'The development add-on request failed.'"
    />

    <div v-if="serverLog" class="agents-addon-preview__log">
      <p class="agents-addon-preview__log-title">Server log (last lines)</p>
      <pre aria-label="Last lines of the add-on server's log">{{ serverLog }}</pre>
    </div>

    <div class="agents-addon-preview__actions">
      <button
        v-if="canRequest"
        type="button"
        class="k-btn k-btn--primary"
        :disabled="requesting || loading"
        @click="emit('request-addon')"
      >
        {{ requestLabel }}
      </button>
      <a
        v-if="bound && href"
        :href="href"
        class="k-btn k-btn--primary"
        @click="openAddon"
      >
        Open {{ addon.displayName }}
      </a>
      <button
        v-if="showThreadAction"
        type="button"
        class="k-btn k-btn--ghost"
        @click="emit('open-thread')"
      >
        Open in Thread
      </button>
      <button
        type="button"
        class="k-btn k-btn--ghost"
        :disabled="loading"
        @click="emit('refresh')"
      >
        {{ loading ? 'Checking…' : 'Check again' }}
      </button>
    </div>

    <dl class="agents-addon-preview__meta">
      <div>
        <dt>Template</dt>
        <dd><code>{{ templateName || 'addon' }}</code></dd>
      </div>
      <div>
        <dt>Add-on</dt>
        <dd><code>{{ addon.addon || 'Pending' }}</code></dd>
      </div>
      <div>
        <dt>AddonRequest</dt>
        <dd><code>{{ addon.request }}</code></dd>
      </div>
      <div>
        <dt>Binding</dt>
        <dd><code>{{ addon.binding || addon.phase || 'Pending' }}</code></dd>
      </div>
    </dl>
  </component>
</template>
