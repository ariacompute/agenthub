import http from 'node:http'
import { once } from 'node:events'

/**
 * A local A2A agent, for the cases that exercise the outgoing half of the
 * protocol.
 *
 * agenthub's A2A client only shows what it really does against somebody else's
 * server: a card that is fetched, a message/send that carries the context, a
 * park that is answered on the peer's own task, a cancel that reaches it. None
 * of that is observable against the seeded demo agent, which is an in-process
 * mock. So the cases point a resource at this stub instead.
 *
 * It binds 127.0.0.1:0 and speaks only what the client uses — card, send, get,
 * resume, cancel. That is not "a third party": no outbound network, no
 * credentials, no data leaves the machine, which is why the cases need no
 * opt-in switch (see e2e/README.md).
 *
 * Passing `token` makes it behave like a peer that requires a Bearer credential
 * on the card and on every JSON-RPC call. That is what exercises
 * `credential_env` — the path that used to be covered only by the opt-in real
 * endpoint — without leaving the machine.
 *
 * Scripting is by prompt, so one stub serves every scenario:
 *
 *   "ask: ..."          parks the task in input-required
 *   "ask: decision ..." parks and refuses a free-text answer (-32602), so the
 *                       client has to retry with metadata.decision
 *   "ask: lost ..."     parks and then loses the task (-32001), so the client
 *                       has to re-run the turn instead of answering nothing
 *   anything else       completes at once
 */
