/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

import { kubeVerbPath } from './kube'

export const EMBED_PROTOCOL = 'railgrid.embed.v1' as const
const APPS_PROJECTS_REF = { group: 'apps.ai.railgrid.ai', version: 'v1alpha1', resource: 'projects' } as const
const APPS_STUDIOS_REF = { group: 'apps.ai.railgrid.ai', version: 'v1alpha1', resource: 'studios' } as const
const STUDIO_NAME = 'studio'
export const MIN_EMBED_HEIGHT = 120
export const MAX_EMBED_HEIGHT = 1400
export const DEFAULT_EMBED_HEIGHT = 360
export const MAX_PROPS_BYTES = 8 * 1024
export const MAX_PROPOSAL_BYTES = 16 * 1024

export type ProjectEmbedSurface = 'document' | 'slides'
export type ProjectEmbedMode = 'view' | 'edit'
export type ProjectEmbedTheme = 'light' | 'dark'

export interface ProjectEmbedPropSchema {
  type: 'string' | 'number' | 'integer' | 'boolean'
  title?: string
  description?: string
  default?: string | number | boolean
  enum?: Array<string | number | boolean>
  minimum?: number
  maximum?: number
  minLength?: number
  maxLength?: number
}

export interface ProjectEmbedPropsSchema {
  type: 'object'
  additionalProperties?: boolean
  properties?: Record<string, ProjectEmbedPropSchema>
}

export interface ProjectEmbedWidget {
  id: string
  title: string
  description?: string
  route: string
  defaultHeight?: 'auto' | number
  props?: ProjectEmbedPropsSchema
}

export interface ProjectEmbedInfo {
  projectName: string
  projectUID: string
  displayName: string
  promoted: boolean
  ready: boolean
  accessAllowed: boolean
  accessReason?: string
  url?: string
  origin?: string
  publishingMode?: 'public' | 'restricted' | 'private'
  manifestVersion?: number
  manifestDigest?: string
  widgets?: ProjectEmbedWidget[]
}

export interface EmbeddableProjectItem {
  projectName: string
  projectUID: string
  displayName: string
  promoted: boolean
  ready: boolean
  accessAllowed: boolean
  accessReason?: string
  url?: string
  origin?: string
  publishingMode?: 'public' | 'restricted' | 'private'
  manifestVersion?: number
  widgetCount: number
  widgets?: ProjectEmbedWidget[]
}

export interface ProjectEmbedProposal {
  markdown: string
  title?: string
}

export interface ProjectEmbedContext {
  cluster: string
  theme: ProjectEmbedTheme
  fetch: (input: string, init?: RequestInit) => Promise<Response>
  navigateTo?: (target: { addon: string; path?: string }, options?: { replace?: boolean }) => boolean
  hrefFor?: (target: { addon: string; path?: string }) => string | null
}

export type IncomingEmbedMessage =
  | { type: 'embed:ready'; capabilities: string[] }
  | { type: 'embed:resize'; height: number }
  | { type: 'embed:props-update'; props: Record<string, unknown> }
  | { type: 'embed:propose-summary'; proposal: ProjectEmbedProposal }

const textEncoder = new TextEncoder()

function isPlainRecord(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === 'object' && !Array.isArray(value)
}

function utf8ByteLength(value: string): number {
  return textEncoder.encode(value).byteLength
}

export function clampEmbedHeight(height: unknown, fallback = DEFAULT_EMBED_HEIGHT): number {
  if (typeof height !== 'number' || !Number.isFinite(height)) {
    return fallback
  }
  return Math.max(MIN_EMBED_HEIGHT, Math.min(MAX_EMBED_HEIGHT, Math.round(height)))
}

