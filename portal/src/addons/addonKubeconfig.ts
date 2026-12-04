// A kubeconfig for something an add-on serves below a workspace: a
// Kubernetes API that is a verb on one of the add-on's objects (an edge's
// cluster, reached through its tunnel).
//
// It is the workspace's own kubeconfig, which the hub writes, with the server
// moved down to that path. So it signs in exactly as the workspace's does,
// and kcp decides on every request whether its holder may use the verb.

import { KUBECONFIG_TOKEN_PLACEHOLDER } from '../lib/tenancyApi'

// subPath is a path below a workspace's cluster as an add-on may name it:
// relative, plain segments only. It returns the cleaned path, or null.
export function workspaceSubPath(path: string): string | null {
  const segments = path.split('/')
  if (segments.length < 2 || (segments[0] !== 'apis' && segments[0] !== 'api')) return null
  for (const segment of segments) {
    if (!segment || segment === '.' || segment === '..' || !/^[A-Za-z0-9._~-]+$/.test(segment)) return null
  }
  return segments.join('/')
}

// pointKubeconfigAt moves the server of a workspace's kubeconfig down to
// subPath, and names its cluster, user and context `name` so it merges into
// a kubeconfig that also holds the workspace's. It returns null when the
// kubeconfig is not one for `cluster`.
export function pointKubeconfigAt(kubeconfig: string, cluster: string, subPath: string, name: string): string | null {
  const server = new RegExp(`^(\\s*server:\\s*)(\\S*/clusters/${cluster.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')})\\s*$`, 'm')
  if (!server.test(kubeconfig)) return null
  let out = kubeconfig.replace(server, (_line, key: string, url: string) => `${key}${url}/${subPath}`)
  // The hub names the cluster, the user and the context alike, after the
  // workspace; that name is the current context.
  const current = /^current-context:\s*(\S+)\s*$/m.exec(out)?.[1]
  if (current) {
    const quoted = current.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
    out = out.replace(new RegExp(`^(\\s*(?:-\\s+)?(?:name|cluster|user|current-context):\\s*)${quoted}\\s*$`, 'gm'), `$1${name}`)
  }
  return out
}

// withToken puts the caller's own token where the hub left a placeholder: a
// deployment without an identity provider has nothing else to sign in with.
export function withToken(kubeconfig: string, token: string): string {
  return kubeconfig.split(KUBECONFIG_TOKEN_PLACEHOLDER).join(JSON.stringify(token))
}
