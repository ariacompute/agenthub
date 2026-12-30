import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'

const apiMock = vi.hoisted(() => {
  const make = () => vi.fn().mockResolvedValue({})
  return {
    listResources: make(),
    getResourcesBatch: make(),
    listTasks: make(),
    healthz: make(),
    createResource: make(),
    updateResource: make(),
    deleteResource: make(),
    probeResource: make(),
    listRegistries: make(),
    listApprovals: make(),
    createRegistry: make(),
    deleteRegistry: make(),
    setResourceStatus: make(),
    listSources: make(),
    createSource: make(),
    deleteSource: make(),
    syncSource: make(),
    pruneSource: make(),
  }
})

vi.mock('../src/lib/api.js', () => apiMock)

import * as api from '../src/lib/api.js'
import { KINDS, STATUSES, TASK_POLL_WATCHDOG_TICKS, useHubStore } from '../src/lib/store.js'

beforeEach(() => {
  setActivePinia(createPinia())
  for (const fn of Object.values(apiMock)) fn.mockReset().mockResolvedValue({})
})

describe('catalogue constants', () => {
  it('exposes the five protocol kinds plus custom', () => {
    expect(KINDS).toEqual(['model', 'agent', 'mcp', 'skill', 'cli', 'custom'])
  })
  it('exposes the curation statuses', () => {
    expect(STATUSES).toEqual(['draft', 'pending', 'approved', 'rejected', 'deprecated'])
  })
})

describe('refreshResources', () => {
  it('stores resources, counts and health splits', async () => {
    api.listResources.mockResolvedValue({
      resources: [{ id: 'r1' }],
      counts: { mcp: 1 },
      health: { healthy: 1 },
    })
    const store = useHubStore()
    await store.refreshResources()
    expect(store.resources).toEqual([{ id: 'r1' }])
    expect(store.counts).toEqual({ mcp: 1 })
    expect(store.healthCounts).toEqual({ healthy: 1 })
    expect(store.errorCode).toBe('')
  })

  it('records the code on failure', async () => {
    api.listResources.mockRejectedValue({ code: 'resource_not_found' })
    const store = useHubStore()
    await store.refreshResources()
    expect(store.errorCode).toBe('resource_not_found')
    expect(store.resources).toEqual([])
  })

  it('falls back to a generic code when the failure carries none', async () => {
    // A dropped connection has no envelope: without the fallback the console
    // would clear the error and look healthy over a list it never read.
    api.listResources.mockRejectedValue(new Error('socket closed'))
    const store = useHubStore()
    await store.refreshResources()
    expect(store.errorCode).toBe('internal_error')
    expect(store.loading).toBe(false)
  })

  it('discards a superseded read so an older filter cannot win the grid', async () => {
    const store = useHubStore()
    let resolveOld
    const old = new Promise((resolve) => { resolveOld = resolve })
    api.listResources.mockReturnValueOnce(old).mockResolvedValueOnce({ resources: [{ id: 'fresh' }], total: 1 })
    const pending = store.refreshResources({ q: 'old' })
    await store.refreshResources({ q: 'new' })
    resolveOld({ resources: [{ id: 'stale' }], total: 1 })
    await pending
    expect(store.resources).toEqual([{ id: 'fresh' }])
    expect(store.loading).toBe(false)
  })

  it('does not let a stale failure overwrite a newer result', async () => {
    const store = useHubStore()
    let rejectOld
    const old = new Promise((_, reject) => { rejectOld = reject })
    api.listResources.mockReturnValueOnce(old).mockResolvedValueOnce({ resources: [{ id: 'fresh' }] })
    const pending = store.refreshResources({ q: 'old' })
    await store.refreshResources({ q: 'new' })
    rejectOld({ code: 'old_failure' })
    await pending
    expect(store.resources).toEqual([{ id: 'fresh' }])
    expect(store.errorCode).toBe('')
  })
})

