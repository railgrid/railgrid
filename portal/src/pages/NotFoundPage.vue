<script setup lang="ts">
import { Hexagon, ArrowLeft } from 'lucide-vue-next'
</script>

<template>
  <div class="contour-grid relative flex min-h-screen items-center justify-center bg-surface">
    <div class="relative text-center">
      <div class="k-card mx-auto flex h-20 w-20 items-center justify-center">
        <Hexagon class="h-10 w-10 text-text-muted/25" :stroke-width="1.25" />
      </div>
      <h1 class="font-sans mt-6 text-7xl font-semibold tracking-tighter text-text-primary">404</h1>
      <p class="mt-2 text-[13px] text-text-muted">This page doesn't exist</p>
      <router-link
        to="/"
        class="k-btn k-btn--ghost mt-8 inline-flex items-center gap-2"
      >
        <ArrowLeft class="h-3.5 w-3.5" :stroke-width="1.75" />
        Back to home
      </router-link>
    </div>
  </div>
</template>
