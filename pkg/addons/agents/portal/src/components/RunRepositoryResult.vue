<script setup lang="ts">
// A repository run's result and what it handed back (README, Repository
// runs): the Repository and base it ran on, the commit, branch and pull
// request it became, and its artifacts, each previewed or downloaded only
// once the bytes the page decoded hash to the receipt on the Run.
import StatusBadge from '@portal/portalkit/StatusBadge.vue'
import { computed, ref, watch } from 'vue'
import { Download, Eye, LoaderCircle } from 'lucide-vue-next'
import type { ApiClient } from '../api'
import type { Run, RunArtifactReceipt } from '../types'
import { fmtBytes, imageURL, previewKind, safeLink, screenshotsOf, textOf, verifiedBytes, type Screenshot } from '../run-artifacts'

const props = defineProps<{ api: ApiClient; run: Run }>()

const repo = computed(() => props.run.spec.repository)
const result = computed(() => props.run.status?.result)
const published = computed(() => props.run.status?.conditions?.find(c => c.type === 'ResultPublished'))
const prLink = computed(() => safeLink(result.value?.pullRequest?.url))

const artifacts = ref<RunArtifactReceipt[]>([])
const listError = ref('')
watch(() => [props.run.metadata.name, (props.run.status?.artifacts ?? []).map(a => a.name + a.digest).join(',')], async () => {
  const name = props.run.metadata.name
  if (!(props.run.status?.artifacts ?? []).length) {
    artifacts.value = []
    return
  }
  try {
    const items = await props.api.runArtifacts(name)
    if (name === props.run.metadata.name) {
      artifacts.value = items
      listError.value = ''
    }
  } catch (cause) {
    listError.value = (cause as Error).message
  }
}, { immediate: true })

// The receipt the page holds is the Run's, not the list's: a file is
// checked against what the Run says it is.
function receiptOf(name: string): RunArtifactReceipt | undefined {
  return (props.run.status?.artifacts ?? []).find(a => a.name === name)
}

interface Preview { name: string; text?: string; truncated?: boolean; image?: string; screenshots?: Screenshot[] }
const preview = ref<Preview | null>(null)
const busy = ref('')
const failure = ref('')

async function load(name: string): Promise<{ receipt: RunArtifactReceipt; bytes: Uint8Array } | null> {
  const receipt = receiptOf(name)
  if (!receipt) {
    failure.value = `The run keeps no receipt for ${name}.`
    return null
  }
  busy.value = name
  failure.value = ''
  try {
    const got = await props.api.runArtifact(props.run.metadata.name, name)
    const bytes = await verifiedBytes(receipt, got)
    if (!bytes) {
      failure.value = `${name} does not match its receipt; it is not shown.`
      return null
    }
    return { receipt, bytes }
  } catch (cause) {
    failure.value = (cause as Error).message
    return null
  } finally {
    busy.value = ''
  }
}

async function show(name: string): Promise<void> {
  if (preview.value?.name === name) {
    preview.value = null
    return
  }
  const got = await load(name)
  if (!got) return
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
  if (!got) return
  // Saved as bytes, whatever the harness called them: never opened here.
  const url = URL.createObjectURL(new Blob([got.bytes as BlobPart], { type: 'application/octet-stream' }))
  const link = document.createElement('a')
  link.href = url
  link.download = name
  link.rel = 'noopener'
  link.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}
</script>

<template>
  <section v-if="repo" class="agents-run-section agents-run-repository" aria-labelledby="agents-run-repository-heading" data-run-repository>
    <h2 id="agents-run-repository-heading">Repository</h2>
    <div class="agents-runmeta">
      <div class="agents-runmeta-cell"><span class="agents-runmeta-k">repository</span><span class="agents-runmeta-v mono">{{ repo.repositoryRef }}</span></div>
      <div class="agents-runmeta-cell"><span class="agents-runmeta-k">base</span><span class="agents-runmeta-v mono">{{ repo.baseCommit }}</span></div>
      <div v-if="published" class="agents-runmeta-cell">
        <span class="agents-runmeta-k">result</span>
        <span class="agents-runmeta-v">
          <StatusBadge :status="published.reason || published.status" :tone="published.status === 'True' ? 'success' : published.reason === 'Unusable' ? 'danger' : 'warning'" />
          <span v-if="published.message" class="agents-run-check-message">{{ published.message }}</span>
        </span>
      </div>
      <template v-if="result">
        <div v-if="result.noChanges" class="agents-runmeta-cell"><span class="agents-runmeta-k">changes</span><span class="agents-runmeta-v">none: the worktree still matched the base</span></div>
        <div v-if="result.commit" class="agents-runmeta-cell"><span class="agents-runmeta-k">commit</span><span class="agents-runmeta-v mono">{{ result.commit }}</span></div>
        <div v-if="result.tree" class="agents-runmeta-cell"><span class="agents-runmeta-k">tree</span><span class="agents-runmeta-v mono">{{ result.tree }}</span></div>
        <div v-if="result.branch" class="agents-runmeta-cell"><span class="agents-runmeta-k">branch</span><span class="agents-runmeta-v mono">{{ result.branch }}</span></div>
        <div v-if="result.pullRequest" class="agents-runmeta-cell">
          <span class="agents-runmeta-k">pull request</span>
          <span class="agents-runmeta-v">
            <a v-if="prLink" :href="prLink" target="_blank" rel="noopener noreferrer">#{{ result.pullRequest.number }}</a>
            <template v-else>#{{ result.pullRequest.number }}</template>
            <span v-if="result.pullRequest.base" class="muted"> into {{ result.pullRequest.base }}</span>
          </span>
        </div>
        <div v-if="result.bundleDigest" class="agents-runmeta-cell"><span class="agents-runmeta-k">bundle</span><span class="agents-runmeta-v mono">sha256:{{ result.bundleDigest.slice(0, 16) }}… · {{ fmtBytes(result.bundleSize || 0) }}</span></div>
      </template>
      <div v-else-if="!published" class="agents-runmeta-cell"><span class="agents-runmeta-k">result</span><span class="agents-runmeta-v muted">not yet: the run has not completed</span></div>
    </div>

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
      <div v-if="preview" class="agents-run-artifact-preview" :aria-label="`Preview of ${preview.name}`">
        <pre v-if="preview.text !== undefined" class="k-resource-technical__pre">{{ preview.text }}</pre>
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
.agents-run-artifacts-heading {
  margin: 16px 0 8px;
  font-size: 13px;
  font-weight: 650;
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
