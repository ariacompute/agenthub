import {
  expectAvailable, expectStatus, expectShape, expectArray, requireState,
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
  }),

  c('an audit event detail is readable', 'GET /api/audit/{id}', async (ctx) => {
    const id = requireState(ctx, 'auditEventId', 'audit event')
    const res = await ctx.api('GET', `/api/audit/${encodeURIComponent(id)}`)
    expectStatus(res, 200, 'audit detail')
    expectShape(res, ['hash', 'httpMethod', 'path'], 'audit detail')
  }),

  c('the A2A task id is filed on the audit row of its call', 'GET /api/audit?task=', async (ctx) => {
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
  }),

  c('the task id is searchable from the console query', 'GET /api/audit?q=', async (ctx) => {
    const taskId = requireState(ctx, 'taskId', 'A2A task search')
    const res = await ctx.api('GET', '/api/audit', { query: { q: taskId, limit: 20 } })
    expectAvailable(res, 'audit task search')
    expectArray(res, 'events', 'audit task search')
    const hit = (res.json.events ?? []).some((event) => event.taskId === taskId)
    if (!hit) throw new Error(`searching ${taskId} did not return its audit row`)
  }),

  c('an unknown audit event is a clean 404', 'GET /api/audit/{id}', async (ctx) => {
    const res = await ctx.api('GET', '/api/audit/e2e-no-event')
    expectStatus(res, 404, 'unknown audit event')
  }),
]
