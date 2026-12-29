<script setup lang="ts">
// v1's AgentRichComposer: the console's rich composer (AgentKit's
// AIConversationComposer) with the agent's attachment transport, the
// `attachments` verb. Files are uploaded as drafts of the session as they
// are picked, pasted or dropped; the turn that sends them takes them by id.
//
// v2 has no per-message skills or resource references (an Agent's skills
// are its configuration, engine/plan.go), so the composer offers no slash
// commands; the chat shows the agent's skills beside it instead.
import { computed, ref } from 'vue'
import AIConversationComposer, { type AgentKitAttachmentTransport } from '@portal/agentkit/AIConversationComposer.vue'
import type { AgentKitComposerPart, AgentKitComposerState, AgentKitQuoteInput, AgentKitSkill, AgentKitSlashCommand } from '@portal/agentkit/composer'
import { ApiError, type ApiClient } from '../api'

const props = withDefaults(defineProps<{
  api: ApiClient
  agent: string
  ownerKey: string
  draftStorageKey: string
  modelValue: string
  contentParts?: AgentKitComposerPart[]
  // draftScopeKey is the session the uploads belong to.
  draftScopeKey: string
  attachmentsAvailable?: boolean
  attachmentsUnavailableReason?: string
  attachmentsUnavailableLabel?: string
  skills?: AgentKitSkill[]
  selectedSkills?: AgentKitSkill[]
  commands?: AgentKitSlashCommand[]
  manageSkillsLabel?: string
  canOpenSkill?: boolean
  // activeRun: a turn holds the session; nothing is attached to a steer.
  activeRun?: boolean
  disabled?: boolean
  submitting?: boolean
  placeholder?: string
}>(), {
  contentParts: () => [],
  attachmentsAvailable: true,
  attachmentsUnavailableReason: '',
  attachmentsUnavailableLabel: 'Files',
  skills: () => [],
  selectedSkills: () => [],
  commands: () => [],
  canOpenSkill: false,
  activeRun: false,
  disabled: false,
  submitting: false,
  placeholder: 'Message the agent',
})

const emit = defineEmits<{
  'update:modelValue': [value: string]
  'update:contentParts': [value: AgentKitComposerPart[]]
  'update:selectedSkills': [value: AgentKitSkill[]]
  'update:attachmentsPending': [value: boolean]
  attachmentUnavailable: [reason: string]
  state: [value: AgentKitComposerState]
  submit: [value: AgentKitComposerState]
  invokeCommand: [detail: { id: string; argument: string }]
  manageSkills: []
  openSkill: [skillID: string]
}>()

const inner = ref<InstanceType<typeof AIConversationComposer> | null>(null)
const attachmentTransport = computed<AgentKitAttachmentTransport | null>(() => {
  if (!props.attachmentsAvailable || !props.draftScopeKey) return null
  const api = props.api
  const agent = props.agent
  const sessionID = props.draftScopeKey
  const storageKey = props.draftStorageKey
  return {
    upload: (file, signal, clientID) => api.uploadAttachment(agent, sessionID, file, signal, clientID),
    delete: (attachmentID) => api.deleteAttachment(agent, sessionID, attachmentID),
    isNotFoundError: (error) => error instanceof ApiError && error.status === 404,
    removeOwnerDraftReceipt: (_scopeKey, attachmentID) => removeReceiptFromStoredDraft(storageKey, attachmentID),
  }
})

// A draft receipt the composer removed leaves the stored draft too, so a
// reload does not bring back a file that is gone.
function removeReceiptFromStoredDraft(storageKey: string, attachmentID: string): boolean {
  if (!storageKey || typeof localStorage === 'undefined') return false
  try {
    const raw = localStorage.getItem(storageKey)
    if (!raw) return true
    const value = JSON.parse(raw) as { contentParts?: AgentKitComposerPart[] }
    if (Array.isArray(value.contentParts)) {
      value.contentParts = value.contentParts.filter((part) => part.type !== 'attachment' || part.attachment.id !== attachmentID)
      localStorage.setItem(storageKey, JSON.stringify(value))
    }
    return true
  } catch {
    return false
  }
}

function updateContentParts(parts: unknown[]) { emit('update:contentParts', parts as AgentKitComposerPart[]) }
function forwardState(value: AgentKitComposerState) { emit('state', value) }
function forwardSubmit(value: AgentKitComposerState) { emit('submit', value) }

function focus(atEnd = false) { inner.value?.focus(atEnd) }
function insertQuote(quote: string | AgentKitQuoteInput): boolean { return inner.value?.insertQuote(quote) ?? false }
function commitAttachments(ids: readonly string[], scope: string, owner: string) { inner.value?.commitAttachments(ids, scope, owner) }
function adoptAttachmentDraftScope(previous: string, next: string, owner: string, ids: readonly string[]) {
  inner.value?.adoptAttachmentDraftScope(previous, next, owner, ids)
}

defineExpose({ focus, insertQuote, commitAttachments, adoptAttachmentDraftScope })
</script>

<template>
  <AIConversationComposer
    ref="inner"
    :model-value="modelValue"
    :content-parts="contentParts"
    :draft-scope-key="draftScopeKey"
    :attachment-owner-key="ownerKey"
    :attachment-transport="attachmentTransport"
    :attachments-available="attachmentsAvailable"
    :attachments-unavailable-reason="attachmentsUnavailableReason"
    :attachments-unavailable-label="attachmentsUnavailableLabel"
    :skills="skills"
    :selected-skills="selectedSkills"
    :commands="commands"
    :manage-skills-label="manageSkillsLabel"
    :can-open-skill="canOpenSkill"
    :disabled="disabled"
    :submitting="submitting"
    :active-run="activeRun"
    :queueing-enabled="false"
    :placeholder="placeholder"
    @update:model-value="emit('update:modelValue', $event)"
    @update:content-parts="updateContentParts"
    @update:selected-skills="emit('update:selectedSkills', $event)"
    @update:attachments-pending="emit('update:attachmentsPending', $event)"
    @attachment-unavailable="emit('attachmentUnavailable', $event)"
    @state="forwardState"
    @submit="forwardSubmit"
    @invoke-command="emit('invokeCommand', $event)"
    @manage-skills="emit('manageSkills')"
    @open-skill="emit('openSkill', $event)"
  >
    <template #controls><slot name="controls" /></template>
    <template #actions><slot name="actions" /></template>
  </AIConversationComposer>
</template>
