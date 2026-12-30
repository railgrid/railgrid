<script setup lang="ts">
import { ArrowLeft, Compass } from 'lucide-vue-next'
import AuthShell from '@/components/AuthShell.vue'
import StatusEmblem from '@/components/StatusEmblem.vue'
</script>

<template>
  <AuthShell>
    <section aria-labelledby="not-found-heading">
      <StatusEmblem>
        <Compass class="size-[22px]" :stroke-width="1.75" />
      </StatusEmblem>
      <h1 id="not-found-heading" class="text-2xl font-semibold tracking-[-0.025em] text-text-primary">
        Page not found
      </h1>
      <p class="mt-2 text-sm/5 text-balance text-text-secondary">
        We couldn't find that page (404). It doesn't exist or may have been moved.
      </p>
      <div class="mt-6">
        <router-link to="/" class="k-btn k-btn--primary min-h-11 w-full text-sm font-semibold">
          <ArrowLeft class="size-4" :stroke-width="1.8" aria-hidden="true" />
          Back to home
        </router-link>
      </div>
    </section>
  </AuthShell>
</template>
