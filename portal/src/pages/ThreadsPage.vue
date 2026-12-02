<script setup lang="ts">
import { computed } from 'vue'
import { useRouter } from 'vue-router'
import { Hexagon, MessageSquare, RefreshCw } from 'lucide-vue-next'
import AppLayout from '@/components/AppLayout.vue'
import InlineNotification from '@/portalkit/InlineNotification.vue'
import LoadingSkeleton from '@/portalkit/LoadingSkeleton.vue'
import ResourceTimestamp from '@/portalkit/ResourceTimestamp.vue'
import { useScopedNavigation } from '@/composables/useScopedNavigation'
import { useThreadsStore, type HostThreadEntry } from '@/stores/threads'
import { trackEvent } from '@/telemetry/track'
import type { ThreadQuickAction } from '@/portalkit/threads'

const router = useRouter()
const { scopePath } = useScopedNavigation()
const threads = useThreadsStore()

const isInitialLoading = computed(() => threads.loading && !threads.loaded)

function threadTarget(entry: HostThreadEntry): string {
  const cleanSubPath = entry.openSubPath.replace(/^#\/?/, '').replace(/^\//, '')
  const base = scopePath(`/providers/${encodeURIComponent(entry.providerName)}/${cleanSubPath}`)
  return `${base}${base.includes('?') ? '&' : '?'}from=threads`
}

function openThread(entry: HostThreadEntry, section: 'needs_you' | 'unread' | 'recent'): void {
  trackEvent('thread_opened', { section })
  void router.push(threadTarget(entry))
}

async function runQuickAction(entry: HostThreadEntry, action: ThreadQuickAction): Promise<void> {
  trackEvent('threads_quick_action', { provider: entry.providerName, action: action.id })
  await threads.resolveQuickAction(entry, action)
}

function isActionBusy(entry: HostThreadEntry): boolean {
  return threads.busyActionIds.has(`${entry.providerName}:${entry.objectName}:${entry.id}`)
}
</script>

<template>
  <AppLayout>
    <div class="space-y-6">
      <header class="mb-6 flex flex-wrap items-start justify-between gap-4">
        <div>
          <h1 class="flex items-center gap-2 text-xl font-semibold text-text-primary">
            <MessageSquare class="h-5 w-5 text-accent" :stroke-width="1.75" aria-hidden="true" />
            Threads
          </h1>
          <p class="mt-1 text-sm text-text-muted">
            What your agents need from you, and what they've said since you last looked. Threads open in the agent's own chat.
          </p>
        </div>
        <button
          type="button"
          class="k-btn k-btn--ghost"
          :disabled="threads.loading"
          :aria-busy="threads.loading || undefined"
          @click="threads.refresh()"
        >
          <RefreshCw class="h-3.5 w-3.5" :class="{ 'k-spin': threads.loading }" aria-hidden="true" />
          {{ threads.loading ? 'Refreshing…' : 'Refresh' }}
        </button>
      </header>

    <div v-for="err in threads.providerErrors" :key="err.providerName">
      <InlineNotification
        tone="warning"
        :message="err.message"
        action-label="Try again"
        :action-busy="threads.loading"
        @action="threads.refresh()"
      />
    </div>

    <LoadingSkeleton v-if="isInitialLoading" label="Loading threads…" />

    <template v-else>
      <!-- Needs you -->
      <section aria-labelledby="threads-needs-you-heading" class="space-y-3">
        <div class="flex items-center gap-2">
          <h2 id="threads-needs-you-heading" class="text-xs font-semibold uppercase tracking-wider text-text-muted">
            Needs you
          </h2>
          <span v-if="threads.needsYou.length" class="k-badge k-badge--muted k-badge--label">{{ threads.needsYou.length }}</span>
        </div>

        <p v-if="!threads.needsYou.length" class="rounded-lg border border-border-subtle bg-surface-raised/40 px-4 py-3 text-sm text-text-muted">
          Nothing is waiting on you.
        </p>

        <ul v-else class="space-y-3">
          <li
            v-for="entry in threads.needsYou"
            :key="`${entry.providerName}:${entry.objectName}:${entry.id}`"
            class="rounded-lg border border-border-subtle bg-surface-raised p-4"
          >
            <div class="flex flex-wrap items-center justify-between gap-2 text-xs text-text-secondary">
              <div class="flex min-w-0 items-center gap-2">
                <Hexagon class="h-3.5 w-3.5 shrink-0 text-accent" :stroke-width="1.75" aria-hidden="true" />
                <span class="font-medium text-text-primary">{{ entry.agent.displayName || entry.agent.name }}</span>
                <span aria-hidden="true">·</span>
                <span class="truncate">{{ entry.origin }}</span>
              </div>
              <ResourceTimestamp :value="entry.lastActivityAt" label="Last activity" />
            </div>

            <p class="mt-2 text-sm font-medium text-text-primary">{{ entry.decision?.summary || entry.title }}</p>

            <InlineNotification v-if="entry.actionError" tone="error" class="mt-2" :message="entry.actionError" />

            <div class="mt-3 flex flex-wrap items-center gap-2">
              <button
                v-for="action in entry.decision?.quick ?? []"
                :key="action.id"
                type="button"
                class="k-btn"
                :class="action.tone === 'primary' ? 'k-btn--primary' : action.tone === 'danger' ? 'k-btn--danger' : 'k-btn--ghost'"
                :disabled="isActionBusy(entry)"
                @click="runQuickAction(entry, action)"
              >
                {{ action.label }}
              </button>
              <button
                type="button"
                class="k-btn k-btn--ghost"
                @click="openThread(entry, 'needs_you')"
              >
                Open thread
              </button>
            </div>
          </li>
        </ul>
      </section>

      <!-- Unread -->
      <section aria-labelledby="threads-unread-heading" class="space-y-3">
        <div class="flex items-center gap-2">
          <h2 id="threads-unread-heading" class="text-xs font-semibold uppercase tracking-wider text-text-muted">
            Unread
          </h2>
          <span v-if="threads.unread.length" class="k-badge k-badge--muted k-badge--label">{{ threads.unread.length }}</span>
        </div>

        <p v-if="!threads.unread.length" class="rounded-lg border border-border-subtle bg-surface-raised/40 px-4 py-3 text-sm text-text-muted">
          You're caught up.
        </p>

        <ul v-else class="divide-y divide-border-subtle rounded-lg border border-border-subtle bg-surface-raised">
          <li
            v-for="entry in threads.unread"
            :key="`${entry.providerName}:${entry.objectName}:${entry.id}`"
          >
            <button
              type="button"
              class="flex w-full items-start justify-between gap-4 px-4 py-3 text-left transition-colors hover:bg-surface-overlay/60"
              @click="openThread(entry, 'unread')"
            >
              <div class="min-w-0 flex-1">
                <div class="flex items-center gap-2">
                  <span class="h-2 w-2 shrink-0 rounded-full bg-accent" aria-hidden="true" />
                  <MessageSquare class="h-3.5 w-3.5 shrink-0 text-text-muted" :stroke-width="1.75" aria-hidden="true" />
                  <span class="truncate text-sm font-medium text-text-primary">{{ entry.title }}</span>
                </div>
                <p class="mt-0.5 text-xs text-text-secondary">
                  {{ entry.agent.displayName || entry.agent.name }} · {{ entry.origin }}
                </p>
                <p v-if="entry.preview" class="mt-1 truncate text-xs text-text-muted">
                  {{ entry.preview }}
                </p>
              </div>
              <ResourceTimestamp :value="entry.lastActivityAt" label="Last activity" class="shrink-0 text-xs text-text-muted" />
            </button>
          </li>
        </ul>
      </section>

      <!-- Recent -->
      <details v-if="threads.recent.length" class="rounded-lg border border-border-subtle bg-surface-raised/40 p-4">
        <summary class="cursor-pointer select-none text-xs font-semibold uppercase tracking-wider text-text-muted hover:text-text-secondary">
          Recent ({{ threads.recent.length }})
        </summary>
        <ul class="mt-3 divide-y divide-border-subtle rounded-lg border border-border-subtle bg-surface-raised">
          <li
            v-for="entry in threads.recent"
            :key="`${entry.providerName}:${entry.objectName}:${entry.id}`"
          >
            <button
              type="button"
              class="flex w-full items-center justify-between gap-4 px-4 py-2.5 text-left transition-colors hover:bg-surface-overlay/60"
              @click="openThread(entry, 'recent')"
            >
              <div class="min-w-0 flex-1">
                <span class="block truncate text-sm text-text-primary">{{ entry.title }}</span>
                <span class="block text-xs text-text-secondary">{{ entry.agent.displayName || entry.agent.name }} · {{ entry.origin }}</span>
              </div>
              <ResourceTimestamp :value="entry.lastActivityAt" label="Last activity" class="shrink-0 text-xs text-text-muted" />
            </button>
          </li>
        </ul>
      </details>
    </template>
    </div>
  </AppLayout>
</template>
