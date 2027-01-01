import assert from 'node:assert/strict'
import test from 'node:test'
import {
  PROJECT_FILE_MAX_BYTES,
  PROJECT_TEXT_FILE_MAX_BYTES,
  PROJECT_UPLOAD_MAX_BYTES_PER_BATCH,
  PROJECT_UPLOAD_MAX_FILES_PER_BATCH,
  chunkProjectUploadFiles,
  deriveDisplayNameFromSource,
  encodeProjectUploadFile,
  formatOversizedUploadError,
  formatUploadByteSize,
  normalizeRelativeUploadPath,
  parseGitHubRepoInput,
  prepareProjectUploadFiles,
  shouldIgnoreUploadPath,
  validatePreparedProjectUpload,
} from './projectUpload.ts'

test('parseGitHubRepoInput accepts owner/repo, GitHub URLs, and monorepo tree URLs and rejects invalid values', () => {
  assert.deepEqual(parseGitHubRepoInput('acme/billing-ui'), {
    owner: 'acme',
    repo: 'billing-ui',
    fullName: 'acme/billing-ui',
  })
  assert.deepEqual(parseGitHubRepoInput('https://github.com/acme/billing-ui.git/'), {
    owner: 'acme',
    repo: 'billing-ui',
    fullName: 'acme/billing-ui',
  })
  assert.deepEqual(parseGitHubRepoInput('git@github.com:acme/ops_portal.git'), {
    owner: 'acme',
    repo: 'ops_portal',
    fullName: 'acme/ops_portal',
  })
  assert.deepEqual(parseGitHubRepoInput('https://github.com/acme/monorepo/tree/main/apps/web'), {
    owner: 'acme',
    repo: 'monorepo',
    fullName: 'acme/monorepo',
    branch: 'main',
    path: 'apps/web',
  })
  assert.deepEqual(parseGitHubRepoInput('acme/monorepo/tree/release-1/services/api/'), {
    owner: 'acme',
    repo: 'monorepo',
    fullName: 'acme/monorepo',
    branch: 'release-1',
    path: 'services/api',
  })
  assert.deepEqual(parseGitHubRepoInput('https://github.com/acme/monorepo/tree/dev'), {
    owner: 'acme',
    repo: 'monorepo',
    fullName: 'acme/monorepo',
    branch: 'dev',
  })
  assert.equal(parseGitHubRepoInput('only-one-segment'), null)
  assert.equal(parseGitHubRepoInput('a/b/c'), null)
  assert.equal(parseGitHubRepoInput('acme/monorepo/blob/main/README.md'), null)
  assert.equal(parseGitHubRepoInput('acme/monorepo/tree/main/../secret'), null)
  assert.equal(parseGitHubRepoInput('acme/..'), null)
  assert.equal(parseGitHubRepoInput('./repo'), null)
  assert.equal(parseGitHubRepoInput(''), null)
})

test('deriveDisplayNameFromSource humanizes slugs and acronyms', () => {
  assert.equal(deriveDisplayNameFromSource('acme/billing-ui'), 'Billing UI')
  assert.equal(deriveDisplayNameFromSource('invoice_importer/'), 'Invoice Importer')
  assert.equal(deriveDisplayNameFromSource('partner-api.git'), 'Partner API')
  assert.equal(deriveDisplayNameFromSource(''), '')
})

