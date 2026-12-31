<script setup lang="ts">
// One Guestbook: the book (an object in kcp: its spec, status and
// conditions), its entries (rows of the add-on's database, read with the
// entries verb, newest first, a page at a time), and a form to sign it (the
// sign verb). Publishes passive view state for the floating Workspace
// Assistant overlay.
import ConditionsPanel from '@portal/portalkit/ConditionsPanel.vue'
import InlineNotification from '@portal/portalkit/InlineNotification.vue'
import ResourceBackLink from '@portal/portalkit/ResourceBackLink.vue'
import ResourcePage from '@portal/portalkit/ResourcePage.vue'
import ResourceSectionCard from '@portal/portalkit/ResourceSectionCard.vue'
import ResourceTable from '@portal/portalkit/ResourceTable.vue'
import ResourceTimestamp from '@portal/portalkit/ResourceTimestamp.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { isKubeNotFound } from '@portal/portalkit/kube'
import { toast } from '@portal/portalkit/toast'
import { useWatchRefresh } from '@portal/portalkit/useWatch'
import { Lock, LockOpen, PenLine, Trash2 } from 'lucide-vue-next'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { errorMessage, type GuestbooksAPI } from '../api'
import { MAX_MESSAGE, guestbookStatus, statusTone, type Entry, type Guestbook } from '../addon'
import type { AssistantEvent, QuickstartContext } from '../context'
import { askToDelete, remove } from './remove'

const props = defineProps<{
  api: GuestbooksAPI
  ctx: QuickstartContext
  name: string
  cited: AssistantEvent | null
  href: (path: string) => string | undefined
  go: (path: string, event?: MouseEvent, options?: { replace?: boolean }) => void
}>()
const emit = defineEmits<{ 'dismiss-cited': [] }>()

const book = ref<Guestbook | null>(null)
const loaded = ref(false)
const loading = ref(false)
const error = ref<string | null>(null)
const deleting = ref(false)
const toggling = ref(false)

async function load() {
  loading.value = true
  try {
    book.value = await props.api.get(props.name)
    error.value = null
  } catch (e) {
    error.value = isKubeNotFound(e) ? `There is no Guestbook ${props.name} in this workspace.` : errorMessage(e)
  } finally {
    loaded.value = true
    loading.value = false
  }
}
void load()
// Read the book again whenever it changes: the add-on writes its status a
// moment after it is created, closed or opened.
useWatchRefresh(() => ({ fetch: props.ctx.fetch, targets: [props.api.watchTarget(props.name)] }), load)

// The entries are rows, not objects: there is no watch on them. The page
// reads the newest page when it opens and after the person signs, and older
// pages when asked.
const entries = ref<Entry[]>([])
const total = ref(0)
const before = ref<number | undefined>()
const entriesLoaded = ref(false)
const entriesLoading = ref(false)
const entriesError = ref<string | null>(null)

async function loadEntries(more = false) {
  entriesLoading.value = true
  try {
    const page = await props.api.entries(props.name, { before: more ? before.value : undefined, limit: 20 })
    entries.value = more ? [...entries.value, ...page.entries] : page.entries
    total.value = page.total
    before.value = page.before || undefined
    entriesError.value = null
  } catch (e) {
    entriesError.value = errorMessage(e)
  } finally {
    entriesLoaded.value = true
    entriesLoading.value = false
  }
}
void loadEntries()

const columns = [
  { key: 'message', label: 'Message', primary: true },
  { key: 'author', label: 'Signed by' },
  { key: 'createdAt', label: 'When' },
]
const rows = computed(() => entries.value.map(e => ({ id: e.id, message: e.message, author: e.author, createdAt: e.createdAt })))

const message = ref('')
const signing = ref(false)
const signError = ref('')
const status = computed(() => (book.value ? guestbookStatus(book.value) : ''))
const closed = computed(() => !!book.value?.spec?.closed)

async function sign() {
  signError.value = ''
  const text = message.value.trim()
  if (!text || text.length > MAX_MESSAGE) {
    signError.value = `A message is 1 to ${MAX_MESSAGE} characters.`
    return
  }
  signing.value = true
  try {
    const entry = await props.api.sign(props.name, text)
    message.value = ''
    toast('ok', `Signed as ${entry.author}.`)
    await loadEntries()
  } catch (e) {
    signError.value = errorMessage(e)
  } finally {
    signing.value = false
  }
}

// The person opened this Guestbook from the assistant's reply: read it and
// its entries again, the assistant may have signed it.
const citedHere = computed(() => props.cited?.name === props.name)
watch(() => props.cited, event => {
  if (event?.name !== props.name) return
  void load()
  void loadEntries()
})

