// Connecting an edge's agent: the credential it runs with, and the command
// that starts it.

import type { EdgesContext } from './types'

// MASKED stands for the agent credential wherever a command is shown: it is
// a credential, and only the copy carries it.
export const MASKED = '••••••••••••'

// agentCommand is the command that starts an edge's agent on the edge. The
// credential says where kcp is and which edge the agent is.
export function agentCommand(credential: string): string {
  return `railgrid-agent --credential ${credential}`
}

// agentCredential asks kcp for what an edge's agent runs with: the edge's
// agent-credential verb, answered by the add-on as the signed-in user is
// allowed. null means the edge's identity is not ready yet; ask again.
export async function agentCredential(ctx: EdgesContext, resource: string, name: string): Promise<AgentCredential | null> {
  const response = await ctx.fetch(`/clusters/${encodeURIComponent(ctx.cluster)}/${verbPath(resource, name, 'agent-credential')}`)
  if (response.status === 503 || response.status === 404) return null
  if (!response.ok) throw new Error(`Reading the agent credential failed (HTTP ${response.status}).`)
  const body = (await response.json()) as { credential?: string; release?: string }
  return body.credential ? { credential: body.credential, release: body.release || '' } : null
}

// AGENT_DOWNLOADS is where releases attach the agent binaries, one per
// `uname -s`-`uname -m` (railgrid-agent-Linux-x86_64, -Darwin-arm64, ...).
export const AGENT_DOWNLOADS = 'https://github.com/railgrid/railgrid/releases'

// downloadCommand fetches the agent binary of the add-on's release (with
// none, the latest) for the machine it runs on into /usr/local/bin.
export function downloadCommand(release: string): string {
  const base = release ? `${AGENT_DOWNLOADS}/download/${release}` : `${AGENT_DOWNLOADS}/latest/download`
  return [
    'sudo mkdir -p /usr/local/bin && \\',
    `sudo curl -fsSLo /usr/local/bin/railgrid-agent ${base}/railgrid-agent-$(uname -s)-$(uname -m) && \\`,
    'sudo chmod +x /usr/local/bin/railgrid-agent',
  ].join('\n')
}

// installCommand keeps a server's or a Mac's agent running as a service: a
// systemd system unit on Linux (hence sudo), the user's own launchd job on a
// Mac (never sudo: the agent's harnesses run as the user it runs as).
export function installCommand(credential: string, mac: boolean): string {
  return `${mac ? '' : 'sudo '}railgrid-agent install --credential ${credential}`
}

// AGENT_CHART is the edge agent's Helm chart (deploy/charts/railgrid-edge-agent),
// published with every release under the release's version.
export const AGENT_CHART = 'oci://ghcr.io/railgrid/charts/railgrid-edge-agent'

// AgentCredential is the agent-credential verb's answer: the credential, and
// the release the add-on is, empty when it is no release.
export interface AgentCredential {
  credential: string
  release: string
}

// helmCommand installs a Kubernetes edge's agent into the cluster it connects:
// it runs there and serves that cluster as its own ServiceAccount. The chart
// is the add-on's own release (a chart's version is the tag without its "v");
// with none, helm installs the latest stable chart.
export function helmCommand(credential: string, release: string): string {
  const version = release.replace(/^v/, '')
  return [
    `helm upgrade --install railgrid-edge-agent ${AGENT_CHART} \\`,
    ...(version ? [`  --version ${version} \\`] : []),
    '  --namespace railgrid-edge-agent --create-namespace \\',
    `  --set-string credential=${credential}`,
  ].join('\n')
}

// verbPath is a verb of an edge, below the workspace's cluster: what the
// console's terminal and kubeconfig are pointed at.
export function verbPath(resource: string, name: string, verb: string): string {
  return `apis/edges.railgrid.ai/v1alpha1/${resource}/${encodeURIComponent(name)}/${verb}`
}
