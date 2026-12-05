// The add-on's own addresses as hrefs, for links a person may open in a new
// tab or copy: the console's page for this add-on (ctx.basePath, kept by
// api.ts) followed by the add-on's own routing (routes.ts).

import { basePath } from './api'

export function addonHref(subPath: string): string {
  const base = (basePath() ?? '').replace(/\/+$/, '')
  const sub = subPath.replace(/^\/+/, '')
  return sub ? `${base}/${sub}` : base
}
