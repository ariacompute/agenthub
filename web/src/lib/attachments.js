// Attachment helpers for the Playground: an attachment item is either an
// inline File (bytes sent in the A2A message) or a shared-file reference (id +
// uri resolved by the server against the caller's own files).
import { fileToBase64, filesUrl, uploadFile } from './api.js'

export const DEFAULT_MIME = 'application/octet-stream'

export function attachmentItemKey() {
  return `att-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`
}

/** One picker item for a File the person chose. */
export function attachmentFromFile(file) {
  return {
    key: attachmentItemKey(),
    kind: 'file',
    name: file.name,
    size: file.size,
    mime: file.type || DEFAULT_MIME,
    file,
  }
}

/** Appends picked files to the current list without touching the original. */
export function appendAttachmentFiles(items = [], files = []) {
  const next = items.slice()
  for (const file of files || []) next.push(attachmentFromFile(file))
  return next
}

/** The uploaded (URI) item for an inline item plus its /api/files metadata. */
export function uploadedAttachmentItem(item, meta) {
  return {
    key: item.key,
    kind: 'uri',
    name: meta.name || item.name,
    size: meta.size ?? item.size,
    mime: meta.mime || item.mime,
    id: meta.id,
    uri: filesUrl(meta.id),
  }
}

/**
 * Uploads every inline item one at a time (the files endpoint takes a single
 * file per request) and keeps failed items inline so they can still be sent or
 * retried. Returns the new item list and the last machine readable error code.
 */
export async function uploadAttachments(items, upload = uploadFile) {
  const next = []
  let error = ''
  for (const item of items || []) {
    if (!item || item.kind !== 'file' || !item.file) {
      next.push(item)
      continue
    }
    try {
      const meta = await upload(item.file)
      next.push(uploadedAttachmentItem(item, meta))
    } catch (uploadError) {
      next.push(item)
      error = uploadError?.code || 'internal_error'
    }
  }
  return { items: next, error }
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
