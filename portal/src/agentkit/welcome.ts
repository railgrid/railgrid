/*
 * Copyright 2026 The Railgrid Authors.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

/** Extract a capitalized first name from a display name or email address. */
export function welcomeFirstName(displayName?: string | null, email?: string | null): string {
  const cleanName = displayName?.trim() ?? ''
  if (cleanName && !cleanName.includes('@')) {
    const first = cleanName.split(/\s+/)[0]
    if (first) return first
  }
  const cleanEmail = email?.trim() ?? ''
  const at = cleanEmail.indexOf('@')
  if (at > 0) {
    const segment = cleanEmail.slice(0, at).split(/[._+-]/)[0]
    if (segment && /[a-zA-Z]/.test(segment)) {
      return segment.charAt(0).toUpperCase() + segment.slice(1)
    }
  }
  return ''
}

/** Build the personalized welcome greeting shared across Home and Threads empty states. */
export function welcomeGreeting(name?: string | null, options?: { prompt?: string }): string {
  const clean = name?.trim() ?? ''
  const prompt = options && 'prompt' in options ? (options.prompt?.trim() ?? '') : "What's next?"
  if (clean) return prompt ? `Good to see you, ${clean}. ${prompt}` : `Good to see you, ${clean}.`
  return prompt ? `Good to see you. ${prompt}` : 'Good to see you.'
}
