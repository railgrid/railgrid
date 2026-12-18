/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

export interface ModelWithReadiness {
  status?: {
    conditions?: ReadonlyArray<{
      type?: string
      status?: string
      message?: string
    }>
  }
}

export const DEFAULT_MODEL_UNREADY_MESSAGE = 'Model is not ready'

// modelUnreadyMessage returns a user-facing message when a Model has an
// explicit Ready condition whose status is not "True", or undefined when it
// is ready or has not reported a Ready condition yet.
export function modelUnreadyMessage(model: ModelWithReadiness | undefined): string | undefined {
  const ready = model?.status?.conditions?.find(c => c.type === 'Ready')
  if (!ready || ready.status === 'True') return undefined
  return ready.message?.trim() || DEFAULT_MODEL_UNREADY_MESSAGE
}
