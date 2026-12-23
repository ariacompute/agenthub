// Pure topology projection for the console's graph screen.
//
// Everything here is free of Vue and of the network: nodes and edges are built
// from a resource catalogue, a task window and the spans of those tasks. The
// view only renders the result, which is what makes the graph testable in the
// console's node test environment (the .vue templates are not mounted there).
//
// Rules that matter:
//   - "in use" is task activity: a resource is used when a task or one of its
//     spans names it. An agent that was used also pulls in the mcp servers and
//     skill manuals bound to it, so the structure around the activity is visible.
//   - flow edges come from consecutive spans of one task. A control span
//     (branch / parallel) carries no resourceId and is skipped rather than
//     invented as a node.
//   - an id that is no longer in the catalogue is skipped: inventing a kind for
//     it would put a made-up lane on screen.
//   - same from -> to is one edge; a flow edge wins over a binding edge, the
//     worst status wins, and the newest timestamp wins.

import { nameOf, rawNameOf } from './format.js'

export { nameOf }

export const KINDS = ['model', 'agent', 'mcp', 'skill', 'cli', 'custom']

export const ACTIVE_STATES = ['submitted', 'working', 'input-required']

export const MAX_TASKS = 50
export const MAX_NODES = 120

const STATUS_WEIGHT = { skipped: 1, ok: 2, 'input-required': 3, error: 4 }

// Timestamps arrive as ISO strings; an unparsable value is simply "oldest", so
// one bad row cannot decide the window order.
function timestampOf(value) {
  const ms = Date.parse(value || '')
  return Number.isFinite(ms) ? ms : 0
}

function statusOf(value) {
  return Object.prototype.hasOwnProperty.call(STATUS_WEIGHT, value) ? value : 'ok'
}

function worseStatus(a, b) {
  return STATUS_WEIGHT[statusOf(b)] > STATUS_WEIGHT[statusOf(a)] ? statusOf(b) : statusOf(a)
}

function kindOf(entry) {
  return KINDS.includes(entry?.kind) ? entry.kind : 'custom'
}

/**
 * Health is a string on the wire, but older fixtures and a few test doubles
 * carry `{ status }`. Accept both so the node never renders an empty health.
 */
export function healthOf(entry) {
  const health = entry?.health
  if (typeof health === 'string') return health || 'unknown'
  if (health && typeof health === 'object') return health.status || 'unknown'
  return 'unknown'
}

/** Newest first, with the id as a stable tie-break. */
export function pickTaskWindow(tasks, windowSize, maxTasks = MAX_TASKS) {
  const sorted = [...(tasks ?? [])].sort((a, b) => {
    const byTime = timestampOf(b?.status?.timestamp) - timestampOf(a?.status?.timestamp)
    if (byTime !== 0) return byTime
    return String(a?.id ?? '').localeCompare(String(b?.id ?? ''))
  })
  const size = windowSize > 0 ? Math.min(windowSize, maxTasks) : maxTasks
  return sorted.slice(0, size)
}

function bindingsOf(entry, catalogue) {
  if (entry?.kind !== 'agent') return []
  const agent = entry.kind_config?.agent
  if (!agent) return []
  const out = []
  for (const [field, kind] of [['mcp', 'mcp'], ['skills', 'skill']]) {
    const refs = Array.isArray(agent[field]) ? agent[field] : []
    for (const raw of refs) {
      const id = typeof raw === 'string' ? raw.trim() : ''
      const target = catalogue.get(id)
      if (!target || target.kind !== kind) continue
      out.push({ from: entry.id, to: id })
    }
  }
  return out
}

/**
 * @param {object} input
 * @param {Array} input.resources  the whole catalogue the caller may see
 * @param {Array} input.tasks      every task the server returned
 * @param {object} input.spansByTask  taskId -> span array
 * @param {'inUse'|'all'} input.scope
 * @param {number} input.windowSize  0 means "all tasks in the cap"
 */
