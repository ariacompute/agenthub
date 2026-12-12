import {
  expectAvailable, expectStatus, expectShape, expectValue, requireState, skip,
} from '../../lib/assertions.js'
import { createResource, uniqueName } from '../fixtures.js'
import { deleteIfExists } from '../../lib/cleanup.js'
import { startPeerStub } from '../../lib/peer-stub.js'

const group = 'schedules, computers & knowledge'
const c = (id, route, run, extra = {}) => ({ id, group, route, ...extra, run })

function moduleOrSkip(res, label) {
  if (res.status === 503 || res.code === 'feature_unavailable' || res.code === 'sandbox_unsupported') {
    skip(`${label}: module disabled on this instance (${res.code || res.status})`)
  }
}

export default [
  c('schedules are listed', 'GET /api/schedules', async (ctx) => {
    const res = await ctx.api('GET', '/api/schedules')
    moduleOrSkip(res, 'schedule list')
    expectAvailable(res, 'schedule list')
    if (!Array.isArray(res.json)) throw new Error('schedule list is not an array')
  }),

  c('create a schedule', 'POST /api/schedules', async (ctx) => {
    const res = await ctx.api('POST', '/api/schedules', {
      body: { goal: 'e2e periodic check', trigger: 'manual', cronExpr: '', enabled: false },
    })
    moduleOrSkip(res, 'create schedule')
    expectStatus(res, 201, 'create schedule')
    ctx.state.scheduleId = res.json?.id
    requireState(ctx, 'scheduleId')
    ctx.cleanup(`schedule ${ctx.state.scheduleId}`, () => deleteIfExists(ctx.api, `/api/schedules/${ctx.state.scheduleId}`))
  }, { provides: 'scheduleId' }),

  c('a schedule can be read', 'GET /api/schedules/{id}', async (ctx) => {
    const res = await ctx.api('GET', `/api/schedules/${requireState(ctx, 'scheduleId')}`)
    expectStatus(res, 200, 'get schedule')
    expectValue(res.json?.id, ctx.state.scheduleId, 'schedule id')
  }),

  c('a schedule can be replaced', 'PUT /api/schedules/{id}', async (ctx) => {
    const res = await ctx.api('PUT', `/api/schedules/${requireState(ctx, 'scheduleId')}`, {
      body: { goal: 'e2e periodic check renamed', trigger: 'manual', cronExpr: '', enabled: false },
    })
    expectStatus(res, 200, 'update schedule')
    expectValue(res.json?.goal, 'e2e periodic check renamed', 'schedule goal')
  }),

  c('an empty goal is refused', 'POST /api/schedules', async (ctx) => {
    const res = await ctx.api('POST', '/api/schedules', { body: { goal: '', trigger: 'manual' } })
    moduleOrSkip(res, 'empty schedule goal')
    expectStatus(res, 400, 'empty schedule goal')
  }),

  c('firing a schedule needs the router', 'POST /api/schedules/{id}/run', async (ctx) => {
    const res = await ctx.api('POST', `/api/schedules/${requireState(ctx, 'scheduleId')}/run`, { body: {} })
    if (res.status === 503 || res.code === 'feature_unavailable') {
      skip('scheduler router is disabled (AGENTHUB_ROUTER_ENABLED=false)')
    }
    expectStatus(res, [200, 202], 'run schedule')
  }),

  c('delete the schedule', 'DELETE /api/schedules/{id}', async (ctx) => {
    const res = await ctx.api('DELETE', `/api/schedules/${requireState(ctx, 'scheduleId')}`)
    expectStatus(res, 204, 'delete schedule')
    delete ctx.state.scheduleId
  }),

  c('computers are listed', 'GET /api/computers', async (ctx) => {
    const res = await ctx.api('GET', '/api/computers')
    moduleOrSkip(res, 'computer list')
    expectAvailable(res, 'computer list')
    if (!Array.isArray(res.json)) throw new Error('computer list is not an array')
  }),

  c('create a computer card', 'POST /api/computers', async (ctx) => {
    const agentId = ctx.state.parkResource || requireState(ctx, 'resourceId')
    const res = await ctx.api('POST', '/api/computers', {
      body: { agentId, kind: 'browser', status: 'idle' },
    })
    if (res.status === 409 || res.status === 503) {
      skip(`computer creation needs a sandbox lease (${res.code || res.status})`)
    }
    expectStatus(res, 201, 'create computer')
    ctx.state.computerId = res.json?.id
    requireState(ctx, 'computerId')
    ctx.cleanup(`computer ${ctx.state.computerId}`, () => deleteIfExists(ctx.api, `/api/computers/${ctx.state.computerId}`))
  }, { provides: 'computerId' }),

  c('a computer card can be read', 'GET /api/computers/{id}', async (ctx) => {
    const res = await ctx.api('GET', `/api/computers/${requireState(ctx, 'computerId')}`)
    expectStatus(res, 200, 'get computer')
  }),

  c('an unknown computer is a clean 404', 'GET /api/computers/{id}', async (ctx) => {
    const res = await ctx.api('GET', '/api/computers/e2e-no-computer')
    moduleOrSkip(res, 'unknown computer')
    expectStatus(res, 404, 'unknown computer')
  }),

  c('delete the computer card', 'DELETE /api/computers/{id}', async (ctx) => {
    const res = await ctx.api('DELETE', `/api/computers/${requireState(ctx, 'computerId')}`)
    expectStatus(res, 204, 'delete computer')
    delete ctx.state.computerId
  }),

  c('knowledge chunks are readable', 'GET /api/knowledge', async (ctx) => {
    const res = await ctx.api('GET', '/api/knowledge', { query: { agentId: ctx.state.parkResource || '' } })
    moduleOrSkip(res, 'knowledge list')
    expectAvailable(res, 'knowledge list')
    // The listing is a page, not a bare array: it carries the window and the
    // total of the filtered set, so a caller can tell the last page from more.
    expectShape(res, ['chunks', 'total', 'limit', 'offset'], 'knowledge list')
    if (!Array.isArray(res.json.chunks)) throw new Error('knowledge list chunks is not an array')
    if (typeof res.json.total !== 'number') throw new Error('knowledge list has no numeric total')
    // No limit is the pre-paging answer: the whole set, still counted.
    expectValue(res.json.limit, 0, 'no limit means the whole list')
    expectValue(res.json.offset, 0, 'no offset means from the first row')
  }),

  c('ingest a knowledge chunk', 'POST /api/knowledge', async (ctx) => {
    const agentId = uniqueName('e2e-kb')
    const res = await ctx.api('POST', '/api/knowledge', {
      body: { agentId, chunkText: 'the handbook says X', sourceRef: 'e2e#1' },
    })
    moduleOrSkip(res, 'ingest knowledge')
    expectStatus(res, 201, 'ingest knowledge')
    // The ingestion answer is a contract, not just the row: the per-chunk flag
    // plus the corpus-level position that tells a writer where it landed.
    expectShape(res, [
      'id', 'agentId', 'chunkText', 'sourceRef', 'createdAt',
      'injectionTruncated', 'corpusChunks', 'injectionPosition',
    ], 'ingest knowledge')
    expectValue(res.json.injectionTruncated, false, 'a chunk within 2 KiB is not flagged')
    expectValue(res.json.corpusChunks, 1, 'chunks in a freshly named corpus')
    expectValue(res.json.injectionPosition, 1, 'the only chunk injects first')
    const id = res.json?.id
    if (!id) throw new Error('the ingested chunk carried no id')
    ctx.state.knowledge = {
      id,
      agentId,
      // ownerId is omitempty: the platform owner writes the instance corpus and
      // the field is absent, while any other writer must read it back unchanged.
      hasOwnerId: Object.prototype.hasOwnProperty.call(res.json, 'ownerId'),
      ownerId: res.json.ownerId,
    }
    ctx.cleanup(`knowledge ${id}`, () => deleteIfExists(ctx.api, `/api/knowledge/${id}`))
  }, { provides: 'knowledge' }),

  c('the ingested chunk is listed under its corpus', 'GET /api/knowledge', async (ctx) => {
    const kb = requireState(ctx, 'knowledge')
    const res = await ctx.api('GET', '/api/knowledge', { query: { agentId: kb.agentId } })
    moduleOrSkip(res, 'knowledge list')
    expectStatus(res, 200, 'knowledge list')
    expectShape(res, ['chunks', 'total', 'limit', 'offset'], 'knowledge list')
    expectValue(res.json.total, 1, 'one chunk in this corpus')
    const listed = (res.json.chunks || []).find((chunk) => chunk.id === kb.id)
    if (!listed) throw new Error('the chunk just ingested is not in the listing')
    expectShape({ json: listed }, ['id', 'agentId', 'chunkText', 'sourceRef', 'createdAt'],
      'listed knowledge chunk')
    // The owner dimension is a contract too: the listing has to agree with the
    // ingest answer about whether this chunk carries an ownerId.
    const hasOwnerId = Object.prototype.hasOwnProperty.call(listed, 'ownerId')
    if (hasOwnerId !== kb.hasOwnerId || (hasOwnerId && listed.ownerId !== kb.ownerId)) {
      throw new Error(`the listing disagrees with the ingest answer about ownerId: ${JSON.stringify(listed)}`)
    }

    // The page is a page: a bounded window echoes what it was given, an offset
    // past the end is an empty page with an honest total, and an impossible
    // window is refused instead of silently clamped.
    const first = await ctx.api('GET', '/api/knowledge',
      { query: { agentId: kb.agentId, limit: '1' } })
    expectValue(first.json.limit, 1, 'the echoed limit')
    expectValue(first.json.offset, 0, 'the echoed offset')
    expectValue(first.json.total, 1, 'the total describes the corpus, not the page')
    if (first.json.chunks?.length !== 1) {
      throw new Error(`limit=1 returned ${first.json.chunks?.length} chunks`)
    }
    const past = await ctx.api('GET', '/api/knowledge',
      { query: { agentId: kb.agentId, limit: '1', offset: '5' } })
    expectValue(past.json.total, 1, 'an offset past the end keeps the total')
    if (!Array.isArray(past.json.chunks) || past.json.chunks.length !== 0) {
      throw new Error('an offset past the end is an empty page, not an error')
    }
    const impossible = await ctx.api('GET', '/api/knowledge', { query: { limit: 'abc' } })
    expectStatus(impossible, 400, 'an impossible page')
  }),

  // F14.4 end to end: a persona binds a corpus, and the delegated run receives
  // it while the conversation keeps only what the person typed.
  c('a persona injects its bound corpus into the delegated run', 'POST /api/threads/{id}/messages', async (ctx) => {
    const kb = requireState(ctx, 'knowledge')
    const stub = await startPeerStub()
    ctx.cleanup('persona peer', () => stub.close())
    const agent = await createResource(ctx, 'agent', {
      persona: { knowledge_ref: kb.agentId },
      kind_config: { agent: { card_url: stub.cardURL, timeout_ms: 10000 } },
    })
    const thread = await ctx.api('POST', '/api/threads', {
      body: { title: 'e2e persona', participants: [agent.id] },
    })
    expectStatus(thread, 201, 'create persona thread')
    const threadId = thread.json?.ID || thread.json?.id
    if (!threadId) throw new Error('the thread carried no id')
    ctx.cleanup(`thread ${threadId}`, () => deleteIfExists(ctx.api, `/api/threads/${threadId}`))

    const res = await ctx.api('POST', `/api/threads/${threadId}/messages`, {
      // The @handle makes this a direct delegation (synchronous) instead of a
      // router ticket, so the peer has been called by the time the post returns.
      body: { body: `@${agent.id} what does the handbook say?`, mentions: [agent.id] },
    })
    expectStatus(res, 201, 'post persona message')
    const sends = stub.byMethod('message/send')
    if (sends.length !== 1) throw new Error(`the peer saw ${sends.length} message/send calls, want 1`)
    const text = sends[0].params?.message?.parts?.[0]?.text || ''
    if (!text.includes('Reference context:') || !text.includes('the handbook says X')) {
      throw new Error(`the bound corpus did not reach the peer: ${text.slice(0, 200)}`)
    }
    if (!text.includes('what does the handbook say?')) {
      throw new Error('the injected context displaced the instruction')
    }

    // The peer's own reply may echo what it was sent; what must not happen is
    // the platform writing the bound context into the human's stored message.
    const history = await ctx.api('GET', `/api/threads/${threadId}`)
    const stored = (history.json?.messages || []).filter(
      (m) => (m.AuthorType || m.authorType) === 'user',
    )
    if (JSON.stringify(stored).includes('Reference context:')) {
      throw new Error('the injected context was written into the conversation')
    }

    // A chunk over the per-chunk budget is clipped and says so, rather than
    // growing the prompt until a peer's body limit rejects it.
    const oversized = await ctx.api('POST', '/api/knowledge', {
      body: { agentId: kb.agentId, chunkText: 'y'.repeat(3000) },
    })
    expectStatus(oversized, 201, 'ingest an oversized chunk')
    expectValue(oversized.json?.injectionTruncated, true, 'a chunk over 2 KiB is flagged')
    expectValue(oversized.json?.corpusChunks, 2, 'chunks after the second ingest')
    // Newest first: the chunk just written is the first one the injector reads.
    expectValue(oversized.json?.injectionPosition, 1, 'the newest chunk injects first')
    ctx.cleanup(`oversized knowledge ${oversized.json?.id}`,
      () => deleteIfExists(ctx.api, `/api/knowledge/${oversized.json?.id}`))
    const second = await ctx.api('POST', `/api/threads/${threadId}/messages`, {
      body: { body: `@${agent.id} and again`, mentions: [agent.id] },
    })
    expectStatus(second, 201, 'post second persona message')
    const latest = stub.byMethod('message/send').at(-1)
    const latestText = latest?.params?.message?.parts?.[0]?.text || ''
    if (!latestText.includes('… (truncated)')) {
      throw new Error(`an oversized corpus was not marked as truncated: ${latestText.slice(0, 200)}`)
    }
    // Clipping the newest chunk must not evict the older one: the rest of the
    // 8 KiB budget still belongs to it.
    if (!latestText.includes('the handbook says X')) {
      throw new Error(`the clipped chunk evicted the older corpus: ${latestText.slice(0, 200)}`)
    }
  }),

  c('delete the knowledge chunk', 'DELETE /api/knowledge/{id}', async (ctx) => {
    const kb = requireState(ctx, 'knowledge')
    const res = await ctx.api('DELETE', `/api/knowledge/${kb.id}`)
    expectStatus(res, 204, 'delete knowledge')
    delete ctx.state.knowledge
  }),
]
