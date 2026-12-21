// Connecting an edge's agent: the credential it runs with, and the command
// that starts it.

import type { EdgeKind, EdgesContext } from './types'

// MASKED stands for the agent credential wherever a command is shown: it is
// a credential, and only the copy carries it.
export const MASKED = '••••••••••••'

// INSTALLER installs the railgrid CLI and the edge agent, railgrid-agent
// (install.sh at the repository root, published with every release).
export const INSTALLER = 'https://downloads.railgrid.ai/install.sh'

// agentCommand connects a Linux server, a Mac, or a Windows host: install
// railgrid-agent (at the add-on's own release when it is one), then start it.
// The credential says where kcp is and which edge the agent is. On Linux/Mac
// the agent is started by the path the installer puts it at: ~/.local/bin is
// often not on PATH (never on a fresh Mac), and the command is pasted right
// after the install.
export function agentCommand(credential: string, release: string, kind?: EdgeKind): string {
  if (kind === 'windows') {
    const version = release ? `/${release}` : '/latest/download'
    const base = release
      ? `https://downloads.railgrid.ai/cli/railgrid${version}`
      : `https://github.com/railgrid/railgrid/releases${version}`
    return [
      `$archive = "$env:TEMP\\railgrid-agent.zip"`,
      `$dest = "$env:LOCALAPPDATA\\railgrid\\bin"`,
      `New-Item -ItemType Directory -Force -Path $dest | Out-Null`,
      `Invoke-WebRequest -Uri "${base}/railgrid-agent_Windows_x86_64.zip" -OutFile $archive`,
      `Expand-Archive -Path $archive -DestinationPath $dest -Force`,
      `& "$dest\\railgrid-agent.exe" --credential ${credential}`,
    ].join('\n')
  }
  const pin = release ? `RAILGRID_VERSION=${release} ` : ''
  return [
    `curl -fsSL ${INSTALLER} | ${pin}sh`,
    `~/.local/bin/railgrid-agent --credential ${credential}`,
  ].join('\n')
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
