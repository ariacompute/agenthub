import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'

const SRC = fileURLToPath(new URL('../src/', import.meta.url))

const HUE_WORDS = [
  'blue',
  'purple',
  'violet',
  'cyan',
  'teal',
  'green',
  'yellow',
  'red',
  'orange',
  'pink',
  'magenta',
  'indigo',
  'lime',
  'amber',
  'turquoise',
  'navy',
  'maroon',
  'olive',
  'crimson',
  'salmon',
  'gold',
  'bronze',
]

function walk(dir) {
  const out = []
  for (const entry of readdirSync(dir)) {
    const path = join(dir, entry)
    if (statSync(path).isDirectory()) {
      out.push(...walk(path))
    } else if (/\.(vue|js|css)$/.test(entry)) {
      out.push(path)
    }
  }
  return out
}

const FILES = walk(SRC)

function hexSamples(source) {
  const samples = []
  const re = /#([0-9a-fA-F]{3,8})\b/g
  let match
  while ((match = re.exec(source))) {
    samples.push(match[1])
  }
  return samples
}

function channelsOf(hex) {
  if (hex.length === 3 || hex.length === 4) {
    return hex.slice(0, 3).split('').map((c) => parseInt(c + c, 16))
  }
  return [hex.slice(0, 2), hex.slice(2, 4), hex.slice(4, 6)].map((c) => parseInt(c, 16))
}

describe('monochrome guard', () => {
  it('scans the whole src tree', () => {
    expect(FILES.length).toBeGreaterThan(8)
  })

  it('uses only grey hex colours (R === G === B)', () => {
    for (const file of FILES) {
      for (const hex of hexSamples(readFileSync(file, 'utf8'))) {
        const [r, g, b] = channelsOf(hex)
        expect(r, `${file}: #${hex} is not grey`).toBe(g)
        expect(g, `${file}: #${hex} is not grey`).toBe(b)
      }
    }
  })

  it('uses only neutral rgb()/rgba()/hsl() channels', () => {
    const re = /(?:rgba?|hsla?)\(([^)]*)\)/g
    for (const file of FILES) {
      const source = readFileSync(file, 'utf8')
      let match
      while ((match = re.exec(source))) {
        const parts = match[1].split(',').map((part) => parseFloat(part))
        if (parts.length < 3 || parts.slice(0, 3).some(Number.isNaN)) continue
        const [a, b, c] = parts.slice(0, 3)
        const neutral = a === b && b === c
        const monochromeEnds = (a === 0 || a === 255) && (b === 0 || b === 255) && (c === 0 || c === 255)
        expect(neutral || monochromeEnds, `${file}: ${match[0]} is not neutral`).toBe(true)
      }
    }
  })

  it('never mentions a hue word', () => {
    for (const file of FILES) {
      const source = readFileSync(file, 'utf8').toLowerCase()
      for (const word of HUE_WORDS) {
        expect(new RegExp(`\\b${word}\\b`).test(source), `${file} mentions "${word}"`).toBe(false)
      }
    }
  })
})

// tiny-text is an element-level rule that the source scan only runs on the
// .vue files registered for the HTML engine; the global stylesheet is scanned
// by regex and invisible to it. Pin the 12px floor across both so a sub-12px
// declaration in style.css cannot slip past every gate again. rem/em convert
// at the 16px root size and pt at 96/72, so 0.7rem cannot bypass a px-only
// matcher.
const ROOT_FONT_PX = 16

export function fontSizeToPx(value, unit) {
  const n = Number(value)
  if (!Number.isFinite(n)) return Number.NaN
  switch (String(unit).toLowerCase()) {
    case 'px':
      return n
    case 'rem':
    case 'em':
      return n * ROOT_FONT_PX
    case 'pt':
      return n * (96 / 72)
    default:
      return Number.NaN
  }
}

describe('type scale guard', () => {
  it('converts rem, em and pt onto the same 12px floor', () => {
    expect(fontSizeToPx(0.7, 'rem')).toBeCloseTo(11.2)
    expect(fontSizeToPx(0.7, 'rem')).toBeLessThan(12)
    expect(fontSizeToPx(0.75, 'em')).toBe(12)
    expect(fontSizeToPx(9, 'pt')).toBe(12)
    expect(fontSizeToPx(8, 'pt')).toBeLessThan(12)
    expect(fontSizeToPx(12, 'px')).toBe(12)
    expect(Number.isNaN(fontSizeToPx('x', 'px'))).toBe(true)
    expect(Number.isNaN(fontSizeToPx(12, 'vw'))).toBe(true)
  })

  it('never sets text below 12px', () => {
    for (const file of FILES) {
      if (!/\.(vue|css)$/.test(file)) continue
      const source = readFileSync(file, 'utf8')
      const re = /font-size:\s*([0-9]*\.?[0-9]+)(px|rem|em|pt)\b/gi
      let match
      while ((match = re.exec(source))) {
        expect(
          fontSizeToPx(match[1], match[2]),
          `${file}: ${match[0]} is below the 12px floor`,
        ).toBeGreaterThanOrEqual(12)
      }
    }
  })
})
