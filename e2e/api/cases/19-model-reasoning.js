import {
  expectRpcOk, expectSseAvailable, expectTaskState, expectValue, requireState,
} from '../../lib/assertions.js'
import { createResource, messageParams, rpcBody } from '../fixtures.js'
import { startModelStub } from '../../lib/model-stub.js'

/**
 * A reasoning model answered through a real OpenAI-compatible endpoint.
 *
 * `reasoning_content` is the model's chain of thought, not the reply. Both the
 * non-streamed call and the streamed one must surface only `content`, so the
 * task record and the SSE frames never mix the thought into the answer.
 */
const group = 'model reasoning'
const c = (id, route, run, extra = {}) => ({ id, group, route, ...extra, run })

const atTerminal = (frame) => {
  try {
    const result = JSON.parse(frame.data).result || {}
    return result.final === true || result.status?.final === true ||
      ['completed', 'failed', 'canceled', 'input-required'].includes(result.status?.state)
  } catch { return false }
}

function replyTextOf(task) {
  const agent = (task.history || []).filter((message) => message.role === 'agent').at(-1)
  return (agent?.parts || []).map((part) => part.text || '').join('')
}

export default [
  c('a reasoning model gateway is registered', 'POST /api/resources', async (ctx) => {
    const stub = await startModelStub()
    ctx.cleanup('local model gateway stub', () => stub.close())
    const model = await createResource(ctx, 'model', {
      kind_config: {
        model: {
          provider_mode: 'openai_compatible',
          endpoint: stub.endpoint,
          model_id: 'e2e-reasoner',
          timeout_ms: 10000,
        },
      },
    })
    ctx.state.reasoningModel = { stub, id: model.id }
  }, { provides: 'reasoningModel' }),

  c('message/send returns only the reply, not the reasoning', 'POST /a2a', async (ctx) => {
    const model = requireState(ctx, 'reasoningModel')
    const res = await ctx.rpc(130, 'message/send', messageParams(model.id, 'hello'))
    const task = expectRpcOk(res, 'reasoning model message/send')
    expectTaskState(task, 'completed', 'reasoning model send')
    const text = replyTextOf(task)
    expectValue(text, model.stub.answer, 'the task reply is the visible content only')
    if (text.includes(model.stub.reasoning)) {
      throw new Error('the task reply leaked reasoning_content into the answer')
    }
    const call = model.stub.calls.at(-1)
    expectValue(call.prompt, 'hello', 'the prompt reached the gateway')
    expectValue(call.stream, false, 'message/send uses the non-streamed path')
  }),

  c('message/stream returns only the reply, not the reasoning', 'POST /a2a', async (ctx) => {
    const model = requireState(ctx, 'reasoningModel')
    const stream = await ctx.stream('POST', '/a2a', {
      body: rpcBody(131, 'message/stream', messageParams(model.id, 'hello')),
      timeoutMs: 12000,
      maxFrames: 80,
      stopWhen: atTerminal,
    })
    expectSseAvailable(stream, 'reasoning model message/stream')
    if (!stream.frames.length) throw new Error('the reasoning model stream emitted no frames')
    if (stream.text.includes('DONE]')) throw new Error('the stream emitted a forbidden [DONE] sentinel')
    if (stream.text.includes(model.stub.reasoning)) {
      throw new Error('the SSE stream leaked reasoning_content into the answer')
    }
    if (!stream.text.includes(model.stub.answer)) {
      throw new Error('the SSE stream did not carry the visible reply')
    }

    const artifacts = new Map()
    for (const frame of stream.frames) {
      let envelope
      try { envelope = JSON.parse(frame.data) } catch { continue }
      const result = envelope.result || {}
      if (result.artifact) {
        const artifact = result.artifact
        const id = artifact.artifactId || `artifact-${artifacts.size}`
        const parts = (artifact.parts || []).map((part) => part.text || '').join('')
        artifacts.set(id, artifact.append === true ? (artifacts.get(id) || '') + parts : parts)
      }
    }
    for (const text of artifacts.values()) {
      if (text && text !== model.stub.answer) {
        throw new Error(`streamed artifact carried unexpected text: ${JSON.stringify(text)}`)
      }
    }
    const call = model.stub.calls.at(-1)
    expectValue(call.stream, true, 'message/stream uses the streamed path')
  }),
]
