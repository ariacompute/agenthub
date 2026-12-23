<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { useHubStore } from '../lib/store.js'
import { useCopy, enumLabel } from '../lib/use-copy.js'
import { ACTIVE_STATES, buildTopology, edgePath, healthOf, layout2d, nameOf, pickTaskWindow } from '../lib/topology.js'
import { rawNameOf } from '../lib/format.js'
import { createTopologyScene } from '../lib/topology-three.js'
import { getTaskSpans, subscribeTaskEvents } from '../lib/api.js'
import StateDot from '../components/StateDot.vue'
import { BookOpen, Bot, Cpu, Plug, Shapes, Terminal } from '@lucide/vue'

const POLL_MS = 5000

const store = useHubStore()
const { t } = useCopy('topology')
const shell = useCopy('shell')

const mode = ref('2d')
const scope = ref('inUse')
const windowSize = ref(10)
const spansByTask = ref({})
const fallback = ref(false)

const canvasRef = ref(null)
const canvasWrapRef = ref(null)
const scene = shallowRef(null)
let canvasObserver = null

const KIND_ICONS = { model: Cpu, agent: Bot, mcp: Plug, skill: BookOpen, cli: Terminal, custom: Shapes }

function iconFor(kind) {
  return KIND_ICONS[kind] ?? Shapes
}

// The graph is a pure projection of the catalogue window and the span cache, so
// the same data drives the SVG, the canvas and the keyboard list.
const graph = computed(() =>
  buildTopology({
    resources: store.resources,
    tasks: store.tasks,
    spansByTask: spansByTask.value,
    scope: scope.value,
    windowSize: windowSize.value,
  }),
)

const layout = computed(() => layout2d(graph.value.nodes))

function radiusOf(node) {
  return 12 + Math.min(node.usage || 0, 4) * 1.6
}

const drawnNodes = computed(() =>
  graph.value.nodes.map((node) => {
    const position = layout.value.positions[node.id] ?? { x: 0, y: 0 }
    return {
      ...node,
      x: position.x,
      y: position.y,
      r: radiusOf(node),
      label: node.name.length > 18 ? `${node.name.slice(0, 17)}…` : node.name,
    }
  }),
)

const drawnEdges = computed(() =>
  graph.value.edges
    .map((edge, index) => ({
      ...edge,
      d: edgePath(layout.value.positions[edge.from], layout.value.positions[edge.to], index),
    }))
    .filter((edge) => edge.d),
)

const selectedResource = computed(
  () => store.resources.find((resource) => resource.id === store.selectedResourceID) ?? null,
)
const selectedNode = computed(
  () => graph.value.nodes.find((node) => node.id === store.selectedResourceID) ?? null,
)
const selectedUsage = computed(() => selectedNode.value?.usage ?? 0)

// --- data ---------------------------------------------------------------

let polling = false
let spanFlight = false
let pollTimer = null
let disposed = false

async function loadSpans() {
  if (spanFlight) return
  spanFlight = true
  try {
    const wanted = pickTaskWindow(store.tasks, windowSize.value)
    const next = { ...spansByTask.value }
    const keep = new Set(wanted.map((task) => task.id))
    for (const id of Object.keys(next)) if (!keep.has(id)) delete next[id]
    await Promise.all(
      wanted.map(async (task) => {
        const active = ACTIVE_STATES.includes(task?.status?.state)
        if (next[task.id] && !active) return
        try {
          const data = await getTaskSpans(task.id)
          next[task.id] = Array.isArray(data?.spans) ? data.spans : []
        } catch (error) {
          console.error('agenthub: load spans failed', error)
        }
      }),
    )
    spansByTask.value = next
  } finally {
    spanFlight = false
  }
}

async function load() {
  if (polling) return
  polling = true
  try {
    // A run or probe rewrites health, and the graph draws the whole catalogue,
    // so the read is unpaged rather than whatever window the registry used.
    await store.refreshAllResources()
    const ok = await store.refreshTasks()
    if (ok) await loadSpans()
    // The screen may have been left while the reads were in flight; subscribing
    // now would leave an EventSource nobody closes.
    if (disposed) return
    syncStreams()
  } finally {
    polling = false
  }
}

// --- live task streams ---------------------------------------------------

const streams = new Map()

