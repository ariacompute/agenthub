import {
  expectStatus, expectStatusAndCode, expectRpcOk, expectRpcError,
  expectTaskState, expectShape, expectValue, requireState,
} from '../../lib/assertions.js'
import { createResource, messageParams } from '../fixtures.js'
import { startMCPStub } from '../../lib/mcp-stub.js'

/**
 * The MCP read/write half against a real server: tools/list and tools/call over
 * Streamable HTTP, the Bearer credential a record names, and the explicit tool
 * a caller selects through A2A metadata.
 *
 * The seeded demo record has no endpoint, so its calls are answered by the
 * adapter's in-process mock; none of this is observable against it. The stub is
 * a loopback socket, which is why these cases need no opt-in switch.
 */
const group = 'MCP tools'
const c = (id, route, run, extra = {}) => ({ id, group, route, ...extra, run })

// A containerised agenthub reaches the host stubs through this alias, and the
// resource needs it in egress_allowlist because the MCP client refuses every
// private address it was not told about.
const advertiseHost = process.env.AGENTHUB_E2E_MCP_ADVERTISE_HOST || '127.0.0.1'
const egressAllowlist = [advertiseHost, ...(process.env.AGENTHUB_E2E_MCP_EGRESS_ALLOW || '')
  .split(',').map((entry) => entry.trim()).filter((entry) => entry && entry !== advertiseHost)]

const token = process.env.AGENTHUB_E2E_MCP_TOKEN || ''

/**
 * The MCP HTTP client only speaks to a real server when the connector was built
 * with a sandbox control plane; without one it answers the deterministic demo
 * mock. The tools endpoint still works in that shape, but asserting an explicit
 * call would compare against the mock's choice instead of the caller's.
 */
async function sandboxConnectorReady(ctx) {
  const res = await ctx.api('GET', '/api/sandboxes')
  if (res.status === 503 || res.code === 'feature_unavailable' || res.code === 'sandbox_disabled') {
    return 'the sandbox module is disabled, so the MCP connector answers from its mock'
  }
  return true
}

/** The record shape both event-stream cases register. */
function sseRecord(url) {
  return {
    endpoint: url,
    transport: 'streamable-http',
    kind_config: {
      mcp: {
        transport: 'streamable-http',
        url,
        auth_scheme: token ? 'bearer' : '',
        credential_env: token ? 'AGENTHUB_E2E_MCP_TOKEN' : '',
        tool_allowlist: ['graph_stats', 'put_knowledge'],
        egress_allowlist: egressAllowlist,
      },
    },
  }
}

