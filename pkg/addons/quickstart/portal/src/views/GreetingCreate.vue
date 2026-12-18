<script setup lang="ts">
// The create form: a name for the object and who it greets. The add-on's
// reconciler writes the message once it exists.
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { isKubeAlreadyExists } from '@portal/portalkit/kube'
import { ref } from 'vue'
import { errorMessage, type GreetingsAPI } from '../api'
import { NAME_PATTERN, newGreeting } from '../addon'
import { routePath } from '../routes'

const props = defineProps<{
  api: GreetingsAPI
  href: (path: string) => string | undefined
  go: (path: string, event?: MouseEvent, options?: { replace?: boolean }) => void
}>()

const name = ref('')
const who = ref('')
const nameError = ref('')
const whoError = ref('')
const formError = ref('')
const submitting = ref(false)

function validate(): boolean {
  nameError.value = NAME_PATTERN.test(name.value) && name.value.length <= 63
    ? ''
    : 'Lowercase letters, digits and dashes, starting and ending with a letter or digit.'
  whoError.value = who.value.trim() && who.value.length <= 128 ? '' : 'Say who to greet (up to 128 characters).'
  return !nameError.value && !whoError.value
}

async function submit() {
  formError.value = ''
  if (!validate()) return
  submitting.value = true
  try {
    await props.api.create(newGreeting(name.value, who.value.trim()))
    props.go(routePath({ page: 'detail', name: name.value }), undefined, { replace: true })
  } catch (e) {
    formError.value = isKubeAlreadyExists(e) ? `A Greeting named ${name.value} already exists.` : errorMessage(e)
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <section class="k-create-page">
    <header class="k-create-header">
      <h2 class="k-create-title">New greeting</h2>
      <p class="k-create-description">The add-on greets whoever you name here, and its greet verb says the message to anyone who calls it.</p>
    </header>
    <form class="k-create-surface" :aria-busy="submitting" novalidate @submit.prevent="submit">
      <div class="k-create-body">
        <div class="k-create-fields">
        <label class="qs-field" for="qs-greeting-name">
          <span class="qs-field-label">Name</span>
          <input id="qs-greeting-name" v-model="name" class="k-input" placeholder="hello-world" autocomplete="off" required :aria-invalid="nameError ? 'true' : undefined" />
          <span v-if="nameError" class="qs-field-error" role="alert">{{ nameError }}</span>
        </label>
        <label class="qs-field" for="qs-greeting-who">
          <span class="qs-field-label">Greets</span>
          <input id="qs-greeting-who" v-model="who" class="k-input" placeholder="World" autocomplete="off" required :aria-invalid="whoError ? 'true' : undefined" />
          <span v-if="whoError" class="qs-field-error" role="alert">{{ whoError }}</span>
        </label>
        <InlineNotification v-if="formError" tone="error" :message="formError" />
        </div>
      </div>
      <div class="k-create-actions">
        <a class="k-btn k-btn--ghost" :href="href('greetings')" @click="go('greetings', $event)">Cancel</a>
        <button class="k-btn k-btn--primary" type="submit" :disabled="submitting">{{ submitting ? 'Creating…' : 'Create greeting' }}</button>
      </div>
    </form>
  </section>
</template>
