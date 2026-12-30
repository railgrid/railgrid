import { describe, expect, it } from 'vitest'
import { activeSectionTab, parseRoute, routePath, type Route } from './routes'

describe('routes', () => {
  it('parses the pages', () => {
    expect(parseRoute('')).toEqual({ page: 'on-call' })
    expect(parseRoute(undefined)).toEqual({ page: 'on-call' })
    expect(parseRoute('on-call')).toEqual({ page: 'on-call' })
    expect(parseRoute('rotas')).toEqual({ page: 'list' })
    expect(parseRoute('new')).toEqual({ page: 'create' })
    expect(parseRoute('rotas/platform')).toEqual({ page: 'detail', name: 'platform' })
    expect(parseRoute('rotas/platform?tab=x')).toEqual({ page: 'detail', name: 'platform' })
    expect(parseRoute('somewhere/else/entirely')).toEqual({ page: 'on-call' })
    expect(parseRoute('rotas/%E0%A4%A')).toEqual({ page: 'list' })
  })
  it('round-trips', () => {
    const routes: Route[] = [{ page: 'on-call' }, { page: 'list' }, { page: 'create' }, { page: 'detail', name: 'a-b' }]
    for (const route of routes) expect(parseRoute(routePath(route))).toEqual(route)
  })
  it('names the pages and the resource route spec.ui declares', () => {
    expect(routePath({ page: 'on-call' })).toBe('on-call')
    expect(routePath({ page: 'list' })).toBe('rotas')
    expect(routePath({ page: 'detail', name: 'x' })).toBe('rotas/x')
  })
  it('maps top-level routes to section tabs and hides tabs on create/detail', () => {
    expect(activeSectionTab({ page: 'on-call' })).toBe('on-call')
    expect(activeSectionTab({ page: 'list' })).toBe('rotas')
    expect(activeSectionTab({ page: 'create' })).toBeNull()
    expect(activeSectionTab({ page: 'detail', name: 'platform' })).toBeNull()
  })
})
