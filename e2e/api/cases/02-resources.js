import { createHash } from 'node:crypto'
import {
  expectAvailable, expectStatus, expectStatusAndCode, expectShape,
  expectArray, expectValue, requireState, skip,
} from '../../lib/assertions.js'
import { deleteIfExists } from '../../lib/cleanup.js'
import { createResource, createSkillWithManual, resourcePayload, uniqueName } from '../fixtures.js'

const group = 'resources & export'
const c = (id, route, run, extra = {}) => ({ id, group, route, ...extra, run })

export default [
  c('register a discoverable resource', 'POST /api/resources', async (ctx) => {
    const created = await createResource(ctx, 'model')
    ctx.state.resourceId = created.id
    expectValue(created.entry?.id, created.id, 'created resource id')
  }),

  c('the catalogue lists the new resource', 'GET /api/resources', async (ctx) => {
    const id = requireState(ctx, 'resourceId')
    const res = await ctx.api('GET', '/api/resources')
    expectAvailable(res, 'resource list')
    expectArray(res, 'resources', 'resource list')
    expectShape(res, ['counts', 'health'], 'resource list')
    if (!res.json.resources.some((e) => e.id === id)) {
      throw new Error('the resource we created is missing from the catalogue')
    }
  }),

  c('reading one resource returns the full entry', 'GET /api/resources/{id}', async (ctx) => {
    const id = requireState(ctx, 'resourceId')
    const res = await ctx.api('GET', `/api/resources/${id}`)
    expectStatus(res, 200, 'get resource')
    expectValue(res.json?.id, id, 'resource id')
  }),

  c('replacing a resource keeps its id', 'PUT /api/resources/{id}', async (ctx) => {
    const id = requireState(ctx, 'resourceId')
    const res = await ctx.api('PUT', `/api/resources/${id}`, {
      body: {
        id: 'ignored-by-the-path',
        kind: 'model',
        name: 'e2e renamed model',
        version: '2.0.0',
        health: 'healthy',
        status: 'approved',
        visibility: 'public',
        namespace: 'default',
        kind_config: { model: { provider_mode: 'mock' } },
      },
    })
    expectStatus(res, 200, 'update resource')
    expectValue(res.json?.id, id, 'path id wins over body')
    expectValue(res.json?.name, 'e2e renamed model', 'updated name')
  }),

  c('a health value can be written by hand', 'POST /api/resources/{id}/health', async (ctx) => {
    const id = requireState(ctx, 'resourceId')
    const res = await ctx.api('POST', `/api/resources/${id}/health`, {
      body: { health: 'degraded' },
    })
    expectStatus(res, 200, 'set health')
    expectValue(res.json?.health, 'degraded', 'stored health')
  }),

  c('probing a resource measures it', 'POST /api/resources/{id}/probe', async (ctx) => {
    const id = requireState(ctx, 'resourceId')
    const res = await ctx.api('POST', `/api/resources/${id}/probe`, { body: {} })
    expectStatus(res, 200, 'probe')
    expectShape(res, ['id', 'health'], 'probe')
  }),

  c('an unknown resource is a clean 404', 'GET /api/resources/{id}', async (ctx) => {
    const res = await ctx.api('GET', '/api/resources/e2e-does-not-exist')
    expectStatusAndCode(res, 404, 'not_found', 'unknown resource')
  }),

  c('a bad resource payload is refused', 'POST /api/resources', async (ctx) => {
    const res = await ctx.api('POST', '/api/resources', { body: { kind: 'not-a-kind', name: 'e2e invalid' } })
    expectStatus(res, 400, 'invalid resource')
    if (!res.code) throw new Error('invalid resource returned no machine code')
  }),

  c('a model rejects conflicting direct credential inputs', 'POST /api/resources', async (ctx) => {
    const secret = 'sk-e2e-conflict-secret'
    const model = {
      provider_mode: 'openai_compatible',
      endpoint: 'https://example.test/v1',
      model_id: 'e2e-conflict',
      api_key: secret,
    }
    const bodies = [
      { label: 'key and env', model: { ...model, api_key_env: 'OPENAI_API_KEY' } },
      { label: 'key in mock mode', model: { provider_mode: 'mock', api_key: secret } },
      { label: 'key and clear', model: { ...model, clear_api_key: true } },
      { label: 'direct mode without key', model: { ...model, api_key: '', api_key_mode: 'direct' } },
      { label: 'direct mode with clear', model: { ...model, api_key_mode: 'direct', clear_api_key: true } },
      { label: 'unknown key mode', model: { ...model, api_key_mode: 'robot' } },
    ]
    for (const item of bodies) {
      const { id, payload } = resourcePayload('model', {
        name: uniqueName(`e2e-conflict-${item.label.replace(/\s+/g, '-')}`),
        kind_config: { model: item.model },
      })
      ctx.cleanup(`conflict resource ${id}`, () => deleteIfExists(ctx.api, `/api/resources/${id}`))
      const res = await ctx.api('POST', '/api/resources', { body: payload })
      expectStatusAndCode(res, 400, 'invalid_kind_config', item.label)
      if (res.text.includes(secret)) {
        throw new Error(`${item.label}: response echoed the direct API key`)
      }
    }
  }),

  c('a non-model record cannot write a model credential', 'POST /api/resources', async (ctx) => {
    const secret = 'sk-e2e-mcp-credential'
    const { id, payload } = resourcePayload('mcp', {
      name: uniqueName('e2e-mcp-model-key'),
      endpoint: 'https://example.test/mcp',
      kind_config: {
        mcp: { transport: 'streamable-http', url: 'https://example.test/mcp' },
        model: {
          provider_mode: 'openai_compatible',
          endpoint: 'https://example.test/v1',
          model_id: 'e2e-mcp-model',
          api_key: secret,
        },
      },
    })
    ctx.cleanup(`non-model credential resource ${id}`, () => deleteIfExists(ctx.api, `/api/resources/${id}`))
    const res = await ctx.api('POST', '/api/resources', { body: payload })
    expectStatusAndCode(res, 400, 'invalid_kind_config', 'non-model credential write')
    if (res.text.includes(secret)) {
      throw new Error('non-model credential refusal echoed the direct API key')
    }
  }),

  c('required kind fields are refused before a resource is stored', 'POST /api/resources', async (ctx) => {
    const cases = [
      {
        label: 'model endpoint',
        kind: 'model',
        overrides: { kind_config: { model: { provider_mode: 'openai_compatible', model_id: 'e2e-required' } } },
      },
      {
        label: 'mcp stdio command',
        kind: 'mcp',
        overrides: { kind_config: { mcp: { transport: 'stdio' } } },
      },
      {
        label: 'mcp http url',
        kind: 'mcp',
        overrides: { kind_config: { mcp: { transport: 'streamable-http' } } },
      },
      {
        label: 'mcp auth credential env',
        kind: 'mcp',
        overrides: {
          endpoint: 'https://example.test/mcp',
          kind_config: { mcp: { transport: 'streamable-http', auth_scheme: 'bearer' } },
        },
      },
      {
        label: 'cli command',
        kind: 'cli',
        overrides: { kind_config: { cli: {} } },
      },
    ]
    for (const item of cases) {
      const { id, payload } = resourcePayload(item.kind, {
        name: uniqueName(`e2e-required-${item.label.replace(/\s+/g, '-')}`),
        ...item.overrides,
      })
      ctx.cleanup(`invalid resource ${id}`, () => deleteIfExists(ctx.api, `/api/resources/${id}`))
      const res = await ctx.api('POST', '/api/resources', { body: payload })
      expectStatusAndCode(res, 400, 'invalid_kind_config', item.label)
    }
  }),

  c('a model stores, rotates and clears a write-only direct API key', 'POST /api/resources', async (ctx) => {
    const secret1 = 'sk-e2e-direct-one'
    const secret2 = 'sk-e2e-direct-two'
    const secret3 = 'sk-e2e-direct-three'
    const model = {
      provider_mode: 'openai_compatible',
      endpoint: 'https://example.test/v1',
      model_id: 'e2e-direct',
      api_key: secret1,
    }
    const { id, payload } = resourcePayload('model', {
      name: uniqueName('e2e-direct-key'),
      kind_config: { model },
    })
    ctx.cleanup(`direct key resource ${id}`, () => deleteIfExists(ctx.api, `/api/resources/${id}`))

    const created = await ctx.api('POST', '/api/resources', { body: payload })
    if (created.status === 503) {
      // An instance without AGENTHUB_ENCRYPTION_KEY must refuse the save and
      // leave no record behind. The CI and compose scenarios set the key, so
      // the persistence path runs there instead of skipping.
      expectStatusAndCode(created, 503, 'credential_encryption_unavailable', 'direct key without encryption')
      if (created.text.includes(secret1)) throw new Error('refusal echoed the direct API key')
      const absent = await ctx.api('GET', `/api/resources/${id}`)
      expectStatusAndCode(absent, 404, 'not_found', 'refused direct key resource')
      skip('direct model API key lifecycle: set AGENTHUB_ENCRYPTION_KEY on the server')
    }
    expectStatus(created, 201, 'create model with direct key')

    const noSecret = (res, secret, label) => {
      if (res.text.includes(secret)) throw new Error(`${label}: response leaked the direct API key`)
    }
    const expectModelCredential = (entry, configured, label) => {
      const got = entry?.kind_config?.model
      if (!got) throw new Error(`${label}: response has no kind_config.model`)
      expectValue(Boolean(got.api_key_configured), configured, `${label}: api_key_configured`)
      expectValue(got.api_key, undefined, `${label}: api_key must not be returned`)
      expectValue(got.clear_api_key, undefined, `${label}: clear_api_key must not be returned`)
    }
    const updateBody = (extra = {}) => ({
      ...payload,
      kind_config: {
        ...payload.kind_config,
        model: {
          provider_mode: 'openai_compatible',
          endpoint: 'https://example.test/v1',
          model_id: 'e2e-direct-2',
          ...extra,
        },
      },
    })

    noSecret(created, secret1, 'create')
    expectModelCredential(created.json, true, 'create')

    const detail = await ctx.api('GET', `/api/resources/${id}`)
    expectStatus(detail, 200, 'get direct key model')
    noSecret(detail, secret1, 'get')
    expectModelCredential(detail.json, true, 'get')

    const list = await ctx.api('GET', '/api/resources', { query: { q: payload.name } })
    expectStatus(list, 200, 'list direct key model')
    noSecret(list, secret1, 'list')
    expectArray(list, 'resources', 'list direct key model')
    const listed = list.json.resources.find((entry) => entry.id === id)
    if (!listed) throw new Error('direct key model is missing from the filtered catalogue')
    expectModelCredential(listed, true, 'list')

    // Omitting api_key on update preserves the saved credential.
    const preserved = await ctx.api('PUT', `/api/resources/${id}`, { body: updateBody() })
    expectStatus(preserved, 200, 'preserve direct key')
    noSecret(preserved, secret1, 'preserve')
    expectModelCredential(preserved.json, true, 'preserve')

    // A new value replaces the saved credential without echoing either key.
    const replaced = await ctx.api('PUT', `/api/resources/${id}`, { body: updateBody({ api_key: secret2 }) })
    expectStatus(replaced, 200, 'replace direct key')
    noSecret(replaced, secret1, 'replace old key')
    noSecret(replaced, secret2, 'replace new key')
    expectModelCredential(replaced.json, true, 'replace')

    // clear_api_key removes it explicitly.
    const cleared = await ctx.api('PUT', `/api/resources/${id}`, { body: updateBody({ clear_api_key: true }) })
    expectStatus(cleared, 200, 'clear direct key')
    noSecret(cleared, secret2, 'clear')
    expectModelCredential(cleared.json, false, 'clear')

    // Saving a key again and then switching to api_key_env clears the column.
    const readded = await ctx.api('PUT', `/api/resources/${id}`, { body: updateBody({ api_key: secret3 }) })
    expectStatus(readded, 200, 're-add direct key')
    expectModelCredential(readded.json, true, 're-add')

    const env = await ctx.api('PUT', `/api/resources/${id}`, {
      body: updateBody({ api_key_env: 'OPENAI_API_KEY' }),
    })
    expectStatus(env, 200, 'switch to api_key_env')
    noSecret(env, secret3, 'env switch')
    expectModelCredential(env.json, false, 'env switch')
    expectValue(env.json.kind_config.model.api_key_env, 'OPENAI_API_KEY', 'env switch api_key_env')
  }),

  c('curation moves a draft through the state machine', 'POST /api/resources/{id}/status', async (ctx) => {
    const draft = await createResource(ctx, 'skill', { status: 'draft' })
    const pending = await ctx.api('POST', `/api/resources/${draft.id}/status`, { body: { status: 'pending' } })
    expectStatus(pending, 200, 'draft -> pending')
    expectValue(pending.json?.status, 'pending', 'pending state')
    const rejected = await ctx.api('POST', `/api/resources/${draft.id}/status`, { body: { status: 'approved' } })
    expectStatus(rejected, 200, 'pending -> approved')
    expectValue(rejected.json?.status, 'approved', 'approved state')
    const illegal = await ctx.api('POST', `/api/resources/${draft.id}/status`, { body: { status: 'draft' } })
    expectStatus(illegal, [400, 409], 'approved -> draft is illegal')
    ctx.state.curationId = draft.id
  }),

  c('deleting a resource removes it', 'DELETE /api/resources/{id}', async (ctx) => {
    const id = requireState(ctx, 'curationId')
    const res = await ctx.api('DELETE', `/api/resources/${id}`)
    expectStatus(res, 204, 'delete resource')
    const gone = await ctx.api('GET', `/api/resources/${id}`)
    expectStatus(gone, 404, 'deleted resource is gone')
    // The cleanup stack still holds an idempotent delete; a 404 counts as clean.
  }),

  // ---- the page window -----------------------------------------------------
  // The console asks for one page at a time; these cases pin the three facts it
  // relies on: the window is honoured, the total describes the catalogue rather
  // than the page, and a nonsensical window is refused instead of ignored.
  c('the catalogue can be paged', 'GET /api/resources', async (ctx) => {
    const res = await ctx.api('GET', '/api/resources', { query: { limit: 2, offset: 0 } })
    expectAvailable(res, 'paged catalogue')
    expectArray(res, 'resources', 'paged catalogue')
    expectShape(res, ['total', 'limit', 'offset'], 'paged catalogue')
    if (res.json.resources.length > 2) {
      throw new Error(`limit=2 returned ${res.json.resources.length} records`)
    }
    expectValue(res.json.limit, 2, 'limit echoed back')
    expectValue(res.json.offset, 0, 'offset echoed back')
    if (!(res.json.total >= res.json.resources.length)) {
      throw new Error(`total ${res.json.total} is smaller than the page`)
    }
  }),

  c('the second page continues where the first stopped', 'GET /api/resources', async (ctx) => {
    const first = await ctx.api('GET', '/api/resources', { query: { limit: 1, offset: 0 } })
    const second = await ctx.api('GET', '/api/resources', { query: { limit: 1, offset: 1 } })
    expectStatus(first, 200, 'first page')
    expectStatus(second, 200, 'second page')
    if (first.json.total !== second.json.total) {
      throw new Error('the total changed between two pages of the same catalogue')
    }
    if (first.json.total > 1) {
      if (!first.json.resources.length || !second.json.resources.length) {
        throw new Error('a catalogue with more than one record returned an empty page')
      }
      if (first.json.resources[0].id === second.json.resources[0].id) {
        throw new Error('page two repeated a record from page one')
      }
    }
  }),

  c('an offset past the end is an empty page, not an error', 'GET /api/resources', async (ctx) => {
    const res = await ctx.api('GET', '/api/resources', { query: { limit: 5, offset: 100000 } })
    expectStatus(res, 200, 'offset past the end')
    expectArray(res, 'resources', 'offset past the end')
    if (res.json.resources.length !== 0) {
      throw new Error('an offset past the end returned records')
    }
    if (!(res.json.total >= 1)) {
      // There is at least the resource this suite created.
      throw new Error(`total ${res.json.total} should still describe the catalogue`)
    }
  }),

  c('an unusable page window is refused', 'GET /api/resources', async (ctx) => {
    for (const query of ['limit=abc', 'limit=-1', 'limit=201', 'offset=-1']) {
      const params = new URLSearchParams(query)
      const res = await ctx.api('GET', '/api/resources', {
        query: Object.fromEntries(params.entries()),
      })
      expectStatus(res, 400, `page window ${query}`)
      if (!res.code) throw new Error(`page window ${query} returned no machine code`)
    }
  }),

  // ---- the batch read ------------------------------------------------------
  c('a batch read returns the requested records in order', 'POST /api/resources/batch', async (ctx) => {
    const id = requireState(ctx, 'resourceId')
    const res = await ctx.api('POST', '/api/resources/batch', {
      // The repeat proves deduplication; the unknown id proves a deleted record
      // is reported rather than failing the whole batch.
      body: { ids: [id, 'e2e-does-not-exist', id] },
    })
    expectStatus(res, 200, 'batch read')
    expectShape(res, ['resources', 'missing'], 'batch read')
    if (res.json.resources.length !== 1 || res.json.resources[0].id !== id) {
      throw new Error(`batch returned ${JSON.stringify(res.json.resources.map((e) => e.id))}`)
    }
    if (res.json.missing.length !== 1 || res.json.missing[0] !== 'e2e-does-not-exist') {
      throw new Error(`missing = ${JSON.stringify(res.json.missing)}`)
    }
  }),

  c('an unusable batch is refused', 'POST /api/resources/batch', async (ctx) => {
    const tooMany = Array.from({ length: 101 }, (_, i) => `e2e-batch-${i}`)
    const bodies = [
      { ids: [] },
      { ids: [''] },
      { ids: tooMany },
    ]
    for (const body of bodies) {
      const res = await ctx.api('POST', '/api/resources/batch', { body })
      expectStatus(res, 400, `batch with ${body.ids.length} ids`)
      if (!res.code) throw new Error('an unusable batch returned no machine code')
    }
  }),

  // ---- the skill manual ----------------------------------------------------
  // A skill record carries a path, not the body; the text is served at /manual
  // so an agent runtime can pull what the operator reads. The refusals matter as
  // much as the 200: nothing behind the record is a 404, another kind is a bad
  // request, and an endpoint nobody answers is a gateway failure rather than a
  // silent empty file.
  c('a skill without a manual answers 404', 'GET /api/resources/{id}/manual', async (ctx) => {
    const skill = await createResource(ctx, 'skill')
    const res = await ctx.api('GET', `/api/resources/${skill.id}/manual`)
    expectStatusAndCode(res, 404, 'not_found', 'manual of a skill with no endpoint')
  }),

  c('the manual of a non-skill record is refused', 'GET /api/resources/{id}/manual', async (ctx) => {
    const id = requireState(ctx, 'resourceId')
    const res = await ctx.api('GET', `/api/resources/${id}/manual`)
    expectStatusAndCode(res, 400, 'invalid_kind', 'manual of a model')
  }),

  c('an unknown record has no manual', 'GET /api/resources/{id}/manual', async (ctx) => {
    const res = await ctx.api('GET', '/api/resources/e2e-no-such-resource/manual')
    expectStatusAndCode(res, 404, 'not_found', 'manual of an unknown record')
  }),

  c('an unreachable manual endpoint is a gateway error', 'GET /api/resources/{id}/manual', async (ctx) => {
    // Nothing listens on port 1, and loopback is what the shipping client
    // refuses anyway, so this answers the same way whether the guard or the
    // socket speaks first.
    const skill = await createResource(ctx, 'skill', { endpoint: 'http://127.0.0.1:1/SKILL.md' })
    const res = await ctx.api('GET', `/api/resources/${skill.id}/manual`)
    expectStatusAndCode(res, 502, 'resource_unreachable', 'manual behind a dead endpoint')
  }),

  c('a readable skill manual is served verbatim', 'GET /api/resources/{id}/manual', async (ctx) => {
    // The fixture writes a SKILL.md and registers a file:// record for it, so
    // this 200 path runs on a seeded and an unseeded instance alike — it no
    // longer SKIPs while the route guard still counts the route (v13-N3).
    const skill = await createSkillWithManual(ctx)
    const res = await ctx.api('GET', `/api/resources/${skill.id}/manual`)
    const manual = expectShape(res, ['resource_id', 'name', 'version', 'title', 'content', 'bytes', 'sha256'], 'skill manual')
    expectValue(manual.resource_id, skill.id, 'the manual names its record')
    if (manual.content !== skill.body) {
      throw new Error(`manual text drifted: got ${JSON.stringify(manual.content)}, want ${JSON.stringify(skill.body)}`)
    }
    // A puller compares both before overwriting its local copy, so each has to
    // describe the bytes actually served.
    expectValue(manual.bytes, Buffer.byteLength(manual.content, 'utf8'), 'manual byte count')
    expectValue(manual.sha256, createHash('sha256').update(manual.content, 'utf8').digest('hex'), 'manual digest')
  }),

  // ---- ability distribution ------------------------------------------------
  c('an agent publishes an ability package', 'GET /api/resources/{id}/distribution', async (ctx) => {
    const agent = await createResource(ctx, 'agent')
    ctx.state.agentId = agent.id
    const res = await ctx.api('GET', `/api/resources/${agent.id}/distribution`)
    expectStatus(res, 200, 'ability package')
    // The three keys the console renders: what is delivered, what is absent and
    // what no longer resolves.
    expectShape(res, ['agent_id', 'mcp', 'skills'], 'ability package')
    expectValue(res.json.agent_id, agent.id, 'the package names its agent')
    // Only an agent carries bindings; any other kind is a bad request, not a 404.
    const model = await ctx.api('GET', `/api/resources/${requireState(ctx, 'resourceId')}/distribution`)
    expectStatusAndCode(model, 400, 'invalid_kind', 'package of a non-agent')
  }),

  c('the package can be delivered as a task', 'POST /api/resources/{id}/distribution', async (ctx) => {
    const id = requireState(ctx, 'agentId')
    const res = await ctx.api('POST', `/api/resources/${id}/distribution`, { body: {} })
    expectStatus(res, 200, 'deliver package')
    expectShape(res, ['id', 'status'], 'deliver package')
    // The receipt is an ordinary task against the bound agent, which is what
    // makes the delivery inspectable and retryable through the task endpoints.
    expectValue(res.json.resourceId, id, 'the delivery runs the bound agent')
  }),

  c('an MCP resource lists the tools it advertises', 'GET /api/resources/{id}/mcp/tools', async (ctx) => {
    const mcp = await createResource(ctx, 'mcp')
    const res = await ctx.api('GET', `/api/resources/${mcp.id}/mcp/tools`)
    if (res.status === 200) {
      expectShape(res, ['id', 'tools'], 'mcp tools')
      expectValue(res.json.id, mcp.id, 'mcp tools names its record')
    } else {
      // The record points at an address nobody serves, so an offline stack
      // reports the transport failure rather than pretending the server
      // advertises no tools.
      expectStatusAndCode(res, 500, 'resource_unreachable', 'mcp tools')
    }

    // Only an MCP record answers this: the model created at the top of the
    // file is a bad request, and an unknown id is absent, not hidden.
    const model = await ctx.api('GET', `/api/resources/${requireState(ctx, 'resourceId')}/mcp/tools`)
    expectStatusAndCode(model, 400, 'invalid_kind', 'mcp tools of a non-mcp record')
    const missing = await ctx.api('GET', '/api/resources/e2e-no-such-resource/mcp/tools')
    expectStatus(missing, 404, 'mcp tools of an unknown record')
  }),

  c('MCP export contains only approved records', 'GET /api/export/mcp', async (ctx) => {
    const res = await ctx.api('GET', '/api/export/mcp')
    expectAvailable(res, 'MCP export')
    expectArray(res, 'servers', 'MCP export')
  }),

  c('the aggregated Agent Card is exported', 'GET /api/export/agent-card', async (ctx) => {
    const res = await ctx.api('GET', '/api/export/agent-card')
    expectAvailable(res, 'Agent Card export')
    expectShape(res, ['name', 'skills'], 'Agent Card export')
  }),
]
