import { describe, expect, it } from 'vitest'
import {
  ACTIVE_STATES,
  KINDS,
  MAX_NODES,
  MAX_TASKS,
  buildTopology,
  edgePath,
  healthOf,
  layout2d,
  layout3d,
  nameOf,
  pickTaskWindow,
  themeColors,
} from '../src/lib/topology.js'

const RESOURCES = [
  { id: 'model-1', kind: 'model', name: 'gpt', health: 'healthy' },
  {
    id: 'agent-1',
    kind: 'agent',
    name: 'planner',
    health: { status: 'degraded' },
    kind_config: { agent: { mcp: ['mcp-1', 'missing'], skills: ['skill-1', 'mcp-1'] } },
  },
  { id: 'mcp-1', kind: 'mcp', name: 'search', health: 'unhealthy' },
  { id: 'skill-1', kind: 'skill', name: 'triage', health: 'healthy' },
  { id: 'cli-1', kind: 'cli', name: 'gh', health: 'unknown' },
  { id: 'custom-1', kind: 'custom', name: 'other', health: 'healthy' },
]

const TASKS = [
  { id: 't-new', resourceId: 'agent-1', status: { state: 'working', timestamp: '2026-01-02T00:00:00Z' } },
  { id: 't-old', resourceId: 'mcp-1', status: { state: 'completed', timestamp: '2026-01-01T00:00:00Z' } },
  { id: 't-mid', resourceId: 'skill-1', status: { state: 'completed', timestamp: '2026-01-01T12:00:00Z' } },
  { id: 't-gone', resourceId: 'deleted-resource', status: { state: 'completed', timestamp: '2026-01-01T06:00:00Z' } },
]

const SPANS = {
  't-new': [
    { resourceId: 'agent-1', status: 'ok', startAt: '2026-01-02T00:00:01Z', endAt: '2026-01-02T00:00:02Z' },
    { resourceId: 'mcp-1', status: 'error', startAt: '2026-01-02T00:00:03Z', endAt: '2026-01-02T00:00:04Z' },
    { resourceId: 'mcp-1', status: 'ok', startAt: '2026-01-02T00:00:05Z' },
    { resourceId: 'skill-1', status: 'ok', startAt: '2026-01-02T00:00:06Z' },
  ],
  't-old': [{ resourceId: 'mcp-1', status: 'ok', startAt: '2026-01-01T00:00:01Z' }],
  't-mid': [{ resourceId: 'skill-1', status: 'ok', startAt: '2026-01-01T12:00:01Z' }],
}

const input = (overrides = {}) => ({
  resources: RESOURCES,
  tasks: TASKS,
  spansByTask: SPANS,
  scope: 'inUse',
  windowSize: 10,
  ...overrides,
})

describe('healthOf / nameOf', () => {
  it('accepts the wire string and the older object shape', () => {
    expect(healthOf({ health: 'healthy' })).toBe('healthy')
    expect(healthOf({ health: { status: 'degraded' } })).toBe('degraded')
    expect(healthOf({ health: { status: '' } })).toBe('unknown')
    expect(healthOf({ health: {} })).toBe('unknown')
    expect(healthOf({})).toBe('unknown')
    expect(healthOf({ health: '' })).toBe('unknown')
    expect(healthOf(null)).toBe('unknown')
  })

  it('prefers the display name, then the registry name, then the id', () => {
    expect(nameOf({ display_name: 'Shown', name: 'raw', id: 'x' })).toBe('Shown')
    expect(nameOf({ name: 'raw', id: 'x' })).toBe('raw')
    expect(nameOf({ id: 'x' })).toBe('x')
    expect(nameOf(null)).toBe('')
  })
})

