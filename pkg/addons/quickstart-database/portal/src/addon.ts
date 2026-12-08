// What this add-on is, for its pages: the API they read and write, and the
// name its custom element is defined under. Renaming the add-on changes this
// file (and the Go side: apis/v1alpha1, main.go).
import type { KubeObject, KubeResourceRef } from '@portal/portalkit/kube'

// The add-on's API: apis/v1alpha1/groupversion_info.go's GroupName and
// Version.
export const GROUP = 'guestbook.railgrid.ai'
export const VERSION = 'v1alpha1'

// guestbooks is the Guestbook kind's resource: the plural of
// +kubebuilder:resource:path in apis/v1alpha1/types_guestbook.go.
export const guestbooks: KubeResourceRef = { group: GROUP, version: VERSION, resource: 'guestbooks' }

// BUILD_NAME is the element's name when the console does not say which name
// to define: <railgrid-addon-guestbook>.
export const BUILD_NAME = 'guestbook'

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

// Guestbook is apis/v1alpha1.Guestbook on the wire: the book, an object in
// kcp.
export interface Guestbook extends KubeObject {
  spec?: { title?: string; closed?: boolean }
  status?: {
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

// Entry is one signature: a row of the add-on's database, which the verbs
// read and write (entries/entries.go).
export interface Entry {
  id: number
  author: string
  message: string
  createdAt: string
}

// EntriesPage is some of a book's entries, newest first; before reads the
// next, older page.
export interface EntriesPage {
  entries: Entry[]
  total: number
  before?: number
}

// MAX_MESSAGE is the longest message the database takes, in characters.
export const MAX_MESSAGE = 500

// guestbookStatus is what a list shows of a Guestbook: Open while it takes
// signatures, Closed once closed, Pending until the add-on has seen it.
export function guestbookStatus(book: Guestbook): 'Open' | 'Closed' | 'Pending' | 'Deleting' {
  if (book.metadata.deletionTimestamp) return 'Deleting'
  const ready = book.status?.conditions?.find(c => c.type === 'Ready')
  const current = (book.status?.observedGeneration ?? 0) >= (book.metadata.generation ?? 0)
  if (!ready || !current) return 'Pending'
  return ready.status === 'True' ? 'Open' : 'Closed'
}

// statusTone is the badge's colour of a status the console does not know.
export function statusTone(status: string): 'success' | 'muted' | 'warning' | 'danger' {
  switch (status) {
    case 'Open':
      return 'success'
    case 'Closed':
      return 'muted'
    case 'Deleting':
      return 'danger'
    default:
      return 'warning'
  }
}

// newGuestbook is the object the create page sends.
export function newGuestbook(name: string, title: string): Guestbook {
  return {
    apiVersion: `${GROUP}/${VERSION}`,
    kind: 'Guestbook',
    metadata: { name },
    spec: { title },
  }
}

// NAME_PATTERN is a Kubernetes object name (a DNS subdomain, kept to one
// label here so it also reads well in a URL).
export const NAME_PATTERN = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/
