// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Product telemetry: which page was opened and which marked control was
// clicked. On by default on tagged releases, and the operator can turn it off;
// docs/telemetry.md is the contract for what leaves the browser.
//
// This file is the vendor-neutral core and has no imports, so it can be
// tested on its own. install.ts connects it to the router, the document and
// the hub. Nothing here knows which analytics backend the hub relays to.
//
// What an event may carry is deliberately narrow, because the portal's URLs
// hold organization and workspace IDs and its pages hold tenant data:
//   - the route NAME and the route PATTERN (/:orgID/:workspaceID/mcp), never
//     the address bar;
//   - an event name and data-track-* labels an engineer wrote into the markup,
//     never text read from the page or a form.

export interface TelemetryEvent {
  type: 'page' | 'event'
  name: string
  route: string
  props?: Record<string, string>
  referrer?: string
  screen?: string
  language?: string
}

// The parts of a vue-router location this module reads.
export interface RouteLike {
  name?: string | symbol | null
  params?: Record<string, string | string[] | undefined>
  matched?: ReadonlyArray<{ path: string }>
  meta?: Record<string, unknown>
}

const ADDON_NAME = /^[a-z0-9][a-z0-9-]{0,62}$/

export type AddonKind = 'core' | 'org' | 'unknown'

// routePattern returns the pattern the route matched with its parameters left
// as placeholders: /:orgID/:workspaceID/settings/workspaces. The one
// substitution is the add-on page, whose pattern is the same for every add-on;
// there the in-add-on subPath is dropped and :addon is replaced by the add-on's
// name when it is a core add-on. An organization's own add-on is named by that
// organization, so it is reported as "org-addon"; a name the catalog does not
// know yet stays the :addon placeholder.
export function routePattern(route: RouteLike, addonKind: (name: string) => AddonKind = () => 'unknown'): string {
  let pattern = route.matched?.[route.matched.length - 1]?.path ?? ''
  // Strip the custom regexes and repeat modifiers vue-router allows in a
  // pattern: /:orgID([0-9a-f-]{36}) -> /:orgID, /:subPath(.*)* -> /:subPath.
  for (let previous = ''; previous !== pattern;) {
    previous = pattern
    pattern = pattern.replace(/\([^()]*\)/g, '')
  }
  pattern = pattern.replace(/[*+?]/g, '')
  if (route.name === 'addon') {
    const name = route.params?.addon
    pattern = pattern.replace('/:subPath', '')
    const kind = typeof name === 'string' && ADDON_NAME.test(name) ? addonKind(name) : 'unknown'
    if (kind === 'core') pattern = pattern.replace(':addon', name as string)
    else if (kind === 'org') pattern = pattern.replace(':addon', 'org-addon')
  }
  return pattern.startsWith('/') ? pattern : `/${pattern}`
}

export function pageEvent(route: RouteLike, addonKind?: (name: string) => AddonKind): TelemetryEvent {
  const telemetryName = typeof route.meta?.telemetryName === 'string' && route.meta.telemetryName ? route.meta.telemetryName : ''
  const name = telemetryName || (typeof route.name === 'string' && route.name ? route.name : 'unnamed')
  return { type: 'page', name, route: routePattern(route, addonKind) }
}

// repeatsPage reports an add-on page view that says nothing new. Every
// navigation inside an add-on is a route change in the host, and all of them
// collapse to the same pattern once the in-add-on path is dropped, so without
// this an add-on page is counted once per click inside it.
export function repeatsPage(previous: TelemetryEvent | undefined, next: TelemetryEvent): boolean {
  return next.name === 'addon' && previous?.name === 'addon' && previous.route === next.route
}

// What may be reported before anyone has signed in: the sign-in page's own
// page views and its sign-in click. The hub enforces the same list on the
// route that takes no credentials; this copy only avoids sending what it
// would drop.
const PUBLIC_PAGES: Record<string, string> = { login: '/login', 'auth-callback': '/auth/callback' }

export function allowedBeforeSignIn(event: TelemetryEvent): boolean {
  if (event.type === 'page') return PUBLIC_PAGES[event.name] === event.route
  return event.name === 'sign_in' && event.route === PUBLIC_PAGES.login
}

// addonOfTag returns the add-on whose UI a custom element is:
// RAILGRID-ADDON-DATA-WAREHOUSE -> data-warehouse, anything else -> ''.
export function addonOfTag(tagName: string): string {
  const match = /^railgrid-addon-([a-z0-9][a-z0-9-]{0,127})$/.exec(tagName.toLowerCase())
  return match ? match[1] : ''
}

// addonEvent decides what a click or a call from inside an add-on's UI may
// report. A core add-on's bundle is ours, so its event passes and is labelled
// with the add-on. An organization's own add-on is code that organization
// wrote: its event names and labels are whatever it chose, so nothing from
// inside it is reported at all.
export function addonEvent(addon: string, kind: AddonKind, props?: Record<string, string>): Record<string, string> | null {
  if (kind !== 'core') return null
  return { ...props, addon }
}

// trackProps reads data-track-placement="sidebar" as { placement: 'sidebar' }.
export function trackProps(dataset: Record<string, string | undefined>): Record<string, string> {
  const props: Record<string, string> = {}
  for (const [key, value] of Object.entries(dataset)) {
    if (/^track[A-Z]/.test(key) && value) props[key[5].toLowerCase() + key.slice(6)] = value
  }
  return props
}

// externalOrigin returns the origin of a referrer on another site, and
// nothing for an in-app one (whose path would carry tenant IDs).
export function externalOrigin(referrer: string, ownOrigin: string): string {
  try {
    const origin = new URL(referrer).origin
    return origin !== ownOrigin && origin !== 'null' ? origin : ''
  } catch {
    return ''
  }
}

export interface TrackerOptions {
  // Whether the hub has telemetry turned on. Read on every event.
  enabled: () => boolean
  // Delivers one batch. Must not throw into the caller's flow.
  send: (events: TelemetryEvent[]) => void
  // Milliseconds events wait so a burst leaves as one request.
  delay?: number
  schedule?: (flush: () => void, delay: number) => void
}

// Matches the hub relay's per-request limits.
export const MAX_BATCH = 20
export const MAX_PUBLIC_BATCH = 4

// chunkEvents splits events into batches of at most maxSize items.
export function chunkEvents(events: TelemetryEvent[], maxSize: number): TelemetryEvent[][] {
  if (!events.length || maxSize <= 0) return []
  const chunks: TelemetryEvent[][] = []
  for (let i = 0; i < events.length; i += maxSize) {
    chunks.push(events.slice(i, i + maxSize))
  }
  return chunks
}

export function createTracker(options: TrackerOptions) {
  const schedule = options.schedule ?? ((flush, delay) => { setTimeout(flush, delay) })
  let queue: TelemetryEvent[] = []
  let scheduled = false

  function flush(): void {
    scheduled = false
    while (queue.length) {
      const batch = queue.slice(0, MAX_BATCH)
      queue = queue.slice(MAX_BATCH)
      try { options.send(batch) } catch { /* telemetry never affects the app */ }
    }
  }

  function record(event: TelemetryEvent): void {
    if (!options.enabled()) return
    // An unsent backlog means the hub is unreachable; do not grow it.
    if (queue.length >= MAX_BATCH * 5) return
    queue.push(event)
    if (scheduled) return
    scheduled = true
    schedule(flush, options.delay ?? 2000)
  }

  return { record, flush }
}