// The registry list is a server-side window now. Three properties matter and all
// three are easy to lose: the window reaches the server, a mutation re-reads the
// same window (otherwise saving a record dumps the whole directory into the grid),
// and a view that needs everything can still say so.
describe('catalogue paging', () => {
  it('sends the window and stores the total', async () => {
    api.listResources.mockResolvedValue({ resources: [{ id: 'r1' }], total: 137, limit: 25, offset: 50 })
    const store = useHubStore()

    expect(await store.refreshResources({ limit: 25, offset: 50 })).toBe(true)

    expect(api.listResources).toHaveBeenCalledWith({ limit: 25, offset: 50 })
    expect(store.resourceTotal).toBe(137)
  })

  it('re-reads the remembered window when a caller passes none', async () => {
    api.listResources.mockResolvedValue({ resources: [], total: 0 })
    const store = useHubStore()
    await store.refreshResources({ limit: 25, offset: 50 })

    api.listResources.mockClear()
    await store.refreshResources()

    expect(api.listResources).toHaveBeenCalledWith({ limit: 25, offset: 50 })
  })

  it('forgets the window when the whole catalogue is asked for', async () => {
    api.listResources.mockResolvedValue({ resources: [], total: 0 })
    const store = useHubStore()
    await store.refreshResources({ limit: 25, offset: 50 })

    await store.refreshAllResources()
    api.listResources.mockClear()
    await store.refreshResources()

    expect(api.listResources).toHaveBeenCalledWith({})
  })

  it('falls back to the page length when the answer carries no total', async () => {
    api.listResources.mockResolvedValue({ resources: [{ id: 'a' }, { id: 'b' }] })
    const store = useHubStore()
    await store.refreshResources({ limit: 25 })
    expect(store.resourceTotal).toBe(2)
  })
})

describe('resolveResourceNames', () => {
  it('resolves a batch in one request, deduplicated', async () => {
    api.getResourcesBatch.mockResolvedValue({
      resources: [
        { id: 'r1', name: 'Alpha' },
        { id: 'r2', name: 'Beta' },
      ],
      missing: [],
    })
    const store = useHubStore()

    expect(await store.resolveResourceNames(['r1', 'r2', 'r1', '', null])).toEqual({ r1: 'Alpha', r2: 'Beta' })
    expect(api.getResourcesBatch).toHaveBeenCalledWith(['r1', 'r2'])
  })

  it('returns the display name for records that carry one', async () => {
    api.getResourcesBatch.mockResolvedValue({
      resources: [{ id: 'r1', name: 'aria-agent-cloud', display_name: 'Canonical Agent Cloud' }],
      missing: [],
    })
    const store = useHubStore()

    expect(await store.resolveResourceNames(['r1'])).toEqual({ r1: 'Canonical Agent Cloud' })
  })

  it('does not call the server when there is nothing to resolve', async () => {
    const store = useHubStore()
    expect(await store.resolveResourceNames([])).toEqual({})
    expect(await store.resolveResourceNames()).toEqual({})
    expect(api.getResourcesBatch).not.toHaveBeenCalled()
  })

  it('fails soft so the table can fall back to the id it already has', async () => {
    api.getResourcesBatch.mockRejectedValue({ code: 'internal_error' })
    const store = useHubStore()

    expect(await store.resolveResourceNames(['r1'])).toEqual({})
    expect(store.errorCode).toBe('internal_error')
  })

  it('answers an empty map when the batch carries no rows', async () => {
    api.getResourcesBatch.mockResolvedValue({})
    const store = useHubStore()

    expect(await store.resolveResourceNames(['r1'])).toEqual({})
    expect(store.errorCode).toBe('')
  })

  it('names a generic code when the batch rejection carries none', async () => {
    api.getResourcesBatch.mockRejectedValue(new Error('socket closed'))
    const store = useHubStore()

    expect(await store.resolveResourceNames(['r1'])).toEqual({})
    expect(store.errorCode).toBe('internal_error')
  })
})

