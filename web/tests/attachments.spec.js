import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  appendAttachmentFiles,
  attachmentFromFile,
  attachmentPart,
  buildAttachmentParts,
  uploadedAttachmentItem,
  uploadAttachments,
} from '../src/lib/attachments.js'
import {
  MAX_A2A_BODY,
  MAX_INLINE_ATTACHMENT_BYTES,
  fileToBase64,
  filesUrl,
  listFiles,
  request,
  resumeTask,
  sendTask,
  streamTask,
  uploadFile,
} from '../src/lib/api.js'

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

const jsonResponse = (payload, status = 200) => ({
  ok: status >= 200 && status < 300,
  status,
  text: async () => JSON.stringify(payload),
})

function fakeFile(name, type, bytes) {
  return {
    name,
    type,
    size: bytes.length,
    arrayBuffer: async () => bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength),
  }
}

describe('attachment parts', () => {
  it('encodes an inline file as a base64 file part', async () => {
    const file = fakeFile('notes.txt', 'text/plain', new TextEncoder().encode('hello'))
    const parts = await buildAttachmentParts([{ kind: 'file', name: 'notes.txt', mime: 'text/plain', file }])
    expect(parts).toEqual([
      { type: 'file', file: { name: 'notes.txt', mimeType: 'text/plain', bytes: 'aGVsbG8=' } },
    ])
  })

  it('sends a shared-file reference as a uri file part', async () => {
    const parts = await buildAttachmentParts([
      { kind: 'uri', name: 'big.pdf', mime: 'application/pdf', uri: filesUrl('file_1') },
    ])
    expect(parts).toEqual([
      { type: 'file', file: { name: 'big.pdf', mimeType: 'application/pdf', uri: '/api/files/file_1/content' } },
    ])
  })

  it('defaults the mime type and skips empty items', async () => {
    const file = fakeFile('blob.bin', '', new TextEncoder().encode('x'))
    const parts = await buildAttachmentParts([null, { kind: 'file', file }, { kind: 'uri' }])
    expect(parts).toHaveLength(1)
    expect(parts[0].file.mimeType).toBe('application/octet-stream')
    expect(await attachmentPart({ kind: 'uri', uri: '' })).toBeNull()
  })

  it('encodes payloads larger than one chunk without stack overflow', async () => {
    const bytes = new Uint8Array(0x8000 * 2 + 7).fill(65)
    const encoded = await fileToBase64(fakeFile('big.txt', 'text/plain', bytes))
    expect(encoded.length).toBeGreaterThan(0x8000)
    expect(encoded.startsWith('QUFB')).toBe(true)
  })
})

describe('attachment upload client', () => {
  class FakeFormData {
    constructor() {
      this.entries = new Map()
    }

    append(key, value) {
      this.entries.set(key, value)
    }

    get(key) {
      return this.entries.get(key)
    }
  }

  it('posts multipart form data without a JSON content type', async () => {
    vi.stubGlobal('FormData', FakeFormData)
    const fetchMock = vi.fn(async () => jsonResponse({ id: 'file_1', name: 'a.txt' }, 201))
    vi.stubGlobal('fetch', fetchMock)
    const file = fakeFile('a.txt', 'text/plain', new TextEncoder().encode('hi'))
    const meta = await uploadFile(file)
    expect(meta.id).toBe('file_1')
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe('/api/files')
    expect(init.method).toBe('POST')
    expect(init.headers['Content-Type']).toBeUndefined()
    expect(init.body).toBeInstanceOf(FakeFormData)
    expect(init.body.get('file')).toBe(file)
  })

  it('keeps the server code when the file store is disabled', async () => {
    vi.stubGlobal('FormData', FakeFormData)
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse({ code: 'files_disabled' }, 503)))
    const file = fakeFile('a.txt', 'text/plain', new TextEncoder().encode('hi'))
    await expect(uploadFile(file)).rejects.toMatchObject({ code: 'files_disabled', status: 503 })
  })

  it('lists shared files and encodes ids in content urls', async () => {
    const fetchMock = vi.fn(async () => jsonResponse({ files: [], maxBytes: 100, backend: 'local' }))
    vi.stubGlobal('fetch', fetchMock)
    await listFiles()
    expect(fetchMock.mock.calls[0][0]).toBe('/api/files')
    expect(filesUrl('a/b')).toBe('/api/files/a%2Fb/content')
  })
})