export function buildTopology({
  resources = [],
  tasks = [],
  spansByTask = {},
  scope = 'inUse',
  windowSize = 10,
  maxTasks = MAX_TASKS,
  maxNodes = MAX_NODES,
} = {}) {
  const catalogue = new Map()
  for (const entry of resources ?? []) {
    if (entry && typeof entry.id === 'string' && entry.id) catalogue.set(entry.id, entry)
  }

  const windowTasks = pickTaskWindow(tasks, windowSize, maxTasks)
  const usage = new Map()

  for (const task of windowTasks) {
    const seen = new Set()
    const active = ACTIVE_STATES.includes(task?.status?.state)
    const touch = (id, at) => {
      if (!id || !catalogue.has(id)) return
      const row = usage.get(id) ?? { count: 0, lastAt: '', active: false }
      if (!seen.has(id)) {
        seen.add(id)
        row.count += 1
      }
      if (timestampOf(at) >= timestampOf(row.lastAt)) row.lastAt = at || row.lastAt
      if (active) row.active = true
      usage.set(id, row)
    }
    touch(task?.resourceId, task?.status?.timestamp)
    const spans = Array.isArray(spansByTask?.[task?.id]) ? spansByTask[task.id] : []
    for (const span of spans) {
      touch(span?.resourceId, span?.endAt || span?.startAt)
    }
  }

  const bindings = []
  for (const entry of catalogue.values()) {
    bindings.push(...bindingsOf(entry, catalogue))
  }

  const visible = new Set()
  if (scope === 'all') {
    for (const id of catalogue.keys()) visible.add(id)
  } else {
    for (const id of usage.keys()) visible.add(id)
    // A used agent brings its bound abilities with it. The reverse expansion
    // (used mcp -> every agent that binds it) would drag unrelated agents in.
    for (const binding of bindings) {
      if (usage.has(binding.from)) visible.add(binding.to)
    }
  }

  const ordered = [...visible]
    .map((id) => catalogue.get(id))
    .filter(Boolean)
    .sort((a, b) => {
      const byKind = KINDS.indexOf(kindOf(a)) - KINDS.indexOf(kindOf(b))
      if (byKind !== 0) return byKind
      const left = usage.get(a.id)
      const right = usage.get(b.id)
      if (Boolean(right?.active) !== Boolean(left?.active)) return right?.active ? 1 : -1
      const byCount = (right?.count ?? 0) - (left?.count ?? 0)
      if (byCount !== 0) return byCount
      return String(a.id).localeCompare(String(b.id))
    })

  const truncated = ordered.length > maxNodes
  const picked = ordered.slice(0, maxNodes)
  const pickedIds = new Set(picked.map((entry) => entry.id))
  const boundTargets = new Set(bindings.map((binding) => binding.to))

  const nodes = picked.map((entry) => {
    const row = usage.get(entry.id)
    return {
      id: entry.id,
      name: nameOf(entry),
      rawName: rawNameOf(entry),
      kind: kindOf(entry),
      health: healthOf(entry),
      usage: row?.count ?? 0,
      lastAt: row?.lastAt ?? '',
      active: Boolean(row?.active),
      bound: boundTargets.has(entry.id),
    }
  })

  const edgeMap = new Map()
  const addEdge = (from, to, relation, status, active, at) => {
    if (!from || !to || from === to) return
    if (!pickedIds.has(from) || !pickedIds.has(to)) return
    const id = `${from}->${to}`
    const current = edgeMap.get(id)
    if (current) {
      if (relation === 'flow') current.count += 1
      current.relation = current.relation === 'flow' || relation === 'flow' ? 'flow' : 'bind'
      current.status = worseStatus(current.status, status)
      current.active = current.active || Boolean(active)
      if (timestampOf(at) >= timestampOf(current.lastAt)) current.lastAt = at || current.lastAt
      return
    }
    edgeMap.set(id, {
      id,
      from,
      to,
      relation,
      status: statusOf(status),
      active: Boolean(active),
      count: relation === 'flow' ? 1 : 0,
      lastAt: at || '',
    })
  }

  for (const binding of bindings) {
    addEdge(binding.from, binding.to, 'bind', 'ok', false, '')
  }

  for (const task of windowTasks) {
    const spans = (Array.isArray(spansByTask?.[task?.id]) ? spansByTask[task.id] : [])
      .map((span, index) => ({ span, index }))
      .sort((a, b) => {
        const byTime = timestampOf(a.span?.startAt) - timestampOf(b.span?.startAt)
        return byTime !== 0 ? byTime : a.index - b.index
      })
      .map((row) => row.span)
    const active = ACTIVE_STATES.includes(task?.status?.state)
    for (let i = 0; i + 1 < spans.length; i += 1) {
      const from = spans[i]?.resourceId
      const to = spans[i + 1]?.resourceId
      // The hop carries the worst of the two steps it joins: a failing callee
      // colours the edge that called it, not only the node it landed on.
      const status = worseStatus(spans[i]?.status, spans[i + 1]?.status)
      addEdge(from, to, 'flow', status, active, spans[i]?.endAt || spans[i]?.startAt)
    }
  }

  const edges = [...edgeMap.values()].sort((a, b) => a.id.localeCompare(b.id))

  return {
    nodes,
    edges,
    tasks: windowTasks,
    truncated,
    catalogueSize: catalogue.size,
    usedCount: usage.size,
  }
}

