import { describe, expect, it } from 'vitest'
import { createLatestRequest } from '../src/lib/latest-request.js'

// The audit view's "filter looks applied but shows the old rows" bug is a
// response-order race. Pin the token rules the fix depends on: a superseded
// request is never accepted, and each view gets its own independent sequence.
describe('createLatestRequest', () => {
  it('accepts only the most recently started token', () => {
    const seq = createLatestRequest()
    const first = seq.start()
    expect(seq.isLatest(first)).toBe(true)
    const second = seq.start()
    expect(seq.isLatest(first)).toBe(false)
    expect(seq.isLatest(second)).toBe(true)
    expect(seq.current()).toBe(second)
  })

  it('keeps sequences independent across views', () => {
    const a = createLatestRequest()
    const b = createLatestRequest()
    const aToken = a.start()
    expect(b.isLatest(aToken)).toBe(false)
    expect(b.isLatest(b.start())).toBe(true)
    expect(a.isLatest(aToken)).toBe(true)
  })
})
