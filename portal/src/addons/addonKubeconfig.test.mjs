import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'

const source = await readFile(path.join(path.resolve(new URL('.', import.meta.url).pathname), 'addonKubeconfig.ts'), 'utf8')
const { outputText } = ts.transpileModule(source.replace(/^import .*$/gm, ''), {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
})
const mod = { exports: {} }
new Function('module', 'exports', 'KUBECONFIG_TOKEN_PLACEHOLDER', outputText)(mod, mod.exports, 'REPLACE_WITH_YOUR_TOKEN')
const { pointKubeconfigAt, withToken, workspaceSubPath } = mod.exports

// What the hub writes for a workspace (pkg/util/kubeconfig).
const workspace = `apiVersion: v1
clusters:
- cluster:
    insecure-skip-tls-verify: true
    server: https://kcp.example/clusters/2r4g6075o2pp5mr3
  name: team
contexts:
- context:
    cluster: team
    user: team
  name: team
current-context: team
kind: Config
users:
- name: team
  user:
    token: REPLACE_WITH_YOUR_TOKEN
`
const edge = 'apis/edges.railgrid.ai/v1alpha1/kubernetesclusters/prod/k8s'

test('the kubeconfig is the workspace\'s, pointed at the path and named for it', () => {
  const out = pointKubeconfigAt(workspace, '2r4g6075o2pp5mr3', edge, 'prod')
  assert.match(out, new RegExp(`^    server: https://kcp.example/clusters/2r4g6075o2pp5mr3/${edge}$`, 'm'))
  assert.match(out, /^current-context: prod$/m)
  assert.equal(out.match(/^\s*(?:- )?(?:name|cluster|user): prod$/gm).length, 5)
  assert.doesNotMatch(out, /: team$/m)
  // How it signs in is untouched.
  assert.match(out, /token: REPLACE_WITH_YOUR_TOKEN/)
  assert.match(withToken(out, 'a"b'), /token: "a\\"b"/)
})

test('a kubeconfig for another cluster is not rewritten', () => {
  assert.equal(pointKubeconfigAt(workspace, 'othercluster', edge, 'prod'), null)
  assert.equal(pointKubeconfigAt(workspace, '2r4g6075o2pp5mr', edge, 'prod'), null)
})

test('an add-on names a path below the workspace, and only that', () => {
  assert.equal(workspaceSubPath(edge), edge)
  assert.equal(workspaceSubPath('api/v1/namespaces'), 'api/v1/namespaces')
  for (const bad of ['', 'apis', '/apis/x', 'apis/../../root', 'apis//x', 'apis/x/', 'clusters/other/apis/x', 'apis/x?y=1', 'apis/x%2F..', 'apis/x y', 'https://elsewhere/apis/x']) {
    assert.equal(workspaceSubPath(bad), null, bad)
  }
})
