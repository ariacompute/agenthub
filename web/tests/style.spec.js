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

// A custom property may be declared in style.css and consumed in a .vue file,
// so collect them across every scanned file before checking any declaration.
// Every value is kept, not just the first: a variable can be rewritten inside
// a @media block, and the guard must see the narrow-screen value too. CSS also
// allows the last declaration in a block to omit its semicolon, so a value runs
// to `;` or `}` rather than requiring a semicolon.
export function collectCssVars(source, into = new Map()) {
  const re = /(--[\w-]+)\s*:\s*([^;}]+)/g
  let match
  while ((match = re.exec(source))) {
    const name = match[1]
    const value = match[2].trim()
    if (!into.has(name)) into.set(name, [])
    if (!into.get(name).includes(value)) into.get(name).push(value)
  }
  return into
}

const CSS_VARS = new Map()
for (const file of FILES) {
  if (!/\.(vue|css)$/.test(file)) continue
  collectCssVars(readFileSync(file, 'utf8'), CSS_VARS)
}

// Names used through var() that have no declaration anywhere in the scanned
// sources. The guard treats these as "cannot prove compliance" rather than
// skipping them; env() and other function forms are untouched (known blind
// spot, matching AGENTS.md / requirements.md).
export function unresolvedVarNames(expr, vars = CSS_VARS, seen = new Set()) {
  if (typeof expr !== 'string') return []
  const names = new Set()
  const re = /var\(\s*(--[\w-]+)\s*\)/gi
  let match
  while ((match = re.exec(expr))) {
    const name = match[1]
    if (seen.has(name) || !vars.has(name)) {
      names.add(name)
      continue
    }
    const stored = vars.get(name)
    const values = Array.isArray(stored) ? stored : [stored]
    for (const value of values) {
      for (const nested of unresolvedVarNames(value, vars, new Set([...seen, name]))) names.add(nested)
    }
  }
  return [...names]
}

// Evaluate only the length forms the guard can resolve: a bare number+unit,
// var(--name) (including chained variables and a variable's every declared
// value), and calc() with signed length terms. For a multi-value variable the
// smallest resolvable px wins, so a sub-12px @media override cannot hide behind
// a compliant base value. Anything else returns NaN and is skipped — this is a
// safety net, not a CSS parser. `vars` accepts either Map<string,string> or
// Map<string,string[]> so existing negative controls keep working.
export function evaluateLength(expr, vars = CSS_VARS, seen = new Set()) {
  if (typeof expr !== 'string') return Number.NaN
  const value = expr.trim()
  const variable = /^var\(\s*(--[\w-]+)\s*\)$/i.exec(value)
  if (variable) {
    const name = variable[1]
    if (seen.has(name) || !vars.has(name)) return Number.NaN
    const stored = vars.get(name)
    const values = Array.isArray(stored) ? stored : [stored]
    const results = values
      .map((v) => evaluateLength(v, vars, new Set([...seen, name])))
      .filter(Number.isFinite)
    return results.length ? Math.min(...results) : Number.NaN
  }
  const calc = /^calc\((.*)\)$/is.exec(value)
  if (calc) {
    const re = /([+-]?)\s*([0-9]*\.?[0-9]+)\s*(px|rem|em|pt)\b/gi
    let match
    let total = 0
    let found = false
    while ((match = re.exec(calc[1]))) {
      const px = fontSizeToPx(match[2], match[3])
      if (!Number.isFinite(px)) continue
      total += (match[1] === '-' ? -1 : 1) * px
      found = true
    }
    return found ? total : Number.NaN
  }
  const literal = /^([0-9]*\.?[0-9]+)\s*(px|rem|em|pt)$/i.exec(value)
  return literal ? fontSizeToPx(literal[1], literal[2]) : Number.NaN
}

