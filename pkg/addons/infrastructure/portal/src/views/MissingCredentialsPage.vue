<script setup lang="ts">
import { computed } from 'vue'
import CopyValue from '@portal/portalkit/CopyValue.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import { addonHref } from '../links'

const props = defineProps<{ tenantPath?: string | null }>()
const emit = defineEmits<{ (e: 'navigate', view: string): void }>()

// Build a kubectl snippet templated against the caller's tenant
// path so the user can copy-paste rather than learn kcp's per-cluster
// flag dance.
const cmd = computed(() => {
  const wsPath = props.tenantPath || '<your-tenant-workspace-path>'
  return `kubectl --context railgrid-${wsPath.split(':').pop()} \\
  create secret generic cloud-credentials \\
  --from-literal=aws_access_key_id=YOUR_KEY \\
  --from-literal=aws_secret_access_key=YOUR_SECRET \\
  --from-literal=aws_region=us-east-1`
})
</script>

<template>
  <section class="page">
    <ResourceBackLink :href="addonHref('templates')" @back="emit('navigate', 'catalog')">Back to templates</ResourceBackLink>
    <ResourcePage
      title="Cloud credentials missing"
      subtitle="The provider needs a Secret named cloud-credentials in your workspace's default namespace before it can provision templates."
      :loaded="true"
    >
      <template #body>
        <div class="infra-detail-sections">
          <ResourceSectionCard title="Create it">
            <CopyValue :value="cmd" label="Copy kubectl command" select-all multiline />
            <p class="page-meta">
              Per-cloud key conventions (AWS, GCP, Azure, k8s) are documented in
              the provider's <code>docs/credentials.md</code> — published RGD
              templates assume those exact key names.
            </p>
          </ResourceSectionCard>

          <ResourceSectionCard title="Why?">
            <p>
              This provider is a broker: when you provision a template it creates the
              underlying resource on your behalf. The provisioner needs cloud credentials to
              actually talk to AWS / GCP / Azure. We resolve them per-request from your
              workspace so credentials never leak across tenants.
            </p>
          </ResourceSectionCard>
        </div>
      </template>
    </ResourcePage>
  </section>
</template>
