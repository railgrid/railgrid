<!-- Who may use a Model or a ToolConnection, and granting or revoking it for
     a ServiceAccount (an agent's, a project's) with the signed-in user's own
     permissions (access.ts). The role an add-on keeps for one of its agents
     or projects is listed as managed by it, and not revoked here: the add-on
     would write it straight back. -->
<script setup lang="ts">
import { computed, ref } from 'vue'
import { Plus } from 'lucide-vue-next'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTableDeleteButton from '@portal/portalkit/ResourceTableDeleteButton.vue'
import { confirmDialog } from '@portal/portalkit/confirm'
import { toast } from '@portal/portalkit/toast'
import { isKubeForbidden } from '@portal/portalkit/kube'
import { api, errorMessage } from '../api'
import { parseServiceAccount, subjectLabel, type Grant, type UseResource } from '../access'
import { useRead } from '../useRead'

const props = defineProps<{ resource: UseResource; name: string; label: string }>()

const grants = useRead(() => api.listUseGrants(props.resource, props.name), undefined, ['clusterroles', 'clusterrolebindings'])
const identities = useRead(() => api.listWorkloadIdentities().catch(() => []), undefined, ['workloadidentities'])
const account = ref('')
const busy = ref(false)
const error = ref<string | null>(null)

const rows = computed(() => (grants.value.value ?? []).map((grant, index) => ({
  id: `${grant.binding}:${index}`,
  who: subjectLabel(grant.subject),
  kind: grant.subject.kind,
  via: grant.reconciledBy
    ? `${grant.role} (managed by ${grant.reconciledBy})`
    : grant.broad ? `${grant.role} (every ${props.resource === 'models' ? 'model' : 'connection'})` : grant.role,
  grant,
})))
const readError = computed(() => {
  const e = grants.error.value
  if (!e) return null
  return /forbidden/i.test(e) ? 'You cannot read the workspace’s roles, so who may use this is not shown. A workspace admin can.' : e
})

async function grant() {
  error.value = null
  const subject = parseServiceAccount(account.value)
  if (!subject) {
    error.value = 'Enter a ServiceAccount as name (in default) or namespace/name.'
    return
  }
  busy.value = true
  try {
    await api.grantUse(props.resource, props.name, subject)
    toast('info', `${subjectLabel(subject)} may now use ${props.label}.`)
    account.value = ''
    await grants.reload()
  } catch (e) {
    error.value = isKubeForbidden(e)
      ? `Not allowed: you can grant only what you may do yourself, and writing roles and bindings needs a workspace admin. ${errorMessage(e)}`
      : errorMessage(e)
  } finally {
    busy.value = false
  }
}

async function revoke(g: Grant) {
  const ok = await confirmDialog({
    title: `Revoke ${subjectLabel(g.subject)}?`,
    message: g.managed
      ? `${subjectLabel(g.subject)} will no longer be able to use ${props.label}.`
      : `This removes ${subjectLabel(g.subject)} from the binding ${g.binding}, which grants role ${g.role}: everything that role allows, not only ${props.label}.`,
    confirmLabel: 'Revoke',
    danger: true,
  })
  if (!ok) return
  busy.value = true
  error.value = null
  try {
    await api.revokeUse(props.resource, props.name, g.binding, g.subject)
    toast('info', `Revoked ${subjectLabel(g.subject)}.`)
    await grants.reload()
  } catch (e) {
    error.value = errorMessage(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <ResourceSectionCard eyebrow="Access" title="Who may use it" :description="`Agents and projects run as ServiceAccounts, and may use ${label} only when a role in this workspace allows them “use” on it. The add-on that runs an agent or project grants it what it names; any other grant you can make only for what you may do yourself.`">
    <InlineNotification v-if="error" tone="error" :message="error" dismissible @dismiss="error = null" />
    <ResourceTable
      :columns="[{ key: 'who', label: 'Who', primary: true }, { key: 'kind', label: 'Kind' }, { key: 'via', label: 'Through role' }, { key: 'actions', label: '', ariaLabel: 'Actions', align: 'end' }]"
      :rows="rows"
      row-key="id"
      :aria-label="`Who may use ${label}`"
      :interactive="false"
      :loaded="grants.loaded.value || !!readError"
      :loading="grants.loading.value"
      :error="readError"
      retryable
      empty-text="No role in this workspace grants use of it yet."
      @retry="grants.reload"
    >
      <template #who="{ row }"><code>{{ row.who }}</code></template>
      <template #actions="{ row }">
        <span v-if="(row.grant as Grant).reconciledBy" class="k-model-form-hint" :title="`The ${(row.grant as Grant).reconciledBy} add-on grants this for what the ${(row.grant as Grant).reconciledBy === 'apps' ? 'project' : 'agent'} names; change that to take it away.`">Managed by {{ (row.grant as Grant).reconciledBy }}</span>
        <ResourceTableDeleteButton v-else :label="`Revoke ${row.who}`" :disabled="busy" @click="revoke(row.grant as Grant)" />
      </template>
    </ResourceTable>
    <form class="ai-grant" @submit.prevent="grant">
      <label class="k-model-form-field ai-grant__field" :for="`ai-grant-${resource}`">
        Grant use to a ServiceAccount
        <input :id="`ai-grant-${resource}`" v-model="account" class="k-input" :list="`ai-grant-${resource}-options`" placeholder="agent-name-… or namespace/name" autocomplete="off" :disabled="busy" />
        <datalist :id="`ai-grant-${resource}-options`">
          <option v-for="identity in identities.value.value ?? []" :key="identity.name" :value="identity.name">{{ identity.owner ? `${identity.owner} identity` : '' }}</option>
        </datalist>
        <span class="k-model-form-hint">An agent’s or project’s ServiceAccount is shown on its own page; those in this workspace are offered as you type.</span>
      </label>
      <button class="k-btn k-btn--primary" type="submit" :disabled="busy || !account.trim()"><Plus :size="14" :stroke-width="1.75" aria-hidden="true" /> Grant</button>
    </form>
  </ResourceSectionCard>
</template>
