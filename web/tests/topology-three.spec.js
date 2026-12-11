import { afterEach, describe, expect, it, vi } from 'vitest'
import { createTopologyScene, healthOpacity } from '../src/lib/topology-three.js'

function makeThree() {
  class Vector3 {
    constructor(x = 0, y = 0, z = 0) {
      this.x = x
      this.y = y
      this.z = z
    }
    set(x, y, z) {
      this.x = x
      this.y = y
      this.z = z
      return this
    }
    project() {
      this.x /= 1000
      this.y /= 1000
      this.z = 0.5
      return this
    }
  }
  class Object3D {
    constructor() {
      this.children = []
      this.position = new Vector3()
      this.scale = new Vector3(1, 1, 1)
      this.userData = {}
    }
    add(child) {
      this.children.push(child)
    }
    remove(child) {
      this.children = this.children.filter((entry) => entry !== child)
    }
    lookAt() {}
    traverse(fn) {
      fn(this)
      for (const child of this.children) child.traverse?.(fn)
    }
  }
  class Scene extends Object3D {}
  class Group extends Object3D {}
  class Mesh extends Object3D {
    constructor(geometry, material) {
      super()
      this.geometry = geometry
      this.material = material
    }
  }
  class Line extends Mesh {
    computeLineDistances() {
      this.distances = true
    }
  }
  class Points extends Mesh {}
  class Sprite extends Object3D {
    constructor(material) {
      super()
      this.material = material
    }
  }
  class PerspectiveCamera extends Object3D {
    constructor() {
      super()
      this.aspect = 1
      this.updates = 0
    }
    updateProjectionMatrix() {
      this.updates += 1
    }
  }
  class WebGLRenderer {
    constructor(options) {
      this.canvas = options.canvas
      this.renders = 0
      this.size = null
      this.pixelRatio = 1
    }
    setPixelRatio(value) {
      this.pixelRatio = value
    }
    setSize(width, height) {
      this.size = [width, height]
    }
    render() {
      this.renders += 1
    }
    dispose() {
      this.disposed = true
    }
  }
  class SphereGeometry {
    constructor(radius) {
      this.radius = radius
    }
    dispose() {
      this.disposed = true
    }
  }
  class BufferGeometry {
    setFromPoints(points) {
      this.points = points
      return this
    }
    setAttribute(name, attribute) {
      this.attribute = attribute
      return this
    }
    dispose() {
      this.disposed = true
    }
  }
  class BufferAttribute {
    constructor(array) {
      this.array = array
      this.needsUpdate = false
    }
    setXYZ(index, x, y, z) {
      this.array[index * 3] = x
      this.array[index * 3 + 1] = y
      this.array[index * 3 + 2] = z
    }
  }
  class Material {
    constructor(options = {}) {
      Object.assign(this, options)
    }
    dispose() {
      this.disposed = true
    }
  }
  class MeshBasicMaterial extends Material {}
  class LineBasicMaterial extends Material {}
  class LineDashedMaterial extends Material {}
  class PointsMaterial extends Material {}
  class SpriteMaterial extends Material {}
  class CanvasTexture {
    constructor(canvas) {
      this.canvas = canvas
    }
    dispose() {
      this.disposed = true
    }
  }
  class QuadraticBezierCurve3 {
    constructor(from, control, to) {
      this.from = from
      this.control = control
      this.to = to
    }
    getPoints(count) {
      return Array.from({ length: count }, (_, index) => new Vector3(index, 0, 0))
    }
    getPoint(t) {
      return new Vector3(t, t, 0)
    }
  }
  return {
    Vector3,
    Object3D,
    Scene,
    Group,
    Mesh,
    Line,
    Points,
    Sprite,
    PerspectiveCamera,
    WebGLRenderer,
    SphereGeometry,
    BufferGeometry,
    BufferAttribute,
    MeshBasicMaterial,
    LineBasicMaterial,
    LineDashedMaterial,
    PointsMaterial,
    SpriteMaterial,
    CanvasTexture,
    QuadraticBezierCurve3,
  }
}

const NODES = [
  { id: 'agent-1', name: 'planner', kind: 'agent', health: 'healthy', usage: 2, active: true },
  { id: 'mcp-1', name: 'a very long resource name', kind: 'mcp', health: 'unhealthy', usage: 0, active: false },
]

const EDGES = [
  { id: 'agent-1->mcp-1', from: 'agent-1', to: 'mcp-1', relation: 'flow', status: 'ok', active: true, count: 2 },
  { id: 'mcp-1->agent-1', from: 'mcp-1', to: 'agent-1', relation: 'bind', status: 'ok', active: false, count: 0 },
]

const canvas = { clientWidth: 800, clientHeight: 600 }

afterEach(() => {
  delete globalThis.document
  delete globalThis.requestAnimationFrame
  delete globalThis.cancelAnimationFrame
  delete globalThis.devicePixelRatio
})

