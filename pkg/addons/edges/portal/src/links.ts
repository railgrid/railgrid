// A link inside the add-on is a real href (open in a new tab, copy the
// address) that an ordinary click hands to the console's router instead.

import type { EdgesContext } from './types'

export function href(ctx: EdgesContext, subPath: string): string {
  return subPath ? `${ctx.basePath}/${subPath}` : ctx.basePath
}

export function follow(ctx: EdgesContext, subPath: string, event: MouseEvent): void {
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  ctx.navigate(subPath)
}