describe('refreshDiscoverableResources', () => {
  it('stores the server-approved catalogue without touching the management list', async () => {
    api.listResources.mockResolvedValue({ resources: [{ id: 'a1', status: 'approved' }] })
    const store = useHubStore()
    store.resources = [{ id: 'draft', status: 'draft' }]

    expect(await store.refreshDiscoverableResources()).toBe(true)

    expect(api.listResources).toHaveBeenCalledWith({ discoverable: true })
    expect(store.discoverableResources).toEqual([{ id: 'a1', status: 'approved' }])
    expect(store.resources).toEqual([{ id: 'draft', status: 'draft' }])
    expect(store.errorCode).toBe('')
  })

  it('keeps the last good catalogue and reports the code on failure', async () => {
    api.listResources.mockRejectedValue({ code: 'service_unavailable' })
    const store = useHubStore()
    store.discoverableResources = [{ id: 'a1' }]

    expect(await store.refreshDiscoverableResources()).toBe(false)

    expect(store.discoverableResources).toEqual([{ id: 'a1' }])
    expect(store.errorCode).toBe('service_unavailable')
  })

  it('falls back to a generic code and survives a thin answer', async () => {
    api.listResources.mockRejectedValueOnce(new Error('socket closed'))
    const store = useHubStore()
    expect(await store.refreshDiscoverableResources()).toBe(false)
    expect(store.errorCode).toBe('internal_error')

    api.listResources.mockResolvedValueOnce(null)
    expect(await store.refreshDiscoverableResources()).toBe(true)
    expect(store.discoverableResources).toEqual([])
    expect(store.errorCode).toBe('')
  })
})

describe('refreshTasks', () => {
  it('shows the newest task first', async () => {
    api.listTasks.mockResolvedValue({ tasks: [{ id: 'a' }, { id: 'b' }] })
    const store = useHubStore()
    await store.refreshTasks()
    expect(store.tasks.map((t) => t.id)).toEqual(['b', 'a'])
  })

  it('discards a superseded task read', async () => {
    const store = useHubStore()
    let resolveOld
    const old = new Promise((resolve) => { resolveOld = resolve })
    api.listTasks.mockReturnValueOnce(old).mockResolvedValueOnce({ tasks: [{ id: 'fresh' }] })
    const pending = store.refreshTasks()
    await store.refreshTasks()
    resolveOld({ tasks: [{ id: 'stale' }] })
    await pending
    expect(store.tasks.map((t) => t.id)).toEqual(['fresh'])
  })

  it('keeps the periodic poll single-flight so a slow read still lands', async () => {
    const store = useHubStore()
    let resolveSlow
    const slow = new Promise((resolve) => { resolveSlow = resolve })
    api.listTasks.mockReturnValueOnce(slow).mockResolvedValueOnce({ tasks: [{ id: 'later' }] })
    const first = store.pollTasks()
    // A second tick while the slow read is in flight must not start a newer
    // request that would invalidate it; it is simply skipped.
    expect(await store.pollTasks()).toBe(false)
    expect(api.listTasks).toHaveBeenCalledTimes(1)
    resolveSlow({ tasks: [{ id: 'slow' }] })
    expect(await first).toBe(true)
    expect(store.tasks.map((t) => t.id)).toEqual(['slow'])
    // Once the poll has settled the next tick runs normally.
    expect(await store.pollTasks()).toBe(true)
    expect(store.tasks.map((t) => t.id)).toEqual(['later'])
  })

  it('releases a hung poll after the watchdog so the heartbeat can recover', async () => {
    const store = useHubStore()
    let resolveHung
    const hung = new Promise((resolve) => { resolveHung = resolve })
    api.listTasks.mockReturnValueOnce(hung).mockResolvedValueOnce({ tasks: [{ id: 'recovered' }] })
    const first = store.pollTasks()
    for (let i = 0; i < TASK_POLL_WATCHDOG_TICKS - 1; i += 1) {
      expect(await store.pollTasks()).toBe(false)
    }
    expect(api.listTasks).toHaveBeenCalledTimes(1)
    expect(store.errorCode).toBe('')
    // The next skipped tick trips the watchdog: the lock is released, an
    // error is recorded, and a fresh read is allowed to land.
    expect(await store.pollTasks()).toBe(true)
    expect(store.errorCode).toBe('')
    expect(store.tasks.map((t) => t.id)).toEqual(['recovered'])
    expect(store.tasksPolling).toBe(false)
    resolveHung({ tasks: [{ id: 'stale' }] })
    await first
    expect(store.tasks.map((t) => t.id)).toEqual(['recovered'])
    expect(store.tasksPolling).toBe(false)
  })

  it('records an error when a hung poll never settles', async () => {
    const store = useHubStore()
    api.listTasks.mockReturnValue(new Promise(() => {}))
    store.pollTasks()
    for (let i = 0; i < TASK_POLL_WATCHDOG_TICKS - 1; i += 1) {
      expect(await store.pollTasks()).toBe(false)
    }
    // The watchdog tick starts a fresh read; that read is also hung, so the
    // call itself never settles. The error is recorded before it starts.
    store.pollTasks()
    await Promise.resolve()
    expect(store.errorCode).toBe('internal_error')
    expect(store.tasksPolling).toBe(true)
  })

  it('keeps an existing error code when the hung poll watchdog fires', async () => {
    const store = useHubStore()
    store.errorCode = 'resource_unreachable'
    api.listTasks.mockReturnValue(new Promise(() => {}))
    store.pollTasks()
    for (let i = 0; i < TASK_POLL_WATCHDOG_TICKS - 1; i += 1) {
      expect(await store.pollTasks()).toBe(false)
    }
    store.pollTasks()
    await Promise.resolve()
    expect(store.errorCode).toBe('resource_unreachable')
  })
})

