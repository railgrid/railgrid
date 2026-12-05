// The workbench's attachments: what the transcript needs to show a file a
// message carried, or a screenshot a preview check took, without knowing
// how the bytes are read. The workbench provides the loader; the rows and
// messages deep in the transcript inject it.

import type { InjectionKey } from 'vue'
import type { AgentKitAttachmentReceipt } from '@portal/agentkit/composer'
import type { AttachmentReceipt } from './types'

// AttachmentLoader reads one of the viewer's attachments of the project.
export type AttachmentLoader = (id: string, signal: AbortSignal) => Promise<Blob>

export const ATTACHMENT_LOADER: InjectionKey<AttachmentLoader | null> = Symbol('apps-assistant-attachment-loader')

// agentKitReceipt is a receipt as AgentKit's chips and previews take it.
export function agentKitReceipt(receipt: AttachmentReceipt): AgentKitAttachmentReceipt {
  return {
    id: receipt.id, filename: receipt.filename, contentType: receipt.contentType,
    sizeBytes: receipt.sizeBytes, sha256: receipt.sha256, createdAt: receipt.createdAt,
  }
}

// receiptsOf is the receipts of ids the viewer knows, in the message's order;
// an id without one (another person's upload, a list not loaded yet) is
// left out.
export function receiptsOf(ids: readonly string[] | undefined, known: ReadonlyMap<string, AttachmentReceipt>): AgentKitAttachmentReceipt[] {
  const out: AgentKitAttachmentReceipt[] = []
  for (const id of ids ?? []) {
    const receipt = known.get(id)
    if (receipt) out.push(agentKitReceipt(receipt))
  }
  return out
}

// isAttachmentReceipt checks an upload's answer before the composer keeps it.
export function isAttachmentReceipt(value: unknown): value is AttachmentReceipt {
  if (!value || typeof value !== 'object') return false
  const v = value as Record<string, unknown>
  return typeof v.id === 'string' && !!v.id && typeof v.filename === 'string' && typeof v.contentType === 'string' &&
    typeof v.sizeBytes === 'number' && typeof v.sha256 === 'string'
}
