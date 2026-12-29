import {
  expectAvailable, expectRpcError, expectRpcOk, expectSseAvailable, expectStatus,
  expectTaskState, expectValue, requireState, skip,
} from '../../lib/assertions.js'
import { deleteIfExists } from '../../lib/cleanup.js'
import { startModelStub } from '../../lib/model-stub.js'
import { createResource, fileForm, messageParams, rpcBody } from '../fixtures.js'

/**
 * Attachments in the A2A data plane: inline base64 file parts and shared-file
 * URIs resolved for the caller. A stub model gateway records the exact content
 * parts it receives, so the cases prove the attachment bytes reached the
 * connector instead of just being stored on the task.
 */
const group = 'attachments'
const c = (id, route, run, extra = {}) => ({ id, group, route, ...extra, run })

const atTerminal = (frame) => {
  try {
    const result = JSON.parse(frame.data).result || {}
    return result.final === true || result.status?.final === true ||
      ['completed', 'failed', 'canceled', 'input-required'].includes(result.status?.state)
  } catch { return false }
}

const inlineFilePart = (name, content, mime = 'text/plain') => ({
  type: 'file',
  file: {
    name,
    mimeType: mime,
    bytes: Buffer.from(content).toString('base64'),
  },
})

const promptTextOf = (call) => {
  const prompt = call?.prompt
  if (Array.isArray(prompt)) return prompt.map((part) => part.text || '').join('\n')
  return String(prompt || '')
}

function replyTextOf(task) {
  const agent = (task.history || []).filter((message) => message.role === 'agent').at(-1)
  return (agent?.parts || []).map((part) => part.text || '').join('')
}

