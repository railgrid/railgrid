<!--
  The add-on's pages. Which one shows is the address the console hands down
  (ctx.subPath), so reload, back and forward all land where they were.
-->
<script setup lang="ts">
import { computed } from 'vue'
import ConfirmDialog from '@portal/portalkit/ConfirmDialog.vue'
import EdgeConnect from './EdgeConnect.vue'
import EdgeDetail from './EdgeDetail.vue'
import EdgeList from './EdgeList.vue'
import { parseRoute } from './routes'
import type { EdgesContext } from './types'

const props = defineProps<{ ctx: EdgesContext }>()
const route = computed(() => parseRoute(props.ctx.subPath))
</script>

<template>
  <!-- A page is for one workspace: another workspace starts it afresh. -->
  <div :key="ctx.cluster" class="edges">
    <EdgeList v-if="route.page === 'list'" :ctx="ctx" />
    <EdgeConnect v-else-if="route.page === 'connect'" :ctx="ctx" />
    <EdgeDetail v-else-if="route.page === 'edge'" :key="`${route.kind}/${route.name}`" :ctx="ctx" :kind="route.kind" :name="route.name" />
    <div v-else class="edges-missing">
      <h1>There is no such page</h1>
      <a class="k-btn k-btn--ghost" :href="ctx.basePath" @click.prevent="ctx.navigate('')">Back to edges</a>
    </div>
    <!-- The kit's confirm dialog renders the state of this bundle's copy. -->
    <ConfirmDialog />
  </div>
</template>