describe('resource mutations', () => {
  it('registers and refreshes on success', async () => {
    api.createResource.mockResolvedValue({})
    api.listResources.mockResolvedValue({ resources: [{ id: 'r1' }] })
    const store = useHubStore()
    expect(await store.register({ name: 'x' })).toBe(true)
    expect(store.errorCode).toBe('')
    expect(store.resources).toEqual([{ id: 'r1' }])
  })

  it('returns false and records the code on register failure', async () => {
    api.createResource.mockRejectedValue({ code: 'invalid_entry' })
    const store = useHubStore()
    expect(await store.register({ name: 'x' })).toBe(false)
    expect(store.errorCode).toBe('invalid_entry')
  })

  it('removes and refreshes', async () => {
    api.deleteResource.mockResolvedValue({})
    const store = useHubStore()
    expect(await store.remove('r1')).toBe(true)
    expect(api.deleteResource).toHaveBeenCalledWith('r1')
  })

  it('probes a single resource', async () => {
    api.probeResource.mockResolvedValue({})
    const store = useHubStore()
    expect(await store.probe('r1')).toBe(true)
    expect(api.probeResource).toHaveBeenCalledWith('r1')
  })
})

describe('registry governance', () => {
  it('loads registries and the approval queue', async () => {
    api.listRegistries.mockResolvedValue({ registries: [{ id: 'ns1' }] })
    api.listApprovals.mockResolvedValue({ records: [{ id: 'rec1' }] })
    const store = useHubStore()
    await store.refreshRegistries()
    await store.refreshApprovals()
    expect(store.registries).toEqual([{ id: 'ns1' }])
    expect(store.approvals).toEqual([{ id: 'rec1' }])
  })

  it('saves and removes a registry', async () => {
    api.createRegistry.mockResolvedValue({})
    api.deleteRegistry.mockResolvedValue({})
    const store = useHubStore()
    expect(await store.saveRegistry({ id: 'ns1' })).toBe(true)
    expect(await store.removeRegistry('ns1')).toBe(true)
    expect(api.deleteRegistry).toHaveBeenCalledWith('ns1')
  })

  it('curates a record then refreshes both views', async () => {
    api.setResourceStatus.mockResolvedValue({})
    api.listResources.mockResolvedValue({ resources: [] })
    api.listApprovals.mockResolvedValue({ records: [] })
    const store = useHubStore()
    expect(await store.curate('r1', 'approved', 'looks good')).toBe(true)
    expect(api.setResourceStatus).toHaveBeenCalledWith('r1', 'approved', 'looks good')
  })
})

describe('upstream sources', () => {
  it('loads sources', async () => {
    api.listSources.mockResolvedValue({ sources: [{ id: 's1' }] })
    const store = useHubStore()
    await store.refreshSources()
    expect(store.sources).toEqual([{ id: 's1' }])
  })

  it('saves and removes a source', async () => {
    api.createSource.mockResolvedValue({})
    api.deleteSource.mockResolvedValue({})
    const store = useHubStore()
    expect(await store.saveSource({ name: 'up' })).toBe(true)
    expect(await store.removeSource('s1')).toBe(true)
  })

  it('returns the sync result to the caller', async () => {
    api.syncSource.mockResolvedValue({ status: 'ok', imported: 3 })
    api.listSources.mockResolvedValue({ sources: [] })
    api.listResources.mockResolvedValue({ resources: [] })
    const store = useHubStore()
    const result = await store.syncSource('s1')
    expect(result).toEqual({ status: 'ok', imported: 3 })
  })
})