export function validateRelativeRoute(route: string): string | null {
  if (!route || route.length > 256 || !route.startsWith('/') || route.startsWith('//')) {
    return null
  }
  if (/[?#\\'"\s\u0000-\u001f\u007f]/.test(route)) {
    return null
  }
  for (const segment of route.slice(1).split('/')) {
    if (segment === '.' || segment === '..') {
      return null
    }
    let decoded: string
    try {
      decoded = decodeURIComponent(segment)
    } catch {
      return null
    }
    if (
      decoded === '.' ||
      decoded === '..' ||
      /[/?#\\'"\s\u0000-\u001f\u007f]/.test(decoded)
    ) {
      return null
    }
  }
  return route
}

export function resolveEmbedIframeURL(
  info: ProjectEmbedInfo,
  target: { widgetId?: string; route?: string },
): { url: string; origin: string; widget?: ProjectEmbedWidget; error?: string } {
  if (!info.promoted) {
    return { url: '', origin: '', error: 'This project has not been promoted to production.' }
  }
  if (!info.accessAllowed) {
    return { url: '', origin: '', error: 'Access to this production project is restricted.' }
  }
  if (!info.ready || !info.url || !info.origin) {
    return { url: '', origin: '', error: 'The production app is still provisioning or unavailable.' }
  }

  let routePath = '/'
  let matchedWidget: ProjectEmbedWidget | undefined
  if (target.widgetId) {
    matchedWidget = info.widgets?.find(w => w.id === target.widgetId)
    if (!matchedWidget) {
      return { url: '', origin: '', error: `Widget "${target.widgetId}" is not declared in the promoted manifest.` }
    }
    const safeWidgetRoute = validateRelativeRoute(matchedWidget.route)
    if (!safeWidgetRoute) {
      return { url: '', origin: '', error: `Widget "${target.widgetId}" declares an invalid route.` }
    }
    routePath = safeWidgetRoute
  } else if (target.route) {
    const safeRoute = validateRelativeRoute(target.route)
    if (!safeRoute) {
      return { url: '', origin: '', error: 'Invalid embed route.' }
    }
    routePath = safeRoute
  }

  const base = info.url.replace(/\/+$/, '')
  const joined = routePath === '/' ? `${base}/` : `${base}${routePath}`
  let parsed: URL
  try {
    parsed = new URL(joined)
  } catch {
    return { url: '', origin: '', error: 'Invalid production embed URL.' }
  }
  if ((parsed.protocol !== 'https:' && parsed.protocol !== 'http:') || parsed.origin !== info.origin) {
    return { url: '', origin: '', error: 'Invalid production embed URL.' }
  }
  return {
    url: joined,
    origin: info.origin,
    ...(matchedWidget ? { widget: matchedWidget } : {}),
  }
}

export function parseIncomingEmbedMessage(
  event: { origin: string; source: unknown; data: unknown },
  expectedOrigin: string,
  expectedSource: unknown,
): IncomingEmbedMessage | null {
  if (!expectedOrigin || !expectedSource || event.origin !== expectedOrigin || event.source !== expectedSource) {
    return null
  }
  const data = event.data
  if (!isPlainRecord(data) || data.protocol !== EMBED_PROTOCOL || typeof data.type !== 'string') {
    return null
  }
  const payload = isPlainRecord(data.payload) ? data.payload : {}

  switch (data.type) {
    case 'embed:ready': {
      const caps = Array.isArray(payload.capabilities)
        ? payload.capabilities.filter((c): c is string => typeof c === 'string')
        : []
      return { type: 'embed:ready', capabilities: caps }
    }
    case 'embed:resize': {
      if (typeof payload.height !== 'number' || !Number.isFinite(payload.height)) {
        return null
      }
      return { type: 'embed:resize', height: clampEmbedHeight(payload.height) }
    }
    case 'embed:props-update': {
      if (!isPlainRecord(payload.props)) {
        return null
      }
      let serialized: string | undefined
      try {
        serialized = JSON.stringify(payload.props)
      } catch {
        return null
      }
      if (typeof serialized !== 'string' || utf8ByteLength(serialized) > MAX_PROPS_BYTES) {
        return null
      }
      return { type: 'embed:props-update', props: payload.props }
    }
    case 'embed:propose-summary': {
      if (typeof payload.markdown !== 'string' || payload.markdown.trim() === '') {
        return null
      }
      if (utf8ByteLength(payload.markdown) > MAX_PROPOSAL_BYTES) {
        return null
      }
      const title = typeof payload.title === 'string' && payload.title.trim() !== ''
        ? payload.title.trim().slice(0, 120)
        : undefined
      return {
        type: 'embed:propose-summary',
        proposal: { markdown: payload.markdown, ...(title ? { title } : {}) },
      }
    }
    default:
      return null
  }
}

export function buildHostEmbedMessage(
  type: 'embed:init' | 'embed:theme' | 'embed:mode' | 'embed:props',
  payload: Record<string, unknown>,
) {
  return {
    protocol: EMBED_PROTOCOL,
    type,
    payload,
  }
}

export class ProjectEmbedRequestError extends Error {
  readonly status: number
  readonly code: string

  constructor(status: number, code: string, message: string) {
    super(message)
    this.status = status
    this.code = code
  }
}

async function decodeVerbResponse<T>(resp: Response): Promise<T> {
  const text = await resp.text()
  let parsed: { result?: T; error?: { code?: string; message?: string } } | null = null
  try {
    parsed = text ? JSON.parse(text) : null
  } catch {
    parsed = null
  }
  if (!resp.ok || parsed?.error) {
    const code = parsed?.error?.code || `HTTP_${resp.status}`
    const message = parsed?.error?.message || `Request failed with status ${resp.status}`
    throw new ProjectEmbedRequestError(resp.status, code, message)
  }
  if (!parsed || parsed.result === undefined) {
    throw new ProjectEmbedRequestError(resp.status, 'InvalidResponse', 'Empty verb result')
  }
  return parsed.result
}

export async function fetchProjectEmbed(
  ctx: Pick<ProjectEmbedContext, 'cluster' | 'fetch'>,
  projectName: string,
  expectedUID?: string,
): Promise<ProjectEmbedInfo> {
  const url = kubeVerbPath(ctx.cluster, APPS_PROJECTS_REF, projectName, 'embed', {
    query: expectedUID ? { expectedUID } : undefined,
  })
  const resp = await ctx.fetch(url, { method: 'GET' })
  return decodeVerbResponse<ProjectEmbedInfo>(resp)
}

export async function fetchEmbeddableProjects(
  ctx: Pick<ProjectEmbedContext, 'cluster' | 'fetch'>,
): Promise<EmbeddableProjectItem[]> {
  const url = kubeVerbPath(ctx.cluster, APPS_STUDIOS_REF, STUDIO_NAME, 'embeddable-project-list')
  const resp = await ctx.fetch(url, { method: 'GET' })
  const data = await decodeVerbResponse<{ items?: EmbeddableProjectItem[] }>(resp)
  return Array.isArray(data.items) ? data.items : []
}