describe('attachment A2A payloads', () => {
  const filePart = { type: 'file', file: { name: 'a.txt', mimeType: 'text/plain', bytes: 'aGk=' } }

  it('appends file parts after the text part', async () => {
    const fetchMock = vi.fn(async () => jsonResponse({ result: { id: 'task-1' } }))
    vi.stubGlobal('fetch', fetchMock)
    await sendTask({ resourceId: 'r1', text: 'read this', parts: [filePart] })
    const params = JSON.parse(fetchMock.mock.calls[0][1].body).params
    expect(params.message.parts).toEqual([{ type: 'text', text: 'read this' }, filePart])
    expect(params.metadata).toEqual({ resourceId: 'r1' })
  })

  it('carries file parts on the streaming path too', async () => {
    const body = { getReader: () => ({ read: async () => ({ done: true }), cancel: async () => {} }) }
    const fetchMock = vi.fn(async () => ({ ok: true, status: 200, body }))
    vi.stubGlobal('fetch', fetchMock)
    await streamTask({ resourceId: 'r1', text: 'go', parts: [filePart] }, () => {})
    const payload = JSON.parse(fetchMock.mock.calls[0][1].body)
    expect(payload.method).toBe('message/stream')
    expect(payload.params.message.parts).toEqual([{ type: 'text', text: 'go' }, filePart])
  })

  it('rejects a body over the 1 MiB cap before sending', async () => {
    const fetchMock = vi.fn()
    vi.stubGlobal('fetch', fetchMock)
    const huge = {
      type: 'file',
      file: { name: 'big.bin', mimeType: 'application/octet-stream', bytes: 'A'.repeat(MAX_A2A_BODY) },
    }
    await expect(sendTask({ resourceId: 'r1', text: 'go', parts: [huge] })).rejects.toMatchObject({
      code: 'file_too_large',
    })
    await expect(streamTask({ resourceId: 'r1', text: 'go', parts: [huge] }, () => {})).rejects.toMatchObject({
      code: 'file_too_large',
    })
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('passes file parts through resume', async () => {
    const fetchMock = vi.fn(async () => jsonResponse({ id: 'task-1' }))
    vi.stubGlobal('fetch', fetchMock)
    await resumeTask('task-1', 'continue', [filePart])
    const payload = JSON.parse(fetchMock.mock.calls[0][1].body)
    expect(payload.message.parts).toEqual([{ type: 'text', text: 'continue' }, filePart])
  })
})

describe('attachment items', () => {
  it('builds an inline item with a default mime type and a unique key', () => {
    const file = fakeFile('blob.bin', '', new TextEncoder().encode('x'))
    const item = attachmentFromFile(file)
    expect(item).toMatchObject({
      kind: 'file',
      name: 'blob.bin',
      size: 1,
      mime: 'application/octet-stream',
      file,
    })
    expect(item.key).toMatch(/^att-/)
    expect(attachmentFromFile(file).key).not.toBe(item.key)
  })

  it('appends picked files without mutating the current list', () => {
    const existing = { key: 'att-keep', kind: 'uri', name: 'a.txt', uri: filesUrl('file_1') }
    const list = [existing]
    const next = appendAttachmentFiles(list, [
      fakeFile('a.txt', 'text/plain', new TextEncoder().encode('hi')),
      fakeFile('b.png', 'image/png', new Uint8Array([1, 2, 3])),
    ])
    expect(list).toEqual([existing])
    expect(next).toHaveLength(3)
    expect(next[0]).toBe(existing)
    expect(next[1]).toMatchObject({ kind: 'file', name: 'a.txt', size: 2, mime: 'text/plain' })
    expect(next[2]).toMatchObject({ kind: 'file', name: 'b.png', size: 3, mime: 'image/png' })
    expect(appendAttachmentFiles(undefined, null)).toEqual([])
  })

  it('derives the uploaded item uri and falls back to the picked metadata', () => {
    const item = {
      key: 'att-1',
      kind: 'file',
      name: 'notes.txt',
      size: 12,
      mime: 'text/plain',
      file: fakeFile('notes.txt', 'text/plain', new TextEncoder().encode('hello world!')),
    }
    expect(uploadedAttachmentItem(item, { id: 'file_9' })).toEqual({
      key: 'att-1',
      kind: 'uri',
      name: 'notes.txt',
      size: 12,
      mime: 'text/plain',
      id: 'file_9',
      uri: '/api/files/file_9/content',
    })
    expect(
      uploadedAttachmentItem(item, { id: 'file_9', name: 'stored.txt', size: 99, mime: 'text/markdown' }),
    ).toMatchObject({ name: 'stored.txt', size: 99, mime: 'text/markdown' })
  })
})

describe('attachment upload flow', () => {
  const fileItem = (name, type) => {
    const bytes = new TextEncoder().encode(name)
    return {
      key: `att-${name}`,
      kind: 'file',
      name,
      size: bytes.length,
      mime: type,
      file: fakeFile(name, type, bytes),
    }
  }

  it('uploads inline items in order and leaves already uploaded ones untouched', async () => {
    const uploaded = []
    const upload = vi.fn(async (file) => {
      uploaded.push(file.name)
      return { id: `file_${uploaded.length}`, name: file.name, size: file.size, mime: file.type }
    })
    const uriItem = {
      key: 'att-doc',
      kind: 'uri',
      name: 'doc.pdf',
      size: 42,
      mime: 'application/pdf',
      id: 'file_doc',
      uri: filesUrl('file_doc'),
    }
    const items = [fileItem('a.txt', 'text/plain'), uriItem, fileItem('c.png', 'image/png')]
    const { items: next, error } = await uploadAttachments(items, upload)
    expect(error).toBe('')
    expect(uploaded).toEqual(['a.txt', 'c.png'])
    expect(next.map((item) => item.key)).toEqual(['att-a.txt', 'att-doc', 'att-c.png'])
    expect(next[1]).toBe(uriItem)
    expect(next[0]).toMatchObject({
      kind: 'uri',
      id: 'file_1',
      name: 'a.txt',
      mime: 'text/plain',
      uri: '/api/files/file_1/content',
    })
    expect(next[2]).toMatchObject({ kind: 'uri', id: 'file_2', uri: '/api/files/file_2/content' })
  })

  it('keeps failed items inline and keeps the last machine readable error', async () => {
    const upload = vi.fn(async (file) => {
      if (file.name === 'bad1.txt') {
        throw Object.assign(new Error('files_disabled'), { code: 'files_disabled' })
      }
      if (file.name === 'bad2.txt') {
        throw Object.assign(new Error('boom'), { code: 'file_store_error' })
      }
      return { id: 'file_ok', name: file.name, size: file.size, mime: file.type }
    })
    const bad1 = fileItem('bad1.txt', 'text/plain')
    const good = fileItem('good.txt', 'text/plain')
    const bad2 = fileItem('bad2.txt', 'text/plain')
    const { items: next, error } = await uploadAttachments([bad1, good, bad2], upload)
    expect(upload).toHaveBeenCalledTimes(3)
    expect(error).toBe('file_store_error')
    expect(next[0]).toBe(bad1)
    expect(next[1]).toMatchObject({ kind: 'uri', id: 'file_ok' })
    expect(next[2]).toBe(bad2)
  })

  it('falls back to internal_error when an upload error carries no code', async () => {
    const upload = vi.fn(async () => {
      throw new Error('network down')
    })
    const item = fileItem('a.txt', 'text/plain')
    const { items: next, error } = await uploadAttachments([item], upload)
    expect(error).toBe('internal_error')
    expect(next).toEqual([item])
  })

  it('handles an empty list and skipped items without calling upload', async () => {
    const upload = vi.fn()
    expect(await uploadAttachments([], upload)).toEqual({ items: [], error: '' })
    const uriItem = { key: 'att-u', kind: 'uri', uri: '/api/files/file_1/content' }
    expect(await uploadAttachments([uriItem, null], upload)).toEqual({ items: [uriItem, null], error: '' })
    expect(upload).not.toHaveBeenCalled()
  })
})

describe('attachment payload edge cases', () => {
  it('falls back to the File name and type for a bare inline item', async () => {
    const file = fakeFile('note.txt', 'text/plain', new TextEncoder().encode('hi'))
    const part = await attachmentPart({ kind: 'file', file })
    expect(part).toEqual({
      type: 'file',
      file: { name: 'note.txt', mimeType: 'text/plain', bytes: 'aGk=' },
    })
    expect(await attachmentPart({ kind: 'file', name: 'x', mime: 'text/plain' })).toBeNull()
  })

  it('preserves mixed item order and skips empty entries', async () => {
    const file = fakeFile('note.txt', 'text/plain', new TextEncoder().encode('hi'))
    const parts = await buildAttachmentParts([
      { kind: 'uri', name: 'doc.pdf', mime: 'application/pdf', uri: filesUrl('file_1') },
      null,
      { kind: 'file', file },
      { kind: 'uri', name: 'blank.pdf', mime: 'application/pdf', uri: '' },
    ])
    expect(parts).toEqual([
      { type: 'file', file: { name: 'doc.pdf', mimeType: 'application/pdf', uri: '/api/files/file_1/content' } },
      { type: 'file', file: { name: 'note.txt', mimeType: 'text/plain', bytes: 'aGk=' } },
    ])
  })

  it('encodes an empty file to an empty base64 string', async () => {
    const encoded = await fileToBase64(fakeFile('empty.txt', 'text/plain', new Uint8Array(0)))
    expect(encoded).toBe('')
  })

  it('sends only the text part when no attachments are given', async () => {
    const fetchMock = vi.fn(async () => jsonResponse({ result: { id: 'task-1' } }))
    vi.stubGlobal('fetch', fetchMock)
    await sendTask({ resourceId: 'r1', text: 'hello', flow: 'two-step' })
    const params = JSON.parse(fetchMock.mock.calls[0][1].body).params
    expect(params.message).toEqual({ role: 'user', parts: [{ type: 'text', text: 'hello' }] })
    expect(params.metadata).toEqual({ resourceId: 'r1', flow: 'two-step' })
  })

  it('passes only the text part through resume without attachments', async () => {
    const fetchMock = vi.fn(async () => jsonResponse({ id: 'task-1' }))
    vi.stubGlobal('fetch', fetchMock)
    await resumeTask('task-1', 'continue')
    const payload = JSON.parse(fetchMock.mock.calls[0][1].body)
    expect(payload.message.parts).toEqual([{ type: 'text', text: 'continue' }])
  })

  it('sends a body under the 1 MiB cap and reports the cap as a constant', async () => {
    expect(MAX_A2A_BODY).toBe(1024 * 1024)
    expect(MAX_INLINE_ATTACHMENT_BYTES).toBe(700 << 10)
    const fetchMock = vi.fn(async () => jsonResponse({ result: { id: 'task-1' } }))
    vi.stubGlobal('fetch', fetchMock)
    // 700 KiB decoded fits the 700 KiB inline cap and stays under the wire cap.
    const bytes = btoa('A'.repeat(MAX_INLINE_ATTACHMENT_BYTES))
    const part = {
      type: 'file',
      file: { name: 'big.txt', mimeType: 'text/plain', bytes },
    }
    await sendTask({ resourceId: 'r1', text: 'go', parts: [part] })
    const sent = fetchMock.mock.calls[0][1].body
    expect(sent.length).toBeLessThanOrEqual(MAX_A2A_BODY)
    expect(JSON.parse(sent).params.message.parts[1]).toEqual(part)
  })

  it('rejects an inline file over 700 KiB decoded on both send paths before sending', async () => {
    // v32-N1: a 720 KiB file base64-encodes to ~983 KiB, which passes the 1 MiB
    // envelope check but is refused by the server's decoded inline limit.
    const fetchMock = vi.fn()
    vi.stubGlobal('fetch', fetchMock)
    const bytes = btoa('A'.repeat(MAX_INLINE_ATTACHMENT_BYTES + 1024))
    const part = { type: 'file', file: { name: 'too-big.txt', mimeType: 'text/plain', bytes } }
    await expect(sendTask({ resourceId: 'r1', text: 'go', parts: [part] })).rejects.toMatchObject({
      code: 'file_too_large',
    })
    await expect(streamTask({ resourceId: 'r1', text: 'go', parts: [part] }, () => {})).rejects.toMatchObject({
      code: 'file_too_large',
    })
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('sets the JSON content type by default and omits it for json:false', async () => {
    const fetchMock = vi.fn(async () => jsonResponse({ ok: true }))
    vi.stubGlobal('fetch', fetchMock)
    await request('/api/x', { method: 'POST', body: '{}' })
    expect(fetchMock.mock.calls[0][1].headers['Content-Type']).toBe('application/json')
    await request('/api/files', { method: 'POST', json: false, body: 'raw' })
    const init = fetchMock.mock.calls[1][1]
    expect(init.headers['Content-Type']).toBeUndefined()
    expect(init.credentials).toBe('include')
    expect(init.json).toBeUndefined()
    expect(init.timeoutMs).toBeUndefined()
    expect(init.body).toBe('raw')
  })
})

// v31-N4: the console has to pass parts to both resumeTask calls and offer a
// picker in both resume areas, not just on the initial send.
describe('resume attachments in the console', () => {
  const view = readFileSync(fileURLToPath(new URL('../src/views/PlaygroundView.vue', import.meta.url)), 'utf8')

  it('passes built attachment parts to both resumeTask calls', () => {
    const calls = view.match(/resumeTask\([^)]*\)/g) || []
    expect(calls).toHaveLength(2)
    expect(calls.every((call) => /\bparts\b/.test(call))).toBe(true)
  })

  it('renders an AttachmentPicker inside both resume areas', () => {
    const blocks = view.split('class="resume"').slice(1)
    expect(blocks).toHaveLength(2)
    for (const block of blocks) {
      expect(block).toContain('<AttachmentPicker')
    }
  })
})
