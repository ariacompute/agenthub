import http from 'node:http'
import { once } from 'node:events'

/**
 * A local MCP server, for the cases that exercise the connector's read/write
 * half: tools/list and tools/call over Streamable HTTP, including the Bearer
 * credential a resource names in credential_env.
 *
 * The seeded demo record has no endpoint, so the adapter answers from its
 * in-process mock and nothing about the wire format is observable. A real
 * server is the only way to assert that the tool name the caller chose is the
 * one that left the process, that its arguments arrived unchanged, and that an
 * allowlisted tool outside the list never reaches the server.
 *
 * Like the A2A peer stub it binds a loopback socket by default: no opt-in
 * switch is needed because nothing leaves the machine. AGENTHUB_E2E_MCP_BIND_HOST
 * / _ADVERTISE_HOST move it to 0.0.0.0 / host.docker.internal when the target
 * agenthub runs in a container (see e2e/README.md).
 *
 * Only the three methods the connector sends are implemented — initialize is
 * for completeness of a stdio-shaped client, never called over HTTP here.
 */
const DEFAULT_TOOLS = [
  {
    name: 'graph_stats',
    description: 'read the knowledge graph counters',
    inputSchema: { type: 'object', properties: {} },
  },
  {
    name: 'put_knowledge',
    description: 'write one concept into the knowledge graph',
    inputSchema: {
      type: 'object',
      properties: { concept_id: { type: 'string' } },
      required: ['concept_id'],
    },
  },
]

export async function startMCPStub(options = {}) {
  const token = options.token || ''
  const tools = options.tools || DEFAULT_TOOLS
  /**
   * Answer as an event stream instead of a JSON body. MCP Streamable HTTP lets a
   * server choose either media type for the same JSON-RPC message, and the
   * connector must read both; the default stays JSON so the older cases keep
   * asserting the cheaper path.
   */
  const sse = options.sse === true
  /** Every JSON-RPC call the server answered, in order. */
  const calls = []
  const server = http.createServer((req, res) => {
    handle(req, res).catch((error) => {
      if (!res.headersSent) res.writeHead(500, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ jsonrpc: '2.0', id: null, error: { code: -32603, message: String(error?.message || error) } }))
    })
  })
  const bindHost = process.env.AGENTHUB_E2E_MCP_BIND_HOST || '127.0.0.1'
  const advertisedHost = process.env.AGENTHUB_E2E_MCP_ADVERTISE_HOST || bindHost
  server.listen(0, bindHost)
  await once(server, 'listening')
  const baseURL = `http://${advertisedHost}:${server.address().port}`
  const url = `${baseURL}/mcp`

  async function handle(req, res) {
    const call = { http: req.method, path: String(req.url || '/').split('?')[0], authorization: req.headers.authorization || '' }
    if (call.path !== '/mcp' || req.method !== 'POST') {
      calls.push({ ...call, method: 'rejected' })
      return json(res, 404, { jsonrpc: '2.0', id: null, error: { code: -32601, message: 'not_found' } })
    }
    // The credential is checked before the frame is parsed, exactly like a real
    // server: a wrong or missing token is a transport failure to the client
    // (resource_unreachable), not a tool-level error.
    if (token && call.authorization !== `Bearer ${token}`) {
      calls.push({ ...call, method: 'unauthorized' })
      return json(res, 401, { jsonrpc: '2.0', id: null, error: { code: -32001, message: 'unauthorized' } })
    }
    let frame
    try {
      frame = JSON.parse(await readBody(req))
    } catch {
      calls.push({ ...call, method: 'unparsable' })
      return json(res, 400, { jsonrpc: '2.0', id: null, error: { code: -32700, message: 'parse_error' } })
    }
    call.method = frame?.method || ''
    call.params = frame?.params || {}
    calls.push(call)
    const id = frame?.id ?? null
    switch (call.method) {
      case 'initialize':
        return json(res, 200, {
          jsonrpc: '2.0',
          id,
          result: {
            protocolVersion: '2024-11-05',
            capabilities: { tools: {} },
            serverInfo: { name: 'e2e-mcp', version: '1.0.0' },
          },
        })
      case 'tools/list':
        return json(res, 200, { jsonrpc: '2.0', id, result: { tools } })
      case 'tools/call': {
        const name = frame?.params?.name
        if (!tools.some((tool) => tool.name === name)) {
          call.error = { code: -32602, message: 'unknown_tool' }
          return json(res, 200, { jsonrpc: '2.0', id, error: { code: -32602, message: 'unknown_tool' } })
        }
        const argumentsSeen = frame?.params?.arguments ?? {}
        return json(res, 200, {
          jsonrpc: '2.0',
          id,
          result: {
            content: [{ type: 'text', text: `mcp ${name} answered` }],
            structuredContent: { tool: name, arguments: argumentsSeen },
          },
        })
      }
      default:
        return json(res, 200, { jsonrpc: '2.0', id, error: { code: -32601, message: 'method_not_found' } })
    }
  }

  function json(res, status, body) {
    const frame = JSON.stringify(body)
    if (!sse) {
      res.writeHead(status, { 'content-type': 'application/json' })
      res.end(frame)
      return
    }
    // One event per request: a comment heartbeat, then the frame as `data:`,
    // which is the shape a streaming server writes on the wire.
    res.writeHead(status, { 'content-type': 'text/event-stream', 'cache-control': 'no-cache' })
    res.end(`: keep-alive\n\nevent: message\ndata: ${frame}\n\n`)
  }

  return {
    baseURL,
    url,
    tools,
    calls,
    /** Calls of one JSON-RPC method, in arrival order. */
    byMethod(method) {
      return calls.filter((call) => call.method === method)
    },
    async close() {
      server.closeAllConnections?.()
      server.closeIdleConnections?.()
      await new Promise((resolve) => server.close(() => resolve()))
    },
  }
}

function readBody(req) {
  return new Promise((resolve, reject) => {
    const chunks = []
    req.on('data', (chunk) => chunks.push(chunk))
    req.on('end', () => resolve(Buffer.concat(chunks).toString('utf8')))
    req.on('error', reject)
  })
}