// Scan one source string for sub-12px declarations and return the offending
// snippets. Kept separate from the file walk so the blind-spot arms can feed a
// synthetic string straight in. The declaration matchers stop at `;` or `}`,
// so a final declaration without a semicolon is no longer invisible.
export function sub12FontSizes(source, vars = CSS_VARS) {
  const bad = []
  const check = (value, snippet) => {
    const missing = unresolvedVarNames(value, vars)
    if (missing.length) {
      bad.push(`${snippet} uses undefined var(${missing.join(', ')})`)
      return
    }
    const px = evaluateLength(value, vars)
    if (Number.isFinite(px) && px < 12) bad.push(`${snippet} is below the 12px floor`)
  }
  const size = /font-size\s*:\s*([^;}]+)/gi
  let match
  while ((match = size.exec(source))) check(match[1].trim(), match[0])
  const shorthand = /\bfont\s*:\s*([^;}]+)/gi
  while ((match = shorthand.exec(source))) check(firstFontLength(match[1]), match[0])
  return bad
}

// A font shorthand's first length is its size; keywords, line-height and font
// families around it are not lengths.
const FONT_LENGTH_TOKEN_RE = /(?:var\(\s*--[\w-]+\s*\)|calc\([^)]*\)|[0-9]*\.?[0-9]+\s*(?:px|rem|em|pt)\b)/i

export function firstFontLength(value) {
  return FONT_LENGTH_TOKEN_RE.exec(value)?.[0] || ''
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
      const bad = sub12FontSizes(readFileSync(file, 'utf8'))
      expect(bad, `${file}: ${bad.join('; ')}`).toEqual([])
    }
  })

  // Negative control: the old literal-only matcher let all three forms slip
  // through. Pin them here so the guard cannot silently lose an axis again.
  it('sees through a literal length', () => {
    expect(evaluateLength('11px')).toBeLessThan(12)
  })
  it('sees through var()', () => {
    expect(evaluateLength('var(--v23-tiny)', new Map([['--v23-tiny', '10px']]))).toBeLessThan(12)
  })
  it('sees through chained var()', () => {
    expect(
      evaluateLength('var(--chain)', new Map([['--chain', 'var(--base)'], ['--base', '0.7rem']])),
    ).toBeLessThan(12)
  })
  it('sees through calc()', () => {
    expect(evaluateLength('calc(0.5rem + 1px)')).toBeLessThan(12)
  })
  it('accepts a large calc()', () => {
    expect(evaluateLength('calc(0.75rem + 99px)')).toBeGreaterThanOrEqual(12)
  })
  it('flags an unresolved var() at the guard even though evaluateLength skips it', () => {
    expect(Number.isNaN(evaluateLength('var(--missing)'))).toBe(true)
    expect(unresolvedVarNames('var(--missing)')).toEqual(['--missing'])
  })
  it('finds the size in a font shorthand', () => {
    expect(firstFontLength('10px/1.4 "Inter", sans-serif')).toBe('10px')
    expect(firstFontLength('italic 600 13px/1.2 sans-serif')).toBe('13px')
    expect(firstFontLength('inherit')).toBe('')
  })
})

// v24-N2 blind-spot arms: each of these used to pass the guard. Feed the
// synthetic declaration straight to sub12FontSizes so the arm cannot be
// swallowed by the file-only walk.
describe('type scale guard blind spots', () => {
  it('catches a sub-12px font-size with no trailing semicolon', () => {
    expect(sub12FontSizes('.probe { font-size: 11px }')).toHaveLength(1)
  })

  it('catches a sub-12px font shorthand with no trailing semicolon', () => {
    expect(sub12FontSizes('.probe { font: 10px/1.4 "Inter", sans-serif }')).toHaveLength(1)
  })

  it('catches a variable rewritten below the floor inside a media query', () => {
    const source = ':root{--m:20px}\n@media (max-width:767px){:root{--m:10px}}\n.probe{font-size:var(--m)}'
    const vars = collectCssVars(source)
    expect(vars.get('--m')).toEqual(['20px', '10px'])
    expect(sub12FontSizes(source, vars)).toHaveLength(1)
  })

  it('catches an undefined variable used as a font size', () => {
    expect(sub12FontSizes('.probe{font-size:var(--v24-missing)}')).toHaveLength(1)
  })

  it('still passes compliant values and known blind spots', () => {
    expect(sub12FontSizes('.probe { font-size: 12px }')).toEqual([])
    expect(sub12FontSizes('.probe { font-size: 0.75rem }')).toEqual([])
    expect(sub12FontSizes('.probe { font-size: env(safe-area-inset-top) }')).toEqual([])
  })
})