describe('pickTaskWindow', () => {
  it('keeps the newest tasks and caps the window', () => {
    const picked = pickTaskWindow(TASKS, 10)
    expect(picked.map((task) => task.id)).toEqual(['t-new', 't-mid', 't-gone', 't-old'])
    expect(pickTaskWindow(TASKS, 2).map((task) => task.id)).toEqual(['t-new', 't-mid'])
    expect(pickTaskWindow(TASKS, 0).length).toBe(4)
  })

  it('falls back to the id when timestamps tie and tolerates missing input', () => {
    const tied = [
      { id: 'b', status: { timestamp: '2026-01-01T00:00:00Z' } },
      { id: 'a', status: { timestamp: '2026-01-01T00:00:00Z' } },
      { id: 'c', status: {} },
    ]
    expect(pickTaskWindow(tied, 10).map((task) => task.id)).toEqual(['a', 'b', 'c'])
    expect(pickTaskWindow(undefined, 10)).toEqual([])
    expect(pickTaskWindow(TASKS, 0, 1).length).toBe(1)

    // A row without an id sorts under the empty string, not under "undefined".
    const anonymous = [{ status: {} }, { status: {} }]
    expect(pickTaskWindow(anonymous, 10)).toHaveLength(2)
  })
})

describe('buildTopology', () => {
  it('builds the in-use graph and pulls in an agent binding', () => {
    const graph = buildTopology(input())
    expect(graph.nodes.map((node) => node.id)).toEqual(['agent-1', 'mcp-1', 'skill-1'])
    expect(graph.catalogueSize).toBe(6)
    expect(graph.usedCount).toBe(3)
    expect(graph.truncated).toBe(false)
    expect(graph.tasks.map((task) => task.id)).toEqual(['t-new', 't-mid', 't-gone', 't-old'])

    const agent = graph.nodes.find((node) => node.id === 'agent-1')
    expect(agent).toMatchObject({
      kind: 'agent', health: 'degraded', usage: 1, active: true, bound: false, rawName: 'planner',
    })
    const mcp = graph.nodes.find((node) => node.id === 'mcp-1')
    expect(mcp).toMatchObject({ kind: 'mcp', usage: 2, active: true, bound: true })
    const skill = graph.nodes.find((node) => node.id === 'skill-1')
    expect(skill).toMatchObject({ kind: 'skill', usage: 2, active: true, bound: true })

    const flow = graph.edges.find((edge) => edge.id === 'agent-1->mcp-1')
    expect(flow).toMatchObject({ relation: 'flow', status: 'error', active: true, count: 1 })
    expect(flow.lastAt).toBe('2026-01-02T00:00:02Z')
    expect(graph.edges.find((edge) => edge.id === 'mcp-1->skill-1')).toMatchObject({
      relation: 'flow',
      status: 'ok',
      count: 1,
    })
    // The self hop and the missing catalogue entry are not edges.
    expect(graph.edges.some((edge) => edge.from === edge.to)).toBe(false)
    expect(graph.edges.some((edge) => edge.from === 'deleted-resource')).toBe(false)
  })

  it('shows the whole catalogue in the all scope, and merges a binding into its flow edge', () => {
    const graph = buildTopology(input({ scope: 'all' }))
    expect(graph.nodes).toHaveLength(6)
    expect(graph.nodes.map((node) => node.kind)).toEqual([...KINDS])
    const agentToSkill = graph.edges.filter((edge) => edge.id === 'agent-1->skill-1')
    expect(agentToSkill).toHaveLength(1)
    expect(agentToSkill[0].relation).toBe('bind')
    expect(graph.edges.find((edge) => edge.id === 'mcp-1->skill-1').relation).toBe('flow')
    expect(graph.edges.find((edge) => edge.id === 'agent-1->mcp-1').count).toBe(1)
  })

  it('draws nothing in the in-use scope when no task or binding is active', () => {
    const graph = buildTopology(input({ tasks: [], spansByTask: {} }))
    expect(graph.nodes).toEqual([])
    expect(graph.edges).toEqual([])
    expect(graph.usedCount).toBe(0)
  })

  it('honours the task window and the node cap', () => {
    const recent = buildTopology(input({ windowSize: 1 }))
    expect(recent.nodes.map((node) => node.id)).toEqual(['agent-1', 'mcp-1', 'skill-1'])
    expect(recent.edges.find((edge) => edge.id === 'agent-1->mcp-1').count).toBe(1)

    const capped = buildTopology(input({ maxNodes: 1 }))
    expect(capped.truncated).toBe(true)
    expect(capped.nodes.map((node) => node.id)).toEqual(['agent-1'])
    expect(capped.edges).toEqual([])
  })

  it('sorts by activity, usage and id inside a kind', () => {
    const resources = [
      { id: 'agent-z', kind: 'agent', name: 'zeta' },
      { id: 'agent-a', kind: 'agent', name: 'alpha' },
      { id: 'agent-m', kind: 'agent', name: 'mid' },
    ]
    const tasks = [
      { id: 't1', resourceId: 'agent-a', status: { state: 'completed', timestamp: '2026-01-01T00:00:00Z' } },
      { id: 't2', resourceId: 'agent-m', status: { state: 'working', timestamp: '2026-01-01T00:00:01Z' } },
      { id: 't3', resourceId: 'agent-a', status: { state: 'completed', timestamp: '2026-01-01T00:00:02Z' } },
    ]
    const graph = buildTopology({ resources, tasks, spansByTask: {}, scope: 'all' })
    expect(graph.nodes.map((node) => node.id)).toEqual(['agent-m', 'agent-a', 'agent-z'])

    // Nothing active and nothing used: the id breaks the tie.
    const unranked = buildTopology({
      resources: [
        { id: 'agent-z', kind: 'agent' },
        { id: 'agent-a', kind: 'agent' },
      ],
      tasks: [],
      spansByTask: {},
      scope: 'all',
    })
    expect(unranked.nodes.map((node) => node.id)).toEqual(['agent-a', 'agent-z'])
  })

  it('keeps a binding that is only a structure, even when its agent was never called', () => {
    const resources = [
      { id: 'agent-1', kind: 'agent', kind_config: { agent: { mcp: ['mcp-1'] } } },
      { id: 'mcp-1', kind: 'mcp' },
    ]
    const graph = buildTopology({ resources, tasks: [], spansByTask: {}, scope: 'all' })
    expect(graph.edges).toEqual([
      expect.objectContaining({ from: 'agent-1', to: 'mcp-1', relation: 'bind', count: 0 }),
    ])
  })

  it('ignores malformed entries instead of inventing nodes', () => {
    const resources = [
      { id: 'unknown-kind', kind: 'future-kind', name: 'x' },
      { id: '', kind: 'agent' },
      null,
      { id: 'agent-1', kind: 'agent', kind_config: { agent: { mcp: [null, '', 'missing'], skills: 'nope' } } },
    ]
    const graph = buildTopology({
      resources,
      tasks: [{ id: 't', resourceId: 'unknown-kind', status: { state: 'completed', timestamp: '2026-01-01T00:00:00Z' } }],
      spansByTask: {},
      scope: 'all',
    })
    expect(graph.nodes.map((node) => node.id)).toEqual(['agent-1', 'unknown-kind'])
    expect(graph.nodes.find((node) => node.id === 'unknown-kind').kind).toBe('custom')
    expect(graph.edges).toEqual([])
  })

  it('keeps the raw registry key on nodes whose display name repeats', () => {
    const graph = buildTopology({
      resources: [
        { id: 'dup-a', kind: 'model', name: 'dup-a', display_name: 'Shared Label', health: 'healthy' },
        { id: 'dup-b', kind: 'model', name: 'dup-b', display_name: 'Shared Label', health: 'healthy' },
      ],
      tasks: [],
      spansByTask: {},
      scope: 'all',
    })
    expect(graph.nodes.map((node) => node.name)).toEqual(['Shared Label', 'Shared Label'])
    expect(graph.nodes.map((node) => node.rawName)).toEqual(['dup-a', 'dup-b'])
  })

  it('tolerates missing input and caps the task window', () => {
    expect(buildTopology()).toMatchObject({ nodes: [], edges: [], tasks: [], truncated: false })
    expect(buildTopology({ resources: null }).nodes).toEqual([])
    expect(buildTopology({
      resources: RESOURCES,
      tasks: TASKS,
      spansByTask: { 't-new': 'nope' },
      scope: 'inUse',
    }).nodes).toHaveLength(3)
    expect(MAX_TASKS).toBe(50)
    expect(MAX_NODES).toBe(120)
    expect(ACTIVE_STATES).toContain('input-required')
  })

  it('normalises an unknown span status instead of guessing a colour', () => {
    const graph = buildTopology({
      resources: [
        { id: 'agent-1', kind: 'agent' },
        { id: 'mcp-1', kind: 'mcp' },
      ],
      tasks: [{ id: 't1', resourceId: 'agent-1', status: { state: 'working', timestamp: '2026-01-01T00:00:00Z' } }],
      spansByTask: {
        t1: [
          { resourceId: 'agent-1', status: 'mystery', startAt: '2026-01-01T00:00:00Z' },
          { resourceId: 'mcp-1', status: 'sideways', startAt: '2026-01-01T00:00:01Z' },
        ],
      },
    })
    expect(graph.edges.find((edge) => edge.id === 'agent-1->mcp-1').status).toBe('ok')
  })

  it('keeps a used resource that carries no timestamp at all', () => {
    const graph = buildTopology({
      resources: [{ id: 'agent-1', kind: 'agent' }],
      tasks: [{ id: 't1', resourceId: 'agent-1' }],
      spansByTask: {},
    })
    expect(graph.nodes).toEqual([
      expect.objectContaining({ id: 'agent-1', usage: 1, lastAt: '', active: false }),
    ])
  })

  it('ranks activity over count, and count over id, without usage rows', () => {
    const resources = [
      { id: 'agent-a', kind: 'agent' },
      { id: 'agent-b', kind: 'agent' },
      { id: 'agent-c', kind: 'agent' },
    ]
    const tasks = [
      { id: 't1', resourceId: 'agent-a', status: { state: 'working', timestamp: '2026-01-01T00:00:00Z' } },
    ]
    const graph = buildTopology({ resources, tasks, spansByTask: {}, scope: 'all' })
    expect(graph.nodes.map((node) => node.id)).toEqual(['agent-a', 'agent-b', 'agent-c'])

    // The same records discovered in another order: an unused neighbour is
    // compared before any usage row for it exists.
    const reordered = buildTopology({
      resources: [resources[1], resources[2], resources[0]],
      tasks,
      spansByTask: {},
      scope: 'all',
    })
    expect(reordered.nodes.map((node) => node.id)).toEqual(['agent-a', 'agent-b', 'agent-c'])

    // Two used neighbours: the comparator reads the usage row on both sides.
    const bothUsed = buildTopology({
      resources: [
        { id: 'agent-a', kind: 'agent' },
        { id: 'agent-b', kind: 'agent' },
      ],
      tasks: [
        { id: 't1', resourceId: 'agent-a', status: { state: 'completed', timestamp: '2026-01-01T00:00:00Z' } },
        { id: 't2', resourceId: 'agent-a', status: { state: 'completed', timestamp: '2026-01-01T00:00:01Z' } },
        { id: 't3', resourceId: 'agent-b', status: { state: 'completed', timestamp: '2026-01-01T00:00:02Z' } },
      ],
      spansByTask: {},
      scope: 'all',
    })
    expect(bothUsed.nodes.map((node) => node.id)).toEqual(['agent-a', 'agent-b'])
    expect(bothUsed.nodes.map((node) => node.usage)).toEqual([2, 1])
  })

  it('collapses a repeated binding into one structural edge', () => {
    const resources = [
      { id: 'agent-1', kind: 'agent', kind_config: { agent: { mcp: ['mcp-1', 'mcp-1'] } } },
      { id: 'mcp-1', kind: 'mcp' },
    ]
    const graph = buildTopology({ resources, tasks: [], spansByTask: {}, scope: 'all' })
    expect(graph.edges).toEqual([
      expect.objectContaining({ id: 'agent-1->mcp-1', relation: 'bind', count: 0, lastAt: '' }),
    ])
  })

  it('keeps the span order when two hops share a start time', () => {
    const graph = buildTopology({
      resources: [
        { id: 'agent-1', kind: 'agent' },
        { id: 'mcp-1', kind: 'mcp' },
        { id: 'skill-1', kind: 'skill' },
      ],
      tasks: [{ id: 't1', resourceId: 'agent-1', status: { state: 'completed', timestamp: '2026-01-01T00:00:00Z' } }],
      spansByTask: {
        t1: [
          { resourceId: 'agent-1', status: 'ok', startAt: '2026-01-01T00:00:01Z' },
          { resourceId: 'mcp-1', status: 'ok', startAt: '2026-01-01T00:00:01Z' },
          { resourceId: 'skill-1', status: 'ok', startAt: '2026-01-01T00:00:01Z' },
        ],
      },
    })
    expect(graph.edges.map((edge) => edge.id)).toEqual(['agent-1->mcp-1', 'mcp-1->skill-1'])
  })
})

