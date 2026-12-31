// Shared peer presence color palette and validation helpers.
// Uses no external imports so hack/compose-addon-portal.sh bundles it cleanly.

export const PRESENCE_PALETTE = [
  '#2563eb',
  '#7c3aed',
  '#047857',
  '#b45309',
  '#db2777',
  '#0e7490',
  '#dc2626',
  '#4f46e5',
] as const

const PALETTE_SET = new Set<string>(PRESENCE_PALETTE.map(c => c.toLowerCase()))

export function pickPeerColor(seed: string): string {
  if (!seed) return PRESENCE_PALETTE[0]
  let hash = 0
  for (let i = 0; i < seed.length; i += 1) {
    hash = ((hash << 5) - hash + seed.charCodeAt(i)) | 0
  }
  return PRESENCE_PALETTE[Math.abs(hash) % PRESENCE_PALETTE.length]
}

export function sanitizePeerColor(raw: unknown, fallbackSeed: string): string {
  if (typeof raw === 'string') {
    const trimmed = raw.trim()
    if (PALETTE_SET.has(trimmed.toLowerCase())) {
      return trimmed
    }
  }
  return pickPeerColor(fallbackSeed)
}
