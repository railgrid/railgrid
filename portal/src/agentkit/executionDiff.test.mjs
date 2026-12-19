import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const here = path.resolve(new URL('.', import.meta.url).pathname)

async function loadTS(file) {
  const source = await readFile(path.join(here, file), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const mod = { exports: {} }
  new Function('module', 'exports', 'require', outputText)(mod, mod.exports, name => {
    throw new Error(`unexpected import ${name}`)
  })
  return mod.exports
}

const activity = await loadTS('activity.ts')

test('isUnifiedDiff detects standard unified diffs and rejects prose lookalikes', () => {
  assert.equal(activity.isUnifiedDiff('--- a/x.ts\n+++ b/x.ts\n@@ -1,1 +1,1 @@\n-old\n+new'), true)
  assert.equal(activity.isUnifiedDiff('--- /dev/null\n+++ b/new.ts\n@@ -0,0 +1,1 @@\n+hello'), true)
  assert.equal(activity.isUnifiedDiff('diff --git a/x.ts b/x.ts\nindex 1..2 100644'), true)
  assert.equal(activity.isUnifiedDiff('diff --git a/old.ts b/new.ts\nsimilarity index 100%\nrename from old.ts\nrename to new.ts'), true)
  assert.equal(activity.isUnifiedDiff('diff --git a/s.sh b/s.sh\nold mode 100644\nnew mode 100755'), true)

  assert.equal(activity.isUnifiedDiff(''), false)
  assert.equal(activity.isUnifiedDiff('---\n- bullet one\n- bullet two\n+++ heading'), false)
  assert.equal(activity.isUnifiedDiff('--- a/x.ts\n+++ b/x.ts\nno hunk header here'), false)
  assert.equal(activity.isUnifiedDiff('docs mention diff --git a/foo b/foo inline\nother line'), false)
  assert.equal(activity.isUnifiedDiff('diff --git a/x b/x\nunrelated prose\nindex 0 out of bounds'), false)
  assert.equal(activity.isUnifiedDiff('--- a/x.ts\n+++ b/x.ts\nprose\n@@ -1,1 +1,1 @@'), false)
  assert.equal(activity.isUnifiedDiff('--- a/x.ts\nseparator\n+++ b/x.ts\n@@ -1,1 +1,1 @@'), false)
  assert.equal(activity.isUnifiedDiff('--- a/x.ts\n+++ b/x.ts\n@@ not a hunk @@'), false)
})

test('diffLineKind and classifyDiffLines handle headers and hunk bodies accurately', () => {
  assert.equal(activity.diffLineKind('diff --git a/f b/f'), 'file')
  assert.equal(activity.diffLineKind('--- a/f'), 'file')
  assert.equal(activity.diffLineKind('+++ b/f'), 'file')
  assert.equal(activity.diffLineKind('@@ -1,3 +1,4 @@'), 'hunk')
  assert.equal(activity.diffLineKind('+added'), 'add')
  assert.equal(activity.diffLineKind('-removed'), 'del')
  assert.equal(activity.diffLineKind(' unchanged'), 'context')

  const classified = activity.classifyDiffLines('--- a/query.sql\n+++ b/query.sql\n@@ -1,2 +1,2 @@\n--- old comment\n+++ new note\n select 1')
  assert.deepEqual(classified.map(l => l.kind), ['file', 'file', 'hunk', 'del', 'add', 'context'])

  const multiFile = activity.classifyDiffLines('- preamble bullet\n--- a/f1\n+++ b/f1\n@@ -1,1 +1,1 @@\n-a\n+b\n--- a/f2\n+++ b/f2\n@@ -1,1 +1,1 @@\n-c\n+d')
  assert.deepEqual(multiFile.map(l => l.kind), ['context', 'file', 'file', 'hunk', 'del', 'add', 'file', 'file', 'hunk', 'del', 'add'])

  const sqlMultiHunk = activity.classifyDiffLines('--- a/query.sql\n+++ b/query.sql\n@@ -1,1 +1,1 @@\n--- old comment\n+++ new comment\n@@ -10,1 +10,1 @@\n-select 1\n+select 2')
  assert.deepEqual(sqlMultiHunk.map(l => l.kind), ['file', 'file', 'hunk', 'del', 'add', 'hunk', 'del', 'add'])
})

test('AIExecutionDetails wires safe per-line diff highlighting without v-html', async () => {
  const vue = await readFile(path.join(here, 'AIExecutionDetails.vue'), 'utf8')
  const css = await readFile(path.join(here, 'activity.css'), 'utf8')
  assert.match(vue, /isUnifiedDiff\(fullOutput\.value\)/)
  assert.match(vue, /classifyDiffLines\(source\)/)
  assert.match(vue, /MAX_HIGHLIGHTED_DIFF_LINES/)
  assert.match(vue, /k-ai-diff-lines/)
  assert.match(vue, /k-ai-execution-details__output--diff/)
  assert.match(vue, /k-ai-diff-line--/)
  assert.doesNotMatch(vue, /v-html/)
  assert.match(css, /\.k-ai-diff-line--add/)
  assert.match(css, /\.k-ai-diff-line--del/)
  assert.match(css, /\.k-ai-diff-lines/)
})
