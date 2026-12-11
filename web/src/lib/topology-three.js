// three.js scene for the 3D topology view.
//
// The three namespace is injected rather than imported so the whole factory can
// be driven by a small fake in the node test environment (no WebGL there), which
// is how the renderer-error, rotation, projection and dispose branches stay
// covered. The view passes the real `import * as THREE from 'three'`.
//
// The scene is deliberately simple: spheres for resources, curved lines for the
// relations and a few moving points per flow edge. Everything is monochrome;
// kind and health are carried by luminance, size and motion.

import { layout3d, themeColors } from './topology.js'

const DEFAULT_YAW = -0.6
const DEFAULT_PITCH = 0.5
const DEFAULT_DISTANCE = 900

function clampPitch(value) {
  return Math.max(-1.15, Math.min(1.15, value))
}

function cssColor(value) {
  return `#${Number(value).toString(16).padStart(6, '0')}`
}

export function healthOpacity(health) {
  if (health === 'unhealthy') return 0.55
  if (health === 'degraded') return 0.8
  if (health === 'unknown') return 0.7
  return 1
}

/**
 * @returns an imperative handle, or null when WebGL is unavailable.
 */
export function createTopologyScene(THREE, {
  canvas,
  nodes = [],
  edges = [],
  theme = 'dark',
  animate = true,
} = {}) {
  if (!THREE || !canvas) return null

  let renderer
  try {
    renderer = new THREE.WebGLRenderer({ canvas, antialias: true, alpha: true })
  } catch (error) {
    return null
  }

  const scene = new THREE.Scene()
  const camera = new THREE.PerspectiveCamera(48, 1, 1, 4000)
  const root = new THREE.Group()
  scene.add(root)

  let yaw = DEFAULT_YAW
  let pitch = DEFAULT_PITCH
  let distance = DEFAULT_DISTANCE
  let colors = themeColors(theme)
  let currentNodes = nodes ?? []
  let currentEdges = edges ?? []
  let positions = {}
  let packets = []
  let disposed = false
  let frame = null
  let clock = 0
  let width = 640
  let height = 360

  renderer.setPixelRatio(Math.min(globalThis.devicePixelRatio || 1, 2))

  function measure() {
    width = canvas.clientWidth || 640
    height = canvas.clientHeight || 360
    renderer.setSize(width, height, false)
    camera.aspect = width / height
    camera.updateProjectionMatrix()
  }

  function applyCamera() {
    const cos = Math.cos(pitch)
    camera.position.set(
      Math.sin(yaw) * cos * distance,
      Math.sin(pitch) * distance,
      Math.cos(yaw) * cos * distance,
    )
    camera.lookAt(0, 0, 0)
  }

  function clearRoot() {
    for (const child of [...root.children]) {
      root.remove(child)
      if (child.geometry) child.geometry.dispose()
      if (child.material) {
        if (child.material.map) child.material.map.dispose()
        child.material.dispose()
      }
    }
    packets = []
  }

  function labelFor(node, position) {
    const doc = globalThis.document
    if (!doc) return null
    const textureCanvas = doc.createElement('canvas')
    const context = textureCanvas.getContext && textureCanvas.getContext('2d')
    if (!context) return null
    textureCanvas.width = 256
    textureCanvas.height = 64
    context.clearRect(0, 0, 256, 64)
    context.fillStyle = cssColor(colors.text)
    context.font = '600 22px sans-serif'
    context.textAlign = 'center'
    context.textBaseline = 'middle'
    const text = node.name.length > 18 ? `${node.name.slice(0, 17)}…` : node.name
    context.fillText(text, 128, 32)
    const texture = new THREE.CanvasTexture(textureCanvas)
    const material = new THREE.SpriteMaterial({ map: texture, transparent: true, depthWrite: false })
    const sprite = new THREE.Sprite(material)
    sprite.position.set(position.x, position.y + 34, position.z)
    sprite.scale.set(84, 21, 1)
    return sprite
  }

  function build() {
    clearRoot()
    const layout = layout3d(currentNodes)
    positions = layout.positions

    for (const node of currentNodes) {
      // A node the ring layout does not know (a kind added on the server) still
      // renders at the origin; dropping it would make the scene disagree with
      // the projection, which lists every node.
      const position = positions[node.id] ?? { x: 0, y: 0, z: 0 }
      const radius = 10 + Math.min(node.usage || 0, 6) * 2.5
      const geometry = new THREE.SphereGeometry(radius, 16, 12)
      const material = new THREE.MeshBasicMaterial({
        color: colors.kind[node.kind] ?? colors.kind.custom,
        transparent: true,
        opacity: healthOpacity(node.health),
      })
      const mesh = new THREE.Mesh(geometry, material)
      mesh.position.set(position.x, position.y, position.z)
      mesh.userData = { id: node.id }
      root.add(mesh)

      const label = labelFor(node, position)
      if (label) root.add(label)
    }

    for (const edge of currentEdges) {
      const from = positions[edge.from]
      const to = positions[edge.to]
      if (!from || !to) continue
      const lift = 60 + Math.min(edge.count || 0, 5) * 12
      const curve = new THREE.QuadraticBezierCurve3(
        new THREE.Vector3(from.x, from.y, from.z),
        new THREE.Vector3(
          (from.x + to.x) / 2,
          Math.max(from.y, to.y) + lift,
          (from.z + to.z) / 2,
        ),
        new THREE.Vector3(to.x, to.y, to.z),
      )
      const dashed = edge.relation === 'bind' || edge.status === 'error'
      const material = dashed
        ? new THREE.LineDashedMaterial({
          color: edge.relation === 'bind' ? colors.dim : colors.edge,
          transparent: true,
          opacity: edge.relation === 'bind' ? 0.55 : 0.85,
          dashSize: 8,
          gapSize: 6,
        })
        : new THREE.LineBasicMaterial({
          color: edge.active ? colors.text : colors.edge,
          transparent: true,
          opacity: edge.active ? 0.95 : 0.5,
        })
      const geometry = new THREE.BufferGeometry()
      geometry.setFromPoints(curve.getPoints(24))
      const line = new THREE.Line(geometry, material)
      line.computeLineDistances()
      root.add(line)

      // Only a flow edge carries data; a binding is structure, not traffic.
      if (edge.relation === 'flow') {
        const packetGeometry = new THREE.BufferGeometry()
        const attribute = new THREE.BufferAttribute(new Float32Array(9), 3)
        packetGeometry.setAttribute('position', attribute)
        const packetMaterial = new THREE.PointsMaterial({
          color: colors.text,
          size: edge.active ? 7 : 4,
          transparent: true,
          opacity: edge.active ? 1 : 0.55,
        })
        const object = new THREE.Points(packetGeometry, packetMaterial)
        root.add(object)
        packets.push({
          curve,
          attribute,
          speed: edge.active ? 0.4 : 0.14,
          offset: (packets.length % 9) / 9,
        })
      }
    }

    applyCamera()
    renderOnce()
  }

  function renderOnce() {
    if (disposed) return
    renderer.render(scene, camera)
  }

  function advance() {
    clock += 0.016
    for (const packet of packets) {
      for (let i = 0; i < 3; i += 1) {
        const t = (clock * packet.speed + packet.offset + i / 3) % 1
        const point = packet.curve.getPoint(t)
        packet.attribute.setXYZ(i, point.x, point.y, point.z)
      }
      packet.attribute.needsUpdate = true
    }
  }

  function tick() {
    if (disposed) return
    advance()
    renderOnce()
    if (typeof globalThis.requestAnimationFrame === 'function') {
      frame = globalThis.requestAnimationFrame(tick)
    }
  }

  function start() {
    if (!animate) return
    if (typeof globalThis.requestAnimationFrame !== 'function') return
    frame = globalThis.requestAnimationFrame(tick)
  }

  function stop() {
    if (frame == null) return
    if (typeof globalThis.cancelAnimationFrame === 'function') {
      globalThis.cancelAnimationFrame(frame)
    }
    frame = null
  }

  measure()
  applyCamera()
  build()
  start()

  return {
    root,
    update(nextNodes = [], nextEdges = []) {
      if (disposed) return
      currentNodes = nextNodes
      currentEdges = nextEdges
      build()
    },
    setTheme(next) {
      if (disposed) return
      colors = themeColors(next)
      build()
    },
    rotate(dx, dy) {
      if (disposed) return
      yaw += Number(dx) || 0
      pitch = clampPitch(pitch + (Number(dy) || 0))
      applyCamera()
      if (!animate) renderOnce()
    },
    reset() {
      if (disposed) return
      yaw = DEFAULT_YAW
      pitch = DEFAULT_PITCH
      distance = DEFAULT_DISTANCE
      applyCamera()
      if (!animate) renderOnce()
    },
    projectNodes() {
      if (disposed) return []
      measure()
      return currentNodes.map((node) => {
        const position = positions[node.id]
        if (!position) return { id: node.id, x: 0, y: 0, visible: false }
        const vector = new THREE.Vector3(position.x, position.y, position.z)
        vector.project(camera)
        return {
          id: node.id,
          x: (vector.x + 1) * 0.5 * width,
          y: (1 - vector.y) * 0.5 * height,
          visible: vector.z > -1 && vector.z < 1,
        }
      })
    },
    resize() {
      if (disposed) return
      measure()
      if (!animate) renderOnce()
    },
    renderOnce,
    dispose() {
      if (disposed) return
      disposed = true
      stop()
      clearRoot()
      renderer.dispose()
    },
  }
}