function publishViewState() {
  const b = book.value
  if (!b) {
    props.ctx.publishViewState?.(null)
    return
  }
  const location: Record<string, string | number | boolean> = {
    resource: props.name.slice(0, 128),
    closed: closed.value,
    entries: total.value,
  }
  if (status.value) location.status = status.value.slice(0, 128)
  const title = (b.spec?.title ?? '').replace(/[\x00-\x1f\x7f]/g, ' ').trim().slice(0, 128)
  if (title) location.title = title
  props.ctx.publishViewState?.({ mode: 'detail', location })
}
watch([book, status, closed, total, () => props.ctx], publishViewState, { immediate: true })
onBeforeUnmount(() => props.ctx.publishViewState?.(null))

async function toggleClosed() {
  toggling.value = true
  try {
    book.value = await props.api.setClosed(props.name, !closed.value)
  } catch (e) {
    error.value = errorMessage(e)
  } finally {
    toggling.value = false
  }
}

async function destroy() {
  if (!(await askToDelete(props.name))) return
  deleting.value = true
  try {
    await remove(props.api, props.name, book.value?.metadata.uid)
    props.go('guestbooks', undefined, { replace: true })
  } catch (e) {
    error.value = errorMessage(e)
  } finally {
    deleting.value = false
  }
}
</script>

<template>
  <ResourceBackLink :href="href('guestbooks') ?? ''" @back="go('guestbooks')">Guestbooks</ResourceBackLink>
  <ResourcePage
    :title="book?.spec?.title || name"
    kind="Guestbook"
    :loaded="loaded && !!book"
    :loading="loading"
    :error="error"
    :stale="!!book && !!error"
    retryable
    @retry="load"
  >
    <template v-if="status" #status><StatusBadge :status="status" :tone="statusTone(status)" /></template>
    <template #actions>
      <button class="k-btn k-btn--ghost" type="button" :disabled="toggling || !book" @click="toggleClosed">
        <LockOpen v-if="closed" :size="14" aria-hidden="true" />
        <Lock v-else :size="14" aria-hidden="true" />
        {{ closed ? 'Reopen' : 'Close' }}
      </button>
      <button class="k-btn k-btn--danger" type="button" :disabled="deleting || !book" @click="destroy">
        <Trash2 :size="14" aria-hidden="true" /> {{ deleting ? 'Deleting…' : 'Delete' }}
      </button>
    </template>

    <div class="qs-sections">
    <InlineNotification
      v-if="citedHere"
      tone="info"
      message="Opened from the assistant's reply. This is the Guestbook as it is now."
      dismissible
      @dismiss="emit('dismiss-cited')"
    />
    <template v-if="book">
      <ResourceSectionCard title="Sign" :description="closed ? 'The book is closed: it takes no more signatures.' : 'Your entry is kept in the add-on\'s database, signed with your name.'">
        <form class="qs-field" novalidate @submit.prevent="sign">
          <label class="qs-field-label" for="gb-message">Message</label>
          <textarea id="gb-message" v-model="message" class="k-input" rows="3" :maxlength="MAX_MESSAGE" :disabled="closed || signing" placeholder="Great to be here!" />
          <span v-if="signError" class="qs-field-error" role="alert">{{ signError }}</span>
          <div class="qs-row-actions">
            <button class="k-btn k-btn--primary" type="submit" :disabled="closed || signing || !message.trim()">
              <PenLine :size="14" aria-hidden="true" /> {{ signing ? 'Signing…' : 'Sign' }}
            </button>
          </div>
        </form>
      </ResourceSectionCard>

      <ResourceSectionCard :title="`Entries (${total})`" description="Rows of the add-on's database, newest first.">
        <ResourceTable
          :columns="columns"
          :rows="rows"
          variant="simple"
          aria-label="Entries"
          row-key="id"
          :loaded="entriesLoaded"
          :loading="entriesLoading"
          :error="entriesError"
          retryable
          empty-text="Nobody has signed this book yet."
          @retry="loadEntries()"
        >
          <template #createdAt="{ value }"><ResourceTimestamp :value="String(value)" label="Signed" /></template>
        </ResourceTable>
        <div v-if="before" class="qs-row-actions">
          <button class="k-btn k-btn--ghost" type="button" :disabled="entriesLoading" @click="loadEntries(true)">Load older entries</button>
        </div>
      </ResourceSectionCard>

      <ConditionsPanel
        :conditions="book.status?.conditions ?? []"
        :generation="book.metadata.generation"
        :observed-generation="book.status?.observedGeneration"
        empty-text="The add-on has not reported on this Guestbook yet."
      />
    </template>
    </div>
  </ResourcePage>
</template>
