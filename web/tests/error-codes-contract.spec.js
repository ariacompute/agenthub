import { readFileSync, readdirSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { CODE_KEYS } from '../src/lib/errors.js'

// The console and the Go error taxonomy drift in one direction only, and it is
// the silent one: the server starts returning a new code, `errorMessage` has no
// key for it, and the operator sees the machine spelling. Nothing fails, because
// tests/errors.spec.js only checks that the table and the copy agree with each
// other. This guard closes the loop against the source: every HTTP code and
// JSON-RPC message the server can emit must be in CODE_KEYS, and every key in
// CODE_KEYS must be one of them (so a typo is not silently unmapped forever).

const REPO = fileURLToPath(new URL('../../', import.meta.url))

function goSources(dir) {
  const out = []
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name)
    if (entry.isDirectory()) {
      out.push(...goSources(path))
      continue
    }
    if (entry.isFile() && entry.name.endsWith('.go') && !entry.name.endsWith('_test.go')) out.push(path)
  }
  return out
}

// Three shapes carry an HTTP code: the constants declared in httputil, the
// per-package literals (`httputil.Code("invalid_registry_source")`), and the
// bodies the middleware and the panic recovery write by hand
// (`w.Write([]byte(`{"code":"rate_limited"}`))`). All are matched on the type
// name or the Write call as well as the value, so a comment quoting a code does
// not enter the set.
function httpCodes() {
  const codes = new Set()
  for (const path of [...goSources(join(REPO, 'internal')), ...goSources(join(REPO, 'cmd'))]) {
    const source = readFileSync(path, 'utf8')
    for (const m of source.matchAll(/\bCode\w*\s+Code\s*=\s*"([a-z0-9_]+)"/g)) codes.add(m[1])
    for (const m of source.matchAll(/httputil\.Code\("([a-z0-9_]+)"\)/g)) codes.add(m[1])
    // The rate limiter, the CSRF guard and recoverPanic write this literal
    // themselves. They are not httputil.Code values, so before this line the
    // guard was blind to exactly the codes the console could not localise.
    for (const m of source.matchAll(/w\.Write\(\[\]byte\(`\{"code":"([a-z0-9_]+)"\}`\)\)/g)) codes.add(m[1])
  }
  return codes
}

// JSON-RPC failures travel as a number plus a message naming this constant, and
// the console localises them through the same table.
function rpcMessages() {
  const source = readFileSync(join(REPO, 'internal/a2a/jsonrpc.go'), 'utf8')
  return new Set([...source.matchAll(/^\s*Msg\w*\s*=\s*"([a-z0-9_]+)"/gm)].map((m) => m[1]))
}

describe('error code contract', () => {
  it('maps every code the server can return', () => {
    const http = httpCodes()
    const rpc = rpcMessages()
    // A regex that stops matching would make the whole guard vacuous, so the
    // extraction itself is asserted first — for both families, because the
    // union below is only as wide as its narrower half.
    expect(http.size, 'the HTTP code extraction found almost nothing').toBeGreaterThan(100)
    expect(rpc.size, 'the JSON-RPC message extraction found almost nothing').toBeGreaterThanOrEqual(14)
    const codes = new Set([...http, ...rpc])

    const unmapped = [...codes].filter((code) => !(code in CODE_KEYS)).sort()
    expect(unmapped, `codes the console cannot localise: ${unmapped.join(', ')}`).toEqual([])
  })

  it('maps every JSON-RPC message, not only the HTTP codes', () => {
    // The union above could in principle hide a message family that shrank to
    // nothing; this assertion states the rule directly, the way the guard's
    // own comment does.
    const unmapped = [...rpcMessages()].filter((code) => !(code in CODE_KEYS)).sort()
    expect(unmapped, `JSON-RPC messages the console cannot localise: ${unmapped.join(', ')}`).toEqual([])
  })

  it('invents no code the server does not return', () => {
    const rpc = rpcMessages()
    expect(rpc.size, 'the JSON-RPC message extraction found almost nothing').toBeGreaterThanOrEqual(14)
    const known = new Set([...httpCodes(), ...rpc])

    const invented = Object.keys(CODE_KEYS)
      .filter((code) => !known.has(code))
      .sort()
    expect(invented, `codes with no Go counterpart: ${invented.join(', ')}`).toEqual([])
  })

  it('gives each code its own copy key', () => {
    // Two codes sharing a key would make one of them unreportable, which is the
    // same failure as having no entry at all.
    const keys = Object.values(CODE_KEYS)
    expect(new Set(keys).size).toBe(keys.length)
  })
})
