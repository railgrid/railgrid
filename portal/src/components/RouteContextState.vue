<script setup lang="ts">
import { computed, useId } from 'vue'
import { useRouter } from 'vue-router'
import { parsePortalScope } from '@/portalkit/navigation'
import { FolderX } from 'lucide-vue-next'
import AuthShell from '@/components/AuthShell.vue'
import StatusEmblem from '@/components/StatusEmblem.vue'
import { useRouteContextStore } from '@/stores/routeContext'
import { useAuthStore } from '@/stores/auth'
import { rememberPortalNext } from '@/auth/portalNext'

const context = useRouteContextStore()
const router = useRouter()
const markGradientId = `rg-route-gate-mark-${useId()}`

// This gate can remain mounted between invalidation, resolution, and the
// router committing its destination. Only settled failures are error screens.
const busy = computed(() => !['unavailable', 'pending', 'error'].includes(context.state))
const activeScope = computed(() => context.target ?? parsePortalScope(context.destination || router.currentRoute.value.path))
const busyLabel = computed(() =>
  context.loadingLabel || (activeScope.value?.workspaceUUID ? 'Loading workspace…' : 'Opening destination…'),
)
const title = computed(() => busy.value ? 'Opening destination' : context.state === 'pending' ? 'Workspace is provisioning' : context.state === 'error' ? 'Unable to verify destination' : 'Destination unavailable')
function retry() { context.retry() }
function switchAccount() {
  const destination = router.currentRoute.value.fullPath
  rememberPortalNext(destination)
  useAuthStore().logout()
  void router.push({ name: 'login', query: { switch: '1', returnTo: destination } })
}
</script>

<template>
  <main
    v-if="busy"
    class="route-context-screen fixed inset-0 z-(--k-layer-modal) bg-surface text-text-primary"
    aria-busy="true"
  >
    <div class="route-context-screen__backdrop flex h-full w-full flex-col items-center justify-center px-6">
      <div class="route-context-screen__content" role="status" aria-live="polite">
        <svg class="route-context-screen__mark" viewBox="0 0 24 24" fill="none" aria-hidden="true">
          <defs>
            <linearGradient :id="markGradientId" x1="12" y1="2" x2="12" y2="22" gradientUnits="userSpaceOnUse">
              <stop offset="0%" stop-color="var(--color-accent)" stop-opacity="0.32" />
              <stop offset="100%" stop-color="var(--color-accent)" stop-opacity="0.14" />
            </linearGradient>
          </defs>
          <path
            class="route-context-screen__track"
            d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"
            fill="none"
            :stroke="`url(#${markGradientId})`"
            stroke-width="2.25"
            stroke-linecap="round"
            stroke-linejoin="round"
          />
          <path
            class="route-context-screen__trace"
            d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"
            pathLength="100"
            fill="none"
            stroke="var(--color-accent)"
            stroke-width="2.5"
            stroke-linecap="round"
            stroke-linejoin="round"
          />
        </svg>
        <p class="route-context-screen__label">{{ busyLabel }}</p>
      </div>
    </div>
  </main>

  <AuthShell v-else overlay>
    <section aria-live="polite">
      <StatusEmblem>
        <FolderX class="size-[22px]" :stroke-width="1.75" />
      </StatusEmblem>
      <h1 class="text-2xl font-semibold tracking-[-0.025em] text-text-primary">{{ title }}</h1>
      <p class="mt-2 text-sm/5 text-balance text-text-secondary">{{ context.message }}</p>
      <div class="mt-6 flex flex-col gap-2.5">
        <button type="button" class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold" @click="retry">Retry</button>
        <div class="grid grid-cols-2 gap-2.5">
          <button type="button" class="k-btn k-btn--ghost min-h-11 w-full text-sm font-medium" @click="switchAccount">Switch account</button>
          <router-link to="/organizations" class="k-btn k-btn--ghost min-h-11 w-full text-sm font-medium">Organizations</router-link>
        </div>
      </div>
    </section>
  </AuthShell>
</template>

<style scoped>
.route-context-screen {
  position: fixed;
  inset: 0;
  z-index: var(--k-layer-modal);
}
.route-context-screen__content {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 14px;
  text-align: center;
}
.route-context-screen__mark {
  width: 36px;
  height: 36px;
  animation: rg-route-mark-breathe 2.4s ease-in-out infinite;
}
.route-context-screen__trace {
  stroke-dasharray: 30 70;
  stroke-dashoffset: 0;
  animation: rg-route-mark-trace 1.6s linear infinite;
}
.route-context-screen__label {
  font-size: 13px;
  line-height: 1.4;
  letter-spacing: 0.005em;
  color: var(--color-text-secondary);
}
@supports ((-webkit-background-clip: text) or (background-clip: text)) {
  .route-context-screen__label {
    background-image: linear-gradient(
      90deg,
      var(--color-text-secondary) 0%,
      var(--color-text-secondary) 40%,
      var(--color-text-primary) 50%,
      var(--color-text-secondary) 60%,
      var(--color-text-secondary) 100%
    );
    background-size: 260% 100%;
    background-position: 100% 0;
    -webkit-background-clip: text;
    background-clip: text;
    -webkit-text-fill-color: transparent;
    animation: rg-route-label-shimmer 2.2s ease-in-out infinite;
  }
}
@keyframes rg-route-mark-breathe {
  0%, 100% { transform: scale(0.97); }
  50% { transform: scale(1.03); }
}
@keyframes rg-route-mark-trace {
  from { stroke-dashoffset: 0; }
  to { stroke-dashoffset: 100; }
}
@keyframes rg-route-label-shimmer {
  0% { background-position: 100% 0; }
  75%, 100% { background-position: 0% 0; }
}
@media (forced-colors: active) {
  .route-context-screen__label {
    animation: none;
    background-image: none;
    -webkit-text-fill-color: currentColor;
  }
}
@media (prefers-reduced-motion: reduce) {
  .route-context-screen__mark {
    animation: none !important;
    transform: none;
  }
  .route-context-screen__trace {
    animation: none !important;
    stroke-dasharray: none;
    stroke-dashoffset: 0;
    opacity: 0.85;
  }
  .route-context-screen__label {
    animation: none !important;
    background-image: none;
    -webkit-text-fill-color: currentColor;
    color: var(--color-text-secondary);
  }
}
:global(html.is-tab-hidden .route-context-screen__mark),
:global(html.is-tab-hidden .route-context-screen__trace),
:global(html.is-tab-hidden .route-context-screen__label) {
  animation-play-state: paused;
}
</style>
