<script setup lang="ts">
// A repository run's result and what it handed back (README, Repository
// runs): the Repository and base it ran on, the commit, branch and pull
// request it became, and its artifacts, each previewed or downloaded only
// once the bytes the page decoded hash to the receipt on the Run.
import CopyValue from '@portal/portalkit/CopyValue.vue'
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ChevronDown, Download, Eye, LoaderCircle } from 'lucide-vue-next'
import type { ApiClient } from '../api'
import type { Run, RunArtifactReceipt } from '../types'
import { fmtBytes, imageURL, previewKind, safeLink, screenshotsOf, textOf, verifiedBytes, type Screenshot } from '../run-artifacts'
import { distinctPublishMessage, shortSha } from '../runs'

const props = defineProps<{ api: ApiClient; run: Run }>()

const repo = computed(() => props.run.spec.repository)
const result = computed(() => props.run.status?.result)
const published = computed(() => props.run.status?.conditions?.find(c => c.type === 'ResultPublished'))
const publishNote = computed(() => distinctPublishMessage(published.value?.message, result.value))
const prLink = computed(() => safeLink(result.value?.pullRequest?.url))

const artifacts = ref<RunArtifactReceipt[]>([])
const listError = ref('')
let listGeneration = 0
let loadGeneration = 0
let disposed = false

watch(() => [props.run.metadata.name, (props.run.status?.artifacts ?? []).map(a => a.name + a.digest).join(',')], async () => {
  const gen = ++listGeneration
  const name = props.run.metadata.name
  if (!(props.run.status?.artifacts ?? []).length) {
    artifacts.value = []
    listError.value = ''
    return
  }
  try {
    const items = await props.api.runArtifacts(name)
    if (!disposed && gen === listGeneration && name === props.run.metadata.name) {
      artifacts.value = items
      listError.value = ''
    }
  } catch (cause) {
    if (!disposed && gen === listGeneration && name === props.run.metadata.name) {
      listError.value = (cause as Error).message
    }
  }
}, { immediate: true })

// The receipt the page holds is the Run's, not the list's: a file is
// checked against what the Run says it is.
function receiptOf(name: string): RunArtifactReceipt | undefined {
  return (props.run.status?.artifacts ?? []).find(a => a.name === name)
}

interface Preview { name: string; text?: string; truncated?: boolean; image?: string; screenshots?: Screenshot[] }
const provenanceOpen = ref(false)
const preview = ref<Preview | null>(null)
const busy = ref('')
const failure = ref('')

watch(() => props.run.metadata.name, () => {
  loadGeneration++
  provenanceOpen.value = false
  preview.value = null
  busy.value = ''
  failure.value = ''
})

onBeforeUnmount(() => {
  disposed = true
  listGeneration++
  loadGeneration++
  busy.value = ''
})

async function load(name: string): Promise<{ receipt: RunArtifactReceipt; bytes: Uint8Array } | null> {
  const runName = props.run.metadata.name
  const receipt = receiptOf(name)
  if (!receipt) {
    failure.value = `The run keeps no receipt for ${name}.`
    return null
  }
  const gen = ++loadGeneration
  busy.value = name
  failure.value = ''
  try {
    const got = await props.api.runArtifact(runName, name)
    if (disposed || gen !== loadGeneration || runName !== props.run.metadata.name) return null
    const bytes = await verifiedBytes(receipt, got)
    if (disposed || gen !== loadGeneration || runName !== props.run.metadata.name) return null
    if (!bytes) {
      failure.value = `${name} does not match its receipt; it is not shown.`
      return null
    }
    return { receipt, bytes }
  } catch (cause) {
    if (!disposed && gen === loadGeneration && runName === props.run.metadata.name) {
      failure.value = (cause as Error).message
    }
    return null
  } finally {
    if (gen === loadGeneration) busy.value = ''
  }
}

async function show(name: string): Promise<void> {
  if (preview.value?.name === name) {
    preview.value = null
    return
  }
  const got = await load(name)
  if (!got || disposed) return
  const kind = previewKind(got.receipt)
  switch (kind) {
    case 'text':
    case 'json':
      preview.value = { name, ...textOf(got.bytes, kind) }
      break
    case 'image': {
      const url = imageURL(got.bytes, got.receipt.mediaType)
      preview.value = url ? { name, image: url } : null
      break
    }
    case 'screenshots':
      preview.value = { name, screenshots: screenshotsOf(got.bytes) }
      break
    default:
      preview.value = null
  }
}

async function download(name: string): Promise<void> {
  const got = await load(name)
  if (!got || disposed) return
  // Saved as bytes, whatever the harness called them: never opened here.
  const url = URL.createObjectURL(new Blob([got.bytes as BlobPart], { type: 'application/octet-stream' }))
  const link = document.createElement('a')
  link.href = url
  link.download = name
  link.rel = 'noopener'
  try {
    link.click()
  } finally {
    setTimeout(() => URL.revokeObjectURL(url), 1000)
  }
}
</script>