test('normalizeRelativeUploadPath and shouldIgnoreUploadPath filter unsafe and ignored entries', () => {
  assert.equal(normalizeRelativeUploadPath('./src\\App.tsx'), 'src/App.tsx')
  assert.equal(normalizeRelativeUploadPath('/package.json'), 'package.json')
  assert.equal(normalizeRelativeUploadPath('../secret'), '')
  assert.equal(normalizeRelativeUploadPath('src/'), '')

  assert.equal(shouldIgnoreUploadPath('.git/config'), true)
  assert.equal(shouldIgnoreUploadPath('.GIT/config'), true)
  assert.equal(shouldIgnoreUploadPath('sub/.Git/HEAD'), true)
  assert.equal(shouldIgnoreUploadPath('.assistant-snapshots/meta.json'), true)
  assert.equal(shouldIgnoreUploadPath('.workspace-write-12345/tmp.txt'), true)
  assert.equal(shouldIgnoreUploadPath('web/node_modules/vue/index.js'), true)
  assert.equal(shouldIgnoreUploadPath('dist/main.js'), true)
  assert.equal(shouldIgnoreUploadPath('.DS_Store'), true)
  assert.equal(shouldIgnoreUploadPath('src/components/Button.vue'), false)
})

test('prepareProjectUploadFiles strips single root dir, filters ignored files, deduplicates, and flags oversized files', () => {
  const mkFile = (name, size = 10) => {
    const blob = new File(['x'.repeat(Math.min(size, 10))], name)
    Object.defineProperty(blob, 'size', { value: size })
    return blob
  }
  const result = prepareProjectUploadFiles([
    { file: mkFile('package.json', 100), relativePath: 'invoice-importer/package.json' },
    { file: mkFile('App.tsx', 200), relativePath: 'invoice-importer/src/App.tsx' },
    { file: mkFile('App.tsx', 200), relativePath: 'invoice-importer/src/App.tsx' },
    { file: mkFile('index.js', 50), relativePath: 'invoice-importer/node_modules/pkg/index.js' },
    { file: mkFile('HEAD', 16), relativePath: 'invoice-importer/.git/HEAD' },
    { file: mkFile('.DS_Store', 12), relativePath: 'invoice-importer/.DS_Store' },
    { file: mkFile('huge.bin', PROJECT_FILE_MAX_BYTES + 1), relativePath: 'invoice-importer/data/huge.bin' },
  ], { stripSingleRootDir: true })

  assert.equal(result.rootFolderName, 'invoice-importer')
  assert.deepEqual(result.files.map(f => f.path), ['package.json', 'src/App.tsx'])
  assert.equal(result.skippedIgnored, 3)
  assert.deepEqual(result.skippedIgnoredGroups, ['.DS_Store', '.git/', 'node_modules/'])
  assert.deepEqual(result.oversized, [{
    path: 'data/huge.bin',
    size: PROJECT_FILE_MAX_BYTES + 1,
    limit: PROJECT_FILE_MAX_BYTES,
    kind: 'binary',
  }])
  assert.equal(result.totalBytes, 300)
  assert.equal(result.batchCount, 1)
})

test('chunkProjectUploadFiles respects both file count and byte limits', () => {
  const many = Array.from({ length: PROJECT_UPLOAD_MAX_FILES_PER_BATCH + 25 }, (_, i) => ({
    path: `file-${i}.ts`,
    file: new File(['a'], `file-${i}.ts`),
    size: 100,
  }))
  const byCount = chunkProjectUploadFiles(many)
  assert.equal(byCount.length, 2)
  assert.equal(byCount[0].length, PROJECT_UPLOAD_MAX_FILES_PER_BATCH)
  assert.equal(byCount[1].length, 25)

  const big = Array.from({ length: 3 }, (_, i) => ({
    path: `asset-${i}.bin`,
    file: new File(['a'], `asset-${i}.bin`),
    size: Math.floor(PROJECT_UPLOAD_MAX_BYTES_PER_BATCH * 0.45),
  }))
  const byBytes = chunkProjectUploadFiles(big)
  assert.equal(byBytes.length, 2)
  assert.equal(byBytes[0].length, 2)
  assert.equal(byBytes[1].length, 1)
})

