// Console API client. Every error keeps the backend's machine readable code in
// `error.code`; localisation happens in the copy layer, never here.
const BASE = ''

// A hung console read used to wait forever: fetch has no default timeout, so
// the 5s task poll could lock itself behind a request that never settled.
// Twenty seconds is longer than a slow catalogue read and short enough that
// the heartbeat recovers without a page reload. Long-running calls opt out
// with timeoutMs: 0.
export const REQUEST_TIMEOUT_MS = 20_000

function abortError() {
  const error = new Error('internal_error')
  error.code = 'internal_error'
  return error
}

export async function request(path, options = {}) {
  const timeoutMs = options.timeoutMs ?? REQUEST_TIMEOUT_MS
  const fetchOptions = { ...options }
  delete fetchOptions.timeoutMs
  delete fetchOptions.json
  delete fetchOptions.headers
  const headers = { ...(options.headers || {}) }
  // Multipart uploads must let the browser set the boundary itself, so callers
  // pass json: false and the JSON content type stays off the request.
  if (options.json !== false) headers['Content-Type'] = 'application/json'
  const init = {
    // Sessions are HttpOnly cookies, so every call has to be allowed to carry
    // them — including the ones the console makes before it knows who you are.
    credentials: 'include',
    ...fetchOptions,
    headers,
  }
  if (timeoutMs > 0 && !init.signal && typeof AbortSignal?.timeout === 'function') {
    init.signal = AbortSignal.timeout(timeoutMs)
  }
  let res
  try {
    res = await fetch(BASE + path, init)
  } catch (err) {
    if (err?.name === 'AbortError' || err?.name === 'TimeoutError') throw abortError()
    throw err
  }
  if (res.status === 204) return null
  const text = await res.text()
  let payload = null
  if (text) {
    try {
      payload = JSON.parse(text)
    } catch (parseError) {
      console.error('agenthub: response is not JSON', parseError)
    }
  }
  if (!res.ok) {
    const error = new Error(payload?.code || 'internal_error')
    error.code = payload?.code || 'internal_error'
    error.status = res.status
    error.payload = payload
    throw error
  }
  return payload
}

function body(data) {
  return { body: JSON.stringify(data) }
}

export function healthz() {
  return request('/healthz')
}

export function listResources({
  kind = '',
  q = '',
  namespace = '',
  status = '',
  discoverable = false,
  limit = 0,
  offset = 0,
} = {}) {
  const params = new URLSearchParams()
  if (kind) params.set('kind', kind)
  if (q) params.set('q', q)
  if (namespace) params.set('namespace', namespace)
  if (status) params.set('status', status)
  // The server applies the approval gate; the console never filters statuses
  // locally for a view that is meant to be invocable.
  if (discoverable) params.set('discoverable', 'true')
  // Paging is opt-in: a caller that asks for no window gets the whole catalogue,
  // which is what every view except the registry list wants. Sending limit=0
  // would be noise, and the URL is asserted in the tests.
  if (limit > 0) params.set('limit', String(limit))
  if (offset > 0) params.set('offset', String(offset))
  const query = params.toString()
  return request(`/api/resources${query ? `?${query}` : ''}`)
}

// getResourcesBatch reads up to 100 records in one request, in the order it was
// asked. The registry list is paged, so a grant row's resource id may sit on a
// page the console has not loaded: resolving those one GET at a time is the
// request burst this replaces.
export function getResourcesBatch(ids) {
  return request('/api/resources/batch', { method: 'POST', ...body({ ids }) })
}

export function createResource(entry) {
  return request('/api/resources', { method: 'POST', ...body(entry) })
}

export function updateResource(id, entry) {
  return request(`/api/resources/${encodeURIComponent(id)}`, { method: 'PUT', ...body(entry) })
}

