import { readPreferenceItem, writePreferenceItem, type PreferenceStorage } from './preferenceStorage'

export const layoutModes = ['grid', 'list'] as const

export type LayoutMode = typeof layoutModes[number]

export const DEFAULT_LAYOUT_MODE: LayoutMode = 'grid'

export type LayoutPreferenceStorage = PreferenceStorage

export function isLayoutMode(value: unknown): value is LayoutMode {
  return value === 'grid' || value === 'list'
}

export function readLayoutPreference(
  key: string,
  storage?: LayoutPreferenceStorage | null,
): LayoutMode {
  const value = readPreferenceItem(key, storage)
  return isLayoutMode(value) ? value : DEFAULT_LAYOUT_MODE
}

export function writeLayoutPreference(
  key: string,
  mode: LayoutMode,
  storage?: LayoutPreferenceStorage | null,
): void {
  writePreferenceItem(key, mode, storage)
}

export function nextLayoutMenuIndex(key: string, currentIndex: number): number | null {
  if (key === 'Home') return 0
  if (key === 'End') return layoutModes.length - 1
  if (key === 'ArrowDown') return currentIndex < layoutModes.length - 1 ? currentIndex + 1 : 0
  if (key === 'ArrowUp') return currentIndex > 0 ? currentIndex - 1 : layoutModes.length - 1
  return null
}
