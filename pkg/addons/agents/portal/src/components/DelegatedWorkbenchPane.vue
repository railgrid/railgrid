<script setup lang="ts">
import { ref } from 'vue'
import { AlertTriangle, Check, X } from 'lucide-vue-next'
import type { DelegatedSubagentGroupView } from '../chat/delegatedWorkbench'
import type { RunVerbTarget, SubagentChildEntry, SubagentPendingRequest } from '../types'
import DelegatedSubagentGroup from './DelegatedSubagentGroup.vue'

const props = defineProps<{
  groups: readonly DelegatedSubagentGroupView[]
  activeChildSessionId?: string
  loading?: boolean
  error?: string
  busyRequestId?: string
  busyAction?: boolean
}>()

const emit = defineEmits<{
  'open-child': [child: SubagentChildEntry]
  'open-child-diff': [child: SubagentChildEntry]
  'invoke-action': [target: RunVerbTarget]
  'respond-request': [detail: { child: SubagentChildEntry; request: SubagentPendingRequest; approved?: boolean; answer?: string }]
}>()

const answers = ref<Record<string, string>>({})

function submitAnswer(child: SubagentChildEntry, request: SubagentPendingRequest): void {
  if (props.busyRequestId === request.id) return
  const answer = (answers.value[request.id] ?? '').trim()
  if (!answer) return
  answers.value[request.id] = ''
  emit('respond-request', { child, request, answer })
}
</script>

<template>
  <div class="agents-delegated-pane" data-testid="delegated-workbench-pane">
    <p v-if="error" class="agents-delegated-pane__error" role="alert">{{ error }}</p>
    <p v-else-if="loading && !groups.length" class="agents-delegated-pane__empty">Loading delegated workers…</p>
    <p v-else-if="!groups.length" class="agents-delegated-pane__empty">
      No delegated workers for this thread yet.
    </p>

    <template v-for="group in groups" :key="group.groupId">
      <DelegatedSubagentGroup
        :group="group"
        :active-child-session-id="activeChildSessionId"
        :busy-action="busyAction"
        @open-child="emit('open-child', $event)"
        @open-child-diff="emit('open-child-diff', $event)"
        @invoke-action="emit('invoke-action', $event)"
      />

      <template v-for="child in group.children" :key="`${group.groupId}-${child.sessionId}-reqs`">
        <div
          v-for="req in child.pendingRequests ?? []"
          :key="req.id"
          class="agents-delegated-request"
          :data-testid="`delegated-request-${req.id}`"
        >
          <div class="agents-delegated-request__head">
            <AlertTriangle :size="13" :stroke-width="2" aria-hidden="true" />
            <span>{{ child.subagent.role }} · {{ req.kind === 'input' ? 'Question' : 'Approval needed' }}</span>
          </div>
          <p class="agents-delegated-request__prompt">{{ req.prompt }}</p>
          <div v-if="req.kind === 'input'" class="agents-delegated-request__input">
            <input
              v-model="answers[req.id]"
              type="text"
              class="k-input"
              placeholder="Reply to worker…"
              @keydown.enter.prevent="submitAnswer(child, req)"
            />
            <button
              type="button"
              class="k-btn k-btn--primary"
              :disabled="busyRequestId === req.id || !(answers[req.id] ?? '').trim()"
              @click="submitAnswer(child, req)"
            >Send</button>
          </div>
          <div v-else class="agents-delegated-request__actions">
            <button
              type="button"
              class="k-btn k-btn--primary"
              :disabled="busyRequestId === req.id"
              @click="emit('respond-request', { child, request: req, approved: true })"
            >
              <Check :size="13" :stroke-width="2" aria-hidden="true" />
              Approve
            </button>
            <button
              type="button"
              class="k-btn k-btn--ghost"
              :disabled="busyRequestId === req.id"
              @click="emit('respond-request', { child, request: req, approved: false })"
            >
              <X :size="13" :stroke-width="2" aria-hidden="true" />
              Deny
            </button>
          </div>
        </div>
      </template>
    </template>
  </div>
</template>