export default [
  c('an attachment model gateway is registered', 'POST /api/resources', async (ctx) => {
    const stub = await startModelStub()
    ctx.cleanup('attachment model gateway stub', () => stub.close())
    const model = await createResource(ctx, 'model', {
      kind_config: {
        model: {
          provider_mode: 'openai_compatible',
          endpoint: stub.endpoint,
          model_id: 'e2e-attachment',
          timeout_ms: 10000,
        },
      },
    })
    ctx.state.attachmentModel = { stub, id: model.id }
  }, { provides: 'attachmentModel' }),

  c('message/send delivers an inline attachment to the model', 'POST /a2a', async (ctx) => {
    const model = requireState(ctx, 'attachmentModel')
    const params = messageParams(model.id, 'summarize the attachment')
    params.message.parts.push(inlineFilePart('notes.txt', 'e2e attachment body'))
    const res = await ctx.rpc(150, 'message/send', params)
    const task = expectRpcOk(res, 'attachment message/send')
    expectTaskState(task, 'completed', 'attachment task')
    expectValue(replyTextOf(task), model.stub.answer, 'the model reply reached the task')
    const call = model.stub.calls.at(-1)
    if (!Array.isArray(call?.prompt)) {
      throw new Error('the attachment call did not use multimodal content parts')
    }
    const sent = promptTextOf(call)
    if (!sent.includes('e2e attachment body') || !sent.includes('notes.txt')) {
      throw new Error(`the model did not receive the attachment: ${JSON.stringify(sent).slice(0, 200)}`)
    }
    ctx.state.attachmentTaskId = task.id
  }, { provides: 'attachmentTaskId' }),

  c('tasks/get keeps the file part in history', 'POST /a2a', async (ctx) => {
    const taskId = requireState(ctx, 'attachmentTaskId')
    const res = await ctx.rpc(151, 'tasks/get', { id: taskId })
    const task = expectRpcOk(res, 'tasks/get attachment task')
    const user = (task.history || []).find((message) =>
      message.role === 'user' && (message.parts || []).some((part) => part.type === 'file'))
    if (!user) throw new Error('the task history lost the attachment file part')
    const file = (user.parts || []).find((part) => part.type === 'file')?.file || {}
    expectValue(file.name, 'notes.txt', 'file part name in history')
    if (!file.bytes) throw new Error('the file part in history has no inline bytes')
  }),

  c('message/stream delivers an inline attachment to the model', 'POST /a2a', async (ctx) => {
    const model = requireState(ctx, 'attachmentModel')
    const params = messageParams(model.id, 'summarize the streamed attachment')
    params.message.parts.push(inlineFilePart('stream.txt', 'e2e streamed attachment body'))
    const stream = await ctx.stream('POST', '/a2a', {
      body: rpcBody(152, 'message/stream', params),
      timeoutMs: 12000,
      maxFrames: 80,
      stopWhen: atTerminal,
    })
    expectSseAvailable(stream, 'attachment message/stream')
    if (!stream.frames.length) throw new Error('the attachment stream emitted no frames')
    if (!stream.text.includes(model.stub.answer)) {
      throw new Error('the attachment stream did not carry the model reply')
    }
    const call = model.stub.calls.at(-1)
    expectValue(call?.stream, true, 'message/stream uses the streamed path')
    if (!Array.isArray(call?.prompt)) {
      throw new Error('the streamed attachment call did not use multimodal content parts')
    }
    const sent = promptTextOf(call)
    if (!sent.includes('e2e streamed attachment body') || !sent.includes('stream.txt')) {
      throw new Error('the streamed model call did not receive the attachment')
    }
  }),

  c('message/stream reports malformed attachments as an error frame', 'POST /a2a', async (ctx) => {
    const model = requireState(ctx, 'attachmentModel')
    const callsBefore = model.stub.calls.length
    const params = messageParams(model.id, 'summarize the broken attachment')
    params.message.parts.push({
      type: 'file',
      file: { name: 'bad.txt', mimeType: 'text/plain', bytes: '%%%' },
    })
    const stream = await ctx.stream('POST', '/a2a', {
      body: rpcBody(153, 'message/stream', params),
      timeoutMs: 12000,
      maxFrames: 40,
      stopWhen: (frame) => frame.event === 'error' || atTerminal(frame),
    })
    expectSseAvailable(stream, 'malformed attachment stream')
    if (!stream.frames.some((frame) => frame.event === 'error') || !stream.text.includes('file_unsupported')) {
      throw new Error(`expected an error frame with file_unsupported, got: ${stream.text.slice(0, 300)}`)
    }
    expectValue(model.stub.calls.length, callsBefore, 'the model must not run for a malformed attachment')
  }),

  c('malformed inline attachments are refused before the connector runs', 'POST /a2a', async (ctx) => {
    const model = requireState(ctx, 'attachmentModel')
    const callsBefore = model.stub.calls.length
    const params = messageParams(model.id, 'summarize the broken attachment')
    params.message.parts.push({
      type: 'file',
      file: { name: 'bad.txt', mimeType: 'text/plain', bytes: '%%%' },
    })
    const res = await ctx.rpc(154, 'message/send', params)
    expectRpcError(res, 'file_unsupported', 'malformed attachment')
    expectValue(model.stub.calls.length, callsBefore, 'the model must not run for a malformed attachment')
  }),

  c('a remote file URI is refused as an attachment source', 'POST /a2a', async (ctx) => {
    const model = requireState(ctx, 'attachmentModel')
    const callsBefore = model.stub.calls.length
    const params = messageParams(model.id, 'summarize a remote file')
    params.message.parts.push({
      type: 'file',
      file: { name: 'remote.txt', mimeType: 'text/plain', uri: 'https://example.test/notes.txt' },
    })
    const res = await ctx.rpc(155, 'message/send', params)
    expectRpcError(res, 'file_unsupported', 'remote file uri')
    expectValue(model.stub.calls.length, callsBefore, 'the model must not run for a remote file URI')
  }),

  c('a shared-file URI attachment is resolved for the owner', 'POST /a2a', async (ctx) => {
    const model = requireState(ctx, 'attachmentModel')
    const filename = `e2e-attachment-${Date.now()}.txt`
    const content = 'shared file attachment body'
    const upload = await ctx.api('POST', '/api/files', {
      body: fileForm(filename, content, 'text/plain'),
    })
    expectAvailable(upload, 'upload attachment file')
    expectStatus(upload, 201, 'upload attachment file')
    const fileId = upload.json?.id
    if (!fileId) throw new Error('upload returned no file id')
    ctx.cleanup(`attachment file ${fileId}`, () => deleteIfExists(ctx.api, `/api/files/${fileId}`))

    const params = messageParams(model.id, 'summarize the shared file')
    params.message.parts.push({
      type: 'file',
      file: { name: filename, mimeType: 'text/plain', uri: `/api/files/${fileId}/content` },
    })
    const res = await ctx.rpc(156, 'message/send', params)
    const task = expectRpcOk(res, 'shared-file attachment send')
    expectTaskState(task, 'completed', 'shared-file attachment task')
    const sent = promptTextOf(model.stub.calls.at(-1))
    if (!sent.includes(content) || !sent.includes(filename)) {
      throw new Error('the model did not receive the shared file content')
    }
  }),

  c('an unknown shared-file URI is refused', 'POST /a2a', async (ctx) => {
    const model = requireState(ctx, 'attachmentModel')
    const callsBefore = model.stub.calls.length
    const params = messageParams(model.id, 'summarize a missing file')
    params.message.parts.push({
      type: 'file',
      file: { name: 'missing.txt', mimeType: 'text/plain', uri: '/api/files/e2e-no-such-file/content' },
    })
    const res = await ctx.rpc(157, 'message/send', params)
    const error = expectRpcError(res, ['file_not_found', 'files_disabled'], 'missing shared file')
    if (error.message === 'files_disabled') skip('shared file storage is disabled on this instance')
    expectValue(model.stub.calls.length, callsBefore, 'the model must not run for a missing shared file')
  }),

  c('tasks/resume accepts a file-only answer and keeps the file part', 'POST /a2a', async (ctx) => {
    const parkResource = requireState(ctx, 'parkResource')
    const parkedRes = await ctx.rpc(158, 'message/send', messageParams(parkResource, 'please approve the change'))
    const parked = expectRpcOk(parkedRes, 'parking send for file-only resume')
    if (parked?.status?.state !== 'input-required') {
      skip('the park resource did not park the task')
    }
    const res = await ctx.rpc(159, 'tasks/resume', {
      id: parked.id,
      message: { role: 'user', parts: [inlineFilePart('approval.txt', 'approval attachment')] },
    })
    const task = expectRpcOk(res, 'file-only tasks/resume')
    expectTaskState(task, 'completed', 'file-only resumed task')
    const userMessages = (task.history || []).filter((message) => message.role === 'user')
    const fileMessage = userMessages.find((message) =>
      (message.parts || []).some((part) => part.type === 'file' && part.file?.name === 'approval.txt'))
    if (!fileMessage) throw new Error('the resumed history lost the file-only answer')
    const replaced = userMessages.some((message) =>
      (message.parts || []).some((part) => part.type === 'text' && part.text === 'approved'))
    if (replaced) throw new Error('the file-only answer was replaced with the synthetic approved text')
  }),

  c('tasks/resume refuses malformed attachments and keeps the task resumable', 'POST /a2a', async (ctx) => {
    const parkResource = requireState(ctx, 'parkResource')
    const parkedRes = await ctx.rpc(160, 'message/send', messageParams(parkResource, 'please approve the rollback'))
    const parked = expectRpcOk(parkedRes, 'parking send for malformed resume')
    if (parked?.status?.state !== 'input-required') {
      skip('the park resource did not park the task')
    }
    const badRes = await ctx.rpc(161, 'tasks/resume', {
      id: parked.id,
      message: {
        role: 'user',
        parts: [{ type: 'file', file: { name: 'bad.txt', mimeType: 'text/plain', bytes: '%%%' } }],
      },
    })
    expectRpcError(badRes, 'file_unsupported', 'malformed resume attachment')

    const okRes = await ctx.rpc(162, 'tasks/resume', {
      id: parked.id,
      message: { role: 'user', parts: [{ type: 'text', text: 'approved' }] },
    })
    const resumed = expectRpcOk(okRes, 'resume after refused attachment')
    expectTaskState(resumed, 'completed', 'task stayed resumable after a malformed attachment')
  }),
]
