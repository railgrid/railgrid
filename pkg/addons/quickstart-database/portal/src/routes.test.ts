import { describe, expect, it } from 'vitest'
import { parseRoute, routePath, type Route } from './routes'

describe('routes', () => {
  it('parses the pages', () => {
    expect(parseRoute('')).toEqual({ page: 'list' })
    expect(parseRoute(undefined)).toEqual({ page: 'list' })
    expect(parseRoute('guestbooks')).toEqual({ page: 'list' })
    expect(parseRoute('new')).toEqual({ page: 'create' })
    expect(parseRoute('guestbooks/hello')).toEqual({ page: 'detail', name: 'hello' })
    expect(parseRoute('guestbooks/new')).toEqual({ page: 'detail', name: 'new' })
    expect(parseRoute('guestbooks/hello?tab=x')).toEqual({ page: 'detail', name: 'hello' })
    expect(parseRoute('somewhere/else/entirely')).toEqual({ page: 'list' })
    expect(parseRoute('guestbooks/%E0%A4%A')).toEqual({ page: 'list' })
  })
  it('round-trips', () => {
    const routes: Route[] = [{ page: 'list' }, { page: 'create' }, { page: 'detail', name: 'a-b' }]
    for (const route of routes) expect(parseRoute(routePath(route))).toEqual(route)
  })
  it('names the resource route spec.ui declares', () => {
    expect(routePath({ page: 'detail', name: 'x' })).toBe('guestbooks/x')
  })
})
