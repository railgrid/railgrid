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

// Shared, vendor-neutral telemetry helpers for core add-ons.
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

export interface TrackableContext {
  track?: (name: string, props?: Record<string, string>) => void
}

const LIMIT_PATTERN = /\b(metering|quota|limit)\b/i

// failureReason maps an error object to a fixed telemetry reason label.
// The error message itself is never returned.
export function failureReason(error: unknown, opts?: { notReady?: boolean }): TelemetryFailureReason {
  if (opts?.notReady) return 'not_ready'
  try {
    const failure = error as { status?: unknown; message?: unknown; technicalDiagnostic?: unknown } | null
    if (failure && typeof failure === 'object' && typeof failure.status === 'number') {
      const status = failure.status
      if (status === 0) return 'network'
      if (status === 400 || status === 422) return 'validation'
      if (status === 401) return 'unauthorized'
      if (status === 403) {
        const hint = [
          typeof failure.technicalDiagnostic === 'string' ? failure.technicalDiagnostic : '',
          typeof failure.message === 'string' ? failure.message : '',
        ].join(' ')
        return LIMIT_PATTERN.test(hint) ? 'limit' : 'forbidden'
      }
      if (status === 404 || status === 410) return 'not_found'
      if (status === 409) return 'conflict'
      if (status === 429) return 'rate_limited'
      if (status === 408 || status === 504) return 'timeout'
      if (status >= 500) return 'server'
      return 'error'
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
