<script setup lang="ts">
// The add-on's pages. The console hands down what follows the add-on's own
// page in the address bar (ctx.subPath); routes.ts says which page that is.
// Every page reads and writes through api.ts, built on ctx.fetch.
import ConfirmDialog from '@portal/portalkit/ConfirmDialog.vue'
import ToastHost from '@portal/portalkit/ToastHost.vue'
import { provideAgentThreadReturn } from '@portal/portalkit/agentThreadReturn'
import { resolveConfirm } from '@portal/portalkit/confirm'
import { addonTargetHref, isPlainClick } from '@portal/addons/addonLinks'
import { computed, onScopeDispose, ref, watch } from 'vue'
import { greetingsAPI } from './api'
import { subscribeAssistant, type AssistantEvent, type QuickstartContext } from './context'
import { parseRoute } from './routes'
import GreetingCreate from './views/GreetingCreate.vue'
import GreetingDetail from './views/GreetingDetail.vue'
import GreetingList from './views/GreetingList.vue'

const props = defineProps<{ ctx: QuickstartContext | null }>()
provideAgentThreadReturn(() => props.ctx?.agentThreadReturn)

const route = computed(() => parseRoute(props.ctx?.subPath))
// A new workspace or a new transport is a new client; the pages read again.
const api = computed(() => (props.ctx?.cluster ? greetingsAPI(props.ctx) : null))
// The key remounts the pages when the workspace changes, so nothing of one
// workspace shows in another.
const workspaceKey = computed(() => props.ctx?.cluster ?? '')

watch(workspaceKey, () => resolveConfirm(false))

// cited is the Greeting the person last opened from the assistant (a
// resource citation in its reply, in the Agents overlay). The detail page
// points it out and reads it again.
const cited = ref<AssistantEvent | null>(null)
let unsubscribe = () => {}
// Each new context is subscribed anew: the end of a context drops its
// handlers.
watch(
  () => props.ctx,
  () => {
    unsubscribe()
    unsubscribe = subscribeAssistant(props.ctx, event => {
      if (event.type !== 'resource' || event.resource !== 'greetings') return false
      cited.value = { ...event }
      // Already showing it: the detail page reads it again, and the console
      // stays. Anywhere else the console navigates to event.path, the
      // Greeting's page, which then shows it as cited.
      return route.value.page === 'detail' && route.value.name === event.name
    })
  },
  { immediate: true },
)
onScopeDispose(() => unsubscribe())

// href is a real address for a link to one of the add-on's pages, so a
// middle-click opens it in a new tab; go takes a plain click over and has the
// console's router move, without reloading the console.
function href(path: string): string | undefined {
  const ctx = props.ctx
  return ctx ? addonTargetHref(ctx, { addon: ctx.addon, path }) : undefined
}
function go(path: string, event?: MouseEvent, options?: { replace?: boolean }): void {
  if (event) {
    if (!isPlainClick(event)) return
    event.preventDefault()
  }
  props.ctx?.navigate(path, options)
}
</script>

<template>
  <div class="qs-app">
    <p v-if="!ctx || !api" class="k-resource-page__subtitle">Select a workspace to see its greetings.</p>
    <template v-else>
      <GreetingCreate v-if="route.page === 'create'" :key="`${workspaceKey}:new`" :api="api" :href="href" :go="go" />
      <GreetingDetail
        v-else-if="route.page === 'detail'"
        :key="`${workspaceKey}:${route.name}`"
        :api="api"
        :ctx="ctx"
        :name="route.name"
        :cited="cited"
        :href="href"
        :go="go"
        @dismiss-cited="cited = null"
      />
      <GreetingList v-else :key="`${workspaceKey}:list`" :api="api" :ctx="ctx" :href="href" :go="go" />
    </template>
    <ConfirmDialog />
    <ToastHost owner="fallback" />
  </div>
</template>
