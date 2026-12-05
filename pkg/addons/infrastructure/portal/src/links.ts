// The add-on's own addresses as hrefs, for links a person may open in a new
// tab or copy: the console's page for this add-on (ctx.basePath, which App.vue
// hands to setLinkBase) followed by the add-on's own routing (routes.ts).

let base = ''

export function setLinkBase(basePath?: string | null): void {
  base = (basePath ?? '').replace(/\/+$/, '')
}

export function addonHref(subPath: string): string {
  const sub = subPath.replace(/^\/+/, '')
  return sub ? `${base}/${sub}` : base
}
