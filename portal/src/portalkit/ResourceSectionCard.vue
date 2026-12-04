<script setup lang="ts">
import { computed } from 'vue'


const props = withDefaults(defineProps<{
  variant?: 'default' | 'document' | 'divided'
  id?: string
  headingId?: string
  eyebrow?: string
  title?: string
  description?: string
}>(), {
  variant: 'default',
  id: '',
  headingId: '',
  eyebrow: '',
  title: '',
  description: '',
})

const headingId = computed(() => props.headingId || (props.id ? `${props.id}-heading` : ''))
</script>

<template>
  <section
    :id="props.id || undefined"
    class="k-resource-section-card"
    :class="{ 'k-resource-section-card--document': variant === 'document', 'k-resource-section-card--divided': variant === 'divided' }"
    :aria-labelledby="props.title && headingId ? headingId : undefined"
    data-k-resource-section-card
  >
    <header
      v-if="props.eyebrow || props.title || props.description || $slots.actions"
      class="k-resource-section-card__header"
    >
      <div v-if="props.eyebrow || props.title || props.description" class="k-resource-section-card__heading">
        <p v-if="props.eyebrow" class="k-resource-section-card__eyebrow">{{ props.eyebrow }}</p>
        <h2 v-if="props.title" :id="headingId || undefined" class="k-resource-section-card__title">{{ props.title }}</h2>
        <p v-if="props.description" class="k-resource-section-card__description">{{ props.description }}</p>
      </div>
      <div v-if="$slots.actions" class="k-resource-section-card__actions">
        <slot name="actions" />
      </div>
    </header>
    <div class="k-resource-section-card__body">
      <slot />
    </div>
  </section>
</template>