describe('selection and health', () => {
  it('tracks the selected task and resource', () => {
    const store = useHubStore()
    store.selectTask('t1')
    store.selectResource('r1')
    expect(store.selectedTaskID).toBe('t1')
    expect(store.selectedResourceID).toBe('r1')
  })

  it('stores health on success and null on failure', async () => {
    api.healthz.mockResolvedValue({ status: 'ok' })
    const store = useHubStore()
    await store.refreshHealth()
    expect(store.health).toEqual({ status: 'ok' })

    api.healthz.mockRejectedValue({ code: 'internal_error' })
    await store.refreshHealth()
    expect(store.health).toBeNull()
  })

  it('pollHealth keeps the last good health on failure', async () => {
    api.healthz.mockResolvedValue({ status: 'ok', agentVersion: '1.20.0' })
    const store = useHubStore()
    expect(await store.pollHealth()).toBe(true)
    expect(store.health.agentVersion).toBe('1.20.0')

    api.healthz.mockRejectedValue({ code: 'internal_error' })
    expect(await store.pollHealth()).toBe(false)
    expect(store.health.agentVersion).toBe('1.20.0')
    expect(store.errorCode).toBe('')
  })

  it('pollHealth replaces both runtime versions on success and keeps both on failure', async () => {
    api.healthz.mockResolvedValueOnce({ status: 'ok', agentVersion: '1.20.0', dshVersion: '0.2.2-rc.2' })
    const store = useHubStore()
    expect(await store.pollHealth()).toBe(true)
    expect(store.health.agentVersion).toBe('1.20.0')
    expect(store.health.dshVersion).toBe('0.2.2-rc.2')

    api.healthz.mockResolvedValueOnce({ status: 'ok', agentVersion: '1.21.0', dshVersion: '0.3.0' })
    expect(await store.pollHealth()).toBe(true)
    expect(store.health.agentVersion).toBe('1.21.0')
    expect(store.health.dshVersion).toBe('0.3.0')

    api.healthz.mockRejectedValueOnce(new Error('socket closed'))
    expect(await store.pollHealth()).toBe(false)
    expect(store.health.agentVersion).toBe('1.21.0')
    expect(store.health.dshVersion).toBe('0.3.0')
    expect(store.errorCode).toBe('')
  })

  it('clears the error code', async () => {
    const store = useHubStore()
    store.errorCode = 'boom'
    store.clearError()
    expect(store.errorCode).toBe('')
  })
})

// ---------------------------------------------------------------------------
// An older server may answer 200 with no body, and a proxy may reject with a
// plain Error. Neither may leave a slice undefined or blank the last code.
// ---------------------------------------------------------------------------

describe('partial payloads', () => {
  it('falls back to empty slices when the payload omits them', async () => {
    const store = useHubStore()
    await store.refreshResources()
    expect(store.resources).toEqual([])
    expect(store.counts).toEqual({})
    expect(store.healthCounts).toEqual({})
  })

  it('keeps empty defaults for the governance slices', async () => {
    const store = useHubStore()
    await store.refreshTasks()
    await store.refreshRegistries()
    await store.refreshApprovals()
    await store.refreshSources()
    expect(store.tasks).toEqual([])
    expect(store.registries).toEqual([])
    expect(store.approvals).toEqual([])
    expect(store.sources).toEqual([])
  })

  it('names an internal error when the rejection carries no code', async () => {
    api.listResources.mockRejectedValue(new Error('network down'))
    const store = useHubStore()
    await store.refreshResources()
    expect(store.errorCode).toBe('internal_error')
  })

  it('falls back the same way on every reader, not just the first one', async () => {
    // Each slice has its own catch block; one that forgot the fallback would put
    // "undefined" in the banner instead of a code the console can localise.
    api.listApprovals.mockRejectedValue(new Error('network down'))
    api.listSources.mockRejectedValue(new Error('network down'))
    api.syncSource.mockRejectedValue(new Error('network down'))

    const store = useHubStore()
    await store.refreshApprovals()
    expect(store.errorCode).toBe('internal_error')
    await store.refreshSources()
    expect(store.errorCode).toBe('internal_error')
    expect(await store.syncSource('s1')).toBeNull()
    expect(store.errorCode).toBe('internal_error')
  })
})

