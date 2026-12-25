<script setup lang="ts">
import { computed, useId } from 'vue'
import { FileText, LoaderCircle, ShieldCheck } from 'lucide-vue-next'
import type { PermissionOptionView } from '@portal/agentkit/thread'
import ApprovalDisclosure from './ApprovalDisclosure.vue'
import { approvalDisclosure } from '../approval-disclosure'

const props = withDefaults(defineProps<{
  tool?: unknown
  args?: unknown
  options?: readonly PermissionOptionView[]
  busy?: 'approve' | 'deny' | string
  disabled?: boolean
  resolved?: 'approve' | 'deny'
  approveLabel?: string
  approveBusyLabel?: string
  headingLevel?: 3 | 4
}>(), { approveLabel: 'Approve', approveBusyLabel: 'Approving…', headingLevel: 3 })
const emit = defineEmits<{ decide: [decision: 'approve' | 'deny', optionID?: string] }>()
const id = useId()
const disclosure = computed(() => approvalDisclosure(props.tool, props.args))
const isExitPlan = computed(() => typeof props.tool === 'string' && /(?:^|__|[:./-])exit[_-]?plan[_-]?mode$/i.test(props.tool.trim()))
const request = computed<Record<string, unknown>>(() => disclosure.value.valid ? JSON.parse(props.args as string) : {})
const command = computed(() => {
  const value = request.value.command
  if (typeof value === 'string') return value
  if (Array.isArray(value) && value.length && value.every(arg => typeof arg === 'string')) return value.map(arg => JSON.stringify(arg)).join(' ')
  return ''
})
const directory = computed(() => typeof request.value.cwd === 'string' ? request.value.cwd : '')
const reason = computed(() => typeof request.value.reason === 'string' ? request.value.reason : '')
function isAllowOption(opt: PermissionOptionView): boolean {
  const kind = opt.kind.trim().toLowerCase()
  return kind.startsWith('allow') || kind.startsWith('approve')
}
function isRejectOption(opt: PermissionOptionView): boolean {
  const kind = opt.kind.trim().toLowerCase()
  return kind.startsWith('reject') || kind.startsWith('deny')
}
// Place reject/deny choices on the left and allow choices on the right to
// match Railgrid's standard [Deny] [Allow] approval button order.
const orderedOptions = computed(() => {
  const opts = props.options ?? []
  const rejects = opts.filter(isRejectOption)
  const others = opts.filter(opt => !isRejectOption(opt) && !isAllowOption(opt))
  const allows = opts.filter(isAllowOption)
  return [...rejects, ...others, ...allows]
})
function isPrimaryOption(opt: PermissionOptionView, index: number): boolean {
  if (!isAllowOption(opt)) return false
  const firstAllow = orderedOptions.value.findIndex(isAllowOption)
  return index === firstAllow
}
function decide(decision: 'approve' | 'deny', optionID?: string): void {
  if (props.busy || props.disabled || props.resolved || (decision === 'approve' && !disclosure.value.valid)) return
  emit('decide', decision, optionID)
}
</script>

