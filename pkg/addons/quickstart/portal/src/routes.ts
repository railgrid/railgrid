// The add-on's pages, below its own page in the console (ctx.subPath):
//
//   ''  | 'greetings'      the list
//   'new'                  the create form
//   'greetings/<name>'     one Greeting
//
// Addon spec.ui (main.go) names 'greetings' as a page and as the route of the
// greetings resource ('greetings/{name}'): keep them in step.

export type Route =
  | { page: 'list' }
  | { page: 'create' }
  | { page: 'detail'; name: string }

export function parseRoute(subPath: string | undefined): Route {
  const parts = (subPath ?? '').split('?')[0].split('/').filter(Boolean)
  if (parts.length === 1 && parts[0] === 'new') return { page: 'create' }
  if (parts.length === 2 && parts[0] === 'greetings') {
    try {
      return { page: 'detail', name: decodeURIComponent(parts[1]) }
    } catch {
      return { page: 'list' }
    }
  }
  return { page: 'list' }
}

export function routePath(route: Route): string {
  switch (route.page) {
    case 'list':
      return 'greetings'
    case 'create':
      return 'new'
    case 'detail':
      return `greetings/${encodeURIComponent(route.name)}`
  }
}