function syncStreams() {
  const active = new Set(
    store.tasks
      .filter((task) => ACTIVE_STATES.includes(task?.status?.state))
      .map((task) => task.id),
  )
  for (const [id, close] of [...streams]) {
    if (!active.has(id)) {
      close()
      streams.delete(id)
    }
  }
  for (const id of active) {
    if (streams.has(id)) continue
    streams.set(
      id,
      subscribeTaskEvents(id, (frame) => {
        if (frame.event === 'task_status_update') {
          store.refreshTasks().then(syncStreams)
        } else if (frame.event === 'task_span_update') {
          refreshSpans(id)
        }
      }),
    )
  }
}

function stopStreams() {
  for (const close of streams.values()) close()
  streams.clear()
}

async function refreshSpans(id) {
  try {
    const data = await getTaskSpans(id)
    spansByTask.value = { ...spansByTask.value, [id]: Array.isArray(data?.spans) ? data.spans : [] }
  } catch (error) {
    console.error('agenthub: refresh spans failed', error)
  }
}

// --- 3D canvas -----------------------------------------------------------

function currentTheme() {
  return globalThis.document?.documentElement?.dataset?.theme === 'light' ? 'light' : 'dark'
}

function reducedMotion() {
  return globalThis.matchMedia?.('(prefers-reduced-motion: reduce)')?.matches === true
}

async function mountScene() {
  if (scene.value || !canvasRef.value) return
  try {
    const THREE = await import('three')
    if (!canvasRef.value) return
    const handle = createTopologyScene(THREE, {
      canvas: canvasRef.value,
      nodes: graph.value.nodes,
      edges: graph.value.edges,
      theme: currentTheme(),
      animate: !reducedMotion(),
    })
    if (!handle) {
      fallback.value = true
      mode.value = '2d'
      return
    }
    scene.value = handle
  } catch (error) {
    console.error('agenthub: 3D scene unavailable', error)
    fallback.value = true
    mode.value = '2d'
  }
}

function disposeScene() {
  scene.value?.dispose()
  scene.value = null
}

let themeObserver = null

function applyTheme() {
  scene.value?.setTheme(currentTheme())
}

function rotateBy(dx, dy) {
  scene.value?.rotate(dx, dy)
}

function resetScene() {
  scene.value?.reset()
}

function onResize() {
  scene.value?.resize()
}

// A window resize is not the only way the canvas changes width: collapsing the
// sidebar (or swapping the navigation rail for the phone drawer) moves the
// content column without touching the window. Observe the wrapper itself so
// the renderer re-measures in all of those cases.
function observeCanvas() {
  canvasObserver?.disconnect()
  canvasObserver = null
  if (mode.value !== '3d' || !canvasWrapRef.value || typeof ResizeObserver === 'undefined') return
  canvasObserver = new ResizeObserver(onResize)
  canvasObserver.observe(canvasWrapRef.value)
}

let drag = null

function onPointerDown(event) {
  drag = { x: event.clientX, y: event.clientY, moved: 0 }
  event.currentTarget.setPointerCapture?.(event.pointerId)
}

function onPointerMove(event) {
  if (!drag) return
  const dx = event.clientX - drag.x
  const dy = event.clientY - drag.y
  drag.x = event.clientX
  drag.y = event.clientY
  drag.moved += Math.abs(dx) + Math.abs(dy)
  if (drag.moved > 3) rotateBy(dx * 0.01, dy * 0.008)
}

function onPointerUp(event) {
  if (!drag) return
  const moved = drag.moved
  drag = null
  if (moved > 6) return
  pickAt(event)
}

function pickAt(event) {
  const handle = scene.value
  if (!handle) return
  const rect = event.currentTarget.getBoundingClientRect()
  const x = event.clientX - rect.left
  const y = event.clientY - rect.top
  let best = null
  for (const node of handle.projectNodes()) {
    if (!node.visible) continue
    const distance = Math.hypot(node.x - x, node.y - y)
    if (distance <= 28 && (!best || distance < best.distance)) best = { id: node.id, distance }
  }
  if (best) store.selectResource(best.id)
}

// --- lifecycle -----------------------------------------------------------

watch(mode, async (next) => {
  if (next === '3d') {
    await nextTick()
    await mountScene()
    observeCanvas()
  } else {
    canvasObserver?.disconnect()
    canvasObserver = null
    disposeScene()
  }
})

watch(graph, (next) => {
  scene.value?.update(next.nodes, next.edges)
})

watch(windowSize, () => {
  loadSpans()
})

