import { describe, expect, it } from 'vitest'
import { parseRoute, routePath, type Route } from './routes'

describe('parseRoute', () => {
  it('maps every page the add-on has', () => {
    expect(parseRoute('')).toEqual({ section: 'models', view: 'list' })
    expect(parseRoute('models')).toEqual({ section: 'models', view: 'list' })
    expect(parseRoute('models/gpt-5')).toEqual({ section: 'models', view: 'detail', name: 'gpt-5' })
    expect(parseRoute('create/model')).toEqual({ section: 'models', view: 'create' })
    expect(parseRoute('create/model/openai')).toEqual({ section: 'models', view: 'create', provider: 'openai' })
    expect(parseRoute('create/model/openrouter/anthropic%2Fclaude')).toEqual({ section: 'models', view: 'create', provider: 'openrouter', model: 'anthropic/claude' })
    expect(parseRoute('create/model/openrouter/anthropic/claude')).toEqual({ section: 'models', view: 'create', provider: 'openrouter', model: 'anthropic/claude' })
    expect(parseRoute('providers')).toEqual({ section: 'providers', view: 'list' })
    expect(parseRoute('providers/open%20ai')).toEqual({ section: 'providers', view: 'detail', name: 'open ai' })
    expect(parseRoute('create/provider')).toEqual({ section: 'providers', view: 'create', family: 'chat' })
    expect(parseRoute('create/provider/harness')).toEqual({ section: 'providers', view: 'create', family: 'harness' })
    expect(parseRoute('/skills/')).toEqual({ section: 'skills', view: 'list' })
    expect(parseRoute('skills/review')).toEqual({ section: 'skills', view: 'list', name: 'review' })
    expect(parseRoute('skills/review/edit')).toEqual({ section: 'skills', view: 'edit', name: 'review' })
    expect(parseRoute('skills/system%3Abuild-app')).toEqual({ section: 'skills', view: 'list', name: 'system:build-app' })
    expect(parseRoute('skills/addon%3Aworksuite%2Fworksuite-slides')).toEqual({ section: 'skills', view: 'list', name: 'addon:worksuite/worksuite-slides' })
    expect(parseRoute('skills/addon:worksuite/worksuite-slides')).toEqual({ section: 'skills', view: 'list', name: 'addon:worksuite/worksuite-slides' })
    expect(parseRoute('skills/addon:worksuite/edit')).toEqual({ section: 'skills', view: 'list', name: 'addon:worksuite/edit' })
    expect(parseRoute('create/skill')).toEqual({ section: 'skills', view: 'create' })
    expect(parseRoute('tools')).toEqual({ section: 'tools', view: 'list' })
    expect(parseRoute('tools/gh')).toEqual({ section: 'tools', view: 'detail', name: 'gh' })
    expect(parseRoute('create/tool')).toEqual({ section: 'tools', view: 'create' })
    expect(parseRoute('create/tool/mcp')).toEqual({ section: 'tools', view: 'create', type: 'mcp' })
  })

  it('lands on the models for anything else', () => {
    expect(parseRoute('nonsense/deep')).toEqual({ section: 'models', view: 'list' })
    expect(parseRoute('create/nothing')).toEqual({ section: 'models', view: 'list' })
  })

  it('round-trips through routePath', () => {
    const routes: Route[] = [
      { section: 'models', view: 'list' },
      { section: 'models', view: 'detail', name: 'a b' },
      { section: 'models', view: 'create', provider: 'p' },
      { section: 'models', view: 'create', provider: 'p', model: 'org/m:1' },
      { section: 'providers', view: 'create', family: 'harness' },
      { section: 'providers', view: 'detail', name: 'p' },
      { section: 'skills', view: 'list', name: 's' },
      { section: 'skills', view: 'list', name: 'addon:worksuite/worksuite-slides' },
      { section: 'skills', view: 'edit', name: 's' },
      { section: 'skills', view: 'create' },
      { section: 'tools', view: 'create', type: 'github' },
      { section: 'tools', view: 'detail', name: 't' },
    ]
    for (const route of routes) expect(parseRoute(routePath(route))).toEqual(route)
  })
})
