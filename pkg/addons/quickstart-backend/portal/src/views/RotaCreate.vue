<script setup lang="ts">
// The create form: who takes turns, from when, in shifts of how long, for
// how many weeks. The add-on plans the shifts once the Rota exists.
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import { isKubeAlreadyExists } from '@portal/portalkit/kube'
import { ref } from 'vue'
import { errorMessage, type OncallAPI } from '../api'
import { NAME_PATTERN, newRota, parseMembers } from '../addon'
import { routePath } from '../routes'

const props = defineProps<{
  api: OncallAPI
  href: (path: string) => string | undefined
  go: (path: string, event?: MouseEvent, options?: { replace?: boolean }) => void
}>()

// The next full hour, in the person's own time, as <input type=datetime-local> wants it.
function nextHour(): string {
  const d = new Date()
  d.setMinutes(0, 0, 0)
  d.setHours(d.getHours() + 1)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:00`
}

const name = ref('')
const members = ref('')
const start = ref(nextHour())
const shiftHours = ref(24)
const weeks = ref(4)
const errors = ref<Record<string, string>>({})
const formError = ref('')
const submitting = ref(false)

function validate(): boolean {
  const e: Record<string, string> = {}
  if (!NAME_PATTERN.test(name.value) || name.value.length > 63) e.name = 'Lowercase letters, digits and dashes, starting and ending with a letter or digit.'
  const people = parseMembers(members.value)
  if (people.length === 0 || people.length > 50) e.members = 'Name 1 to 50 people, separated by commas or lines.'
  if (Number.isNaN(new Date(start.value).getTime())) e.start = 'When the first shift starts.'
  if (!(shiftHours.value >= 1 && shiftHours.value <= 168)) e.shiftHours = '1 to 168 hours.'
  if (!(weeks.value >= 1 && weeks.value <= 12)) e.weeks = '1 to 12 weeks.'
  errors.value = e
  return Object.keys(e).length === 0
}

async function submit() {
  formError.value = ''
  if (!validate()) return
  submitting.value = true
  try {
    await props.api.create(newRota(name.value, parseMembers(members.value), new Date(start.value), shiftHours.value, weeks.value))
    props.go(routePath({ page: 'detail', name: name.value }), undefined, { replace: true })
  } catch (e) {
    formError.value = isKubeAlreadyExists(e) ? `A Rota named ${name.value} already exists.` : errorMessage(e)
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <section class="k-create-page">
    <header class="k-create-header">
      <h2 class="k-create-title">New rota</h2>
      <p class="k-create-description">The members take turns from the start, one shift after another. The add-on plans the shifts into its database and answers who is on call.</p>
    </header>
    <form class="k-create-surface" :aria-busy="submitting" novalidate @submit.prevent="submit">
      <div class="k-create-body">
        <div class="k-create-fields">
        <label class="qs-field" for="oc-name">
          <span class="qs-field-label">Name</span>
          <input id="oc-name" v-model="name" class="k-input" placeholder="platform-team" autocomplete="off" required />
          <span v-if="errors.name" class="qs-field-error" role="alert">{{ errors.name }}</span>
        </label>
        <label class="qs-field" for="oc-members">
          <span class="qs-field-label">Members, in order</span>
          <textarea id="oc-members" v-model="members" class="k-input" rows="3" placeholder="alice, bob, carol" />
          <span v-if="errors.members" class="qs-field-error" role="alert">{{ errors.members }}</span>
        </label>
        <label class="qs-field" for="oc-start">
          <span class="qs-field-label">First shift starts</span>
          <input id="oc-start" v-model="start" class="k-input" type="datetime-local" required />
          <span v-if="errors.start" class="qs-field-error" role="alert">{{ errors.start }}</span>
        </label>
        <label class="qs-field" for="oc-hours">
          <span class="qs-field-label">Shift length (hours)</span>
          <input id="oc-hours" v-model.number="shiftHours" class="k-input" type="number" min="1" max="168" />
          <span v-if="errors.shiftHours" class="qs-field-error" role="alert">{{ errors.shiftHours }}</span>
        </label>
        <label class="qs-field" for="oc-weeks">
          <span class="qs-field-label">Plan ahead (weeks)</span>
          <input id="oc-weeks" v-model.number="weeks" class="k-input" type="number" min="1" max="12" />
          <span v-if="errors.weeks" class="qs-field-error" role="alert">{{ errors.weeks }}</span>
        </label>
        <InlineNotification v-if="formError" tone="error" :message="formError" />
        </div>
      </div>
      <div class="k-create-actions">
        <a class="k-btn k-btn--ghost" :href="href('rotas')" @click="go('rotas', $event)">Cancel</a>
        <button class="k-btn k-btn--primary" type="submit" :disabled="submitting">{{ submitting ? 'Creating…' : 'Create rota' }}</button>
      </div>
    </form>
  </section>
</template>