<template>
  <section class="agents-approval agents-permission-card k-card" :aria-labelledby="`${id}-heading`" :aria-busy="!!busy || undefined">
    <div :id="`${id}-heading`" class="agents-permission-card__heading">
      <FileText v-if="isExitPlan" :size="16" :stroke-width="1.75" aria-hidden="true" />
      <ShieldCheck v-else :size="16" :stroke-width="1.75" aria-hidden="true" />
      {{ isExitPlan ? 'Plan ready for review' : 'Permission required' }}
      <span v-if="!resolved" class="muted">· Waiting for your approval</span>
    </div>
    <component :is="`h${headingLevel}`" class="agents-permission-card__prompt">{{ isExitPlan ? 'Approve this plan to begin execution?' : 'Allow this action?' }}</component>
    <template v-if="command">
      <div class="agents-permission-card__request">
        <span class="agents-permission-card__label">{{ disclosure.tool }} · Command</span>
        <pre class="agents-permission-card__command">{{ command }}</pre>
        <p v-if="directory" class="agents-permission-card__directory">Directory: <code>{{ directory }}</code></p>
        <p v-if="reason" class="agents-permission-card__reason">{{ reason }}</p>
      </div>
      <details class="agents-permission-card__details">
        <summary>Full request</summary>
        <ApprovalDisclosure :tool="tool" :args="args" details-only />
      </details>
    </template>
    <ApprovalDisclosure v-else :tool="tool" :args="args" details-only />
    <p v-if="resolved" class="agents-approval-done" role="status">{{ resolved === 'approve' ? 'Approved — the run is resuming.' : 'Denied — the agent was told no.' }}</p>
    <div v-else-if="orderedOptions.length" class="agents-approval-actions agents-permission-card__actions" role="group" aria-label="Permission decision">
      <button
        v-for="(opt, index) in orderedOptions"
        :key="opt.optionId"
        class="k-btn"
        :class="isPrimaryOption(opt, index) ? 'k-btn--primary' : 'k-btn--ghost secondary'"
        type="button"
        :disabled="disabled || !!busy || (!isRejectOption(opt) && (!isAllowOption(opt) || !disclosure.valid))"
        :aria-busy="busy === opt.optionId || undefined"
        @click="decide(isAllowOption(opt) ? 'approve' : 'deny', opt.optionId)"
      >
        <LoaderCircle v-if="busy === opt.optionId" :size="16" class="k-spin" aria-hidden="true" />{{ opt.name }}
      </button>
    </div>
    <div v-else class="agents-approval-actions agents-permission-card__actions" role="group" aria-label="Permission decision">
      <button class="k-btn k-btn--ghost secondary" type="button" :disabled="disabled || !!busy" :aria-busy="busy === 'deny' || undefined" @click="decide('deny')">
        <LoaderCircle v-if="busy === 'deny'" :size="16" class="k-spin" aria-hidden="true" />{{ busy === 'deny' ? 'Denying…' : 'Deny' }}
      </button>
      <button class="k-btn k-btn--primary" type="button" :disabled="disabled || !!busy || !disclosure.valid" :aria-busy="busy === 'approve' || undefined" @click="decide('approve')">
        <LoaderCircle v-if="busy === 'approve'" :size="16" class="k-spin" aria-hidden="true" />{{ busy === 'approve' ? approveBusyLabel : approveLabel }}
      </button>
    </div>
  </section>
</template>

<style scoped>
.agents-permission-card { display: grid; gap: 12px; min-width: 0; padding: 14px 16px; background: var(--color-surface-overlay, #171927); }
.agents-permission-card__heading { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; color: var(--color-text-secondary, #a7a9c2); font-size: 13px; }
.agents-permission-card__prompt { max-width: 72ch; margin: 0; color: var(--color-text-primary, #e9e9f2); font-size: 16px; font-weight: 500; line-height: 1.4; }
.agents-permission-card__request { display: grid; gap: 6px; min-width: 0; }
.agents-permission-card__label, .agents-permission-card__details { color: var(--color-text-secondary, #a7a9c2); font-size: 13px; }
.agents-permission-card__command { max-block-size: 20dvh; overflow: auto; margin: 0; padding: 10px 12px; border-radius: 6px; background: var(--color-surface-raised, #111320); color: var(--color-text-primary, #e9e9f2); white-space: pre-wrap; overflow-wrap: anywhere; font-size: 13px; }
.agents-permission-card__directory, .agents-permission-card__reason { margin: 0; font-size: 13px; overflow-wrap: anywhere; }
.agents-permission-card__details { min-width: 0; }
.agents-permission-card__details summary { width: fit-content; cursor: pointer; }
.agents-permission-card :deep(.agents-approval-args) { max-block-size: 24dvh; overflow: auto; overflow-wrap: anywhere; margin-block-end: 0; }
.agents-permission-card__actions { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 8px; }
.agents-permission-card__actions button { min-height: 34px; padding-inline: 12px; }
@media (pointer: coarse) { .agents-permission-card__actions button { min-height: 44px; } }
@media (max-width: 639px) {
  .agents-permission-card__actions { gap: 10px; }
  .agents-permission-card__actions > button { min-height: 44px; }
  .agents-permission-card__actions:has(> button:nth-child(2):last-child) > button { flex: 1 1 0; }
  .agents-permission-card__actions:has(> button:nth-child(3)) { flex-direction: column; align-items: stretch; }
  .agents-permission-card__actions:has(> button:nth-child(3)) > button { width: 100%; flex: none; }
}
</style>
