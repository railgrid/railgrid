// The model settings form's draft, to and from the API's shape, with the
// checks the API's schema makes, so a mistake is a message under the field
// rather than a 422.

import type { ModelSettings } from './api'
import type { Model, ModelWire } from './types'
export interface ModelSettingsDraft {
  displayName: string
  reasoningEffort: string
  wire: string
  contextWindow: string
  maxOutputTokens: string
  inputPerMillion: string
  outputPerMillion: string
}

export function emptyDraft(displayName = ''): ModelSettingsDraft {
  return { displayName, reasoningEffort: '', wire: '', contextWindow: '', maxOutputTokens: '', inputPerMillion: '', outputPerMillion: '' }
}

export function draftOf(model: Model): ModelSettingsDraft {
  return {
    displayName: model.displayName ?? '',
    reasoningEffort: model.reasoningEffort ?? '',
    wire: model.wire ?? '',
    contextWindow: model.contextWindow ? String(model.contextWindow) : '',
    maxOutputTokens: model.maxOutputTokens ? String(model.maxOutputTokens) : '',
    inputPerMillion: model.price?.inputPerMillion ?? '',
    outputPerMillion: model.price?.outputPerMillion ?? '',
  }
}

export type DraftErrors = Partial<Record<keyof ModelSettingsDraft, string>>

function count(value: string): number | undefined | null {
  const trimmed = value.trim().replace(/[_,\s]/g, '')
  if (!trimmed) return undefined
  if (!/^[0-9]+$/.test(trimmed) || Number(trimmed) < 1 || !Number.isSafeInteger(Number(trimmed))) return null
  return Number(trimmed)
}

// settingsOf checks the draft and returns the API's settings, or the errors.
export function settingsOf(draft: ModelSettingsDraft): { settings?: ModelSettings; errors: DraftErrors } {
  const errors: DraftErrors = {}
  if (draft.displayName.trim().length > 128) errors.displayName = 'Display names must be 128 characters or fewer.'
  const contextWindow = count(draft.contextWindow)
  if (contextWindow === null) errors.contextWindow = 'Enter a whole number of tokens, or leave it empty.'
  const maxOutputTokens = count(draft.maxOutputTokens)
  if (maxOutputTokens === null) errors.maxOutputTokens = 'Enter a whole number of tokens, or leave it empty.'
  const price = (value: string, key: 'inputPerMillion' | 'outputPerMillion') => {
    const trimmed = value.trim().replace(/^\$/, '')
    if (trimmed && (!/^[0-9]+(\.[0-9]+)?$/.test(trimmed) || trimmed.length > 32)) errors[key] = 'Enter a price such as 2.50, or leave it empty.'
    return trimmed || undefined
  }
  const inputPerMillion = price(draft.inputPerMillion, 'inputPerMillion')
  const outputPerMillion = price(draft.outputPerMillion, 'outputPerMillion')
  if (Object.keys(errors).length) return { errors }
  return {
    errors,
    settings: {
      displayName: draft.displayName.trim() || undefined,
      reasoningEffort: draft.reasoningEffort || undefined,
      wire: (draft.wire || '') as ModelWire | '',
      contextWindow: contextWindow ?? undefined,
      maxOutputTokens: maxOutputTokens ?? undefined,
      price: inputPerMillion || outputPerMillion ? { inputPerMillion, outputPerMillion } : undefined,
    },
  }
}
