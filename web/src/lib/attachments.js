// Attachment helpers for the Playground: an attachment item is either an
// inline File (bytes sent in the A2A message) or a shared-file reference (id +
// uri resolved by the server against the caller's own files).
import { fileToBase64 } from './api.js'

export const DEFAULT_MIME = 'application/octet-stream'

export function attachmentItemKey() {
  return `att-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`
}

/** One A2A file part for an attachment item, or null when it carries nothing. */
export async function attachmentPart(item) {
  if (!item) return null
  const name = item.name || item.file?.name || 'attachment'
  const mimeType = item.mime || item.file?.type || DEFAULT_MIME
  if (item.kind === 'uri') {
    if (!item.uri) return null
    return { type: 'file', file: { name, mimeType, uri: item.uri } }
  }
  if (!item.file) return null
  return {
    type: 'file',
    file: {
      name,
      mimeType,
      bytes: await fileToBase64(item.file),
    },
  }
}

/** The A2A file parts for every attachment item, in the order shown. */
export async function buildAttachmentParts(items = []) {
  const parts = []
  for (const item of items || []) {
    const part = await attachmentPart(item)
    if (part) parts.push(part)
  }
  return parts
}
