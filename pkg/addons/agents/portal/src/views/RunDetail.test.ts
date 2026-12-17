import ts from 'typescript'
import { computed, nextTick, reactive, ref, watch } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import runRepositoryResultSource from '../components/RunRepositoryResult.vue?raw'
import runDetailSource from './RunDetail.vue?raw'
import { fmtBytes, imageURL, previewKind, safeLink, screenshotsOf, textOf } from '../run-artifacts'
import { distinctPublishMessage, shortSha } from '../runs'

const repoScript = runRepositoryResultSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
const compiledRepo = ts.transpileModule(
  repoScript.replace(/^import .*$/gm, ''),
  { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
).outputText

function setupRepoResult(initialRun: Record<string, unknown>, apiOverrides: Partial<{ runArtifacts: (name: string) => Promise<unknown>; runArtifact: (runName: string, name: string) => Promise<unknown> }> = {}) {
  const props = reactive({
    api: {
      runArtifacts: apiOverrides.runArtifacts ?? vi.fn(async () => []),
      runArtifact: apiOverrides.runArtifact ?? vi.fn(async () => new Uint8Array()),
    },
    run: initialRun,
  })
  const unmountCallbacks: Array<() => void> = []
  const verifiedBytes = vi.fn(async (_receipt: unknown, bytes: Uint8Array) => bytes)

  const state = new Function(
    'computed', 'onBeforeUnmount', 'ref', 'watch', 'defineProps',
    'fmtBytes', 'imageURL', 'previewKind', 'safeLink', 'screenshotsOf', 'textOf', 'verifiedBytes',
    'distinctPublishMessage', 'shortSha',
    `${compiledRepo}
    return { repo, result, published, publishNote, prLink, artifacts, listError, provenanceOpen, preview, busy, failure, load, show, download }`,
  )(
    computed,
    (cb: () => void) => { unmountCallbacks.push(cb) },
    ref,
    watch,
    () => props,
    fmtBytes, imageURL, previewKind, safeLink, screenshotsOf, textOf, verifiedBytes,
    distinctPublishMessage, shortSha,
  )

  return {
    props,
    unmount: () => { unmountCallbacks.forEach(cb => cb()) },
    verifiedBytes,
    ...state,
  }
}

describe('RunDetail UX redesign contracts', () => {
  it('uses redactedRequest consistently across title, preview, and expanded request body', () => {
    expect(runDetailSource).toContain('const redactedRequest = computed(() => redactTechnicalSecrets(run.value?.input ?? \'\'))')
    expect(runDetailSource).toContain('const requestPreviewText = computed(() => redactedRequest.value.replace(/\\s+/g, \' \').trim())')
    expect(runDetailSource).toContain('v-if="run.input?.trim()"')
    expect(runDetailSource).toContain('class="agents-run-request-body" role="region" tabindex="0" aria-label="Original request">{{ redactedRequest }}</div>')
    expect(runDetailSource).not.toContain('>{{ run.input }}<')
  })

  it('adds retry focus targets, resets technicalIdsOpen on run change, toggles inspector collapse, and avoids duplicate Execution h2', () => {
    expect(runDetailSource).toContain('<h2 class="k-resource-page__title" tabindex="-1">')
    expect(runDetailSource).toContain('<h1 class="k-resource-page__title" tabindex="-1">{{ runTitle }}</h1>')
    expect(runDetailSource).toContain('technicalIdsOpen.value = false')
    expect(runDetailSource).toContain(':class="{ \'is-inspector-collapsed\': !inspectorOpen }"')
    expect(runDetailSource).toContain('<h2 id="agents-run-execution-meta-heading" class="agents-run-inspector-heading">Context</h2>')
    expect(runDetailSource).not.toContain('<h2 id="agents-run-execution-meta-heading" class="agents-run-inspector-heading">Execution</h2>')
  })

  it('guards live 0ms wall duration and missing timestamps', () => {
    expect(runDetailSource).toContain('if (ms === 0 && LIVE_PHASES.has(current.phase)) return undefined')
    expect(runDetailSource).toContain('<template v-if="run.startedAt || run.createdAt">')
  })

  it('scopes section heading CSS away from markdown prose and keeps responsive/touch rules clean', async () => {
    const fsSpec = ['node', 'fs'].join(':')
    const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }
    const styleSource = readFileSync(new URL('../style.css', import.meta.url), 'utf8')
    expect(styleSource).toContain('railgrid-addon-agents .agents-run-section > h2')
    expect(styleSource).not.toContain('railgrid-addon-agents .agents-run-section h2,')
    expect(styleSource).toContain('repeat(auto-fit, minmax(min(100%, 180px), 1fr))')
    expect(styleSource).toContain('.k-copy-value__text { color: var(--color-text-primary); }')
    expect(styleSource).toContain('.agents-run-inspector-toggle,\n  railgrid-addon-agents .agents-run-inspector-details-summary { min-height: 44px; }')
  })
})