export function deleteResource(id) {
  return request(`/api/resources/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export function setResourceHealth(id, health) {
  return request(`/api/resources/${encodeURIComponent(id)}/health`, { method: 'POST', ...body({ health }) })
}

// The ability package an agent receives: the mcp servers and skill manuals bound
// to it. GET is what the agent itself pulls; POST delivers the same package as a
// task, and the returned task id is the receipt.
export function getResourceDistribution(id) {
  return request(`/api/resources/${encodeURIComponent(id)}/distribution`)
}

export function pushResourceDistribution(id) {
  return request(`/api/resources/${encodeURIComponent(id)}/distribution`, { method: 'POST', ...body({}) })
}

// A probe asks the resource's own connector how the resource is doing and the
// server stores the answer, so the health dot stops showing a guess.
export function probeResource(id) {
  return request(`/api/resources/${encodeURIComponent(id)}/probe`, { method: 'POST', timeoutMs: 0, ...body({}) })
}

// Curation: submitting, approving, rejecting or deprecating a record. The
// reason is operator text about a record and travels with the transition only.
export function setResourceStatus(id, status, reason = '') {
  return request(`/api/resources/${encodeURIComponent(id)}/status`, {
    method: 'POST',
    ...body(reason ? { status, reason } : { status }),
  })
}

export function listApprovals() {
  return request('/api/registries/approvals')
}

export function listRegistries() {
  return request('/api/registries')
}

export function createRegistry(namespace) {
  return request('/api/registries', { method: 'POST', ...body(namespace) })
}

export function updateRegistry(id, namespace) {
  return request(`/api/registries/${encodeURIComponent(id)}`, { method: 'PUT', ...body(namespace) })
}

export function deleteRegistry(id) {
  return request(`/api/registries/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export function listSources(namespace = '') {
  const params = new URLSearchParams()
  if (namespace) params.set('namespace', namespace)
  const query = params.toString()
  return request(`/api/registry-sources${query ? `?${query}` : ''}`)
}

export function createSource(source) {
  return request('/api/registry-sources', { method: 'POST', ...body(source) })
}

export function updateSource(id, source) {
  return request(`/api/registry-sources/${encodeURIComponent(id)}`, { method: 'PUT', ...body(source) })
}

export function deleteSource(id) {
  return request(`/api/registry-sources/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export function syncSource(id) {
  return request(`/api/registry-sources/${encodeURIComponent(id)}/sync`, { method: 'POST', timeoutMs: 0, ...body({}) })
}

/** Prune retired source-owned records; dry_run previews without deleting. */
export function pruneSource(id, { dryRun = false, confirmAll = false } = {}) {
  return request(`/api/registry-sources/${encodeURIComponent(id)}/prune`, {
    method: 'POST',
    timeoutMs: 0,
    ...body({ dry_run: dryRun, confirm_all: confirmAll }),
  })
}

export function listTasks() {
  return request('/api/tasks')
}

export function getTask(id) {
  return request(`/api/tasks/${encodeURIComponent(id)}`)
}

export function getTaskSpans(id) {
  return request(`/api/tasks/${encodeURIComponent(id)}/spans`)
}

export function cancelTask(id) {
  return request(`/api/tasks/${encodeURIComponent(id)}/cancel`, { method: 'POST', ...body({}) })
}

export function resumeTask(id, text, parts = []) {
  return request(`/api/tasks/${encodeURIComponent(id)}/resume`, {
    method: 'POST',
    timeoutMs: 0,
    ...body({ message: { role: 'user', parts: [{ type: 'text', text }, ...(parts || [])] } }),
  })
}

// --- shared files --------------------------------------------------------

// POST /a2a caps its JSON-RPC body at 1 MiB, and one inline file is capped at
// 700 KiB after base64 decoding (the largest size that fits the 1 MiB wire cap).
// Larger files are uploaded to /api/files first and sent as a shared-file URI.
export const MAX_A2A_BODY = 1024 * 1024
export const MAX_INLINE_ATTACHMENT_BYTES = 700 << 10

function decodedBase64Length(encoded) {
  const clean = String(encoded || '').trim()
  if (!clean) return 0
  const padding = clean.endsWith('==') ? 2 : clean.endsWith('=') ? 1 : 0
  return Math.floor((clean.length * 3) / 4) - padding
}

function fileTooLarge() {
  const error = new Error('file_too_large')
  error.code = 'file_too_large'
  return error
}

export function uploadFile(file) {
  const form = new FormData()
  form.append('file', file)
  return request('/api/files', { method: 'POST', json: false, timeoutMs: 0, body: form })
}

export function listFiles() {
  return request('/api/files')
}

export function filesUrl(id) {
  return `/api/files/${encodeURIComponent(id)}/content`
}

/** Chunked ArrayBuffer -> base64 to avoid Function.apply stack overflow. */
export async function fileToBase64(file) {
  const bytes = new Uint8Array(await file.arrayBuffer())
  let binary = ''
  const chunk = 0x8000
  for (let i = 0; i < bytes.length; i += chunk) {
    binary += String.fromCharCode(...bytes.subarray(i, i + chunk))
  }
  return btoa(binary)
}

// --- A2A ------------------------------------------------------------------

function sendParams({ resourceId, text, flow, parts }) {
  const messageParts = [{ type: 'text', text }]
  for (const part of parts || []) {
    if (part) messageParts.push(part)
  }
  const params = { message: { role: 'user', parts: messageParts }, metadata: {} }
  if (resourceId) params.metadata.resourceId = resourceId
  if (flow) params.metadata.flow = flow
  return params
}

function sendBody(method, options) {
  const params = sendParams(options)
  for (const part of params.message.parts) {
    if (part?.type === 'file' && typeof part.file?.bytes === 'string' &&
        decodedBase64Length(part.file.bytes) > MAX_INLINE_ATTACHMENT_BYTES) {
      throw fileTooLarge()
    }
  }
  const body = JSON.stringify({ jsonrpc: '2.0', id: Date.now(), method, params })
  if (new TextEncoder().encode(body).length > MAX_A2A_BODY) {
    throw fileTooLarge()
  }
  return body
}

/** Runs a task and waits for the terminal state. */
export async function sendTask(options) {
  const res = await request('/a2a', {
    method: 'POST',
    timeoutMs: 0,
    body: sendBody('message/send', options),
  })
  if (res?.error) {
    const error = new Error(res.error.message || 'internal_error')
    error.code = res.error.message || 'internal_error'
    throw error
  }
  return res?.result
}

/**
 * Runs a task over SSE. onEvent receives {event, data} for every frame; the
 * stream ends with the terminal status update (there is no sentinel frame).
 *
 * `signal` is optional and new: passing an AbortController signal stops reading
 * and lets the caller walk away mid stream. An abort travels back out as the
 * platform's AbortError, so it never looks like a server failure.
 */
export async function streamTask(options, onEvent, signal) {
  const res = await fetch(BASE + '/a2a', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    signal,
    body: sendBody('message/stream', options),
  })
  if (!res.ok || !res.body) {
    const error = new Error('stream_unavailable')
    error.code = 'stream_unavailable'
    throw error
  }
  const reader = res.body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''
  for (;;) {
    if (signal?.aborted) {
      await reader.cancel()
      break
    }
    const { value, done } = await reader.read()
    if (done) break
    buffer += decoder.decode(value, { stream: true })
    const chunks = buffer.split('\n\n')
    buffer = chunks.pop() || ''
    for (const chunk of chunks) {
      const eventName = /^event:\s*(.+)$/m.exec(chunk)?.[1]?.trim()
      const dataLine = /^data:\s*(.+)$/m.exec(chunk)?.[1]
      if (!dataLine) continue
      let payload
      try {
        // The data line is already valid JSON: its text fields encode newlines
        // as \\n escapes. Unescaping them before parsing turns a valid frame
        // into invalid JSON and silently drops it, including terminal updates.
        payload = JSON.parse(dataLine)
      } catch (parseError) {
        console.error('agenthub: SSE frame is not JSON', parseError)
        continue
      }
      // A JSON-RPC error frame still arrives as HTTP 200. Surface it as a
      // rejection just like sendTask does, or the console stays silent on
      // errors such as file_too_large / file_unsupported (v32-N1).
      if (payload?.error) {
        await reader.cancel().catch(() => {})
        const code = payload.error.data?.code ||
          (typeof payload.error.code === 'string' ? payload.error.code : '') ||
          payload.error.message || 'internal_error'
        const error = new Error(payload.error.message || code)
        error.code = code
        throw error
      }
      onEvent({ event: eventName, data: payload?.result ?? payload })
    }
  }
}

/** Subscribes to the live broker feed of an existing task. */
export function subscribeTaskEvents(id, onEvent) {
  const source = new EventSource(`${BASE}/api/tasks/${encodeURIComponent(id)}/events`)
  for (const name of ['task_status_update', 'task_artifact_update', 'message', 'task_span_update']) {
    source.addEventListener(name, (evt) => {
      try {
        onEvent({ event: name, data: JSON.parse(evt.data) })
      } catch (parseError) {
        console.error('agenthub: SSE frame is not JSON', parseError)
      }
    })
  }
  return () => source.close()
}

export function mcpExport() {
  return request('/api/export/mcp')
}

// --- identity --------------------------------------------------------------

export function authConfig() {
  return request('/api/auth/config')
}

export function register(payload) {
  return request('/api/auth/register', { method: 'POST', ...body(payload) })
}

export function login(email, password) {
  return request('/api/auth/login', { method: 'POST', ...body({ email, password }) })
}

export function logout() {
  return request('/api/auth/logout', { method: 'POST', ...body({}) })
}

export function me() {
  return request('/api/auth/me')
}

export function listSessions() {
  return request('/api/auth/sessions')
}

export function revokeSession(id) {
  return request(`/api/auth/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

// --- administration --------------------------------------------------------

export function listUsers(q = '') {
  const query = q ? `?${new URLSearchParams({ q }).toString()}` : ''
  return request(`/api/users${query}`)
}

export function getUser(id) {
  return request(`/api/users/${encodeURIComponent(id)}`)
}

export function createUser(payload) {
  return request('/api/users', { method: 'POST', ...body(payload) })
}

export function updateUser(id, payload) {
  return request(`/api/users/${encodeURIComponent(id)}`, { method: 'PUT', ...body(payload) })
}

export function deleteUser(id) {
  return request(`/api/users/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export function revokeUserSessions(id) {
  return request(`/api/users/${encodeURIComponent(id)}/sessions`, { method: 'DELETE' })
}

export function listPermissions() {
  return request('/api/permissions')
}

export function listRoles() {
  return request('/api/roles')
}

export function createRole(payload) {
  return request('/api/roles', { method: 'POST', ...body(payload) })
}

export function updateRole(id, payload) {
  return request(`/api/roles/${encodeURIComponent(id)}`, { method: 'PUT', ...body(payload) })
}

export function deleteRole(id) {
  return request(`/api/roles/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export function listGroups() {
  return request('/api/groups')
}

export function createGroup(payload) {
  return request('/api/groups', { method: 'POST', ...body(payload) })
}

export function updateGroup(id, payload) {
  return request(`/api/groups/${encodeURIComponent(id)}`, { method: 'PUT', ...body(payload) })
}

export function deleteGroup(id) {
  return request(`/api/groups/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export function listGrants(resource = '') {
  const query = resource ? `?${new URLSearchParams({ resource }).toString()}` : ''
  return request(`/api/grants${query}`)
}

export function createGrant(payload) {
  return request('/api/grants', { method: 'POST', ...body(payload) })
}

export function deleteGrant(id) {
  return request(`/api/grants/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

// --- database checkpoints -------------------------------------------------

export function listBackups() {
  return request('/api/backups')
}

export function createBackup(label = '') {
  return request('/api/backups', { method: 'POST', timeoutMs: 0, ...body({ label }) })
}

export function getBackupSchedule() {
  return request('/api/backups/schedule')
}

export function saveBackupSchedule(payload) {
  return request('/api/backups/schedule', { method: 'PUT', ...body(payload) })
}

export function deleteBackup(id) {
  return request(`/api/backups/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

// restoreBackup needs the checkpoint id echoed back: it is the last chance to
// notice the wrong row before every table is rewritten.
export function restoreBackup(id, confirm) {
  return request(`/api/backups/${encodeURIComponent(id)}/restore`, { method: 'POST', timeoutMs: 0, ...body({ confirm }) })
}

// downloadBackup is the only endpoint that answers with a file instead of JSON,
// so it cannot go through `request`: the name comes from the header the server
// sends, and the bytes stay a blob until the browser saves them. It still needs
// the same guard — a checkpoint that hangs mid-download otherwise leaves the
// console spinning without any error.
export async function downloadBackup(id) {
  const init = { credentials: 'include' }
  if (typeof AbortSignal?.timeout === 'function') {
    init.signal = AbortSignal.timeout(REQUEST_TIMEOUT_MS)
  }
  try {
    const res = await fetch(`${BASE}/api/backups/${encodeURIComponent(id)}/download`, init)
    if (!res.ok) {
      let failure = 'internal_error'
      try {
        failure = (await res.json())?.code || failure
      } catch (parseError) {
        console.error('agenthub: error body is not JSON', parseError)
      }
      const error = new Error(failure)
      error.code = failure
      error.status = res.status
      throw error
    }
    return { blob: await res.blob(), filename: filenameFrom(res.headers.get('Content-Disposition')) }
  } catch (err) {
    if (err?.name === 'AbortError' || err?.name === 'TimeoutError') throw abortError()
    throw err
  }
}

function filenameFrom(header) {
  const match = /filename="?([^";]+)"?/.exec(header || '')
  return match ? match[1].trim() : 'checkpoint.tar.gz'
}

// --- API keys ------------------------------------------------------------
// Programmatic credentials. The create call returns the key plus a one-time
// `token` that the console shows exactly once; list/get/revoke never expose it.

export function listAPIKeys() {
  return request('/api/api-keys')
}

export function createAPIKey(payload) {
  return request('/api/api-keys', { method: 'POST', ...body(payload) })
}

export function updateAPIKey(id, payload) {
  return request(`/api/api-keys/${encodeURIComponent(id)}`, { method: 'PUT', ...body(payload) })
}

export function revokeAPIKey(id) {
  return request(`/api/api-keys/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

// --- Audit trail ---------------------------------------------------------
// The trail is append only on the server; the console only ever reads it. The
// verify call recomputes the hash chain, which is what turns "these rows exist"
// into "these rows were not edited".

export function listAudit({ from = '', to = '', actor = '', action = '', resource = '', source = '', outcome = '', q = '', before = 0, limit = 100 } = {}) {
  const params = new URLSearchParams()
  if (from) params.set('from', from)
  if (to) params.set('to', to)
  if (actor) params.set('actor', actor)
  if (action) params.set('action', action)
  if (resource) params.set('resource', resource)
  if (source) params.set('source', source)
  if (outcome) params.set('outcome', outcome)
  if (q) params.set('q', q)
  if (before) params.set('before', String(before))
  if (limit) params.set('limit', String(limit))
  const query = params.toString()
  return request(`/api/audit${query ? `?${query}` : ''}`)
}

export function getAudit(eventId) {
  return request(`/api/audit/${encodeURIComponent(eventId)}`)
}

export function verifyAudit({ from = '', to = '' } = {}) {
  const params = new URLSearchParams()
  if (from) params.set('from', from)
  if (to) params.set('to', to)
  const query = params.toString()
  return request(`/api/audit/verify${query ? `?${query}` : ''}`)
}

// saveBlob hands a downloaded archive to the browser. The object URL is revoked
// straight after the click so a large checkpoint does not stay pinned in memory.
export function saveBlob(blob, filename) {
  const url = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.download = filename
  document.body.appendChild(link)
  link.click()
  link.remove()
  URL.revokeObjectURL(url)
}
