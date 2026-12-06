// The add-on's own routing: what follows the console's page for it
// (ctx.subPath). v1 App Studio's addresses, kept:
//
//   ''                         the project gallery
//   '~new'                     create a project
//   '~settings'                the Studio's settings (search, browser, default
//                              model); v1's '~models' pages are the ai
//                              add-on's now, linked from there
//   '<project>'                the project workspace (chat + workbench)
//   '<project>/<tab>'          ... with one workbench tab open: preview, code,
//                              publishing, history, skills, settings,
//                              providers, integrations
//   '~projects/<project>'      the resource route of a Project (v1's
//                              spec.serving.ui.resourceRoutes), the workspace

export const CREATE_PROJECT_ROUTE = '~new'
export const STUDIO_SETTINGS_ROUTE = '~settings'
export const RESOURCE_PROJECTS_ROUTE = '~projects'

export const WORKBENCH_TABS = ['preview', 'code', 'publishing', 'history', 'skills', 'settings', 'providers', 'integrations'] as const
export type WorkbenchRouteTab = typeof WORKBENCH_TABS[number]

export type Route =
  | { kind: 'projects' }
  | { kind: 'create' }
  | { kind: 'studio-settings' }
  | { kind: 'project'; name: string; tab?: WorkbenchRouteTab }

function decode(segment: string): string {
  try {
    return decodeURIComponent(segment)
  } catch {
    return segment
  }
}

export function parseRoute(subPath: string | null | undefined): Route {
  const parts = (subPath ?? '').replace(/^\/+|\/+$/g, '').split('/').filter(Boolean).map(decode)
  const [head, second] = parts
  if (!head) return { kind: 'projects' }
  if (head === CREATE_PROJECT_ROUTE) return { kind: 'create' }
  if (head === STUDIO_SETTINGS_ROUTE || head === '~models') return { kind: 'studio-settings' }
  if (head === RESOURCE_PROJECTS_ROUTE) return second ? { kind: 'project', name: second } : { kind: 'projects' }
  if (head.startsWith('~')) return { kind: 'projects' }
  const tab = WORKBENCH_TABS.includes(second as WorkbenchRouteTab) ? second as WorkbenchRouteTab : undefined
  return tab ? { kind: 'project', name: head, tab } : { kind: 'project', name: head }
}

// pathFor is the subPath of a route, what ctx.navigate takes.
export function pathFor(route: Route): string {
  switch (route.kind) {
    case 'projects':
      return ''
    case 'create':
      return CREATE_PROJECT_ROUTE
    case 'studio-settings':
      return STUDIO_SETTINGS_ROUTE
    case 'project': {
      const name = encodeURIComponent(route.name)
      return route.tab ? `${name}/${route.tab}` : name
    }
  }
}