describe('layouts', () => {
  const nodes = [
    { id: 'm1', kind: 'model' },
    { id: 'a1', kind: 'agent' },
    { id: 'a2', kind: 'agent' },
    { id: 'c1', kind: 'cli' },
  ]

  it('lays out six fixed columns and grows with the busiest lane', () => {
    const layout = layout2d(nodes)
    expect(layout.columns).toHaveLength(6)
    expect(layout.columns.map((column) => column.kind)).toEqual([...KINDS])
    expect(layout.columns.map((column) => column.count)).toEqual([1, 2, 0, 0, 1, 0])
    expect(layout.height).toBe(720)
    expect(layout.positions.a1.x).toBe(layout.positions.a2.x)
    expect(layout.positions.a1.y).toBeLessThan(layout.positions.a2.y)
    expect(layout.positions.m1.x).toBeLessThan(layout.positions.a1.x)

    const tall = layout2d(Array.from({ length: 12 }, (_, i) => ({ id: `a${i}`, kind: 'agent' })))
    expect(tall.height).toBeGreaterThan(720)
    expect(layout2d([], { width: 800, minHeight: 400 })).toMatchObject({ width: 800, height: 400 })
    expect(layout2d().columns.map((column) => column.count)).toEqual([0, 0, 0, 0, 0, 0])
  })

  it('lays out six clusters on a ring', () => {
    const layout = layout3d(nodes)
    expect(layout.clusters).toHaveLength(6)
    expect(layout.clusters.map((cluster) => cluster.kind)).toEqual([...KINDS])
    expect(layout.positions.a1.y).toBe(layout.positions.a2.y)
    expect(layout.positions.a1.x).not.toBe(layout.positions.a2.x)
    expect(layout.positions.m1.z).not.toBe(layout.positions.c1.z)
    expect(layout3d([]).clusters).toHaveLength(6)
    expect(layout3d().clusters.map((cluster) => cluster.count)).toEqual([0, 0, 0, 0, 0, 0])
  })
})

describe('edgePath', () => {
  it('shortens at both ends and bends by index', () => {
    const from = { x: 0, y: 0 }
    const to = { x: 600, y: 0 }
    expect(edgePath(from, to, 0)).toMatch(/^M 70 0 Q 300 -36 530 0$/)
    expect(edgePath(from, to, 1)).not.toBe(edgePath(from, to, 0))
    expect(edgePath(null, to)).toBe('')
    expect(edgePath(from, from)).toBe('')
  })

  it('clamps the padding on a short edge', () => {
    expect(edgePath({ x: 0, y: 0 }, { x: 30, y: 0 })).toMatch(/^M 10 0 Q 15 -36 20 0$/)
  })
})

describe('themeColors', () => {
  it('returns a neutral palette for both themes', () => {
    expect(themeColors('dark').kind.model).toBe(0xffffff)
    expect(themeColors('light').kind.model).toBe(0x0d0d0d)
    expect(themeColors('nope')).toBe(themeColors('dark'))
    for (const theme of ['dark', 'light']) {
      expect(Object.keys(themeColors(theme).kind)).toEqual([...KINDS])
    }
  })
})
