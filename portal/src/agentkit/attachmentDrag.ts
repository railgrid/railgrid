/** True when a drag carries OS files (not text or an in-page element). */
export function dragCarriesFiles(event: Pick<DragEvent, 'dataTransfer'>): boolean {
  return Array.from(event.dataTransfer?.types ?? []).includes('Files')
}

export interface AttachmentDropPolicy {
  blocked: boolean
  attachmentsAvailable: boolean
  unavailableReason?: string
}

/** True when dropping OS files onto the composer should show the active drop highlight. */
export function shouldHighlightFileDrop(policy: AttachmentDropPolicy): boolean {
  return !policy.blocked && policy.attachmentsAvailable
}

/** Browser dragover dropEffect for file drags. Keeps 'copy' when an unavailable reason is configured so the drop event still fires and surfaces feedback. */
export function fileDragDropEffect(policy: AttachmentDropPolicy): 'copy' | 'none' {
  if (policy.blocked) return 'none'
  if (!policy.attachmentsAvailable && !policy.unavailableReason?.trim()) return 'none'
  return 'copy'
}

/** Reason to surface on file drop or image-only paste when attachments are unavailable, or '' when silent/allowed. */
export function unavailableAttachmentFeedback(
  policy: AttachmentDropPolicy,
  options: { hasPlainText?: boolean } = {},
): string {
  if (policy.blocked || policy.attachmentsAvailable || options.hasPlainText) return ''
  return policy.unavailableReason?.trim() || ''
}

/** Files from a drop. Folders are skipped (they arrive as zero-byte File objects). */
export function droppedFiles(dataTransfer: DataTransfer | null | undefined): { files: File[]; skippedFolders: number } {
  if (!dataTransfer) return { files: [], skippedFolders: 0 }
  const items = Array.from(dataTransfer.items ?? []).filter((item) => item.kind === 'file')
  if (items.length && items.every((item) => typeof item.webkitGetAsEntry === 'function')) {
    const files: File[] = []
    let skippedFolders = 0
    for (const item of items) {
      if (item.webkitGetAsEntry()?.isDirectory) {
        skippedFolders += 1
        continue
      }
      const file = item.getAsFile()
      if (file) files.push(file)
    }
    return { files, skippedFolders }
  }
  return { files: Array.from(dataTransfer.files ?? []), skippedFolders: 0 }
}
