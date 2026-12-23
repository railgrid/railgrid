import assert from 'node:assert/strict'
import test from 'node:test'
import {
  PROJECT_FILE_MAX_BYTES,
  PROJECT_UPLOAD_MAX_BYTES_PER_BATCH,
  PROJECT_UPLOAD_MAX_FILES_PER_BATCH,
  chunkProjectUploadFiles,
  deriveDisplayNameFromSource,
  encodeProjectUploadFile,
  formatUploadByteSize,
  normalizeRelativeUploadPath,
  parseGitHubRepoInput,
  prepareProjectUploadFiles,
  shouldIgnoreUploadPath,
} from './projectUpload.ts'

test('parseGitHubRepoInput accepts owner/repo and GitHub URLs and rejects invalid values', () => {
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
  assert.equal(parseGitHubRepoInput('only-one-segment'), null)
  assert.equal(parseGitHubRepoInput('a/b/c'), null)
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
  assert.deepEqual(result.oversized, [{ path: 'data/huge.bin', size: PROJECT_FILE_MAX_BYTES + 1 }])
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
