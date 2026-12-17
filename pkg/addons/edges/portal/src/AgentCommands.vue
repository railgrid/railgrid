<!--
  How an edge's agent is started, by kind: Helm or a kubeconfig for a
  Kubernetes cluster; for a Linux host or a Mac, the binary, installed as a
  service or run in the foreground. The credential is masked in what is shown
  and is in what is copied.
-->
<script setup lang="ts">
import { computed } from 'vue'
import { MASKED, agentCommand, downloadCommand, helmCommand, installCommand } from './config'
import Snippet from './Snippet.vue'
import type { EdgeKind } from './types'

const props = defineProps<{ kind: EdgeKind; credential: string; release: string }>()

const mac = computed(() => props.kind === 'mac')
const run = computed(() => ({ shown: agentCommand(MASKED), copied: agentCommand(props.credential) }))
const helm = computed(() => ({ shown: helmCommand(MASKED, props.release), copied: helmCommand(props.credential, props.release) }))
const install = computed(() => ({ shown: installCommand(MASKED, mac.value), copied: installCommand(props.credential, mac.value) }))
const download = computed(() => downloadCommand(props.release))
</script>

<template>
  <div class="agent-commands">
    <template v-if="kind === 'kubernetes'">
      <Snippet title="Helm: in the cluster" label="Helm install command" :text="helm.shown" :copy-text="helm.copied" />
      <p class="muted">The agent acts in the cluster as cluster-admin; set <code>rbac.clusterRole</code> to bind less.</p>
      <Snippet title="railgrid-agent: outside the cluster" label="agent command" :text="`${run.shown} [--kubeconfig <path>]`" :copy-text="run.copied" />
    </template>
    <template v-else>
      <Snippet title="1. Download railgrid-agent" label="download command" :text="download" />
      <Snippet
        :title="mac ? '2. Keep it running: a launchd job of yours' : '2. Keep it running: a systemd service'"
        label="install command"
        :text="install.shown"
        :copy-text="install.copied"
      />
      <p v-if="mac" class="muted">
        Run it as yourself, not with sudo: the agent's coding harnesses run as the user it runs as. It runs while you are
        logged in; <code>railgrid-agent uninstall</code> removes it.
      </p>
      <p v-else class="muted">
        It starts at boot and restarts on failure. Add flags such as <code>--ssh-user</code> or <code>--label key=value</code>
        to the command; <code>sudo railgrid-agent uninstall</code> removes it.
      </p>
      <Snippet title="Or run it in the foreground" label="agent command" :text="run.shown" :copy-text="run.copied" />
    </template>
    <p class="muted">The credential is shown masked and is in what you copy. It is this edge's own and stops working when the edge is deleted.</p>
  </div>
</template>

<style scoped>
.agent-commands {
  display: grid;
  gap: 0.75rem;
}
</style>
