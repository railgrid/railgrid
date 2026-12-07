// What this add-on is, for its pages: the API they read and write, and the
// name its custom element is defined under. Renaming the add-on changes this
// file (and the Go side: apis/v1alpha1, main.go).

import type { KubeObject, KubeResourceRef } from '@portal/portalkit/kube'

// The add-on's API: apis/v1alpha1/groupversion_info.go's GroupName and
// Version.
export const GROUP = 'quickstart.railgrid.ai'
export const VERSION = 'v1alpha1'

// greetings is the Greeting kind's resource: the plural of
// +kubebuilder:resource:path in apis/v1alpha1/types_greeting.go.
export const greetings: KubeResourceRef = { group: GROUP, version: VERSION, resource: 'greetings' }

// BUILD_NAME is the element's name when the console does not say which name
// to define: <railgrid-addon-quickstart>, the name a console before
// data-railgrid-element loads a core add-on's bundle under.
export const BUILD_NAME = 'quickstart'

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

// Greeting is apis/v1alpha1.Greeting on the wire.
export interface Greeting extends KubeObject {
  spec?: { name?: string }
  status?: {
    message?: string
    observedGeneration?: number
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

// greetingStatus is what a list shows of a Greeting: Ready once the add-on
// wrote its message for the current spec, Pending until then.
export function greetingStatus(greeting: Greeting): 'Ready' | 'Pending' | 'Deleting' {
  if (greeting.metadata.deletionTimestamp) return 'Deleting'
  const ready = greeting.status?.conditions?.find(c => c.type === 'Ready')
  const current = (greeting.status?.observedGeneration ?? 0) >= (greeting.metadata.generation ?? 0)
  return ready?.status === 'True' && current ? 'Ready' : 'Pending'
}

// newGreeting is the object the create page sends.
export function newGreeting(name: string, who: string): Greeting {
  return {
    apiVersion: `${GROUP}/${VERSION}`,
    kind: 'Greeting',
    metadata: { name },
    spec: { name: who },
  }
}

// NAME_PATTERN is a Kubernetes object name (a DNS subdomain, kept to one
// label here so it also reads well in a URL).
export const NAME_PATTERN = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/