<template>
  <section v-if="repo" class="agents-run-section agents-run-card agents-run-repository" aria-labelledby="agents-run-repository-heading" data-run-repository>
    <div class="agents-repo-header">
      <div class="agents-repo-title-group">
        <h2 id="agents-run-repository-heading">Repository</h2>
        <span class="agents-repo-ref mono">{{ repo.repositoryRef }}</span>
      </div>
      <StatusBadge
        v-if="published"
        :status="published.reason || published.status"
        :tone="published.status === 'True' ? 'success' : published.reason === 'Unusable' ? 'danger' : 'warning'"
      />
    </div>

    <p v-if="result?.noChanges" class="agents-repo-note">No repository changes — the worktree matched the base commit.</p>
    <div v-else-if="result && (result.branch || result.commit || result.pullRequest)" class="agents-repo-deliverables">
      <div v-if="result.branch" class="agents-runmeta-cell">
        <span class="agents-runmeta-k">Branch</span>
        <span class="agents-runmeta-v">
          <CopyValue :value="result.branch" :scope="run.metadata.name" label="Copy branch name" />
        </span>
      </div>
      <div v-if="result.commit" class="agents-runmeta-cell">
        <span class="agents-runmeta-k">Commit</span>
        <span class="agents-runmeta-v">
          <CopyValue :value="result.commit" :display-value="shortSha(result.commit)" :scope="run.metadata.name" label="Copy commit SHA" tooltip="Copy full commit SHA" />
        </span>
      </div>
      <div v-if="result.pullRequest" class="agents-runmeta-cell">
        <span class="agents-runmeta-k">Pull request</span>
        <span class="agents-runmeta-v">
          <a v-if="prLink" class="agents-repo-pr-link" :href="prLink" target="_blank" rel="noopener noreferrer">#{{ result.pullRequest.number }}</a>
          <template v-else>#{{ result.pullRequest.number }}</template>
          <span v-if="result.pullRequest.base" class="muted"> into {{ result.pullRequest.base }}</span>
        </span>
      </div>
    </div>
    <p v-if="!result && !published" class="agents-repo-note muted">Waiting for the run to finish before publishing repository changes.</p>
    <p v-if="publishNote" class="agents-repo-note">{{ publishNote }}</p>

    <details
      v-if="repo.baseCommit || result?.tree || result?.bundleDigest"
      class="agents-repo-provenance"
      :open="provenanceOpen"
      @toggle="provenanceOpen = ($event.target as HTMLDetailsElement).open"
    >
      <summary class="agents-repo-provenance-summary">
        <span>Git provenance</span>
        <ChevronDown class="agents-repo-provenance-chevron" :size="14" :stroke-width="1.75" aria-hidden="true" />
      </summary>
      <div class="agents-repo-provenance-grid">
        <div v-if="repo.baseCommit" class="agents-runmeta-cell">
          <span class="agents-runmeta-k">Base commit</span>
          <span class="agents-runmeta-v">
            <CopyValue :value="repo.baseCommit" :display-value="shortSha(repo.baseCommit)" :scope="run.metadata.name" label="Copy base commit SHA" tooltip="Copy full base commit SHA" />
          </span>
        </div>
        <div v-if="result?.tree" class="agents-runmeta-cell">
          <span class="agents-runmeta-k">Tree</span>
          <span class="agents-runmeta-v">
            <CopyValue :value="result.tree" :display-value="shortSha(result.tree)" :scope="run.metadata.name" label="Copy tree SHA" tooltip="Copy full tree SHA" />
          </span>
        </div>
        <div v-if="result?.bundleDigest" class="agents-runmeta-cell">
          <span class="agents-runmeta-k">Bundle</span>
          <span class="agents-runmeta-v agents-repo-bundle">
            <CopyValue
              :value="`sha256:${result.bundleDigest}`"
              :display-value="`sha256:${result.bundleDigest.length > 12 ? `${result.bundleDigest.slice(0, 12)}…` : result.bundleDigest}`"
              :scope="run.metadata.name"
              label="Copy bundle digest"
              tooltip="Copy full bundle digest"
            />
            <span class="muted"> · {{ fmtBytes(result.bundleSize || 0) }}</span>
          </span>
        </div>
      </div>
    </details>

    <template v-if="(run.status?.artifacts ?? []).length">
      <h3 class="agents-run-artifacts-heading">Artifacts</h3>
      <p v-if="listError" class="agents-state agents-state-error" role="status">The artifacts could not be listed: {{ listError }}</p>
      <ul class="agents-run-artifacts">
        <li v-for="a in (artifacts.length ? artifacts : run.status?.artifacts ?? [])" :key="a.name" class="agents-run-artifact">
          <span class="mono">{{ a.name }}</span>
          <span class="muted">{{ a.mediaType || 'application/octet-stream' }} · {{ fmtBytes(a.size) }}</span>
          <span class="agents-run-artifact-actions">
            <button v-if="previewKind(a) !== 'none'" class="k-dashboard-action" type="button" :disabled="!!busy" :aria-expanded="preview?.name === a.name" @click="show(a.name)">
              <LoaderCircle v-if="busy === a.name" class="k-spin" :size="13" :stroke-width="1.75" aria-hidden="true" /><Eye v-else :size="13" :stroke-width="1.75" aria-hidden="true" />
              {{ preview?.name === a.name ? 'Hide' : 'Preview' }}
            </button>
            <button class="k-dashboard-action" type="button" :disabled="!!busy" @click="download(a.name)">
              <Download :size="13" :stroke-width="1.75" aria-hidden="true" /> Download
            </button>
          </span>
        </li>
      </ul>
      <p v-if="failure" class="agents-state agents-state-error" role="alert">{{ failure }}</p>
      <div v-if="preview" class="agents-run-artifact-preview" role="region" :aria-label="`Preview of ${preview.name}`">
        <pre v-if="preview.text !== undefined" class="k-resource-technical__pre" role="region" tabindex="0" :aria-label="`${preview.name} preview text`">{{ preview.text }}</pre>
        <p v-if="preview.truncated" class="agents-hint">The preview stops here; download the file for the rest.</p>
        <img v-if="preview.image" :src="preview.image" :alt="preview.name" />
        <template v-if="preview.screenshots">
          <figure v-for="shot in preview.screenshots" :key="shot.path">
            <img :src="shot.url" :alt="shot.path" />
            <figcaption class="mono">{{ shot.path }}</figcaption>
          </figure>
          <p v-if="!preview.screenshots.length" class="agents-hint">No screenshot in it could be shown.</p>
        </template>
      </div>
    </template>
  </section>