describe('healthOpacity', () => {
  it('maps every health value to a luminance level', () => {
    expect(healthOpacity('healthy')).toBe(1)
    expect(healthOpacity('degraded')).toBe(0.8)
    expect(healthOpacity('unhealthy')).toBe(0.55)
    expect(healthOpacity('unknown')).toBe(0.7)
    expect(healthOpacity('other')).toBe(1)
  })
})

describe('createTopologyScene', () => {
  it('refuses to build without a namespace or a canvas', () => {
    expect(createTopologyScene(null, { canvas })).toBeNull()
    expect(createTopologyScene(makeThree(), {})).toBeNull()
  })

  it('returns null when WebGL is unavailable', () => {
    const THREE = makeThree()
    class Refusing {
      constructor() {
        throw new Error('no webgl')
      }
    }
    THREE.WebGLRenderer = Refusing
    expect(createTopologyScene(THREE, { canvas })).toBeNull()
  })

  it('builds the scene, labels and projections', () => {
    const THREE = makeThree()
    const scene = createTopologyScene(THREE, { canvas, nodes: NODES, edges: EDGES, animate: false })
    expect(scene).not.toBeNull()
    expect(scene.renderOnce).toBeTypeOf('function')

    const projected = scene.projectNodes()
    expect(projected).toHaveLength(2)
    expect(projected[0]).toMatchObject({ id: 'agent-1', visible: true })
    expect(Number.isFinite(projected[0].x)).toBe(true)

    const materials = []
    const walk = (value) => {
      if (!value || typeof value !== 'object') return
      if (value.material) materials.push(value)
      for (const child of value.children ?? []) walk(child)
    }
    walk(scene.root)
    expect(materials.length).toBe(5)
    const materialName = (entry) => entry.material.constructor.name
    expect(materials.filter((entry) => materialName(entry) === 'MeshBasicMaterial')).toHaveLength(2)
    expect(materials.some((entry) => materialName(entry) === 'LineDashedMaterial')).toBe(true)
    expect(materials.some((entry) => materialName(entry) === 'LineBasicMaterial')).toBe(true)
    expect(materials.some((entry) => materialName(entry) === 'PointsMaterial')).toBe(true)
    const agentMesh = materials.find((entry) => entry.material.color === 0xcccccc)
    expect(agentMesh).toBeTruthy()
    expect(agentMesh.material.opacity).toBe(1)

    scene.rotate(0.2, 0.1)
    scene.rotate(0, 100)
    scene.rotate(0, 0)
    scene.reset()
    scene.resize()
    scene.renderOnce()
    expect(scene.projectNodes()).toHaveLength(2)

    scene.setTheme('light')
    const lightMaterials = []
    const collect = (value) => {
      if (value?.material) lightMaterials.push(value.material)
      for (const child of value?.children ?? []) collect(child)
    }
    collect(scene.root)
    expect(lightMaterials.some((material) => material.color === 0x0d0d0d)).toBe(true)

    scene.update(NODES, [])
    expect(scene.root.children).toHaveLength(2)
  })

  it('rebuilds labels when a 2D context is available', () => {
    const THREE = makeThree()
    const context = {
      clearRect: vi.fn(),
      fillText: vi.fn(),
      fillStyle: '',
      font: '',
      textAlign: '',
      textBaseline: '',
    }
    globalThis.document = {
      createElement: () => ({
        width: 0,
        height: 0,
        getContext: () => context,
      }),
    }
    const scene = createTopologyScene(THREE, {
      canvas,
      nodes: [...NODES, { id: 'skill-1', name: 'tiny', kind: 'skill', health: 'unknown' }],
      edges: EDGES,
      animate: false,
    })
    expect(scene).not.toBeNull()
    expect(context.fillText).toHaveBeenCalledTimes(3)
    expect(context.fillText.mock.calls.some(([text]) => text.endsWith('…'))).toBe(true)
  })

  it('skips labels when the canvas has no 2D context', () => {
    const THREE = makeThree()
    globalThis.document = {
      createElement: () => ({ width: 0, height: 0, getContext: () => null }),
    }
    expect(createTopologyScene(THREE, { canvas, nodes: NODES, animate: false })).not.toBeNull()
  })

  it('animates only when asked and cleans up after dispose', () => {
    const THREE = makeThree()
    const callbacks = []
    const cancelled = []
    globalThis.requestAnimationFrame = (fn) => {
      callbacks.push(fn)
      return callbacks.length
    }
    globalThis.cancelAnimationFrame = (id) => cancelled.push(id)
    globalThis.devicePixelRatio = 3

    const scene = createTopologyScene(THREE, { canvas, nodes: NODES, edges: EDGES, animate: true })
    expect(callbacks).toHaveLength(1)
    const frame = callbacks[0]
    frame()
    expect(callbacks.length).toBeGreaterThan(1)

    scene.dispose()
    expect(cancelled).toHaveLength(1)
    scene.dispose()
    scene.update(NODES, EDGES)
    scene.setTheme('light')
    scene.rotate(1, 1)
    scene.reset()
    scene.resize()
    scene.renderOnce()
    expect(scene.projectNodes()).toEqual([])

    // A tick that already captured the closure must stop after dispose.
    frame()
    expect(cancelled).toHaveLength(1)
  })

  it('does not schedule a frame without requestAnimationFrame', () => {
    const THREE = makeThree()
    const scene = createTopologyScene(THREE, { canvas, nodes: NODES, animate: true })
    expect(scene).not.toBeNull()
    scene.dispose()
  })

  it('skips an edge whose endpoint is missing and falls back to the default size', () => {
    const THREE = makeThree()
    const scene = createTopologyScene(THREE, {
      canvas: { clientWidth: 0, clientHeight: 0 },
      nodes: NODES,
      edges: [
        ...EDGES,
        { id: 'agent-1->gone', from: 'agent-1', to: 'gone', relation: 'flow', status: 'ok', active: false, count: 1 },
        { id: 'gone->mcp-1', from: 'gone', to: 'mcp-1', relation: 'flow', status: 'ok', active: false, count: 1 },
      ],
      animate: false,
    })
    expect(scene.projectNodes()).toHaveLength(2)
  })

  it('treats a null node or edge list as empty', () => {
    const THREE = makeThree()
    const scene = createTopologyScene(THREE, { canvas, nodes: null, edges: null, animate: false })
    expect(scene).not.toBeNull()
    expect(scene.projectNodes()).toEqual([])
    scene.update()
    expect(scene.root.children).toEqual([])
  })

  it('renders an unknown kind at the origin and quiet flow edges without emphasis', () => {
    const THREE = makeThree()
    const nodes = [
      { id: 'agent-1', name: 'planner', kind: 'agent', health: 'healthy', usage: 0, active: false },
      { id: 'mcp-1', name: 'search', kind: 'mcp', health: 'unknown', usage: 0, active: false },
      { id: 'future-1', name: 'future', kind: 'future-kind', health: 'unknown', usage: 0, active: false },
    ]
    const edges = [
      { id: 'agent-1->mcp-1', from: 'agent-1', to: 'mcp-1', relation: 'flow', status: 'ok', active: false, count: 1 },
      { id: 'mcp-1->agent-1', from: 'mcp-1', to: 'agent-1', relation: 'flow', status: 'error', active: false, count: 1 },
    ]
    const scene = createTopologyScene(THREE, { canvas, nodes, edges, animate: false })

    const projected = scene.projectNodes()
    expect(projected.find((entry) => entry.id === 'future-1')).toMatchObject({ x: 0, y: 0, visible: false })
    expect(projected.filter((entry) => entry.visible)).toHaveLength(2)

    const materials = []
    const walk = (value) => {
      if (!value || typeof value !== 'object') return
      if (value.material) materials.push(value.material)
      for (const child of value.children ?? []) walk(child)
    }
    walk(scene.root)

    const plain = materials.find((material) => material.constructor.name === 'LineBasicMaterial')
    expect(plain).toMatchObject({ color: 0x8a8a8a, opacity: 0.5 })
    const dashed = materials.find((material) => material.constructor.name === 'LineDashedMaterial')
    expect(dashed).toMatchObject({ color: 0x8a8a8a, opacity: 0.85 })
    const packets = materials.filter((material) => material.constructor.name === 'PointsMaterial')
    expect(packets).toHaveLength(2)
    for (const packet of packets) expect(packet).toMatchObject({ size: 4, opacity: 0.55 })
    // The unknown kind takes the custom luminance rather than an undefined colour.
    expect(materials.some((material) => material.color === 0x2e2e2e)).toBe(true)
  })

  it('disposes the label textures when the scene is rebuilt', () => {
    const THREE = makeThree()
    const context = {
      clearRect: vi.fn(),
      fillText: vi.fn(),
      fillStyle: '',
      font: '',
      textAlign: '',
      textBaseline: '',
    }
    globalThis.document = {
      createElement: () => ({ width: 0, height: 0, getContext: () => context }),
    }
    const scene = createTopologyScene(THREE, { canvas, nodes: NODES, animate: false })

    const textures = []
    const walk = (value) => {
      if (!value || typeof value !== 'object') return
      if (value.material?.map) textures.push(value.material.map)
      for (const child of value.children ?? []) walk(child)
    }
    walk(scene.root)
    expect(textures).toHaveLength(2)

    scene.setTheme('light')
    expect(textures.every((texture) => texture.disposed)).toBe(true)
  })
})