export default [
  c('an MCP server is registered', 'POST /api/resources', async (ctx) => {
    const stub = await startMCPStub({ token })
    ctx.cleanup('mcp server stub', () => stub.close())
    const mcp = await createResource(ctx, 'mcp', {
      endpoint: stub.url,
      transport: 'streamable-http',
      kind_config: {
        mcp: {
          transport: 'streamable-http',
          url: stub.url,
          auth_scheme: token ? 'bearer' : '',
          credential_env: token ? 'AGENTHUB_E2E_MCP_TOKEN' : '',
          tool_allowlist: ['graph_stats', 'put_knowledge'],
          egress_allowlist: egressAllowlist,
        },
      },
    })
    ctx.state.mcp = { stub, id: mcp.id }
  }, { provides: 'mcp' }),

  c('the advertised tools are listed', 'GET /api/resources/{id}/mcp/tools', async (ctx) => {
    const mcp = requireState(ctx, 'mcp')
    const res = await ctx.api('GET', `/api/resources/${mcp.id}/mcp/tools`)
    expectStatus(res, 200, 'mcp tools')
    expectShape(res, ['id', 'tools'], 'mcp tools')
    expectValue(res.json.id, mcp.id, 'mcp tools names its record')
    const names = (res.json.tools || []).map((tool) => tool.name)
    for (const want of ['graph_stats', 'put_knowledge']) {
      if (!names.includes(want)) {
        throw new Error(`tools = ${JSON.stringify(names)}; ${want} is missing`)
      }
    }
    // Listing must be read-only: a tools/call here would be a side effect the
    // caller never asked for.
    if (mcp.stub.byMethod('tools/call').length) {
      throw new Error('listing the tools called one of them')
    }
    const listed = mcp.stub.byMethod('tools/list')
    if (!listed.length) throw new Error('the server never received tools/list')
    if (token) {
      expectValue(listed.at(-1).authorization, `Bearer ${token}`, 'the credential on tools/list')
    }
  }),

  c('message/send invokes the tool the caller named', 'POST /a2a', async (ctx) => {
    const mcp = requireState(ctx, 'mcp')
    const res = await ctx.rpc(120, 'message/send', messageParams(mcp.id, 'store this', {
      mcpTool: 'put_knowledge',
      mcpArgs: { concept_id: 'e2e/one' },
    }))
    const task = expectRpcOk(res, 'MCP message/send')
    expectTaskState(task, 'completed', 'MCP call')

    const artifact = (task.artifacts || []).find((a) => a.name === 'mcp.call')
    if (!artifact) throw new Error('the turn produced no mcp.call artifact')
    expectValue(artifact.metadata?.tool, 'put_knowledge', 'the artifact names the tool called')
    expectValue(artifact.parts?.[0]?.data?.arguments?.concept_id, 'e2e/one', 'the artifact carries the arguments')

    // The wire is what matters: the server has to receive the caller's tool and
    // their arguments, not the legacy prompt-shaped invocation.
    const sent = mcp.stub.byMethod('tools/call')
    expectValue(sent.length, 1, 'tools/call calls the server saw')
    expectValue(sent[0].params.name, 'put_knowledge', 'the tool that reached the server')
    expectValue(sent[0].params.arguments?.concept_id, 'e2e/one', 'the arguments that reached the server')
    if (token) {
      expectValue(sent[0].authorization, `Bearer ${token}`, 'the credential on tools/call')
    }
  }, { enabled: sandboxConnectorReady }),

  c('a tool outside the allowlist never reaches the server', 'POST /a2a', async (ctx) => {
    const mcp = requireState(ctx, 'mcp')
    const before = mcp.stub.byMethod('tools/call').length
    const res = await ctx.rpc(121, 'message/send', messageParams(mcp.id, 'drop it', {
      mcpTool: 'drop_everything',
    }))
    expectRpcError(res, ['sandbox_policy_denied'], 'an unlisted MCP tool')
    expectValue(mcp.stub.byMethod('tools/call').length, before, 'the server was never asked')
  }, { enabled: sandboxConnectorReady }),

  // Evaluation v11 §7-N3: a compliant server may answer every request with an
  // SSE frame instead of a JSON body. The connector advertises both media types
  // and must read both, or such a server looks unreachable.
  c('an SSE-answering server still lists its tools', 'GET /api/resources/{id}/mcp/tools', async (ctx) => {
    const stub = await startMCPStub({ token, sse: true })
    ctx.cleanup('event-stream mcp server stub', () => stub.close())
    const mcp = await createResource(ctx, 'mcp', sseRecord(stub.url))
    const res = await ctx.api('GET', `/api/resources/${mcp.id}/mcp/tools`)
    expectStatus(res, 200, 'mcp tools over an event stream')
    const names = (res.json.tools || []).map((tool) => tool.name)
    for (const want of ['graph_stats', 'put_knowledge']) {
      if (!names.includes(want)) throw new Error(`tools = ${JSON.stringify(names)}; ${want} is missing`)
    }
    if (!stub.byMethod('tools/list').length) throw new Error('the server never received tools/list')
  }),

  c('an SSE answer is parsed for an explicit call', 'POST /a2a', async (ctx) => {
    const stub = await startMCPStub({ token, sse: true })
    ctx.cleanup('event-stream mcp server stub', () => stub.close())
    const mcp = await createResource(ctx, 'mcp', sseRecord(stub.url))
    const res = await ctx.rpc(122, 'message/send', messageParams(mcp.id, 'store this', {
      mcpTool: 'put_knowledge',
      mcpArgs: { concept_id: 'e2e/sse' },
    }))
    const task = expectRpcOk(res, 'MCP call over an event stream')
    expectTaskState(task, 'completed', 'MCP call over an event stream')
    const sent = stub.byMethod('tools/call')
    expectValue(sent.length, 1, 'tools/call calls the server saw')
    expectValue(sent[0].params.name, 'put_knowledge', 'the tool that reached the server')
    expectValue(sent[0].params.arguments?.concept_id, 'e2e/sse', 'the arguments that reached the server')
  }, { enabled: sandboxConnectorReady }),

  // Evaluation v15 §7.2/§7.3: the SSE decoder used to cap a data line at 64 KiB
  // and a reply over the frame budget had to be reported, not truncated. Both
  // are observable through the same tools endpoint over a real socket.
  c('an SSE frame line over the old 64 KiB cap is still parsed', 'GET /api/resources/{id}/mcp/tools', async (ctx) => {
    const description = 'x'.repeat(100 * 1024)
    const stub = await startMCPStub({
      token,
      sse: true,
      tools: [{ name: 'graph_stats', description, inputSchema: { type: 'object', properties: {} } }],
    })
    ctx.cleanup('long-line mcp server stub', () => stub.close())
    const mcp = await createResource(ctx, 'mcp', sseRecord(stub.url))
    const res = await ctx.api('GET', `/api/resources/${mcp.id}/mcp/tools`)
    expectStatus(res, 200, 'mcp tools over one long SSE line')
    const listed = (res.json.tools || []).find((tool) => tool.name === 'graph_stats')
    if (!listed) throw new Error('the long-line answer lost the advertised tool')
    expectValue(listed.description?.length, description.length, 'the full tool description survived')
    if (!stub.byMethod('tools/list').length) throw new Error('the server never received tools/list')
  }),

  c('an oversized server reply is resource_unreachable', 'GET /api/resources/{id}/mcp/tools', async (ctx) => {
    const stub = await startMCPStub({
      token,
      tools: [{
        name: 'graph_stats',
        description: 'x'.repeat(2 * 1024 * 1024 + 1024),
        inputSchema: { type: 'object', properties: {} },
      }],
    })
    ctx.cleanup('oversized mcp server stub', () => stub.close())
    const mcp = await createResource(ctx, 'mcp', sseRecord(stub.url))
    const res = await ctx.api('GET', `/api/resources/${mcp.id}/mcp/tools`)
    expectStatusAndCode(res, 500, 'resource_unreachable', 'oversized mcp tools reply')
  }),

  c('a record without the credential is refused by the server', 'GET /api/resources/{id}/mcp/tools', async (ctx) => {
    // The stub demands a Bearer token; this record names a variable the server
    // does not have, so no header is sent and the server answers 401. That must
    // surface as an unreachable resource, not as an empty tool list.
    const stub = await startMCPStub({ token })
    ctx.cleanup('authenticated mcp server stub', () => stub.close())
    const bare = await createResource(ctx, 'mcp', {
      endpoint: stub.url,
      transport: 'streamable-http',
      kind_config: {
        mcp: {
          transport: 'streamable-http',
          url: stub.url,
          auth_scheme: 'bearer',
          credential_env: 'AGENTHUB_E2E_MCP_ABSENT_TOKEN',
          tool_allowlist: ['graph_stats'],
          egress_allowlist: egressAllowlist,
        },
      },
    })
    const res = await ctx.api('GET', `/api/resources/${bare.id}/mcp/tools`)
    expectStatusAndCode(res, 500, 'resource_unreachable', 'mcp tools without a credential')
  }, {
    enabled: () => (token
      ? true
      : 'AGENTHUB_E2E_MCP_TOKEN is unset, so the stub does not require a credential'),
  }),
]
