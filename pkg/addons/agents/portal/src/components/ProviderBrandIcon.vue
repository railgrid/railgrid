<script setup lang="ts">
import { computed } from 'vue'
import { providerBrandLabel, type ProviderBrand } from '../providerBrand'

const props = withDefaults(defineProps<{
  brand: ProviderBrand
  size?: number
}>(), {
  size: 13,
})

const label = computed(() => providerBrandLabel(props.brand))
</script>

<template>
  <span class="agents-provider-icon" :class="`is-${brand}`" :title="label">
    <!-- OpenAI geometric knot -->
    <svg
      v-if="brand === 'openai'"
      :width="size"
      :height="size"
      viewBox="0 0 24 24"
      fill="currentColor"
      aria-hidden="true"
    >
      <path d="M22.28 9.82a5.98 5.98 0 0 0-.51-4.91 6.05 6.05 0 0 0-6.51-2.9A6.07 6.07 0 0 0 4.98 4.18a5.98 5.98 0 0 0-4 2.9 6.05 6.05 0 0 0 .74 7.1 5.98 5.98 0 0 0 .51 4.91 6.05 6.05 0 0 0 6.51 2.9A5.98 5.98 0 0 0 13.26 24a6.06 6.06 0 0 0 5.77-4.2 5.99 5.99 0 0 0 4-2.9 6.06 6.06 0 0 0-.75-7.08Zm-9.02 12.6a4.47 4.47 0 0 1-2.88-1.04l.14-.08 4.78-2.76a.8.8 0 0 0 .39-.68v-6.74l2.02 1.17a.07.07 0 0 1 .04.05v5.58a4.5 4.5 0 0 1-4.49 4.5Zm-9.66-4.12a4.47 4.47 0 0 1-.54-3.02l.14.09 4.78 2.76a.77.77 0 0 0 .78 0l5.84-3.37v2.33a.08.08 0 0 1-.03.06L9.74 19.95a4.5 4.5 0 0 1-6.14-1.65ZM2.34 7.9a4.48 4.48 0 0 1 2.37-1.97V11.6a.77.77 0 0 0 .39.68l5.81 3.35-2.02 1.17a.08.08 0 0 1-.07 0l-4.83-2.8A4.5 4.5 0 0 1 2.34 7.9Zm16.6 3.85-5.85-3.38 2.02-1.16a.08.08 0 0 1 .07 0l4.83 2.79a4.5 4.5 0 0 1-.68 8.11v-5.68a.79.79 0 0 0-.39-.68Zm2.01-3.02-.14-.09-4.77-2.78a.78.78 0 0 0-.79 0L9.41 9.23V6.9a.07.07 0 0 1 .03-.06l4.83-2.79a4.5 4.5 0 0 1 6.68 4.66ZM8.31 12.86l-2.02-1.16a.08.08 0 0 1-.04-.06V6.07a4.5 4.5 0 0 1 7.38-3.45l-.14.08-4.79 2.76a.8.8 0 0 0-.39.68Zm1.1-2.36 2.6-1.5 2.6 1.5v3l-2.6 1.5-2.6-1.5Z" />
    </svg>

    <!-- Claude / Anthropic starburst -->
    <svg
      v-else-if="brand === 'anthropic'"
      :width="size"
      :height="size"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-width="2"
      stroke-linecap="round"
      aria-hidden="true"
    >
      <path d="M12 2.5v19M2.5 12h19M5.3 5.3l13.4 13.4M18.7 5.3 5.3 18.7M8.4 3.4l7.2 17.2M15.6 3.4 8.4 20.6M3.4 8.4l17.2 7.2M3.4 15.6l17.2-7.2" />
    </svg>

    <!-- Google Gemini 4-point star -->
    <svg
      v-else-if="brand === 'google'"
      :width="size"
      :height="size"
      viewBox="0 0 24 24"
      fill="currentColor"
      aria-hidden="true"
    >
      <path d="M12 2c.6 5.2 4.8 9.4 10 10-5.2.6-9.4 4.8-10 10-.6-5.2-4.8-9.4-10-10 5.2-.6 9.4-4.8 10-10Z" />
    </svg>

    <!-- DeepSeek whale/orbit spark -->
    <svg
      v-else-if="brand === 'deepseek'"
      :width="size"
      :height="size"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-width="2"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      <circle cx="12" cy="12" r="8" />
      <path d="M9 12c0-2 1.8-3.5 4.2-3.5 1.8 0 3.2 1 3.2 2.5s-1.2 2.5-3 2.5H9.5" />
    </svg>

    <!-- Mistral grid block -->
    <svg
      v-else-if="brand === 'mistral'"
      :width="size"
      :height="size"
      viewBox="0 0 24 24"
      fill="currentColor"
      aria-hidden="true"
    >
      <path d="M3 4h4v4H3V4Zm14 0h4v4h-4V4ZM3 9h9v3H3V9Zm9 0h9v3h-9V9Zm-9 5h4v6H3v-6Zm7 0h4v6h-4v-6Zm7 0h4v6h-4v-6Z" />
    </svg>

    <!-- Meta infinity loop -->
    <svg
      v-else-if="brand === 'meta'"
      :width="size"
      :height="size"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-width="2"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      <path d="M18.18 8c-2.36 0-3.95 2.02-6.18 5.22C9.77 10.02 8.18 8 5.82 8a3.82 3.82 0 1 0 0 7.64c2.16 0 3.74-1.66 5.56-4.29l.62-.91.62.91c1.82 2.63 3.4 4.29 5.56 4.29a3.82 3.82 0 1 0 0-7.64Z" />
    </svg>

    <!-- xAI slash emblem -->
    <svg
      v-else-if="brand === 'xai'"
      :width="size"
      :height="size"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-width="2.1"
      stroke-linecap="round"
      aria-hidden="true"
    >
      <path d="m5 19 6.2-7L5 5h3.2l4.6 5.2L17.4 5H19l-6.2 7L19 19h-3.2l-4.6-5.2L6.6 19H5Z" />
    </svg>

    <!-- OpenRouter / generic model router diamond -->
    <svg
      v-else
      :width="size"
      :height="size"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-width="2"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      <circle cx="6" cy="12" r="2.5" />
      <circle cx="18" cy="7" r="2.5" />
      <circle cx="18" cy="17" r="2.5" />
      <path d="M8.5 11.2 15.6 8M8.5 12.8 15.6 16" />
    </svg>
  </span>
</template>

<style scoped>
.agents-provider-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex: none;
  color: var(--color-text-muted);
}
.agents-provider-icon.is-anthropic {
  color: #d97757;
}
.agents-provider-icon.is-google {
  color: #4285f4;
}
.agents-provider-icon.is-deepseek {
  color: #4d6bfe;
}
.agents-provider-icon.is-mistral {
  color: #f59e0b;
}
.agents-provider-icon.is-meta {
  color: #0668e1;
}
</style>
