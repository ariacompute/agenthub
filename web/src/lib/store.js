// Shared console state. Every failure keeps the backend's machine readable code
// in `error.code`; the copy layer turns it into a localised message.
import { defineStore } from 'pinia'
import * as api from './api.js'
import { createLatestRequest } from './latest-request.js'
import { nameOf } from './format.js'

// Filter changes and post-write reloads can overlap on the catalogue and task
// lists. A superseded response is dropped before it overwrites the store, so a
// slow older body cannot make the grid disagree with the selected filter.
const resourceSeq = createLatestRequest()
const taskSeq = createLatestRequest()

// The five protocol shaped kinds plus the custom escape hatch, which mirrors
// the AWS CUSTOM record type: anything that is not one of the five.
export const KINDS = ['model', 'agent', 'mcp', 'skill', 'cli', 'custom']
export const STATUSES = ['draft', 'pending', 'approved', 'rejected', 'deprecated']
// Three skipped 5s beats is 15s of silence: long enough that a slow read still
// lands, short enough that a hung poll does not freeze the console.
export const TASK_POLL_WATCHDOG_TICKS = 3

export const useHubStore = defineStore('hub', {
  state: () => ({
    resources: [],
    // resourceQuery is the window the catalogue was last read with. Mutating
    // actions re-read through it, so deleting a record on page three of one kind
    // keeps the console on that page instead of dumping the whole directory into
    // the registry grid.
    resourceQuery: {},
    // resourceTotal is the size of the whole filtered catalogue, not the page:
    // it is what the pager renders as "1–25 of 137".
    resourceTotal: 0,
    // The discoverable view is a separate slice: an approved-only answer must
    // never overwrite the curator's full catalogue in `resources`.
    discoverableResources: [],
    counts: {},
    healthCounts: {},
    tasks: [],
    tasksPolling: false,
    // ticks skipped while the in-flight poll has not settled, and a generation
    // so a watchdog restart cannot be unlocked by the hung request's finally.
    tasksPollSkipped: 0,
    tasksPollGen: 0,
    health: null,
    // Registry governance: namespaces, the curation queue and the upstream
    // registries. They are separate slices because a failure in one must not
    // blank the others.
    registries: [],
    approvals: [],
    sources: [],
    // Ability distribution: the mcp / skill options the agent drawer offers, the
    // package the server rendered for one agent, and the id of the last task a
    // push created. They are separate from `resources` because a failed preview
    // must not blank the catalogue the drawer is editing.
    bindingOptions: { mcp: [], skill: [] },
    distribution: null,
    distributionTaskID: '',
    selectedTaskID: '',
    selectedResourceID: '',
    errorCode: '',
    loading: false,
  }),
  actions: {
    // write runs one mutating call. A rejection becomes a machine readable code
    // on `errorCode` and `false`, so every action reports a failure the same way.
    async write(call) {
      try {
        await call()
        return true
      } catch (error) {
        this.errorCode = error.code || 'internal_error'
        return false
      }
    },
    // The refresh actions never throw — most callers are fire-and-forget and a
    // blank screen is worse than a stale one — but they do return whether the
    // read landed, so an action that mutates can refuse to claim success while
    // the list on screen is still the old one.
    async refreshResources(params) {
      // A caller that passes no window re-reads whatever the catalogue was last
      // read with — that is what makes a mutation keep the current page. A caller
      // that wants the whole directory says so with refreshAllResources().
      const query = params ?? this.resourceQuery
      if (params) this.resourceQuery = params
      const token = resourceSeq.start()
      this.loading = true
      // One exit, after the finally block: returning from inside both try and
      // catch leaves the fall-through into `finally` unreachable, which reads as
      // a branch no test can take. Hoisting the outcome keeps the same contract
      // and makes every path reachable.
      let landed
      try {
        const data = await api.listResources(query)
        if (resourceSeq.isLatest(token)) {
          this.resources = data?.resources ?? []
          this.resourceTotal = data?.total ?? this.resources.length
          this.counts = data?.counts ?? {}
          this.healthCounts = data?.health ?? {}
          this.errorCode = ''
        }
        // A superseded read still reached the API, and a newer read owns the
        // screen, so callers must not read "landed" as a failed write.
        landed = true
      } catch (error) {
        if (resourceSeq.isLatest(token)) this.errorCode = error.code || 'internal_error'
        landed = false
      } finally {
        if (resourceSeq.isLatest(token)) this.loading = false
      }
      return landed
    },
    // The whole catalogue, unpaged. Topology draws every node, the playground and
    // the grant form offer every record, so those views must not inherit the
    // registry list's window.
    async refreshAllResources() {
      return this.refreshResources({})
    },
    // resolveResourceNames answers id → name for records that are not in the
    // loaded window (a grant row pointing at page seven). It fails soft: an
    // unresolvable id is simply absent and the caller falls back to showing the
    // id it already has, which is what it would have shown anyway.
    async resolveResourceNames(ids) {
      const wanted = [...new Set((ids || []).filter(Boolean))]
      if (!wanted.length) return {}
      try {
        const data = await api.getResourcesBatch(wanted)
        const names = {}
        for (const entry of data?.resources ?? []) names[entry.id] = nameOf(entry)
        this.errorCode = ''
        return names
      } catch (error) {
        this.errorCode = error.code || 'internal_error'
        return {}
      }
    },
    // Consumer pickers read this view. The server applies the approval gate, so
    // a curated record never reaches the client; a failed read keeps the last
    // good list rather than emptying the picker on a transient 500.
    async refreshDiscoverableResources() {
      try {
        const data = await api.listResources({ discoverable: true })
        this.discoverableResources = data?.resources ?? []
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = error.code || 'internal_error'
        return false
      }
    },
    async refreshTasks() {
      const token = taskSeq.start()
      try {
        const data = await api.listTasks()
        if (taskSeq.isLatest(token)) {
          this.tasks = (data?.tasks ?? []).slice().reverse()
          this.errorCode = ''
        }
        return true
      } catch (error) {
        if (taskSeq.isLatest(token)) this.errorCode = error.code || 'internal_error'
        return false
      }
    },
    // The 5s console beat goes through here instead of refreshTasks: starting
    // a fresh read on every tick would let the sequence guard discard every
    // slow response as soon as the next tick fires, so the task list would
    // never update. Skip a tick while the previous poll is still in flight.
    // A hung read never settles, though, so after TASK_POLL_WATCHDOG_TICKS
    // skipped beats the lock is released and the list reports an error
    // instead of freezing in silence until the page is reloaded.
    async pollTasks() {
      if (this.tasksPolling) {
        this.tasksPollSkipped += 1
        if (this.tasksPollSkipped < TASK_POLL_WATCHDOG_TICKS) return false
        if (!this.errorCode) this.errorCode = 'internal_error'
      }
      const gen = ++this.tasksPollGen
      this.tasksPolling = true
      this.tasksPollSkipped = 0
      try {
        return await this.refreshTasks()
      } finally {
        if (this.tasksPollGen === gen) {
          this.tasksPolling = false
          this.tasksPollSkipped = 0
        }
      }
    },
    async refreshHealth() {
      try {
        const data = await api.healthz()
        this.health = data
        return true
      } catch (error) {
        this.health = null
        this.errorCode = error.code || 'internal_error'
        return false
      }
    },
    // Low-frequency refresh for the runtime version stamps. Unlike
    // refreshHealth, a transient failure keeps the last good payload: the
    // console must not drop the hub version while agent-cloud is unreachable.
    async pollHealth() {
      try {
        this.health = await api.healthz()
        return true
      } catch {
        return false
      }
    },
    // These four return the re-read's verdict, not the write's: a `true` means
    // the row is saved *and* the catalogue shows it. When the write lands but
    // the read does not, the caller gets `false` and the banner still carries
    // the reason, instead of a success toast over a stale list.
    async register(entry) {
      if (!(await this.write(() => api.createResource(entry)))) return false
      return this.refreshResources()
    },
    async update(id, entry) {
      if (!(await this.write(() => api.updateResource(id, entry)))) return false
      return this.refreshResources()
    },
    async remove(id) {
      if (!(await this.write(() => api.deleteResource(id)))) return false
      return this.refreshResources()
    },
    // A probe measures one resource and stores what it found; the list is
    // re-read so the card's dot shows the measured value immediately.
    async probe(id) {
      if (!(await this.write(() => api.probeResource(id)))) return false
      return this.refreshResources()
    },
    async refreshRegistries() {
      try {
        const data = await api.listRegistries()
        this.registries = data?.registries ?? []
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = error.code || 'internal_error'
        return false
      }
    },
    async refreshApprovals() {
      try {
        const data = await api.listApprovals()
        this.approvals = data?.records ?? []
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = error.code || 'internal_error'
        return false
      }
    },
    async saveRegistry(namespace) {
      if (!(await this.write(() => api.createRegistry(namespace)))) return false
      return this.refreshRegistries()
    },
    async removeRegistry(id) {
      if (!(await this.write(() => api.deleteRegistry(id)))) return false
      return this.refreshRegistries()
    },
    // Curate applies one transition. It refreshes both the catalogue and the
    // queue, because approving the last pending record empties the queue. The
    // two reads are independent, so both are attempted and both must land.
    async curate(id, status, reason = '') {
      if (!(await this.write(() => api.setResourceStatus(id, status, reason)))) return false
      const catalogue = await this.refreshResources()
      const catalogueCode = catalogue ? '' : this.errorCode
      const queue = await this.refreshApprovals()
      // A successful read clears the banner, so the second one would erase the
      // reason the first failed; restore it before answering.
      this.errorCode = catalogueCode || this.errorCode
      return catalogue && queue
    },
    async refreshSources() {
      try {
        const data = await api.listSources()
        this.sources = data?.sources ?? []
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = error.code || 'internal_error'
        return false
      }
    },
    async saveSource(source) {
      if (!(await this.write(() => api.createSource(source)))) return false
      return this.refreshSources()
    },
    async removeSource(id) {
      if (!(await this.write(() => api.deleteSource(id)))) return false
      return this.refreshSources()
    },
    // syncSource returns the run outcome so the console can show imported,
    // updated and skipped separately instead of a bare "done". The outcome is
    // returned as it came: substituting `null` when the follow-up read fails
    // would hide counts the server did report, and `errorCode` already carries
    // the read failure to the banner.
    async syncSource(id) {
      let result
      try {
        result = await api.syncSource(id)
      } catch (error) {
        this.errorCode = error.code || 'internal_error'
        return null
      }
      const sources = await this.refreshSources()
      const sourcesCode = sources ? '' : this.errorCode
      await this.refreshResources()
      // Same reasoning as curate: the second read may clear the first failure.
      this.errorCode = sourcesCode || this.errorCode
      return result
    },
    // pruneSource returns the outcome (including confirm_required / candidates)
    // or null on failure; a 409 confirmation request is not an error banner.
    async pruneSource(id, opts) {
      let result
      try {
        result = await api.pruneSource(id, opts)
      } catch (error) {
        if (error?.status === 409 && error?.payload?.confirm_required) return error.payload
        this.errorCode = error.code || 'internal_error'
        return null
      }
      const sources = await this.refreshSources()
      const sourcesCode = sources ? '' : this.errorCode
      await this.refreshResources()
      this.errorCode = sourcesCode || this.errorCode
      return result
    },
    // Binding options are the whole catalogue of one kind, unpaged: a drawer that
    // offered only page one of the mcp servers would silently hide half of them.
    // The server already filtered by what this caller may see.
    async refreshBindingOptions() {
      try {
        const [mcp, skill] = await Promise.all([
          api.listResources({ kind: 'mcp' }),
          api.listResources({ kind: 'skill' }),
        ])
        this.bindingOptions = { mcp: mcp?.resources ?? [], skill: skill?.resources ?? [] }
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = error.code || 'internal_error'
        return false
      }
    },
    // The preview keeps the last package that rendered when a re-read fails: a
    // transient 500 should not make an operator think the bindings vanished.
    async loadDistribution(id) {
      try {
        this.distribution = await api.getResourceDistribution(id)
        this.distributionTaskID = ''
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = error.code || 'internal_error'
        return false
      }
    },
    // pushDistribution delivers the package as a task and returns it, so the
    // caller can show the task id as the receipt. A failure leaves the previous
    // receipt alone: the earlier push did happen.
    async pushDistribution(id) {
      try {
        const task = await api.pushResourceDistribution(id)
        this.distributionTaskID = task?.id ?? ''
        this.errorCode = ''
        return task
      } catch (error) {
        this.errorCode = error.code || 'internal_error'
        return null
      }
    },
    clearDistribution() {
      this.distribution = null
      this.distributionTaskID = ''
    },
    selectTask(id) {
      this.selectedTaskID = id
    },
    selectResource(id) {
      this.selectedResourceID = id
    },
    clearError() {
      this.errorCode = ''
    },
  },
})
