// The Studio settings form's draft and the spec it writes.

import type { StudioCR, StudioService } from './api'

// The sizes the Studio's Templates take (the controller defaults to small).
export const STUDIO_SIZES = ['small', 'medium', 'large'] as const

export interface StudioDraft {
  search: StudioService
  browser: StudioService
  defaultModel: string
}

export function studioDraftFromSpec(spec: StudioCR['spec'] | undefined): StudioDraft {
  return {
    search: { disabled: !!spec?.search?.disabled, size: spec?.search?.size ?? '' },
    browser: { disabled: !!spec?.browser?.disabled, size: spec?.browser?.size ?? '' },
    defaultModel: spec?.defaultModel ?? '',
  }
}

function service(draft: StudioService): StudioService {
  const out: StudioService = {}
  if (draft.disabled) out.disabled = true
  const size = draft.size?.trim()
  if (size) out.size = size
  return out
}

// studioSpecFromDraft is the spec the draft means, with nothing set that is
// the default (omitempty on the kind).
export function studioSpecFromDraft(draft: StudioDraft): NonNullable<StudioCR['spec']> {
  const spec: NonNullable<StudioCR['spec']> = { search: service(draft.search), browser: service(draft.browser) }
  const model = draft.defaultModel.trim()
  if (model) spec.defaultModel = model
  return spec
}