test('encodeProjectUploadFile sends UTF-8 as text and binary as base64', async () => {
  const textEntry = { path: 'src/index.ts', file: new File(['export const ok = true\n'], 'index.ts'), size: 23 }
  const encodedText = await encodeProjectUploadFile(textEntry)
  assert.deepEqual(encodedText, { name: 'src/index.ts', content: 'export const ok = true\n' })

  const binBytes = new Uint8Array([0, 1, 2, 255])
  const binEntry = { path: 'logo.bin', file: new File([binBytes], 'logo.bin'), size: 4 }
  const encodedBin = await encodeProjectUploadFile(binEntry)
  assert.equal(encodedBin.name, 'logo.bin')
  assert.equal(encodedBin.encoding, 'base64')
  assert.equal(encodedBin.content, btoa(String.fromCharCode(...binBytes)))
})

test('formatUploadByteSize formats binary units concisely', () => {
  assert.equal(formatUploadByteSize(512), '512 B')
  assert.equal(formatUploadByteSize(2048), '2 KiB')
  assert.equal(formatUploadByteSize(2.1 * 1024 * 1024), '2.1 MiB')
})

test('validatePreparedProjectUpload enforces 2 MiB text limit while allowing 300 KiB text and binary files up to 25 MiB', async () => {
  const mediumTextSize = 300 * 1024
  const bigTextSize = PROJECT_TEXT_FILE_MAX_BYTES + 128 * 1024
  const mediumText = new File(['t'.repeat(mediumTextSize)], 'templates.json', { type: 'application/json' })
  const bigText = new File(['a'.repeat(bigTextSize)], 'package-lock.json', { type: 'application/json' })
  const bigBinBytes = new Uint8Array(bigTextSize)
  bigBinBytes[0] = 0
  bigBinBytes[1] = 255
  const bigBin = new File([bigBinBytes], 'bundle.wasm', { type: 'application/wasm' })
  const smallText = new File(['export const ok = true\n'], 'index.ts', { type: 'text/typescript' })

  const prepared = prepareProjectUploadFiles([
    { file: mediumText, relativePath: 'evaluation-2026-09-13/templates.json' },
    { file: bigText, relativePath: 'package-lock.json' },
    { file: bigBin, relativePath: 'bundle.wasm' },
    { file: smallText, relativePath: 'index.ts' },
  ])
  const validated = await validatePreparedProjectUpload(prepared)
  assert.deepEqual(validated.files.map(f => f.path), ['evaluation-2026-09-13/templates.json', 'bundle.wasm', 'index.ts'])
  assert.deepEqual(validated.oversized, [{
    path: 'package-lock.json',
    size: bigTextSize,
    limit: PROJECT_TEXT_FILE_MAX_BYTES,
    kind: 'text',
  }])
  assert.equal(validated.totalBytes, mediumTextSize + bigTextSize + smallText.size)
  assert.equal(validated.batchCount, 1)

  assert.equal(
    formatOversizedUploadError(validated.oversized),
    'Text files must be 2 MiB or smaller: package-lock.json (2.1 MiB).',
  )
  assert.equal(
    formatOversizedUploadError([{ path: 'big.bin', size: PROJECT_FILE_MAX_BYTES + 1, limit: PROJECT_FILE_MAX_BYTES, kind: 'binary' }]),
    'Files must be 25 MiB or smaller: big.bin (25 MiB).',
  )
  assert.equal(
    formatOversizedUploadError([
      { path: 'package-lock.json', size: bigTextSize, limit: PROJECT_TEXT_FILE_MAX_BYTES, kind: 'text' },
      { path: 'big.bin', size: PROJECT_FILE_MAX_BYTES + 1, limit: PROJECT_FILE_MAX_BYTES, kind: 'binary' },
      { path: 'extra.txt', size: bigTextSize, limit: PROJECT_TEXT_FILE_MAX_BYTES, kind: 'text' },
    ]),
    'Some files exceed upload limits (2 MiB for text, 25 MiB for binary): package-lock.json (2.1 MiB), big.bin (25 MiB) and 1 more.',
  )
})
