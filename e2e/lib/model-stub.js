import http from 'node:http'
import { once } from 'node:events'

/**
 * A local OpenAI-compatible chat-completions endpoint, for the model cases
 * that exercise a real provider call instead of the in-process mock.
 *
 * Reasoning models answer with two fields: the chain of thought lives in
 * reasoning_content while content carries the reply the user should see. The
 * stub returns both (streamed and non-streamed) so the suite can prove that
 * only the final reply reaches the task, the SSE frames and the console.
 *
 * Like the A2A peer and MCP stubs it binds loopback by default. Set
 * AGENTHUB_E2E_MODEL_BIND_HOST=0.0.0.0 and
 * AGENTHUB_E2E_MODEL_ADVERTISE_HOST=host.docker.internal when the server runs
 * in a container (see e2e/README.md).
 */
const REASONING = 'We need to respond to user hello. Need final. Simple greeting.'
const ANSWER = 'Hello! How can I help you today?'

export async function startModelStub(options = {}) {
  const reasoning = options.reasoning ?? REASONING
  const answer = options.answer ?? ANSWER
  const answerChunks = options.answerChunks ?? ['Hello! ', 'How can I ', 'help you today?']
  /** Every chat-completions request the stub answered, in order. */
  const calls = []
  const server = http.createServer((req, res) => {
    handle(req, res).catch((error) => {
      if (!res.headersSent) res.writeHead(500, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ error: { message: String(error?.message || error) } }))
    })
  })
  const bindHost = process.env.AGENTHUB_E2E_MODEL_BIND_HOST || '127.0.0.1'
  const advertisedHost = process.env.AGENTHUB_E2E_MODEL_ADVERTISE_HOST || bindHost
  server.listen(0, bindHost)
  await once(server, 'listening')
  const endpoint = `http://${advertisedHost}:${server.address().port}/v1`

  async function handle(req, res) {
    const call = {
      http: req.method,
      path: String(req.url || '/').split('?')[0],
      authorization: req.headers.authorization || '',
    }
    if (req.method !== 'POST' || !call.path.endsWith('/chat/completions')) {
      calls.push({ ...call, rejected: true })
      res.writeHead(404, { 'content-type': 'application/json' })
      return res.end(JSON.stringify({ error: { message: 'not_found' } }))
    }
    let body
    try {
      body = JSON.parse(await readBody(req))
    } catch {
      calls.push({ ...call, rejected: true })
      res.writeHead(400, { 'content-type': 'application/json' })
      return res.end(JSON.stringify({ error: { message: 'bad_json' } }))
    }
    call.model = body?.model || ''
    call.stream = body?.stream === true
    call.prompt = body?.messages?.[0]?.content || ''
    calls.push(call)

    if (call.stream) {
      res.writeHead(200, {
        'content-type': 'text/event-stream',
        'cache-control': 'no-cache',
        connection: 'keep-alive',
      })
      const frames = [
        { choices: [{ delta: { reasoning_content: reasoning } }] },
        { choices: [{ delta: { reasoning: 'Final check.' } }] },
        ...answerChunks.map((content) => ({ choices: [{ delta: { content } }] })),
      ]
      for (const frame of frames) res.write(`data: ${JSON.stringify(frame)}\n\n`)
      res.end('data: [DONE]\n\n')
      return
    }

    res.writeHead(200, { 'content-type': 'application/json' })
    res.end(JSON.stringify({
      choices: [{
        message: {
          role: 'assistant',
          content: answer,
          reasoning_content: reasoning,
        },
      }],
    }))
  }

  return {
    endpoint,
    reasoning,
    answer,
    calls,
    close: () => new Promise((resolve) => server.close(resolve)),
  }
}

async function readBody(req) {
  const chunks = []
  for await (const chunk of req) chunks.push(chunk)
  return Buffer.concat(chunks).toString('utf8')
}
