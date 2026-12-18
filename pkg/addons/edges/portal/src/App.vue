<!--
  The add-on's pages. Which one shows is the address the console hands down
  (ctx.subPath), so reload, back and forward all land where they were.
-->
<script setup lang="ts">
import { computed } from 'vue'
import ConfirmDialog from '@portal/portalkit/ConfirmDialog.vue'
import ToastHost from '@portal/portalkit/ToastHost.vue'
import { provideAgentThreadReturn } from '@portal/portalkit/agentThreadReturn'
import Detail from './Detail.vue'
import EdgeCollection from './EdgeCollection.vue'
import { edgePath, parseRoute } from './routes'
import type { EdgeKind, EdgesContext } from './types'
import Wizard from './Wizard.vue'

const props = defineProps<{ ctx: EdgesContext }>()
provideAgentThreadReturn(() => props.ctx.agentThreadReturn)
const route = computed(() => parseRoute(props.ctx.subPath))

function created(name: string, kind: EdgeKind) {
  props.ctx.navigate(edgePath(kind, name), { replace: true })
}
</script>

<template>
  <!-- A page is for one workspace: another workspace starts it afresh. -->
  <div :key="ctx.cluster" class="edges-app">
    <Wizard v-if="route.page === 'connect'" :ctx="ctx" @cancel="ctx.navigate('', { replace: true })" @created="created" />
    <Detail
      v-else-if="route.page === 'edge'"
      :key="`${route.kind}/${route.name}`"
      :ctx="ctx"
      :kind="route.kind"
      :name="route.name"
    />
    <div v-else-if="route.page === 'unknown'" class="waiting">
      There is no such page.
      <a class="k-btn k-btn--ghost" :href="ctx.basePath" @click.prevent="ctx.navigate('')">Back to edges</a>
    </div>
    <!-- The collection stays alive behind a detail or the wizard, so its
         search, filters and page come back as they were. -->
    <KeepAlive>
      <EdgeCollection v-if="route.page === 'list'" :ctx="ctx" />
    </KeepAlive>
    <!-- The kit's confirm dialog renders the state of this bundle's copy. -->
    <ConfirmDialog />
    <ToastHost owner="fallback" />
  </div>
</template>
