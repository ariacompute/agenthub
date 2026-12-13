import {
  expectAvailable, expectStatus, expectStatusAndCode, expectShape, expectArray,
  expectTruthy, requireState,
} from '../../lib/assertions.js'

const group = 'audit trail'
const c = (id, route, run, extra = {}) => ({ id, group, route, ...extra, run })

export default [
  c('audit events are listed with stats', 'GET /api/audit', async (ctx) => {
    const res = await ctx.api('GET', '/api/audit', { query: { limit: 20 } })
    expectAvailable(res, 'audit list')
    expectShape(res, ['events', 'stats'], 'audit list')
    expectArray(res, 'events', 'audit list')
    ctx.state.auditEventId = res.json.events?.[0]?.eventId || res.json.events?.[0]?.id
  }),

  c('the hash chain verifies', 'GET /api/audit/verify', async (ctx) => {
    const res = await ctx.api('GET', '/api/audit/verify')
    expectAvailable(res, 'audit verify')
    expectShape(res, ['ok', 'checked'], 'audit verify')
    if (res.json?.ok !== true && res.json?.brokenAt) {
      throw new Error(`the audit chain is broken at ${res.json.brokenAt}`)
    }
    // A clean trail with zero rows would report ok without proving anything.
    // This instance has already signed in by the time the suite reaches audit,
    // so the verifier has to have checked at least one hash chain link.
    expectTruthy(res.json?.checked, 'checked audit rows')
  }),

  c('an audit event detail is readable', 'GET /api/audit/{id}', async (ctx) => {
    const id = requireState(ctx, 'auditEventId', 'audit event')
    const res = await ctx.api('GET', `/api/audit/${encodeURIComponent(id)}`)
    expectStatus(res, 200, 'audit detail')
    expectShape(res, ['hash', 'httpMethod', 'path'], 'audit detail')
  }),

  c('the A2A task id is filed on the audit row of its call', 'GET /api/audit', async (ctx) => {
    // The A2A group runs before this one and provides the task it created;
    // requireState turns a skipped A2A module into a clean skip here too.
    const taskId = requireState(ctx, 'taskId', 'A2A task audit')
    const res = await ctx.api('GET', '/api/audit', { query: { task: taskId, limit: 20 } })
    expectAvailable(res, 'audit task filter')
    expectShape(res, ['events'], 'audit task filter')
    expectArray(res, 'events', 'audit task filter')
    const events = res.json.events
    if (events.length === 0) {
      throw new Error(`no audit row carries task ${taskId}`)
    }
    for (const event of events) {
      if (event.taskId !== taskId) {
        throw new Error(`audit row ${event.eventId} carries ${event.taskId}, want ${taskId}`)
      }
    }

    // The detail endpoint reads the same stored row: the number must not
    // disappear between the list and the drill-down an operator makes next.
    const eventId = events[0].eventId || events[0].id
    if (!eventId) throw new Error('the filtered audit row has no event id')
    const detail = await ctx.api('GET', `/api/audit/${encodeURIComponent(eventId)}`)
    expectStatus(detail, 200, 'audit task detail')
    if (detail.json?.taskId !== taskId) {
      throw new Error(`audit detail carries ${detail.json?.taskId}, want ${taskId}`)
    }
  }),

  c('the task id is searchable from the console query', 'GET /api/audit', async (ctx) => {
    const taskId = requireState(ctx, 'taskId', 'A2A task search')
    const res = await ctx.api('GET', '/api/audit', { query: { q: taskId, limit: 20 } })
    expectAvailable(res, 'audit task search')
    expectShape(res, ['events', 'stats', 'next'], 'audit task search')
    const events = expectArray(res, 'events', 'audit task search')
    const hit = events.some((event) => event.taskId === taskId)
    if (!hit) throw new Error(`searching ${taskId} did not return its audit row`)
    if (!(res.json.stats.total > 0)) throw new Error('the search matched rows but its stats stayed empty')
  }),

  c('task and action filters compose', 'GET /api/audit', async (ctx) => {
    const taskId = requireState(ctx, 'taskId', 'A2A task action filter')
    const res = await ctx.api('GET', '/api/audit', {
      query: { task: taskId, action: 'message/send', limit: 20 },
    })
    expectAvailable(res, 'audit task action filter')
    expectArray(res, 'events', 'audit task action filter')
    const events = res.json.events
    if (events.length === 0) throw new Error(`no message/send row carries task ${taskId}`)
    for (const event of events) {
      // Action travels on the wire as eventName (audit.Event.Action), not
      // "action" — the query parameter is named "action" but the JSON key is not.
      if (event.taskId !== taskId || event.eventName !== 'message/send') {
        throw new Error(`filter leaked ${event.eventId}: task=${event.taskId} action=${event.eventName}`)
      }
    }
  }),

  c('an unknown task id narrows the trail to nothing', 'GET /api/audit', async (ctx) => {
    const res = await ctx.api('GET', '/api/audit', {
      query: { task: 'task-e2e-no-such-task', limit: 20 },
    })
    expectAvailable(res, 'unknown task filter')
    expectShape(res, ['events', 'stats'], 'unknown task filter')
    expectArray(res, 'events', 'unknown task filter')
    if (res.json.events.length !== 0 || res.json.stats.total !== 0) {
      throw new Error('an unknown task id returned rows or a non-zero counter')
    }
  }),

  c('a task filtered trail pages with a cursor', 'GET /api/audit', async (ctx) => {
    const taskId = requireState(ctx, 'taskId', 'A2A task paging')
    const first = await ctx.api('GET', '/api/audit', { query: { task: taskId, limit: 1 } })
    expectAvailable(first, 'task page one')
    expectShape(first, ['events', 'stats', 'next'], 'task page one')
    const firstEvents = expectArray(first, 'events', 'task page one')
    if (firstEvents.length !== 1 || !first.json.next) {
      throw new Error('page one did not return one row and a cursor')
    }
    const cursor = first.json.next
    const second = await ctx.api('GET', '/api/audit', {
      query: { task: taskId, limit: 20, before: cursor },
    })
    expectAvailable(second, 'task page two')
    expectShape(second, ['events', 'stats', 'next'], 'task page two')
    const secondEvents = expectArray(second, 'events', 'task page two')
    for (const event of secondEvents) {
      if (event.taskId !== taskId || !(event.seq < cursor)) {
        throw new Error(`page two leaked ${event.eventId}: task=${event.taskId} seq=${event.seq}`)
      }
      if (event.eventId === firstEvents[0].eventId) {
        throw new Error('the cursor repeated a row from page one')
      }
    }
    // Stats go through the same filter as the rows, so the cursor narrows the
    // counters too: page two may never claim more rows than page one covered.
    if (second.json.stats.total > first.json.stats.total) {
      throw new Error('page two stats exceed the first page of the task trail')
    }
  }),

  c('malformed audit filters are rejected with a machine code', 'GET /api/audit', async (ctx) => {
    // An ignored filter is worse than a refusal: the operator would read a
    // different window than the one shown on screen. The handler rejects each
    // unparseable value before it reaches the store.
    for (const [key, value] of [
      ['before', 'abc'], ['limit', 'many'], ['from', 'yesterday'],
    ]) {
      const res = await ctx.api('GET', '/api/audit', { query: { [key]: value } })
      expectStatusAndCode(res, 400, 'bad_request', `malformed ${key}`)
    }
  }),

  c('an anonymous audit read is unauthenticated', 'GET /api/audit', async (ctx) => {
    const res = await ctx.anon('GET', '/api/audit')
    expectStatusAndCode(res, 401, 'unauthenticated', 'anonymous audit list')
  }),

  c('an unknown audit event is a clean 404', 'GET /api/audit/{id}', async (ctx) => {
    const res = await ctx.api('GET', '/api/audit/e2e-no-event')
    expectStatus(res, 404, 'unknown audit event')
  }),
]
