import fs from 'node:fs'
import path from 'node:path'
import { uniqueId, deleteIfExists } from '../lib/cleanup.js'
import { expectStatus, skip } from '../lib/assertions.js'
import { REPO_ROOT } from '../e2e.config.js'

export const DEMO = {
  send: 'demo-mcp',
  park: 'demo-agent',
  skill: 'demo-skill',
  model: 'demo-model',
  cli: 'demo-cli',
}

export function rpcBody(id, method, params) {
  return { jsonrpc: '2.0', id, method, params }
}

export function messageParams(resourceId, text, extraMetadata = {}) {
  return {
    message: { role: 'user', parts: [{ type: 'text', text }] },
    metadata: { resourceId, ...extraMetadata },
  }
}

export function resumeParams(id, text = 'approved') {
  return { id, message: { role: 'user', parts: [{ type: 'text', text }] } }
}

/** Body for a resource that is immediately discoverable by A2A. */
export function resourcePayload(kind, overrides = {}) {
  const id = uniqueId(`e2e-${kind}`)
  const payload = {
    id,
    kind,
    name: `e2e ${kind} ${id.slice(-6)}`,
    version: '1.0.0',
    health: 'healthy',
    status: 'approved',
    visibility: 'public',
    namespace: 'default',
    ...overrides,
  }
  if (kind === 'model' && !payload.kind_config) {
    payload.kind_config = { model: { provider_mode: 'mock' } }
  }
  if (kind === 'mcp' && !payload.kind_config) {
    payload.endpoint = payload.endpoint || 'https://example.test/mcp'
    payload.transport = payload.transport || 'streamable-http'
  }
  return { id, payload }
}

/** Create a resource and register its removal with the LIFO cleanup stack. */
export async function createResource(ctx, kind = 'model', overrides = {}) {
  const { id, payload } = resourcePayload(kind, overrides)
  const res = await ctx.api('POST', '/api/resources', { body: payload })
  expectStatus(res, 201, `create ${kind} resource`)
  ctx.cleanup(`resource ${id}`, () => deleteIfExists(ctx.api, `/api/resources/${id}`))
  return { id, entry: res.json, payload }
}

/**
 * Create a skill with a real, readable SKILL.md and register its cleanup.
 *
 * The manual endpoint's 200 path used to SKIP on a seeded instance because no
 * record had a body behind it. The fixture now writes one itself, so the case
 * runs on every configuration instead of only on an instance somebody happened
 * to deploy a skill into (evaluation v13-N3).
 *
 * A containerised server cannot see a path on the host. The compose scenario
 * bind-mounts e2e/.skills into the server and sets AGENTHUB_E2E_SKILL_ROOT to
 * the in-container path; a host-built server takes the host path directly.
 */
export async function createSkillWithManual(ctx, body = '# E2E Manual\n\n1. Open the case file\n2. Close it\n') {
  const id = uniqueId('e2e-manual')
  const hostDir = path.join(REPO_ROOT, 'e2e', '.skills', id)
  fs.mkdirSync(path.dirname(hostDir), { recursive: true })
  fs.mkdirSync(hostDir, { recursive: true })
  fs.writeFileSync(path.join(hostDir, 'SKILL.md'), body, 'utf8')
  const containerRoot = process.env.AGENTHUB_E2E_SKILL_ROOT || ''
  const endpoint = 'file://' + (containerRoot ? path.join(containerRoot, id) : hostDir)
  const skill = await createResource(ctx, 'skill', { endpoint })
  ctx.cleanup(`skill manual dir ${id}`, () => fs.rmSync(hostDir, { recursive: true, force: true }))
  return { ...skill, body, endpoint }
}

/** Prefer the seeded demo resources; create an equivalent one when absent. */
export async function pickSendableResource(ctx) {
  const seeded = ctx.state.demoResources || []
  const demo = seeded.find((entry) => entry.id === DEMO.send || String(entry.name || '').startsWith('demo-mcp'))
  if (demo) return { id: demo.id, origin: 'seed' }
  const created = await createResource(ctx, 'model')
  return { id: created.id, origin: 'created' }
}

/** demo-agent parks on "approve"/"confirm" prompts (internal/adapter/agent.go). */
export async function pickParkResource(ctx) {
  const seeded = ctx.state.demoResources || []
  const demo = seeded.find((entry) => entry.id === DEMO.park || String(entry.name || '').startsWith('demo-agent'))
  if (demo) return { id: demo.id, origin: 'seed' }
  const created = await createResource(ctx, 'agent')
  return { id: created.id, origin: 'created' }
}

export function requireParked(result, label = 'HITL') {
  if (result?.status?.state !== 'input-required') {
    skip(`${label}: adapter did not park the task (state ${result?.status?.state || 'none'}); needs an approving agent resource`)
  }
  return result
}

export function fileForm(filename, content, mime = 'text/plain') {
  const form = new FormData()
  form.append('file', new Blob([content], { type: mime }), filename)
  return form
}

export function uniqueName(prefix) {
  return uniqueId(prefix)
}