describe('every action records a failure the same way', () => {
  // Each case runs one action against an api call that fails, and asserts the
  // return value the caller switches on plus the code the console localises.
  const cases = [
    ['refreshTasks', (s) => s.refreshTasks(), 'listTasks', false],
    ['update', (s) => s.update('r1', { name: 'x' }), 'updateResource', false],
    ['remove', (s) => s.remove('r1'), 'deleteResource', false],
    ['probe', (s) => s.probe('r1'), 'probeResource', false],
    ['refreshRegistries', (s) => s.refreshRegistries(), 'listRegistries', false],
    ['refreshApprovals', (s) => s.refreshApprovals(), 'listApprovals', false],
    ['saveRegistry', (s) => s.saveRegistry({ id: 'ns1' }), 'createRegistry', false],
    ['removeRegistry', (s) => s.removeRegistry('ns1'), 'deleteRegistry', false],
    ['curate', (s) => s.curate('r1', 'approved'), 'setResourceStatus', false],
    ['refreshSources', (s) => s.refreshSources(), 'listSources', false],
    ['saveSource', (s) => s.saveSource({ name: 'up' }), 'createSource', false],
    ['removeSource', (s) => s.removeSource('s1'), 'deleteSource', false],
    ['syncSource', (s) => s.syncSource('s1'), 'syncSource', null],
  ]

  for (const [name, run, endpoint, expected] of cases) {
    it(`${name} keeps the machine code and reports the failure`, async () => {
      api[endpoint].mockRejectedValue({ code: 'forbidden' })
      const store = useHubStore()
      const result = await run(store)
      expect(result).toBe(expected)
      expect(store.errorCode).toBe('forbidden')
    })
  }
})

describe('update', () => {
  it('saves the entry, re-reads the catalogue and returns true', async () => {
    api.listResources.mockResolvedValue({ resources: [{ id: 'r1', name: 'renamed' }] })
    const store = useHubStore()
    expect(await store.update('r1', { name: 'renamed' })).toBe(true)
    expect(api.updateResource).toHaveBeenCalledWith('r1', { name: 'renamed' })
    expect(store.resources).toEqual([{ id: 'r1', name: 'renamed' }])
    expect(store.errorCode).toBe('')
  })
})

// ---------------------------------------------------------------------------
// The re-read after a write is part of the action. If it fails the caller must
// not be told "done", and the reason must survive: clearing the code here is
// what used to turn a stale list into a success toast.
// ---------------------------------------------------------------------------

describe('a write that the re-read cannot follow up', () => {
  const cases = [
    ['register', (s) => s.register({ name: 'x' }), 'createResource'],
    ['update', (s) => s.update('r1', { name: 'x' }), 'updateResource'],
    ['remove', (s) => s.remove('r1'), 'deleteResource'],
    ['probe', (s) => s.probe('r1'), 'probeResource'],
    ['saveRegistry', (s) => s.saveRegistry({ id: 'ns1' }), 'createRegistry'],
    ['removeRegistry', (s) => s.removeRegistry('ns1'), 'deleteRegistry'],
    ['saveSource', (s) => s.saveSource({ name: 'up' }), 'createSource'],
    ['removeSource', (s) => s.removeSource('s1'), 'deleteSource'],
  ]

  for (const [name, run, endpoint] of cases) {
    it(`${name} reports failure and keeps the read's code`, async () => {
      api.listResources.mockRejectedValue({ code: 'unavailable' })
      api.listRegistries.mockRejectedValue({ code: 'unavailable' })
      api.listSources.mockRejectedValue({ code: 'unavailable' })

      const store = useHubStore()
      expect(await run(store)).toBe(false)
      // The write itself went through exactly once: the action must not retry it.
      expect(api[endpoint]).toHaveBeenCalledTimes(1)
      expect(store.errorCode).toBe('unavailable')
    })
  }
})

