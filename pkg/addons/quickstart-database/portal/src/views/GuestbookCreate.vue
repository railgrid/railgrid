<script setup lang="ts">
// The create form: a name for the book and what it is for. People sign it
// on its page once it exists.
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { isKubeAlreadyExists } from '@portal/portalkit/kube'
import { ref } from 'vue'
import { errorMessage, type GuestbooksAPI } from '../api'
import { NAME_PATTERN, newGuestbook } from '../addon'
import { routePath } from '../routes'

const props = defineProps<{
  api: GuestbooksAPI
  href: (path: string) => string | undefined
  go: (path: string, event?: MouseEvent, options?: { replace?: boolean }) => void
}>()

const name = ref('')
const title = ref('')
const nameError = ref('')
const titleError = ref('')
const formError = ref('')
const submitting = ref(false)

function validate(): boolean {
  nameError.value = NAME_PATTERN.test(name.value) && name.value.length <= 63
    ? ''
    : 'Lowercase letters, digits and dashes, starting and ending with a letter or digit.'
  titleError.value = title.value.trim() && title.value.length <= 128 ? '' : 'Say what the book is for (up to 128 characters).'
  return !nameError.value && !titleError.value
}

async function submit() {
  formError.value = ''
  if (!validate()) return
  submitting.value = true
  try {
    await props.api.create(newGuestbook(name.value, title.value.trim()))
    props.go(routePath({ page: 'detail', name: name.value }), undefined, { replace: true })
  } catch (e) {
    formError.value = isKubeAlreadyExists(e) ? `A Guestbook named ${name.value} already exists.` : errorMessage(e)
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <section class="k-create-page">
    <header class="k-create-header">
      <h2 class="k-create-title">New guestbook</h2>
      <p class="k-create-description">A book members of the workspace sign. Its entries are kept in the add-on's database and go with it when it is deleted.</p>
    </header>
    <form class="k-create-surface" :aria-busy="submitting" novalidate @submit.prevent="submit">
      <div class="k-create-body">
        <div class="k-create-fields">
        <label class="qs-field" for="gb-name">
          <span class="qs-field-label">Name</span>
          <input id="gb-name" v-model="name" class="k-input" placeholder="team-offsite" autocomplete="off" required :aria-invalid="nameError ? 'true' : undefined" />
          <span v-if="nameError" class="qs-field-error" role="alert">{{ nameError }}</span>
        </label>
        <label class="qs-field" for="gb-title">
          <span class="qs-field-label">Title</span>
          <input id="gb-title" v-model="title" class="k-input" placeholder="Team offsite 2026" autocomplete="off" required :aria-invalid="titleError ? 'true' : undefined" />
          <span v-if="titleError" class="qs-field-error" role="alert">{{ titleError }}</span>
        </label>
        <InlineNotification v-if="formError" tone="error" :message="formError" />
        </div>
      </div>
      <div class="k-create-actions">
        <a class="k-btn k-btn--ghost" :href="href('guestbooks')" @click="go('guestbooks', $event)">Cancel</a>
        <button class="k-btn k-btn--primary" type="submit" :disabled="submitting">{{ submitting ? 'Creating…' : 'Create guestbook' }}</button>
      </div>
    </form>
  </section>
</template>
