export interface NavigatorPlatformLike {
  platform?: string
  userAgent?: string
  userAgentData?: { platform?: string }
}

const WINDOWS_PLATFORM_RE = /\bwin(?:dows|32|64)?\b/i

/**
 * Returns true when running on Windows. Checks UA-CH `userAgentData.platform`
 * first, then falls back to `navigator.platform` and `navigator.userAgent`.
 */
export function isWindowsPlatform(nav?: NavigatorPlatformLike): boolean {
  const target = nav ?? (
    typeof navigator !== 'undefined'
      ? navigator as Navigator & { userAgentData?: { platform?: string } }
      : undefined
  )
  if (!target) return false
  const raw = target.userAgentData?.platform || target.platform || target.userAgent || ''
  return WINDOWS_PLATFORM_RE.test(raw)
}

/**
 * Marks `<html>` with `platform-windows` so CSS can apply low-DPI Windows
 * typography calibrations without affecting macOS, Linux, or HiDPI displays.
 */
export function initPlatformClass(): void {
  if (typeof document === 'undefined') return
  document.documentElement.classList.toggle('platform-windows', isWindowsPlatform())
}
