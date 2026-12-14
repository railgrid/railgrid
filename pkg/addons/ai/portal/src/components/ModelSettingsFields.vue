<!-- A Model's metadata: display name and reasoning effort (v1's App Studio
     model settings), and the call details v2's Model carries: wire, context
     window, max output tokens and price. Shared by adding and editing. -->
<script setup lang="ts">
import FormSelect from '@portal/portalkit/FormSelect.vue'
import { computed, useId } from 'vue'
import { defaultWireLabel, reasoningEffortOptions, WIRE_OPTIONS } from '../reasoning'
import type { ModelSettingsDraft } from '../model-settings'


const props = defineProps<{ modelValue: ModelSettingsDraft; providerType?: string; effortOptions?: string[]; disabled?: boolean; errors?: Partial<Record<keyof ModelSettingsDraft, string>>; hideDisplayName?: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [value: ModelSettingsDraft] }>()
const id = useId().replace(/:/g, '')

function set<K extends keyof ModelSettingsDraft>(key: K, value: string) {
  emit('update:modelValue', { ...props.modelValue, [key]: value })
}
const harness = computed(() => props.providerType === 'claude-code' || props.providerType === 'codex' || props.providerType === 'antigravity')
const wireOptions = computed(() => WIRE_OPTIONS.map(option => option.value ? option : { ...option, label: `${option.label} (${defaultWireLabel(props.providerType)})` }))
const advancedOpen = computed(() => !!(props.modelValue.wire || props.modelValue.contextWindow || props.modelValue.maxOutputTokens || props.modelValue.inputPerMillion || props.modelValue.outputPerMillion || props.errors?.contextWindow || props.errors?.maxOutputTokens || props.errors?.inputPerMillion || props.errors?.outputPerMillion))
</script>

<template>
  <div class="ai-model-settings">
    <label v-if="!hideDisplayName" :for="`${id}-display`" class="k-model-form-field">Display name
      <input :id="`${id}-display`" :value="modelValue.displayName" class="k-input" maxlength="128" :disabled="disabled" @input="set('displayName', ($event.target as HTMLInputElement).value)">
      <span class="k-model-form-hint">Shown in model lists. Empty shows the name.</span>
    </label>
    <label v-if="providerType !== 'claude-code'" class="k-model-form-field"><span :id="`${id}-effort-label`">Default reasoning effort</span>
      <FormSelect :id="`${id}-effort`" :model-value="modelValue.reasoningEffort" :options="reasoningEffortOptions(modelValue.reasoningEffort, props.effortOptions)" :labelledby="`${id}-effort-label`" :describedby="`${id}-effort-hint`" :disabled="disabled" @update:model-value="set('reasoningEffort', $event)" />
      <span :id="`${id}-effort-hint`" class="k-model-form-hint">Sent with every request. What a model accepts is the model’s; one that takes none ignores it or refuses.</span>
    </label>
    <details v-if="!harness" class="ai-advanced" :open="advancedOpen">
      <summary>Call details</summary>
      <div class="k-model-form-columns">
        <label class="k-model-form-field"><span :id="`${id}-wire-label`">Wire</span>
          <FormSelect :id="`${id}-wire`" :model-value="modelValue.wire" :options="wireOptions" :labelledby="`${id}-wire-label`" :disabled="disabled" @update:model-value="set('wire', $event)" />
          <span class="k-model-form-hint">The API the model is called through.</span>
        </label>
        <label :for="`${id}-context`" class="k-model-form-field">Context window (tokens)
          <input :id="`${id}-context`" :value="modelValue.contextWindow" class="k-input" inputmode="numeric" placeholder="Unknown" :disabled="disabled" :aria-invalid="Boolean(errors?.contextWindow)" @input="set('contextWindow', ($event.target as HTMLInputElement).value)">
          <span class="k-model-form-hint" :role="errors?.contextWindow ? 'alert' : undefined">{{ errors?.contextWindow || 'How many tokens the model reads at once.' }}</span>
        </label>
        <label :for="`${id}-output`" class="k-model-form-field">Max output tokens
          <input :id="`${id}-output`" :value="modelValue.maxOutputTokens" class="k-input" inputmode="numeric" placeholder="Unknown" :disabled="disabled" :aria-invalid="Boolean(errors?.maxOutputTokens)" @input="set('maxOutputTokens', ($event.target as HTMLInputElement).value)">
          <span class="k-model-form-hint" :role="errors?.maxOutputTokens ? 'alert' : undefined">{{ errors?.maxOutputTokens || 'The most tokens the model writes in one answer.' }}</span>
        </label>
        <label :for="`${id}-in`" class="k-model-form-field">Input price (USD per million tokens)
          <input :id="`${id}-in`" :value="modelValue.inputPerMillion" class="k-input" inputmode="decimal" placeholder="Unknown" :disabled="disabled" :aria-invalid="Boolean(errors?.inputPerMillion)" @input="set('inputPerMillion', ($event.target as HTMLInputElement).value)">
          <span v-if="errors?.inputPerMillion" class="k-model-form-hint" role="alert">{{ errors.inputPerMillion }}</span>
        </label>
        <label :for="`${id}-out`" class="k-model-form-field">Output price (USD per million tokens)
          <input :id="`${id}-out`" :value="modelValue.outputPerMillion" class="k-input" inputmode="decimal" placeholder="Unknown" :disabled="disabled" :aria-invalid="Boolean(errors?.outputPerMillion)" @input="set('outputPerMillion', ($event.target as HTMLInputElement).value)">
          <span v-if="errors?.outputPerMillion" class="k-model-form-hint" role="alert">{{ errors.outputPerMillion }}</span>
        </label>
      </div>
      <p class="k-model-form-hint">Unset is unknown: there is no catalog to fall back to, so budgets and context limits use what you enter here.</p>
    </details>
  </div>
</template>
