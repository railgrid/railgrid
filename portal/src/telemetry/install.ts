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

import { watch } from 'vue'
import type { RouteLocationNormalized, Router } from 'vue-router'
import { isOrganizationAddon } from '@/addons/addonScript'
import { loadAuth } from '@/auth/token'
import { apiUrl } from '@/lib/apiOrigin'
import { API_PATHS } from '@/lib/constants'
import { useAddonsStore } from '@/stores/addons'
import { useAuthStore } from '@/stores/auth'
import {
  addonEvent,
  addonOfTag,
  allowedBeforeSignIn,
  chunkEvents,
  createTracker,
  externalOrigin,
  MAX_PUBLIC_BATCH,
  pageEvent,
  repeatsPage,
  routePattern,
  trackProps,
  type AddonKind,
  type TelemetryEvent,
} from './telemetry'
import { setTrack, trackEvent } from './track'

const REFERRER_KEY = 'railgrid:telemetry:referrer'

let addonKindOf: (name: string) => AddonKind = () => 'unknown'

// addonTrack returns the track function exposed to an add-on via
// railgridContext.track. Core add-ons are labelled with their name;
// organization add-ons get a no-op because their code is tenant-authored.
export function addonTrack(addonName: string): (name: string, props?: Record<string, string>) => void {
  return (name, props) => {
    const labelled = addonEvent(addonName, addonKindOf(addonName), props)
    if (labelled) trackEvent(name, labelled)
  }
}

// installTelemetry connects the tracker to the router and the document. It is
// inert until /config.json says telemetry is on, which a hub with telemetry off
// (--telemetry=false, or a development build) never does: no request, no
// storage, nothing recorded.
//
// Add-ons need no code for clicks: their UIs render in this document, so a
// data-track attribute inside an add-on element is seen by the same listener.
export function installTelemetry(router: Router): void {
  const arrivedFrom = externalOrigin(document.referrer, window.location.origin)
  const enabled = () => useAuthStore().telemetryEnabled === true
  const currentToken = (): string | null => loadAuth()?.idToken || useAuthStore().token

  function send(events: TelemetryEvent[]): void {
    const token = currentToken()
    // Before sign-in only the sign-in page's own events leave, to the route
    // that takes no credentials, in batches matching its smaller limit.
    const batches = token
      ? [events]
      : chunkEvents(events.filter(allowedBeforeSignIn), MAX_PUBLIC_BATCH)
    for (const batch of batches) {
      if (!batch.length) continue
      // Plain fetch on purpose: a rejected telemetry call must not trip the
      // session-expired handling that authFetch applies to real API calls.
      // Posts go to apiOrigin across CORS (v2 two-listener architecture).
      void fetch(apiUrl(token ? API_PATHS.telemetryEvents : API_PATHS.telemetryPublic), {
        method: 'POST',
        keepalive: true,
        headers: { 'Content-Type': 'application/json', ...(token ? { Authorization: `Bearer ${token}` } : {}) },
        body: JSON.stringify({ events: batch }),
      }).catch(() => { /* best effort */ })
    }
  }

  const tracker = createTracker({ enabled, send })
  // Signed out, anything but the sign-in page's own events is not recorded.
  const record = (event: TelemetryEvent) => {
    if (currentToken() || allowedBeforeSignIn(event)) tracker.record(event)
  }
  // Core add-on names are ours and safe to report; an organization's own
  // add-on is named by that organization and is not.
  const addonKind = (name: string): AddonKind => {
    if (!name) return 'unknown'
    if (name.startsWith('addon-') || isOrganizationAddon(name)) return 'org'
    const row = useAddonsStore().addons.find(item => item.name === name)
    if (!row) return 'unknown'
    return isOrganizationAddon(row.name) ? 'org' : 'core'
  }
  addonKindOf = addonKind
  const context = () => ({
    screen: `${window.screen.width}x${window.screen.height}`,
    language: navigator.language,
  })

  // Remember the arrival origin once telemetry is known to be on, so it
  // survives the sign-in round trip. '' is stored too: a later load in this
  // tab would otherwise record the identity provider as the origin.
  function landingReferrer(): string {
    try {
      const stored = sessionStorage.getItem(REFERRER_KEY)
      if (stored !== null) return stored
      sessionStorage.setItem(REFERRER_KEY, arrivedFrom)
    } catch { /* storage unavailable: fall back to this load's referrer */ }
    return arrivedFrom
  }

  let firstPage = true
  let lastPage: TelemetryEvent | undefined
  function recordPage(to: RouteLocationNormalized) {
    if (!enabled()) return
    const event: TelemetryEvent = { ...pageEvent(to, addonKind), ...context() }
    // Keep firstPage/lastPage untouched when an unauthenticated redirect (e.g.
    // / -> /login) is dropped so the external arrival referrer lands on /login.
    if (!currentToken() && !allowedBeforeSignIn(event)) return
    landingReferrer()
    if (repeatsPage(lastPage, event)) return
    lastPage = event
    if (firstPage) {
      firstPage = false
      const referrer = landingReferrer()
      if (referrer) event.referrer = referrer
    }
    record(event)
  }

  router.afterEach((to, _from, failure) => {
    if (failure) return
    recordPage(to)
  })

  // /config.json loads asynchronously after the initial route resolves, so
  // record the initial page view once telemetry flips on.
  watch(
    () => useAuthStore().telemetryEnabled,
    (on) => {
      const current = router.currentRoute.value
      if (on && firstPage && current.matched.length > 0) recordPage(current)
    },
  )

  const track = (name: string, props?: Record<string, string>) => {
    record({ type: 'event', name, route: routePattern(router.currentRoute.value, addonKind), props, ...context() })
  }
  setTrack(track)

  function onClick(event: MouseEvent): void {
    // A middle click opens a link too; other auxiliary buttons do not.
    if (event.type === 'auxclick' && event.button !== 1) return
    const element = (event.target as Element | null)?.closest?.<HTMLElement>('[data-track]')
    if (!element?.dataset.track) return
    let props: Record<string, string> | null = trackProps(element.dataset)
    // A control inside an add-on's UI: see addonEvent for what may leave.
    let addon = ''
    for (let node: Element | null = element; node && !addon; node = node.parentElement) addon = addonOfTag(node.tagName)
    if (addon) props = addonEvent(addon, addonKind(addon), props)
    if (props) track(element.dataset.track, props)
  }
  document.addEventListener('click', onClick, true)
  document.addEventListener('auxclick', onClick, true)

  // Deliver what is queued before the tab goes away. pagehide covers a
  // navigation to another site (the identity provider, checkout), which is
  // exactly when the last click is the one worth having.
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'hidden') tracker.flush()
  })
  window.addEventListener('pagehide', () => tracker.flush())
}