describe('RunRepositoryResult state, accessibility, and async race protection', () => {
  it('includes accessibility regions, CopyValue scoping, and styled PR links', () => {
    expect(runRepositoryResultSource).toContain(':scope="run.metadata.name"')
    expect(runRepositoryResultSource).toContain('role="region" :aria-label="`Preview of ${preview.name}`"')
    expect(runRepositoryResultSource).toContain('role="region" tabindex="0" :aria-label="`${preview.name} preview text`"')
    expect(runRepositoryResultSource).toContain('color: var(--color-accent);')
    expect(runRepositoryResultSource).toContain('minmax(min(100%, 210px), 1fr)')
  })

  it('discards stale artifact preview/error results and clears busy when switching runs mid-fetch', async () => {
    let resolveRunA!: (bytes: Uint8Array) => void
    const runAFetch = new Promise<Uint8Array>(resolve => { resolveRunA = resolve })
    const runArtifact = vi.fn((runName: string) => {
      if (runName === 'run-a') return runAFetch
      return Promise.resolve(new TextEncoder().encode('run-b-content'))
    })

    const state = setupRepoResult({
      metadata: { name: 'run-a' },
      spec: { repository: { repositoryRef: 'repo', baseCommit: 'aaaa11112222' } },
      status: {
        artifacts: [{ name: 'diff.txt', mediaType: 'text/plain', size: 12, digest: 'abc' }],
      },
    }, { runArtifact })

    state.provenanceOpen.value = true
    const pendingShow = state.show('diff.txt')
    expect(state.busy.value).toBe('diff.txt')

    // Switch to run-b while run-a's artifact request is still in flight
    state.props.run = {
      metadata: { name: 'run-b' },
      spec: { repository: { repositoryRef: 'repo', baseCommit: 'bbbb11112222' } },
      status: { artifacts: [] },
    }
    await nextTick()

    expect(state.provenanceOpen.value).toBe(false)
    expect(state.busy.value).toBe('')
    expect(state.preview.value).toBeNull()
    expect(state.listError.value).toBe('')

    // Resolve the stale run-a request — it must NOT leak into run-b
    resolveRunA(new TextEncoder().encode('run-a-secret-diff'))
    await pendingShow
    expect(state.preview.value).toBeNull()
    expect(state.failure.value).toBe('')
    expect(state.busy.value).toBe('')
  })

  it('does not trigger a download after unmount and revokes blob URLs even when link.click throws', async () => {
    let resolveDownload!: (bytes: Uint8Array) => void
    const state = setupRepoResult({
      metadata: { name: 'run-a' },
      spec: { repository: { repositoryRef: 'repo', baseCommit: 'aaaa11112222' } },
      status: {
        artifacts: [{ name: 'report.txt', mediaType: 'text/plain', size: 4, digest: 'abc' }],
      },
    }, {
      runArtifact: vi.fn(() => new Promise(resolve => { resolveDownload = resolve })),
    })

    const click = vi.fn(() => { throw new Error('blocked') })
    const createObjectURL = vi.fn(() => 'blob:mock-1')
    const revokeObjectURL = vi.fn()
    vi.stubGlobal('URL', { createObjectURL, revokeObjectURL })
    vi.stubGlobal('document', { createElement: () => ({ click, href: '', download: '', rel: '' }) })

    try {
      // Unmount while download fetch is in flight
      const p1 = state.download('report.txt')
      state.unmount()
      resolveDownload(new TextEncoder().encode('data'))
      await p1
      expect(click).not.toHaveBeenCalled()

      // Fresh mount where link.click throws — object URL must still be scheduled for revocation
      vi.useFakeTimers()
      const state2 = setupRepoResult({
        metadata: { name: 'run-b' },
        spec: { repository: { repositoryRef: 'repo', baseCommit: 'bbbb11112222' } },
        status: {
          artifacts: [{ name: 'report.txt', mediaType: 'text/plain', size: 4, digest: 'abc' }],
        },
      }, {
        runArtifact: vi.fn(async () => new TextEncoder().encode('data')),
      })

      await expect(state2.download('report.txt')).rejects.toThrow('blocked')
      expect(createObjectURL).toHaveBeenCalledTimes(1)
      vi.advanceTimersByTime(1000)
      expect(revokeObjectURL).toHaveBeenCalledWith('blob:mock-1')
    } finally {
      vi.useRealTimers()
      vi.unstubAllGlobals()
    }
  })
})

describe('CopyValue displayValue and clipboard fallback', () => {
  it('falls back to full value when displayValue is blank or clipboard copy fails', async () => {
    const fsSpec = ['node', 'fs'].join(':')
    const { readFileSync } = await import(/* @vite-ignore */ fsSpec) as { readFileSync: (p: URL, enc: string) => string }
    const copyValueSource = readFileSync(new URL('../../../../../../portal/src/portalkit/CopyValue.vue', import.meta.url), 'utf8')
    const copyScript = copyValueSource.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
    const compiledCopy = ts.transpileModule(
      copyScript.replace(/^import .*$/gm, ''),
      { compilerOptions: { target: ts.ScriptTarget.ES2020 } },
    ).outputText

    const errors = ref<Record<string, string>>({})
    const props = reactive({
      value: '2d4cf6b9832af9420b271af02e13e951c17cba85',
      displayValue: '   ' as string | undefined,
      label: 'Copy commit SHA',
    })

    const state = new Function(
      'computed', 'ref', 'defineProps', 'defineExpose', 'useClipboardFeedback',
      `${compiledCopy}
      return { copyError, shownDisplay }`,
    )(
      computed,
      ref,
      () => props,
      () => {},
      () => ({ copy: vi.fn(), copiedField: ref(null), pendingField: ref(null), errors }),
    )

    expect(state.shownDisplay.value).toBe('')
    props.displayValue = '2d4cf6b9'
    expect(state.shownDisplay.value).toBe('2d4cf6b9')
    expect(copyValueSource).toContain('{{ copyError || !shownDisplay ? value : shownDisplay }}')
    expect(copyValueSource).toContain(':title="!copyError && shownDisplay && shownDisplay !== value ? value : undefined"')
  })
})
