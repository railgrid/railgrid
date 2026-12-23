<script setup lang="ts">
import { useId } from 'vue'
import { ArrowLeft } from 'lucide-vue-next'

const markGradientId = `rg-not-found-mark-${useId()}`
</script>

<template>
  <main class="grid min-h-dvh place-items-center bg-surface px-6 py-12">
    <section class="w-full max-w-sm text-center" aria-labelledby="not-found-heading">
      <svg
        class="mx-auto size-11"
        viewBox="0 0 24 24"
        fill="none"
        aria-hidden="true"
      >
        <defs>
          <linearGradient :id="markGradientId" x1="12" y1="2" x2="12" y2="22" gradientUnits="userSpaceOnUse">
            <stop offset="0%" stop-color="var(--color-accent)" stop-opacity="0.9" />
            <stop offset="100%" stop-color="var(--color-accent)" stop-opacity="0.22" />
          </linearGradient>
        </defs>
        <path
          d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"
          fill="none"
          :stroke="`url(#${markGradientId})`"
          stroke-width="2.1"
          stroke-linecap="round"
          stroke-linejoin="round"
        />
      </svg>

      <h1
        id="not-found-heading"
        class="mt-5 font-sans text-5xl/none font-semibold tracking-tight tabular-nums text-text-primary"
      >
        404
      </h1>
      <p class="mt-2.5 text-sm leading-relaxed text-text-secondary">
        This page doesn't exist.
      </p>

      <router-link
        to="/"
        class="k-btn k-btn--primary mt-7 inline-flex min-h-10 items-center gap-2 px-[18px]"
      >
        <ArrowLeft class="h-3.5 w-3.5" :stroke-width="1.85" aria-hidden="true" />
        Back to home
      </router-link>
    </section>
  </main>
</template>
