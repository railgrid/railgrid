<!--
  Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

  AIThreadsSkeleton mirrors the full-bleed Threads layout (56px header, 240px left
  rail on desktop, centered conversation empty stage, and bottom composer dock)
  across all hard-refresh loading phases so the transition into live Threads has
  no layout jump or mismatched split-pane flash.
-->
<script setup lang="ts">
import { ensureAgentUIStyles } from '../agentkit/styles'

withDefaults(defineProps<{
  label?: string
}>(), {
  label: 'Loading threads…',
})

ensureAgentUIStyles()
</script>

<template>
  <div
    class="k-ai-threads-skeleton"
    role="status"
    aria-busy="true"
    data-testid="threads-loading-skeleton"
  >
    <span class="k-ai-threads-skeleton__sr">{{ label }}</span>

    <header class="k-ai-threads-skeleton__header" aria-hidden="true">
      <div class="k-ai-threads-skeleton__header-left">
        <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--icon" />
        <span class="k-ai-threads-skeleton__divider" />
        <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--avatar" />
        <div class="k-ai-threads-skeleton__identity">
          <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--title" />
          <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--subtitle" />
        </div>
      </div>
      <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--icon" />
    </header>

    <div class="k-ai-threads-skeleton__body" aria-hidden="true">
      <aside class="k-ai-threads-skeleton__rail">
        <div class="k-ai-threads-skeleton__rail-top">
          <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--new-thread" />
          <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--rail-btn" />
          <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--rail-btn" />
          <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--rail-btn" />
        </div>

        <div class="k-ai-threads-skeleton__group">
          <div class="k-ai-threads-skeleton__folder">
            <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--dot" />
            <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--folder-name" />
          </div>
          <div class="k-ai-threads-skeleton__row">
            <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--row-title-lg" />
            <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--row-meta" />
          </div>
          <div class="k-ai-threads-skeleton__row">
            <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--row-title-md" />
            <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--row-meta" />
          </div>
        </div>

        <div class="k-ai-threads-skeleton__group">
          <div class="k-ai-threads-skeleton__folder">
            <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--dot" />
            <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--folder-name-sm" />
          </div>
          <div class="k-ai-threads-skeleton__row">
            <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--row-title-md" />
            <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--row-meta" />
          </div>
          <div class="k-ai-threads-skeleton__row">
            <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--row-title-lg" />
            <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--row-meta" />
          </div>
          <div class="k-ai-threads-skeleton__row">
            <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--row-title-sm" />
            <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--row-meta" />
          </div>
        </div>
      </aside>

      <div class="k-ai-threads-skeleton__canvas">
        <div class="k-ai-threads-skeleton__stage">
          <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--hero-mark" />
          <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--hero-heading" />
        </div>

        <div class="k-ai-threads-skeleton__dock">
          <div class="k-ai-threads-skeleton__composer">
            <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--placeholder" />
            <div class="k-ai-threads-skeleton__composer-footer">
              <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--plus" />
              <div class="k-ai-threads-skeleton__composer-right">
                <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--model-pill" />
                <span class="k-ai-threads-skeleton__bar k-ai-threads-skeleton__bar--send" />
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