</template>

<style scoped>
.agents-repo-header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 12px;
  margin-block-end: 14px;
}

.agents-repo-title-group {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 10px;
  min-width: 0;
}

.agents-repo-title-group h2 {
  margin: 0;
}

.agents-repo-ref {
  display: inline-flex;
  align-items: center;
  padding: 2px 7px;
  border-radius: 3px;
  border: 1px solid var(--color-border-subtle);
  background: var(--color-surface);
  color: var(--color-text-secondary);
  font-size: 12px;
  line-height: 1.4;
  max-width: 100%;
  overflow-wrap: anywhere;
}

.agents-repo-deliverables {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(min(100%, 210px), 1fr));
  gap: 12px 20px;
}

.agents-repo-pr-link {
  color: var(--color-accent);
  font-weight: 500;
  text-decoration: underline;
  text-underline-offset: 2px;
}

.agents-repo-pr-link:hover {
  color: var(--color-accent-hover);
}

.agents-repo-note {
  margin: 10px 0 0;
  font-size: 13px;
  line-height: 1.55;
  color: var(--color-text-secondary);
  overflow-wrap: anywhere;
}

.agents-repo-note.muted {
  color: var(--color-text-muted);
}

.agents-repo-deliverables + .agents-repo-note {
  margin-block-start: 12px;
}

.agents-repo-provenance {
  margin-block-start: 14px;
  border-top: 1px solid var(--color-border-subtle);
  padding-block-start: 10px;
}

.agents-repo-provenance-summary {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 4px 6px;
  margin-inline-start: -6px;
  border-radius: 4px;
  color: var(--color-text-secondary);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  list-style: none;
  user-select: none;
}

.agents-repo-provenance-summary::-webkit-details-marker {
  display: none;
}

.agents-repo-provenance-summary:hover {
  color: var(--color-text-primary);
  background: var(--color-surface-hover);
}

.agents-repo-provenance-summary:focus-visible {
  outline: 2px solid var(--color-accent);
  outline-offset: 2px;
}

@media (pointer: coarse), (any-pointer: coarse) {
  .agents-repo-provenance-summary {
    min-height: 44px;
  }
}

.agents-repo-provenance-chevron {
  transition: transform 0.15s ease;
}

@media (prefers-reduced-motion: reduce) {
  .agents-repo-provenance-chevron {
    transition: none;
  }
}

.agents-repo-provenance[open] .agents-repo-provenance-chevron {
  transform: rotate(180deg);
}

.agents-repo-provenance-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(min(100%, 180px), 1fr));
  gap: 12px 20px;
  margin-block-start: 12px;
}

.agents-repo-bundle {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px;
}

.agents-run-artifacts-heading {
  margin: 18px 0 8px;
  padding-block-start: 14px;
  border-top: 1px solid var(--color-border-subtle);
  font-size: 13px;
  font-weight: 600;
}

.agents-run-artifacts {
  display: grid;
  gap: 6px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.agents-run-artifact {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 12px;
  min-width: 0;
  overflow-wrap: anywhere;
}

.agents-run-artifact-actions {
  display: inline-flex;
  gap: 6px;
  margin-inline-start: auto;
}

.agents-run-artifact-preview {
  margin-block-start: 10px;
  max-height: 480px;
  overflow: auto;
}

.agents-run-artifact-preview img {
  display: block;
  max-width: 100%;
  height: auto;
  border-radius: 6px;
}

.agents-run-artifact-preview figure { margin: 0 0 12px; }
.agents-run-artifact-preview figcaption { font-size: 12px; margin-block-start: 4px; }
</style>
