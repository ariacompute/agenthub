import {
  AssertionError, expectAvailable, expectStatus, expectShape, expectArray, expectValue,
  expectRpcOk, expectStatusAndCode, requireState,
} from '../../lib/assertions.js'
import { messageParams, requireParked } from '../fixtures.js'

const group = 'task control plane'
const c = (id, route, run, extra = {}) => ({ id, group, route, ...extra, run })

async function freshParkedTask(ctx, salt) {
  const parkResource = requireState(ctx, 'parkResource')
  const res = await ctx.rpc(50 + salt, 'message/send', messageParams(parkResource, `please confirm ${salt}`))
  const task = expectRpcOk(res, 'park for control-plane case')
  requireParked(task, 'control-plane park')
  return task.id
}

export default [
  c('tasks are listed', 'GET /api/tasks', async (ctx) => {
    const res = await ctx.api('GET', '/api/tasks')
    expectAvailable(res, 'task list')
    expectArray(res, 'tasks', 'task list')
  }),

  c('a task can be read by id', 'GET /api/tasks/{id}', async (ctx) => {
    const id = requireState(ctx, 'taskId')
    const res = await ctx.api('GET', `/api/tasks/${id}`)
    expectStatus(res, 200, 'get task')
    expectValue(res.json?.id, id, 'task id')
  }),

  c('a task exposes its trace spans', 'GET /api/tasks/{id}/spans', async (ctx) => {
    const id = requireState(ctx, 'taskId')
    const res = await ctx.api('GET', `/api/tasks/${id}/spans`)
    expectAvailable(res, 'task spans')
    const spans = expectArray(res, 'spans', 'task spans')
    // The topology screen orders hops by startAt and colours them by status, so
    // the projection needs these fields on every span — and every span has to
    // belong to the task that was asked for, not to a neighbour in the store.
    for (const span of spans) {
      expectShape({ json: span }, ['id', 'taskId', 'label', 'startAt', 'durationMs', 'status'], 'task span')
      expectValue(span.taskId, id, 'span task id')
      if (typeof span.startAt !== 'string' || Number.isNaN(Date.parse(span.startAt))) {
        throw new AssertionError(`task span: startAt is not a timestamp — ${JSON.stringify(span.startAt)}`)
      }
    }
  }),

  c('spans of an unknown task are a clean 404', 'GET /api/tasks/{id}/spans', async (ctx) => {
    const res = await ctx.api('GET', '/api/tasks/e2e-no-task/spans')
    expectStatusAndCode(res, 404, 'not_found', 'unknown task spans')
  }),

  c('an unknown task is a clean 404', 'GET /api/tasks/{id}', async (ctx) => {
    const res = await ctx.api('GET', '/api/tasks/e2e-no-task')
    expectStatus(res, 404, 'unknown task')
  }),

  c('control-plane cancel stops a parked task', 'POST /api/tasks/{id}/cancel', async (ctx) => {
    const id = await freshParkedTask(ctx, 1)
    const res = await ctx.api('POST', `/api/tasks/${id}/cancel`, { body: {} })
    expectStatus(res, 200, 'cancel')
    expectValue(res.json?.status?.state, 'canceled', 'cancelled state')
  }),

  c('control-plane resume answers a parked task', 'POST /api/tasks/{id}/resume', async (ctx) => {
    const id = await freshParkedTask(ctx, 2)
    const res = await ctx.api('POST', `/api/tasks/${id}/resume`, {
      body: { message: { role: 'user', parts: [{ type: 'text', text: 'approved' }] } },
    })
    expectStatus(res, 200, 'resume')
    expectValue(res.json?.status?.state, 'completed', 'resumed state')
  }),

  c('resuming a terminal task is refused', 'POST /api/tasks/{id}/resume', async (ctx) => {
    const id = requireState(ctx, 'taskId')
    const res = await ctx.api('POST', `/api/tasks/${id}/resume`, {
      body: { message: { role: 'user', parts: [{ type: 'text', text: 'approved' }] } },
    })
    expectStatus(res, [400, 404, 409], 'resume a terminal task')
  }),

  c('clearing finished tasks reports the counts', 'DELETE /api/tasks', async (ctx) => {
    const res = await ctx.api('DELETE', '/api/tasks', { body: {} })
    expectStatus(res, 200, 'clear tasks')
    expectShape(res, ['deleted', 'kept'], 'clear tasks result')
  }),
]