export async function startPeerStub(options = {}) {
  const name = options.name || 'e2e peer'
  const token = options.token || ''
  /** Every request the stub answered, in order. POSTs carry method/params/result. */
  const calls = []
  /** Peer-side tasks, keyed by the id this stub handed out. */
  const tasks = new Map()
  const cardPath = '/.well-known/agent.json'
  let taskSeq = 0
  let contextSeq = 0

  const server = http.createServer((req, res) => {
    handle(req, res).catch((error) => {
      if (!res.headersSent) res.writeHead(500, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ error: String(error?.message || error) }))
    })
  })
  const bindHost = process.env.AGENTHUB_E2E_PEER_BIND_HOST || '127.0.0.1'
  const advertisedHost = process.env.AGENTHUB_E2E_PEER_ADVERTISE_HOST || bindHost
  server.listen(0, bindHost)
  await once(server, 'listening')
  const baseURL = `http://${advertisedHost}:${server.address().port}`

  async function handle(req, res) {
    const path = String(req.url || '/').split('?')[0]
    const call = { http: req.method, path, authorization: req.headers.authorization || '' }
    // A peer that requires a credential answers 401 before it looks at the
    // route, exactly like a real deployment. The call is recorded so a case can
    // assert the header that arrived (or did not).
    if (token && call.authorization !== `Bearer ${token}`) {
      calls.push(call)
      return json(res, 401, { code: 'unauthorized' })
    }
    if (req.method === 'POST' && path === '/a2a') {
      const body = await readBody(req)
      let envelope
      try {
        envelope = JSON.parse(body)
      } catch {
        call.method = 'unparsable'
        calls.push(call)
        return rpcError(res, call, -32700, 'parse_error')
      }
      call.method = envelope?.method || ''
      call.params = envelope?.params || {}
      calls.push(call)
      return dispatch(res, call)
    }
    calls.push(call)
    if (path === cardPath) return json(res, 200, card())
    if (path === '/broken-card') {
      res.writeHead(200, { 'content-type': 'text/html' })
      return res.end('<html><body>not an agent card</body></html>')
    }
    // Anything else — /missing-card included — is a 404. The "card that is
    // missing" case only needs a URL this peer does not serve.
    return json(res, 404, { code: 'not_found' })
  }

  function card() {
    return {
      name,
      description: 'local A2A stub started by the e2e suite',
      // The card's own url wins over the well-known convention, so this is the
      // endpoint the client posts JSON-RPC to.
      url: `${baseURL}/a2a`,
      version: '1.0.0',
      protocolVersion: '1.0',
      capabilities: { streaming: false },
      defaultInputModes: ['text/plain'],
      defaultOutputModes: ['text/plain'],
      skills: [],
    }
  }

  function json(res, status, body) {
    res.writeHead(status, { 'content-type': 'application/json' })
    res.end(JSON.stringify(body))
  }

  function rpcResult(res, call, result) {
    call.result = result
    json(res, 200, { jsonrpc: '2.0', id: 'stub', result })
  }

  function rpcError(res, call, code, message) {
    call.error = { code, message }
    json(res, 200, { jsonrpc: '2.0', id: 'stub', error: { code, message } })
  }

  function newTask(params) {
    const message = params.message || {}
    const id = `peer-task-${++taskSeq}`
    // A peer assigns the context; a first turn arrives without one and every
    // later turn of the same conversation names the id it got back.
    const contextId = message.contextId || `peer-ctx-${++contextSeq}`
    const text = textOf(message)
    const rec = {
      id, contextId, text, state: 'completed', answer: '', resumes: [],
      mode: scriptOf(text),
    }
    tasks.set(id, rec)
    return rec
  }

  function taskResult(rec, state) {
    return { kind: 'task', id: rec.id, contextId: rec.contextId, status: { state } }
  }

  function completed(rec, text) {
    return {
      ...taskResult(rec, 'completed'),
      artifacts: [{
        artifactId: `${rec.id}-answer`,
        name: 'peer.answer',
        index: 0,
        parts: [{ kind: 'text', text }],
      }],
    }
  }

  function dispatch(res, call) {
    const params = call.params
    switch (call.method) {
      case 'message/send': {
        const rec = newTask(params)
        if (rec.mode === 'plain') {
          return rpcResult(res, call, completed(rec, `peer answered: ${rec.text}`))
        }
        rec.state = 'input-required'
        const question = { kind: 'message', role: 'agent', parts: [{ kind: 'text', text: `peer asks (${rec.mode}): ${rec.text}` }] }
        return rpcResult(res, call, { ...taskResult(rec, 'input-required'), status: { state: 'input-required', message: question } })
      }
      case 'tasks/get': {
        const rec = tasks.get(params?.id)
        if (!rec) return rpcError(res, call, -32001, 'task_not_found')
        if (rec.state === 'working') {
          // The answer was accepted, the work is done: this is the terminal
          // read the client polls for.
          rec.state = 'completed'
          return rpcResult(res, call, completed(rec, `peer finished: ${rec.answer}`))
        }
        return rpcResult(res, call, taskResult(rec, rec.state))
      }
      case 'tasks/resume': {
        const rec = tasks.get(params?.id)
        if (!rec) return rpcError(res, call, -32001, 'task_not_found')
        const metadata = params?.metadata || {}
        rec.resumes.push({ ...metadata, text: textOf(params?.message), contextId: params?.message?.contextId })
        if (rec.mode === 'lost') return rpcError(res, call, -32001, 'task_not_found')
        if (rec.mode === 'decision' && !metadata.decision) return rpcError(res, call, -32602, 'invalid_params')
        rec.answer = textOf(params?.message)
        // A real peer returns as soon as it accepts the answer; the task is
        // still working, which is what keeps the client polling.
        rec.state = 'working'
        return rpcResult(res, call, taskResult(rec, 'working'))
      }
      case 'tasks/cancel': {
        const rec = tasks.get(params?.id)
        if (!rec) return rpcError(res, call, -32002, 'task_not_cancelable')
        rec.state = 'canceled'
        return rpcResult(res, call, taskResult(rec, 'canceled'))
      }
      default:
        return rpcError(res, call, -32601, 'method_not_found')
    }
  }

  return {
    baseURL,
    cardURL: `${baseURL}${cardPath}`,
    brokenCardURL: `${baseURL}/broken-card`,
    missingCardURL: `${baseURL}/missing-card`,
    calls,
    tasks,
    /** Calls of one JSON-RPC method, in arrival order. */
    byMethod(method) {
      return calls.filter((call) => call.method === method)
    },
    /** The peer task id of the most recent message/send. */
    lastTaskID() {
      const sent = calls.filter((call) => call.method === 'message/send')
      return sent.length ? sent[sent.length - 1].result?.id : undefined
    },
    async close() {
      // Go's client keeps connections alive, so close() alone would wait for
      // its idle timeout instead of returning. Nothing else uses this port.
      server.closeAllConnections?.()
      server.closeIdleConnections?.()
      await new Promise((resolve) => server.close(() => resolve()))
    },
  }
}

/** "ask: ..." parks; the word decides what the park expects back. */
function scriptOf(text) {
  if (!/^ask\b/i.test(text.trim())) return 'plain'
  const lower = text.toLowerCase()
  if (lower.includes('decision')) return 'decision'
  if (lower.includes('lost')) return 'lost'
  return 'park'
}

function textOf(message) {
  const parts = Array.isArray(message?.parts) ? message.parts : []
  return parts.map((part) => part?.text || '').join('')
}

function readBody(req) {
  return new Promise((resolve, reject) => {
    const chunks = []
    req.on('data', (chunk) => chunks.push(chunk))
    req.on('end', () => resolve(Buffer.concat(chunks).toString('utf8')))
    req.on('error', reject)
  })
}
