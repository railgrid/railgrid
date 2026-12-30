// The add-on's pages, below its own page in the console (ctx.subPath):
//
//   '' | 'on-call'     who is on call now, and the week's shifts (the backend)
//   'rotas'            the Rotas
//   'new'              the create form
//   'rotas/<name>'     one Rota: its spec, status and planned shifts
//
// Addon spec.ui (main.go) names 'on-call' and 'rotas' as pages and the route
// of the rotas resource ('rotas/{name}'): keep them in step.
export type Route =
  | { page: 'on-call' }
  | { page: 'list' }
  | { page: 'create' }
  | { page: 'detail'; name: string }

export function parseRoute(subPath: string | undefined): Route {
  const parts = (subPath ?? '').split('?')[0].split('/').filter(Boolean)
  if (parts.length === 1 && parts[0] === 'rotas') return { page: 'list' }
  if (parts.length === 1 && parts[0] === 'new') return { page: 'create' }
  if (parts.length === 2 && parts[0] === 'rotas') {
    try {
      return { page: 'detail', name: decodeURIComponent(parts[1]) }
    } catch {
      return { page: 'list' }
    }
  }
  return { page: 'on-call' }
}

export type SectionTab = 'on-call' | 'rotas'

export function routePath(route: Route): string {
  switch (route.page) {
    case 'on-call':
      return 'on-call'
    case 'list':
      return 'rotas'
    case 'create':
      return 'new'
    case 'detail':
      return `rotas/${encodeURIComponent(route.name)}`
  }
}

// activeSectionTab returns the top-level section tab for route, or null on
// routes where the section tab bar is hidden (create, detail).
export function activeSectionTab(route: Route): SectionTab | null {
  switch (route.page) {
    case 'on-call':
      return 'on-call'
    case 'list':
      return 'rotas'
    case 'create':
    case 'detail':
      return null
  }
}
