// What this add-on is, for its pages: the API they read and write, and the
// name its custom element is defined under. Renaming the add-on changes this
// file (and the Go side: apis/v1alpha1, main.go).
import type { KubeObject, KubeResourceRef } from '@portal/portalkit/kube'

// The add-on's API: apis/v1alpha1/groupversion_info.go's GroupName and
// Version.
export const GROUP = 'oncall.railgrid.ai'
export const VERSION = 'v1alpha1'

// rotas is the Rota kind's resource: the plural of +kubebuilder:resource:path
// in apis/v1alpha1/types_rota.go.
export const rotas: KubeResourceRef = { group: GROUP, version: VERSION, resource: 'rotas' }

// The backend endpoints (backend.go): workspace resources of the add-on's
// API, which kcp forwards to the add-on. They are not kinds: there is nothing
// to list or watch, only what the add-on answers.
export const shiftsEndpoint: KubeResourceRef = { group: GROUP, version: VERSION, resource: 'shifts' }
export const onCallEndpoint: KubeResourceRef = { group: GROUP, version: VERSION, resource: 'on-call' }

// BUILD_NAME is the element's name when the console does not say which name
// to define: <railgrid-addon-oncall>.
export const BUILD_NAME = 'oncall'

// elementTag is the custom element the console waits for after it loads
// main.js. The console names it on the <script> element, in its
// data-railgrid-element attribute (@portal/addons/addonScript.ts): an
// organization's add-on gets its name from the hub and a new one for every
// build, neither of which the bundle can know when it is built. currentScript
// is only set while the script first runs: call this at the top level of
// main.ts, never later.
export function elementTag(script: Pick<Element, 'getAttribute'> | null | undefined): string {
  const tag = script?.getAttribute('data-railgrid-element')?.trim()
  return tag || `railgrid-addon-${BUILD_NAME}`
}

// Rota is apis/v1alpha1.Rota on the wire: the rota, an object in kcp.
export interface Rota extends KubeObject {
  spec?: { members?: Array<{ name: string }>; start?: string; shiftHours?: number; weeks?: number }
  status?: {
    observedGeneration?: number
    members?: number
    shifts?: number
    until?: string
    conditions?: Condition[]
  }
}

export interface Condition {
  type: string
  status: string
  reason?: string
  message?: string
  lastTransitionTime?: string
}

// Shift is one person's turn on one Rota: a row of the add-on's database,
// which the reconciler plans and the endpoints read.
export interface Shift {
  rota: string
  person: string
  start: string
  end: string
}

// rotaStatus is what a list shows of a Rota: Ready once its shifts are
// planned for its current spec, Pending until then, Failed when the add-on
// could not plan them.
export function rotaStatus(rota: Rota): 'Ready' | 'Pending' | 'Failed' | 'Deleting' {
  if (rota.metadata.deletionTimestamp) return 'Deleting'
  const ready = rota.status?.conditions?.find(c => c.type === 'Ready')
  const current = (rota.status?.observedGeneration ?? 0) >= (rota.metadata.generation ?? 0)
  if (ready?.status === 'True' && current) return 'Ready'
  return ready?.status === 'False' ? 'Failed' : 'Pending'
}

// newRota is the object the create page sends.
export function newRota(name: string, members: string[], start: Date, shiftHours: number, weeks: number): Rota {
  return {
    apiVersion: `${GROUP}/${VERSION}`,
    kind: 'Rota',
    metadata: { name },
    spec: { members: members.map(m => ({ name: m })), start: start.toISOString().replace(/\.\d{3}Z$/, 'Z'), shiftHours, weeks },
  }
}

// parseMembers reads the members a person typed, one per comma or line.
export function parseMembers(text: string): string[] {
  return [...new Set(text.split(/[\n,]/).map(m => m.trim()).filter(Boolean))]
}

// NAME_PATTERN is a Kubernetes object name (a DNS subdomain, kept to one
// label here so it also reads well in a URL).
export const NAME_PATTERN = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/
