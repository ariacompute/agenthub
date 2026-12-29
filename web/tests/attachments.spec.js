import { afterEach, describe, expect, it, vi } from 'vitest'
import { attachmentPart, buildAttachmentParts } from '../src/lib/attachments.js'
import {
  MAX_A2A_BODY,
  fileToBase64,
  filesUrl,
  listFiles,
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
