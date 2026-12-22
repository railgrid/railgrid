import type { AgentKitAttachmentTransport } from './AIConversationComposer.vue'

// An attachment id the server accepts as clientAttachmentID
// (ai/assistant/attachments ValidateID); anything else lets the server pick one.
export const ATTACHMENT_CLIENT_ID_RE = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/

export const ATTACHMENT_STORAGE_UNAVAILABLE_MESSAGE =
  'File attachments are not available: the agents add-on has no attachment storage configured.'

/** HTTP failure from the agents attachment verb, preserving status code. */
export class AttachmentHTTPError extends Error {
  readonly status: number

  constructor(status: number, message: string) {
    super(message)
    this.name = 'AttachmentHTTPError'
    this.status = status
  }
}

export function agentAttachmentsBasePath(cluster: string, agent: string): string {
  return `/clusters/${encodeURIComponent(cluster)}/apis/agents.ai.railgrid.ai/v1alpha1/agents/${encodeURIComponent(agent)}/attachments`
}

export function buildAttachmentUploadForm(sessionID: string, file: File, clientID?: string): FormData {
  const form = new FormData()
  form.set('sessionID', sessionID)
  form.set('draft', 'true')
  if (clientID && ATTACHMENT_CLIENT_ID_RE.test(clientID)) {
    form.set('clientAttachmentID', clientID)
  }
  form.set('file', file, file.name)
  return form
}

async function readAttachmentErrorMessage(response: Response): Promise<string> {
  try {
    const body = (await response.json()) as { message?: string; error?: { message?: string } }
    return body?.error?.message || body?.message || `Attachment request failed (${response.status}).`
  } catch {
    return `Attachment request failed (${response.status}).`
  }
}

export interface AgentAttachmentTransportOptions {
  fetch: (path: string, init?: RequestInit) => Promise<Response>
  cluster: string
  agent: string
  sessionID: string
  ensureAgent?: () => Promise<string>
  onStorageUnavailable?: (message: string) => void
  removeOwnerDraftReceipt?: (scopeKey: string, attachmentID: string) => boolean | Promise<boolean>
}

export function createAgentAttachmentTransport(options: AgentAttachmentTransportOptions): AgentKitAttachmentTransport {
  let resolvedAgent = options.agent
  return {
    upload: async (file, signal, clientID) => {
      if (options.ensureAgent) {
        resolvedAgent = (await options.ensureAgent()) || resolvedAgent
        if (signal?.aborted) {
          throw new DOMException('Aborted', 'AbortError')
        }
      }
      const baseURL = agentAttachmentsBasePath(options.cluster, resolvedAgent)
      const form = buildAttachmentUploadForm(options.sessionID, file, clientID)
      const response = await options.fetch(baseURL, {
        method: 'POST',
        headers: { Accept: 'application/json' },
        body: form,
        signal,
      })
      if (!response.ok) {
        if (response.status === 501) {
          options.onStorageUnavailable?.(ATTACHMENT_STORAGE_UNAVAILABLE_MESSAGE)
          throw new AttachmentHTTPError(501, ATTACHMENT_STORAGE_UNAVAILABLE_MESSAGE)
        }
        throw new AttachmentHTTPError(response.status, await readAttachmentErrorMessage(response))
      }
      return await response.json()
    },
    delete: async (attachmentID) => {
      const baseURL = agentAttachmentsBasePath(options.cluster, resolvedAgent)
      const url = `${baseURL}/${encodeURIComponent(attachmentID)}?sessionID=${encodeURIComponent(options.sessionID)}`
      const response = await options.fetch(url, {
        method: 'DELETE',
        headers: { Accept: 'application/json' },
      })
      if (!response.ok && response.status !== 404) {
        throw new AttachmentHTTPError(response.status, await readAttachmentErrorMessage(response))
      }
    },
    isNotFoundError: (error) =>
      typeof error === 'object' && error !== null && (error as { status?: unknown }).status === 404,
    ...(options.removeOwnerDraftReceipt ? { removeOwnerDraftReceipt: options.removeOwnerDraftReceipt } : {}),
  }
}