describe('curate', () => {
  it('refreshes the catalogue and the queue, and needs both', async () => {
    const store = useHubStore()
    expect(await store.curate('r1', 'approved')).toBe(true)
    expect(api.setResourceStatus).toHaveBeenCalledWith('r1', 'approved', '')
    expect(api.listResources).toHaveBeenCalled()
    expect(api.listApprovals).toHaveBeenCalled()
    expect(store.errorCode).toBe('')
  })

  it('still re-reads the queue when the catalogue read fails', async () => {
    api.listResources.mockRejectedValue({ code: 'unavailable' })
    api.listApprovals.mockResolvedValue({ records: [{ id: 'r1' }] })

    const store = useHubStore()
    expect(await store.curate('r1', 'approved')).toBe(false)
    // The two slices are independent: a failed catalogue must not skip the queue.
    expect(api.listApprovals).toHaveBeenCalled()
    expect(store.approvals).toEqual([{ id: 'r1' }])
    expect(store.errorCode).toBe('unavailable')
  })

  it('reports failure when only the queue read fails', async () => {
    api.listApprovals.mockRejectedValue({ code: 'unavailable' })
    const store = useHubStore()
    expect(await store.curate('r1', 'rejected')).toBe(false)
    expect(store.errorCode).toBe('unavailable')
  })
})

describe('syncSource', () => {
  it('returns the run outcome and re-reads both slices', async () => {
    api.syncSource.mockResolvedValue({ imported: 2, updated: 1, skipped: 0 })
    const store = useHubStore()
    expect(await store.syncSource('s1')).toEqual({ imported: 2, updated: 1, skipped: 0 })
    expect(api.listSources).toHaveBeenCalled()
    expect(api.listResources).toHaveBeenCalled()
    expect(store.errorCode).toBe('')
  })

  it('keeps the outcome when the re-read fails, and says why', async () => {
    api.syncSource.mockResolvedValue({ imported: 2 })
    api.listSources.mockRejectedValue({ code: 'unavailable' })

    const store = useHubStore()
    // Hiding the counts the server did report would be a second, worse lie.
    expect(await store.syncSource('s1')).toEqual({ imported: 2 })
    expect(store.errorCode).toBe('unavailable')
  })

  it('returns null when the run itself fails', async () => {
    api.syncSource.mockRejectedValue({ code: 'source_disabled' })
    const store = useHubStore()
    expect(await store.syncSource('s1')).toBeNull()
    expect(store.errorCode).toBe('source_disabled')
  })
})

describe('pruneSource', () => {
  it('returns the prune outcome and re-reads both slices', async () => {
    api.pruneSource.mockResolvedValue({ deleted: 2, candidates: ['m1', 'm2'] })
    const store = useHubStore()
    expect(await store.pruneSource('s1', { dryRun: true })).toEqual({ deleted: 2, candidates: ['m1', 'm2'] })
    expect(api.pruneSource).toHaveBeenCalledWith('s1', { dryRun: true })
    expect(api.listSources).toHaveBeenCalled()
    expect(api.listResources).toHaveBeenCalled()
    expect(store.errorCode).toBe('')
  })

  it('treats a 409 confirmation request as data, not an error banner', async () => {
    api.pruneSource.mockRejectedValue({
      status: 409,
      code: 'bad_request',
      payload: { confirm_required: true, candidates: ['m1'] },
    })
    const store = useHubStore()
    expect(await store.pruneSource('s1', { dryRun: true })).toEqual({ confirm_required: true, candidates: ['m1'] })
    expect(store.errorCode).toBe('')
  })

  it('returns null and records the code when prune fails', async () => {
    api.pruneSource.mockRejectedValue({ code: 'source_disabled' })
    const store = useHubStore()
    expect(await store.pruneSource('s1')).toBeNull()
    expect(store.errorCode).toBe('source_disabled')
  })
})

describe('the refresh actions report whether the read landed', () => {
  const refreshers = [
    ['refreshResources', 'listResources'],
    ['refreshTasks', 'listTasks'],
    ['refreshHealth', 'healthz'],
    ['refreshRegistries', 'listRegistries'],
    ['refreshApprovals', 'listApprovals'],
    ['refreshSources', 'listSources'],
  ]

  for (const [action, endpoint] of refreshers) {
    it(`${action} answers true, then false with the code`, async () => {
      const store = useHubStore()
      expect(await store[action]()).toBe(true)
      expect(store.errorCode).toBe('')

      api[endpoint].mockRejectedValue({ code: 'unavailable' })
      expect(await store[action]()).toBe(false)
      expect(store.errorCode).toBe('unavailable')
    })
  }
})