onMounted(async () => {
  // Every teardown handle exists before the first await, so leaving during the
  // initial read still clears the timer, the observer and the listener.
  themeObserver = new MutationObserver(applyTheme)
  themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] })
  window.addEventListener('resize', onResize)
  pollTimer = window.setInterval(() => {
    load()
  }, POLL_MS)
  await load()
  observeCanvas()
})

onBeforeUnmount(() => {
  disposed = true
  if (pollTimer) window.clearInterval(pollTimer)
  pollTimer = null
  stopStreams()
  disposeScene()
  themeObserver?.disconnect()
  themeObserver = null
  canvasObserver?.disconnect()
  canvasObserver = null
  window.removeEventListener('resize', onResize)
})
</script>

<template>
  <section>
    <div class="page-head">
      <h1>{{ t('title') }}</h1>
      <p class="page-sub">{{ t('subtitle') }}</p>
    </div>

    <div class="toolbar">
      <div class="tabs" data-group="mode" role="group" :aria-label="t('graphLabel')">
        <button
          class="tab"
          :class="{ active: mode === '2d' }"
          type="button"
          :aria-pressed="mode === '2d'"
          @click="mode = '2d'"
        >
          {{ t('mode2d') }}
        </button>
        <button
          class="tab"
          :class="{ active: mode === '3d' }"
          type="button"
          :aria-pressed="mode === '3d'"
          @click="mode = '3d'"
        >
          {{ t('mode3d') }}
        </button>
      </div>
      <div class="tabs" data-group="scope" role="group" :aria-label="t('scopeInUse')">
        <button
          class="tab"
          :class="{ active: scope === 'inUse' }"
          type="button"
          :aria-pressed="scope === 'inUse'"
          @click="scope = 'inUse'"
        >
          {{ t('scopeInUse') }}
        </button>
        <button
          class="tab"
          :class="{ active: scope === 'all' }"
          type="button"
          :aria-pressed="scope === 'all'"
          @click="scope = 'all'"
        >
          {{ t('scopeAll') }}
        </button>
      </div>
      <div class="tabs" data-group="window" role="group" :aria-label="t('windowRecent')">
        <button
          class="tab"
          :class="{ active: windowSize === 10 }"
          type="button"
          :aria-pressed="windowSize === 10"
          @click="windowSize = 10"
        >
          {{ t('windowRecent') }}
        </button>
        <button
          class="tab"
          :class="{ active: windowSize === 0 }"
          type="button"
          :aria-pressed="windowSize === 0"
          @click="windowSize = 0"
        >
          {{ t('windowAll') }}
        </button>
      </div>
      <div class="spacer"></div>
      <button class="btn btn-ghost" type="button" @click="load()">{{ shell.t('actionRefresh') }}</button>
    </div>

    <div class="card topo-stage">
      <p v-if="graph.truncated" class="topo-note">{{ t('truncated') }}</p>

      <div v-if="!graph.nodes.length" class="topo-empty">
        <p>{{ t('empty') }}</p>
        <p class="muted">{{ t('emptyHint') }}</p>
      </div>

      <svg
        v-else-if="mode === '2d'"
        class="topo-svg"
        :viewBox="`0 0 ${layout.width} ${layout.height}`"
        role="img"
        :aria-label="t('graphLabel')"
      >
        <g class="topo-columns">
          <g v-for="column in layout.columns" :key="column.kind" class="topo-column">
            <text class="topo-column-title" :x="column.x" y="34" text-anchor="middle">
              {{ enumLabel('kind', column.kind) }}
            </text>
            <text class="topo-column-count" :x="column.x" y="54" text-anchor="middle">{{ column.count }}</text>
          </g>
        </g>
        <g class="topo-edges">
          <path
            v-for="edge in drawnEdges"
            :key="edge.id"
            class="topo-edge"
            :class="[edge.relation, edge.status, { active: edge.active }]"
            :d="edge.d"
          />
        </g>
        <g class="topo-nodes">
          <g
            v-for="node in drawnNodes"
            :key="node.id"
            class="topo-node"
            :class="[node.kind, { selected: node.id === store.selectedResourceID, active: node.active }]"
            role="button"
            tabindex="0"
            :aria-label="node.name"
            :data-raw-name="node.rawName"
            @click="store.selectResource(node.id)"
            @keydown.enter.prevent="store.selectResource(node.id)"
            @keydown.space.prevent="store.selectResource(node.id)"
          >
            <title>{{ node.name }}</title>
            <circle class="topo-halo" :cx="node.x" :cy="node.y" :r="node.r + 6" />
            <circle class="topo-dot" :cx="node.x" :cy="node.y" :r="node.r" />
            <text class="topo-label" :x="node.x" :y="node.y + node.r + 16" text-anchor="middle">
              {{ node.label }}
            </text>
          </g>
        </g>
      </svg>

      <div v-else ref="canvasWrapRef" class="topo-canvas-wrap">
        <canvas
          ref="canvasRef"
          class="topo-canvas"
          tabindex="0"
          role="img"
          :aria-label="t('graphLabel')"
          @pointerdown="onPointerDown"
          @pointermove="onPointerMove"
          @pointerup="onPointerUp"
          @pointercancel="onPointerUp"
          @keydown.left.prevent="rotateBy(-0.15, 0)"
          @keydown.right.prevent="rotateBy(0.15, 0)"
          @keydown.up.prevent="rotateBy(0, -0.12)"
          @keydown.down.prevent="rotateBy(0, 0.12)"
        ></canvas>
        <div class="topo-canvas-bar">
          <span class="muted">{{ t('rotateHint') }}</span>
          <button class="btn btn-ghost" type="button" @click="resetScene">{{ t('resetView') }}</button>
        </div>
      </div>

      <p v-if="fallback" class="topo-note">{{ t('fallback2d') }}</p>

      <div class="legend">
        <span class="legend-item"><span class="topo-swatch flow"></span>{{ t('legendFlow') }}</span>
        <span class="legend-item"><span class="topo-swatch bind"></span>{{ t('legendBind') }}</span>
        <span class="legend-item"><span class="topo-swatch failed"></span>{{ t('legendFailed') }}</span>
      </div>
    </div>

    <div class="topo-lower">
      <div class="card panel topo-list">
        <h2 style="margin-bottom: 6px">{{ t('listTitle') }}</h2>
        <p class="muted topo-list-hint">{{ t('listHint') }}</p>
        <div v-if="graph.nodes.length" class="topo-list-body">
          <button
            v-for="node in graph.nodes"
            :key="node.id"
            class="node"
            :class="[node.kind, { selected: node.id === store.selectedResourceID }]"
            type="button"
            :title="node.name"
            :data-raw-name="node.rawName"
            @click="store.selectResource(node.id)"
          >
            <component :is="iconFor(node.kind)" :size="14" />
            <span class="topo-list-name">{{ node.name }}</span>
            <span v-if="node.name !== node.rawName" class="mono muted topo-list-key">{{ node.rawName }}</span>
            <span class="tab-count">{{ node.usage }}</span>
            <span class="topo-list-state">{{ node.active ? t('active') : t('idle') }}</span>
          </button>
        </div>
        <p v-else class="muted">{{ t('empty') }}</p>
      </div>

      <div v-if="selectedResource" class="card panel topo-detail">
        <h2 style="margin-bottom: 10px">{{ t('detailTitle') }}</h2>
        <div class="tag-row">
          <span
            class="chip"
            :title="rawNameOf(selectedResource)"
            :data-raw-name="rawNameOf(selectedResource)"
          ><strong>{{ nameOf(selectedResource) }}</strong></span>
          <span class="chip">{{ enumLabel('kind', selectedResource.kind) }}</span>
          <span class="chip">{{ selectedNode?.active ? t('active') : t('idle') }}</span>
          <StateDot :state="healthOf(selectedResource)" />
        </div>
        <dl class="topo-facts">
          <div>
            <dt>{{ t('detailKind') }}</dt>
            <dd>{{ enumLabel('kind', selectedResource.kind) }}</dd>
          </div>
          <div>
            <dt>{{ t('detailHealth') }}</dt>
            <dd>{{ enumLabel('health', healthOf(selectedResource)) }}</dd>
          </div>
          <div>
            <dt>{{ t('detailUsage') }}</dt>
            <dd>{{ selectedUsage }}</dd>
          </div>
          <div>
            <dt>{{ t('detailEndpoint') }}</dt>
            <dd class="mono">{{ selectedResource.endpoint || '—' }}</dd>
          </div>
          <div>
            <dt>{{ t('detailCapabilities') }}</dt>
            <dd class="mono">{{ (selectedResource.capabilities ?? []).join(', ') || '—' }}</dd>
          </div>
          <div>
            <dt>{{ t('updatedAt') }}</dt>
            <dd class="mono">{{ selectedResource.updatedAt || '—' }}</dd>
          </div>
        </dl>
      </div>
    </div>
  </section>
</template>