/**
 * Six fixed columns, one per kind, in KINDS order. The height grows with the
 * busiest lane so cards never overlap; an empty lane still gets its header.
 */
export function layout2d(nodes, { width = 1200, minHeight = 720 } = {}) {
  const lanes = KINDS.map((kind) => (nodes ?? []).filter((node) => node.kind === kind))
  const rows = Math.max(1, ...lanes.map((lane) => lane.length))
  const height = Math.max(minHeight, 108 + rows * 68)
  const left = 40
  const right = width - 40
  const columnWidth = (right - left) / KINDS.length
  const top = 80
  const bottom = height - 34
  const step = rows > 1 ? (bottom - top) / (rows - 1) : 0
  const positions = {}
  const columns = KINDS.map((kind, index) => ({
    kind,
    x: left + columnWidth * index + columnWidth / 2,
    count: lanes[index].length,
  }))
  lanes.forEach((lane, index) => {
    const center = (top + bottom) / 2
    lane.forEach((node, row) => {
      positions[node.id] = {
        x: columns[index].x,
        y: lane.length === 1 ? center : center + (row - (lane.length - 1) / 2) * step,
      }
    })
  })
  return { width, height, columns, positions }
}

/**
 * Six clusters on a ring. The vertical axis is left to the renderer's curve
 * lift and camera, so the layout stays a flat, deterministic ring.
 */
export function layout3d(nodes, { radius = 300, perRow = 4, columnGap = 66, rowGap = 60 } = {}) {
  const positions = {}
  const clusters = KINDS.map((kind, index) => {
    const angle = (index / KINDS.length) * Math.PI * 2 - Math.PI / 2
    return {
      kind,
      x: Math.cos(angle) * radius,
      z: Math.sin(angle) * radius,
      count: (nodes ?? []).filter((node) => node.kind === kind).length,
    }
  })
  KINDS.forEach((kind, index) => {
    const lane = (nodes ?? []).filter((node) => node.kind === kind)
    const rows = Math.max(1, Math.ceil(lane.length / perRow))
    lane.forEach((node, row) => {
      const column = row % perRow
      const line = Math.floor(row / perRow)
      positions[node.id] = {
        x: clusters[index].x + (column - (perRow - 1) / 2) * columnGap,
        y: ((rows - 1) / 2 - line) * rowGap,
        z: clusters[index].z,
      }
    })
  })
  return { positions, clusters, radius }
}

/** A quadratic edge between two card centres, shortened to the card edges. */
export function edgePath(from, to, index = 0) {
  if (!from || !to) return ''
  const dx = to.x - from.x
  const dy = to.y - from.y
  const length = Math.hypot(dx, dy)
  if (!length) return ''
  const unitX = dx / length
  const unitY = dy / length
  const pad = Math.min(70, length / 3)
  const startX = from.x + unitX * pad
  const startY = from.y + unitY * pad
  const endX = to.x - unitX * pad
  const endY = to.y - unitY * pad
  const bend = (((index % 5) + 5) % 5 - 2) * 18
  const controlX = (startX + endX) / 2 + -unitY * bend
  const controlY = (startY + endY) / 2 + unitX * bend
  const round = (value) => Math.round(value * 100) / 100
  return `M ${round(startX)} ${round(startY)} Q ${round(controlX)} ${round(controlY)} ${round(endX)} ${round(endY)}`
}

const PALETTES = {
  dark: {
    kind: {
      model: 0xffffff,
      agent: 0xcccccc,
      mcp: 0x999999,
      skill: 0x666666,
      cli: 0x454545,
      custom: 0x2e2e2e,
    },
    edge: 0x8a8a8a,
    text: 0xffffff,
    dim: 0x3a3a3a,
  },
  light: {
    kind: {
      model: 0x0d0d0d,
      agent: 0x2b2b2b,
      mcp: 0x4a4a4a,
      skill: 0x666666,
      cli: 0x8a8a8a,
      custom: 0xa8a8a8,
    },
    edge: 0x4a4a4a,
    text: 0x0d0d0d,
    dim: 0xbbbbbb,
  },
}

export function themeColors(theme) {
  return theme === 'light' ? PALETTES.light : PALETTES.dark
}
