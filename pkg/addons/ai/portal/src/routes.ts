// The add-on's own routing: what follows the console's page for it
// (ctx.subPath). The sections are v1's: Models (with its Provider connections
// tab), the Skills library and Connections (the tool half).
//
//   '' | 'models'                     models
//   'models/<name>'                   one model: settings, default, who may use it
//   'create/model[/<provider>[/<id>]]' add a model, optionally of one provider, one id
//   'providers'                       provider connections and harness identities
//   'providers/<name>'                one provider: settings, key, discovered models, health
//   'create/provider[/harness]'       connect a provider, or add a harness identity
//   'skills[/<name>]'                 the skills library, one selected: a
//                                     workspace skill by its name, a
//                                     platform or add-on skill by its
//                                     qualified id (which may hold a slash)
//   'skills/<name>/edit', 'create/skill'
//   'tools'                           tool connections
//   'tools/<name>'                    one connection: settings and who may use it
//   'create/tool[/<type>]'            choose a type, then its form

export type Section = 'models' | 'providers' | 'skills' | 'tools'

export type Route =
  | { section: 'models'; view: 'list' }
  | { section: 'models'; view: 'detail'; name: string }
  | { section: 'models'; view: 'create'; provider?: string; model?: string }
  | { section: 'providers'; view: 'list' }
  | { section: 'providers'; view: 'detail'; name: string }
  | { section: 'providers'; view: 'create'; family: 'chat' | 'harness' }
  | { section: 'skills'; view: 'list'; name?: string }
  | { section: 'skills'; view: 'edit'; name: string }
  | { section: 'skills'; view: 'create' }
  | { section: 'tools'; view: 'list' }
  | { section: 'tools'; view: 'detail'; name: string }
  | { section: 'tools'; view: 'create'; type?: string }

function decode(segment: string): string {
  try {
    return decodeURIComponent(segment)
  } catch {
    return segment
  }
}

export function parseRoute(subPath: string | null | undefined): Route {
  const parts = (subPath ?? '').replace(/^\/+|\/+$/g, '').split('/').filter(Boolean).map(decode)
  const [first, second, third] = parts
  // A model id may hold a slash (anthropic/claude-…); whatever follows the
  // provider is the id, however the address bar encoded it.
  const fourth = parts.slice(3).join('/')
  switch (first) {
    case 'create':
      if (second === 'model') {
        if (!third) return { section: 'models', view: 'create' }
        return fourth ? { section: 'models', view: 'create', provider: third, model: fourth } : { section: 'models', view: 'create', provider: third }
      }
      if (second === 'provider') return { section: 'providers', view: 'create', family: third === 'harness' ? 'harness' : 'chat' }
      if (second === 'skill') return { section: 'skills', view: 'create' }
      if (second === 'tool') return third ? { section: 'tools', view: 'create', type: third } : { section: 'tools', view: 'create' }
      break
    case 'models':
      return second ? { section: 'models', view: 'detail', name: second } : { section: 'models', view: 'list' }
    case 'providers':
      return second ? { section: 'providers', view: 'detail', name: second } : { section: 'providers', view: 'list' }
    case 'skills':
      // Only the workspace's own skills are edited, and their names hold
      // neither a colon nor a slash.
      if (second && third === 'edit' && parts.length === 3 && !second.includes(':')) return { section: 'skills', view: 'edit', name: second }
      return second ? { section: 'skills', view: 'list', name: parts.slice(1).join('/') } : { section: 'skills', view: 'list' }
    case 'tools':
      return second ? { section: 'tools', view: 'detail', name: second } : { section: 'tools', view: 'list' }
  }
  return { section: 'models', view: 'list' }
}

// routePath is parseRoute's inverse: the subPath of a route.
export function routePath(route: Route): string {
  const e = encodeURIComponent
  switch (route.view) {
    case 'list':
      return route.section === 'skills' && route.name ? `skills/${e(route.name)}` : route.section
    case 'detail':
      return `${route.section}/${e(route.name)}`
    case 'edit':
      return `skills/${e(route.name)}/edit`
    case 'create':
      if (route.section === 'models') return route.provider ? `create/model/${e(route.provider)}${route.model ? `/${e(route.model)}` : ''}` : 'create/model'
      if (route.section === 'providers') return route.family === 'harness' ? 'create/provider/harness' : 'create/provider'
      if (route.section === 'skills') return 'create/skill'
      return route.type ? `create/tool/${e(route.type)}` : 'create/tool'
  }
}
