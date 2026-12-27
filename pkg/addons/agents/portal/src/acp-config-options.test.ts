import { describe, expect, it } from 'vitest'
import {
  composerConfigOptions,
  effectiveConfigOptions,
  findPlanConfigOption,
  isModeOrPlanOption,
  savedConfigOptionsFromSettings,
  togglePlanConfigOption,
  toolbarConfigOptions,
} from './acp-config-options'
import type { ConfigOption } from './types'

const codexOpts: ConfigOption[] = [
  { id: 'model', category: 'model', currentValue: 'gpt-5', options: [{ value: 'gpt-5', name: 'GPT-5' }] },
  { id: 'reasoning_effort', category: 'thought_level', currentValue: 'high', options: [{ value: 'high', name: 'High' }] },
  {
    id: 'mode',
    name: 'Mode',
    category: 'mode',
    currentValue: 'default',
    options: [
      { value: 'read-only', name: 'Read-only' },
      { value: 'default', name: 'Default' },
    ],
  },
  {
    id: 'collaboration_mode',
    name: 'Collaboration',
    currentValue: 'default',
    options: [
      { value: 'default', name: 'Default' },
      { value: 'plan', name: 'Plan' },
    ],
  },
]

const agyOpts: ConfigOption[] = [
  { id: 'model', category: 'model', currentValue: 'gemini-4-neon', options: [{ value: 'gemini-4-neon' }] },
  {
    id: 'mode',
    name: 'Mode',
    category: 'mode',
    currentValue: 'accept-edits',
    options: [
      { value: 'default', name: 'Default' },
      { value: 'accept-edits', name: 'Accept edits' },
      { value: 'plan', name: 'Plan' },
    ],
  },
]

describe('acp-config-options', () => {
  it('filters out model and thought-level options', () => {
    expect(composerConfigOptions(codexOpts).map(o => o.id)).toEqual(['mode', 'collaboration_mode'])
  })

  it('prefers category="mode" and falls back to any option exposing "plan"', () => {
    expect(findPlanConfigOption(agyOpts)?.option.id).toBe('mode')
    expect(findPlanConfigOption(codexOpts)?.option.id).toBe('collaboration_mode')
    expect(findPlanConfigOption([{ id: 'mode', category: 'mode', currentValue: 'default', options: [{ value: 'default' }] }])).toBeUndefined()
  })

  it('merges live/preview options with valid saved settings and ignores stale values', () => {
    const saved = savedConfigOptionsFromSettings({ configOptions: { mode: 'plan', stale: 'x', empty: '  ' } })
    expect(saved).toEqual({ mode: 'plan', stale: 'x' })
    const merged = effectiveConfigOptions(undefined, agyOpts, { mode: 'plan' })
    expect(merged[0].currentValue).toBe('plan')
    const ignored = effectiveConfigOptions(agyOpts, undefined, { mode: 'removed-mode' })
    expect(ignored[0].currentValue).toBe('accept-edits')
    // Live session options always win over stale savedSettings (e.g. after ExitPlanMode).
    const liveWins = effectiveConfigOptions(agyOpts, undefined, { mode: 'plan' })
    expect(liveWins[0].currentValue).toBe('accept-edits')
  })

  it('remembers and restores prior value when toggling plan mode', () => {
    const enter = togglePlanConfigOption(agyOpts, true, {})
    expect(enter).toEqual({ configId: 'mode', value: 'plan', nextPriorValues: { mode: 'accept-edits' } })
    const inPlan = agyOpts.map(o => (o.id === 'mode' ? { ...o, currentValue: 'plan' } : o))
    const exit = togglePlanConfigOption(inPlan, false, enter!.nextPriorValues)
    expect(exit).toEqual({ configId: 'mode', value: 'accept-edits', nextPriorValues: {} })
    const exitFallback = togglePlanConfigOption(inPlan, false, {})
    expect(exitFallback).toEqual({ configId: 'mode', value: 'default', nextPriorValues: {} })
  })

  it('identifies mode and plan-bound options so they stay hidden from the composer toolbar', () => {
    expect(isModeOrPlanOption({ id: 'mode', category: 'mode' })).toBe(true)
    expect(isModeOrPlanOption({ id: 'permission_profile', category: 'mode' })).toBe(true)
    expect(isModeOrPlanOption({ id: 'collaboration_mode' }, 'collaboration_mode')).toBe(true)
    expect(isModeOrPlanOption({ id: 'fast_mode' }, 'collaboration_mode')).toBe(false)
  })

  it('ignores legacy settings.mode="plan" and only reads explicit configOptions', () => {
    expect(savedConfigOptionsFromSettings({ mode: 'plan' })).toEqual({})
    expect(savedConfigOptionsFromSettings({ mode: 'plan', configOptions: { mode: 'default' } })).toEqual({ mode: 'default' })
    expect(savedConfigOptionsFromSettings({ mode: 'plan', configOptions: { collaboration_mode: 'plan' } })).toEqual({ collaboration_mode: 'plan' })
  })

  it('keeps ACP toolbar options opt-in and hides fast-mode, fast, agent, and unknown options by default', () => {
    const advertised: ConfigOption[] = [
      ...codexOpts,
      { id: 'fast-mode', category: 'speed', currentValue: 'fast', options: [{ value: 'off' }, { value: 'fast' }] },
      { id: 'fast', category: 'speed', currentValue: 'off', options: [{ value: 'off' }, { value: 'on' }] },
      { id: 'agent', currentValue: 'default', options: [{ value: 'default' }, { value: 'reviewer' }] },
      { id: 'future_opt', currentValue: 'a', options: [{ value: 'a' }, { value: 'b' }] },
    ]
    expect(toolbarConfigOptions(advertised, 'collaboration_mode')).toEqual([])
    expect(
      toolbarConfigOptions(advertised, 'collaboration_mode', new Set(['future_opt', 'mode', 'collaboration_mode', 'model'])).map(o => o.id),
    ).toEqual(['future_opt'])
  })
})
