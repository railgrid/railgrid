<script setup lang="ts">
import { computed } from 'vue'
import { resolveSkillVisual, SKILL_ICON_SPECS } from './skillIcons'

const props = withDefaults(defineProps<{
  skill?: { id?: string; name?: string; scope?: string; icon?: string } | null
  skillId?: string
  size?: number
}>(), {
  skill: null,
  skillId: '',
  size: 14,
})

const visual = computed(() => resolveSkillVisual(props.skill ?? props.skillId))
const spec = computed(() => SKILL_ICON_SPECS[visual.value.preset])
</script>

<template>
  <svg
    viewBox="0 0 24 24"
    :width="size"
    :height="size"
    :fill="spec.fill"
    :stroke="spec.stroke"
    :stroke-width="spec.strokeWidth"
    :stroke-linecap="spec.strokeWidth ? 'round' : undefined"
    :stroke-linejoin="spec.strokeWidth ? 'round' : undefined"
    aria-hidden="true"
    class="k-ai-skill-icon"
    :class="visual.colorful ? 'k-ai-skill-icon--colorful' : 'k-ai-skill-icon--muted'"
  >
    <component
      :is="shape.tag"
      v-for="(shape, index) in spec.shapes"
      :key="index"
      v-bind="shape.attrs"
    />
  </svg>
</template>
