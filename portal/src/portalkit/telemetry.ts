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

// Shared, vendor-neutral telemetry helpers for the console and core add-ons.
// Only fixed enum labels may leave the browser — never error messages,
// resource names, prompts, or tenant identifiers. See docs/telemetry.md.

export type TelemetryFailureReason =
  | 'not_ready'
  | 'validation'
  | 'unauthorized'
  | 'forbidden'
  | 'limit'
  | 'not_found'
  | 'conflict'
  | 'rate_limited'
  | 'timeout'
  | 'network'
  | 'server'
  | 'aborted'
  | 'error'

export type TrackFn = (name: string, props?: Record<string, string>) => void

export interface TrackableContext {
  track?: TrackFn
}

export interface AddonTracker {
  set: (fn?: TrackFn) => void
  track: TrackFn
}

const LIMIT_PATTERN = /\b(metering|quota|limit)\b/i

// statusReason maps an HTTP status code to a fixed telemetry reason label.
export function statusReason(status: number): TelemetryFailureReason {
  switch (status) {
    case 0:
      return 'network'
    case 400:
    case 422:
      return 'validation'
    case 401:
      return 'unauthorized'
    case 403:
      return 'forbidden'
    case 404:
    case 410:
      return 'not_found'
    case 408:
    case 504:
      return 'timeout'
    case 409:
      return 'conflict'
    case 429:
      return 'rate_limited'
    default:
      return status >= 500 ? 'server' : 'error'
  }
}

// failureReason maps an error object to a fixed telemetry reason label.
// The error message itself is never returned.
export function failureReason(error: unknown, opts?: { notReady?: boolean }): TelemetryFailureReason {
  if (opts?.notReady) return 'not_ready'
  try {
    const failure = error as { status?: unknown; message?: unknown; technicalDiagnostic?: unknown } | null
    if (failure && typeof failure === 'object' && typeof failure.status === 'number') {
      if (failure.status === 403) {
        const hint = [
          typeof failure.technicalDiagnostic === 'string' ? failure.technicalDiagnostic : '',
          typeof failure.message === 'string' ? failure.message : '',
        ].join(' ')
        if (LIMIT_PATTERN.test(hint)) return 'limit'
      }
      return statusReason(failure.status)
    }
    if (error instanceof Error && error.name === 'AbortError') return 'aborted'
    if (error instanceof TypeError) return 'network'
  } catch {
    // Telemetry never affects the app.
  }
  return 'error'
}

// trackAddon invokes ctx.track safely and never throws into caller flows.
export function trackAddon(
  ctx: TrackableContext | null | undefined,
  name: string,
  props?: Record<string, string>,
): void {
  try {
    ctx?.track?.(name, props)
  } catch {
    // Telemetry never affects the app.
  }
}

// createAddonTracker holds a swappable host track callback for add-ons whose
// views import a shared api module instead of threading railgridContext.
export function createAddonTracker(): AddonTracker {
  let trackFn: TrackFn | undefined
  return {
    set(fn?: TrackFn) {
      trackFn = fn
    },
    track(name: string, props?: Record<string, string>) {
      trackAddon(trackFn ? { track: trackFn } : null, name, props)
    },
  }
}
