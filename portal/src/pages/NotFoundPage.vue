<script setup lang="ts">
import { ArrowLeft } from 'lucide-vue-next'
import RailgridMark from '@/portalkit/RailgridMark.vue'
</script>

<template>
  <main class="grid min-h-dvh place-items-center bg-surface px-6 py-12">
    <section class="w-full max-w-sm text-center" aria-labelledby="not-found-heading">
      <RailgridMark class="mx-auto size-11" :stroke-width="2.1" />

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
