import {
  expectRpcOk, expectRpcError, expectTaskState, expectValue, requireState,
} from '../../lib/assertions.js'
import { createResource, messageParams, resumeParams } from '../fixtures.js'
import { startPeerStub } from '../../lib/peer-stub.js'

/**
 * The outgoing half of A2A: agenthub as a client of somebody else's agent.
 *
 * The seeded demo agent is an in-process mock, so none of this is visible
 * against it — the card fetch, the contextId the peer assigns, the park that
 * must be answered on the peer's own task, the cancel that has to reach it.
 * Each case points a resource at a loopback stub (lib/peer-stub.js) instead,
 * which is why these need no opt-in switch: nothing leaves the machine.
 */
const group = 'A2A peer agent'
const c = (id, route, run, extra = {}) => ({ id, group, route, ...extra, run })

// Opt-in: point this at a deployed agent's Agent Card to exercise the same
// outgoing client against a real peer instead of the loopback stub above.
const realCardURL = process.env.AGENTHUB_E2E_REAL_AGENT_CARD_URL || ''
const realCredentialEnv = process.env.AGENTHUB_E2E_REAL_AGENT_CREDENTIAL_ENV || 'AGENT_REAL_A2A_KEY'
const realEnabled = realCardURL
  ? true
  : 'set AGENTHUB_E2E_REAL_AGENT_CARD_URL to run A2A against a deployed agent'

// The credential path in CI. Both this suite and the agenthub process must
// carry the token; ci.yml sets it on the job, so the cases run there.
const peerToken = process.env.AGENTHUB_E2E_PEER_TOKEN || ''
const authenticatedEnabled = peerToken
  ? true
  : 'set AGENTHUB_E2E_PEER_TOKEN on the server and the suite to exercise credential_env'

/** A message that names the conversation, so the peer context can be reused. */
function turn(resourceId, text, contextId) {
  const params = messageParams(resourceId, text)
  params.message.contextId = contextId
  return params
}

export default [
  c('a local A2A peer is registered', 'POST /api/resources', async (ctx) => {
    const stub = await startPeerStub()
    ctx.cleanup('local A2A peer', () => stub.close())
    const agent = await createResource(ctx, 'agent', {
      // A per-agent budget so a hung stub fails this case instead of sitting
      // on the instance default for half a minute.
      kind_config: { agent: { card_url: stub.cardURL, timeout_ms: 10000 } },
    })
    ctx.state.peer = { stub, agentId: agent.id, contextId: `e2e-peer-${agent.id}` }
  }, { provides: 'peer' }),

  c('message/send reaches the peer and completes', 'POST /a2a', async (ctx) => {
    const peer = requireState(ctx, 'peer')
    const res = await ctx.rpc(90, 'message/send', turn(peer.agentId, 'plan the migration', peer.contextId))
    const task = expectRpcOk(res, 'A2A send to a peer')
    expectTaskState(task, 'completed', 'peer turn')
    // The card is what selects the real call over the mock: the artifact names
    // the agent, and the answer is the peer's own text.
    const artifact = (task.artifacts || []).find((a) => a.name === 'agent.a2a')
    if (!artifact) throw new Error('the peer turn produced no agent.a2a artifact')
    expectValue(artifact.metadata?.provider, 'a2a:e2e peer', 'the call went to the peer, not the mock')
    const reply = (task.history || []).at(-1)
    expectValue(reply?.parts?.[0]?.text, 'peer answered: plan the migration', 'answer text')
    const sends = peer.stub.byMethod('message/send')
    expectValue(sends.length, 1, 'message/send calls the peer saw')
    expectValue(sends[0].params.message.parts[0].text, 'plan the migration', 'prompt forwarded verbatim')
    if (!peer.stub.calls.some((call) => call.http === 'GET' && call.path === '/.well-known/agent.json')) {
      throw new Error('the Agent Card was never fetched')
    }
    // A first turn asks the peer for a new context; the id it answered with is
    // what the next turn in this conversation must carry.
    expectValue(sends[0].params.message.contextId, undefined, 'a first turn sends no contextId')
    ctx.state.peerContextId = sends[0].result?.contextId
  }, { provides: 'peerContextId' }),

  c('a second turn continues the peer conversation', 'POST /a2a', async (ctx) => {
    const peer = requireState(ctx, 'peer')
    const contextId = requireState(ctx, 'peerContextId')
    const res = await ctx.rpc(91, 'message/send', turn(peer.agentId, 'and the rollback', peer.contextId))
    const task = expectRpcOk(res, 'second peer turn')
    expectTaskState(task, 'completed', 'second peer turn')
    const sends = peer.stub.byMethod('message/send')
    expectValue(sends.length, 2, 'message/send calls the peer saw')
    expectValue(sends[1].params.message.contextId, contextId, 'the peer context is reused')
  }),

  c('a different conversation starts a new peer context', 'POST /a2a', async (ctx) => {
    const peer = requireState(ctx, 'peer')
    const first = requireState(ctx, 'peerContextId')
    const res = await ctx.rpc(92, 'message/send', turn(peer.agentId, 'unrelated work', `${peer.contextId}-other`))
    expectTaskState(expectRpcOk(res, 'turn in another conversation'), 'completed', 'other conversation')
    const sends = peer.stub.byMethod('message/send')
    const last = sends[sends.length - 1]
    // Another conversation must not inherit a contextId: that would hand one
    // thread the history of another.
    expectValue(last.params.message.contextId, undefined, 'no context is carried across conversations')
    if (last.result?.contextId === first) {
      throw new Error(`the peer reused context ${first} for a different conversation`)
    }
  }),

  c('a peer that asks for an approval parks the task', 'POST /a2a', async (ctx) => {
    const peer = requireState(ctx, 'peer')
    const res = await ctx.rpc(93, 'message/send', turn(peer.agentId, 'ask: approve the deploy', peer.contextId))
    const task = expectRpcOk(res, 'parking send')
    expectTaskState(task, 'input-required', 'peer park')
    // The question the peer asked is the prompt on the local task: a synthetic
    // one would show up in the console instead of what is actually being asked.
    const asked = task.status?.message?.parts?.[0]?.text || ''
    if (!asked.includes('peer asks')) {
      throw new Error(`the parked task does not carry the peer's question: ${asked || 'none'}`)
    }
    ctx.state.peerParked = task.id
    ctx.state.peerParkedTask = peer.stub.lastTaskID()
  }, { provides: ['peerParked', 'peerParkedTask'] }),

  c('tasks/resume answers the peer task and follows it to the end', 'POST /a2a', async (ctx) => {
    const peer = requireState(ctx, 'peer')
    const parkedId = requireState(ctx, 'peerParked')
    const peerTaskId = requireState(ctx, 'peerParkedTask')
    const res = await ctx.rpc(94, 'tasks/resume', resumeParams(parkedId, 'approved'))
    const task = expectRpcOk(res, 'resume a peer park')
    expectTaskState(task, 'completed', 'resumed peer task')
    const resumes = peer.stub.byMethod('tasks/resume')
    expectValue(resumes.length, 1, 'tasks/resume calls the peer saw')
    expectValue(resumes[0].params.id, peerTaskId, "the answer is sent to the peer's own task")
    expectValue(resumes[0].params.metadata?.answer, 'approved', 'the answer travels as metadata.answer')
    // The peer accepts the answer and keeps working, so the terminal state can
    // only come from following the task with tasks/get.
    if (!peer.stub.byMethod('tasks/get').length) {
      throw new Error('the resumed task was never polled: the turn ended while the peer was still working')
    }
    const reply = (task.history || []).at(-1)
    expectValue(reply?.parts?.[0]?.text, 'peer finished: approved', 'the peer answer landed on the local task')
    if (!(task.artifacts || []).some((a) => a.name === 'agent.a2a')) {
      throw new Error('the resumed turn produced no artifact on the local task')
    }
  }),

  c('an approval that wants a decision is retried with one', 'POST /a2a', async (ctx) => {
    const peer = requireState(ctx, 'peer')
    const sent = await ctx.rpc(95, 'message/send', turn(peer.agentId, 'ask: decision on the budget', peer.contextId))
    const parked = expectRpcOk(sent, 'decision park')
    expectTaskState(parked, 'input-required', 'decision park')
    const peerTaskId = peer.stub.lastTaskID()
    const res = await ctx.rpc(96, 'tasks/resume', resumeParams(parked.id, 'yes, go ahead'))
    expectTaskState(expectRpcOk(res, 'decision resume'), 'completed', 'decision turn')
    const resumes = peer.stub.byMethod('tasks/resume').filter((call) => call.params?.id === peerTaskId)
    // The peer refused the free text (-32602) rather than the call, so the
    // client retries exactly once with the decision it derived.
    expectValue(resumes.length, 2, 'the refused answer was retried once')
    expectValue(resumes[0].error?.code, -32602, 'the first answer was refused as invalid_params')
    expectValue(resumes[0].params.metadata?.answer, 'yes, go ahead', 'first attempt carries free text')
    expectValue(resumes[1].params.metadata?.decision, 'allow', 'second attempt carries the decision')
  }),

  c('tasks/cancel reaches the peer task', 'POST /a2a', async (ctx) => {
    const peer = requireState(ctx, 'peer')
    const sent = await ctx.rpc(97, 'message/send', turn(peer.agentId, 'ask: confirm the rollback', peer.contextId))
    const parked = expectRpcOk(sent, 'cancel park')
    expectTaskState(parked, 'input-required', 'cancel park')
    const peerTaskId = peer.stub.lastTaskID()
    const res = await ctx.rpc(98, 'tasks/cancel', { id: parked.id })
    expectTaskState(expectRpcOk(res, 'cancel a parked peer task'), 'canceled', 'cancelled peer task')
    if (!peer.stub.byMethod('tasks/cancel').some((call) => call.params?.id === peerTaskId)) {
      throw new Error('the local cancel never reached the peer task')
    }
  }),

  c('a peer that lost the task is asked again with the answer', 'POST /a2a', async (ctx) => {
    const peer = requireState(ctx, 'peer')
    const sent = await ctx.rpc(99, 'message/send', turn(peer.agentId, 'ask: lost the parked task', peer.contextId))
    const parked = expectRpcOk(sent, 'lost park')
    expectTaskState(parked, 'input-required', 'lost park')
    const res = await ctx.rpc(100, 'tasks/resume', resumeParams(parked.id, 'approved'))
    const task = expectRpcOk(res, 'resume a task the peer lost')
    expectTaskState(task, 'completed', 'the turn was re-run locally')
    const sends = peer.stub.byMethod('message/send')
    const last = sends[sends.length - 1]
    // The peer cannot be answered, but a new turn still can: the answer becomes
    // the prompt instead of the person being told their answer was lost.
    expectValue(last.params.message.parts[0].text, 'approved', 'the answer is re-sent as a new prompt')
  }),

  // ---- a peer that cannot be used is reported, not silently mocked ----------
  c('an unreachable card fails the task as resource_unreachable', 'POST /a2a', async (ctx) => {
    // Port 1 is never an A2A server: the connection is refused at once, which
    // is the difference between "nobody is there" and "the answer was slow".
    const dead = await createResource(ctx, 'agent', {
      kind_config: { agent: { card_url: 'http://127.0.0.1:1/.well-known/agent.json', timeout_ms: 5000 } },
    })
    const res = await ctx.rpc(101, 'message/send', messageParams(dead.id, 'hello'))
    expectRpcError(res, ['resource_unreachable'], 'unreachable peer')
  }),

  c('a card that is not a card is model_provider_malformed', 'POST /a2a', async (ctx) => {
    const peer = requireState(ctx, 'peer')
    const broken = await createResource(ctx, 'agent', {
      kind_config: { agent: { card_url: peer.stub.brokenCardURL, timeout_ms: 5000 } },
    })
    const res = await ctx.rpc(102, 'message/send', messageParams(broken.id, 'hello'))
    expectRpcError(res, ['model_provider_malformed'], 'HTML served as an Agent Card')
  }),

  c('a card that is missing is resource_not_found', 'POST /a2a', async (ctx) => {
    const peer = requireState(ctx, 'peer')
    const gone = await createResource(ctx, 'agent', {
      kind_config: { agent: { card_url: peer.stub.missingCardURL, timeout_ms: 5000 } },
    })
    const res = await ctx.rpc(103, 'message/send', messageParams(gone.id, 'hello'))
    expectRpcError(res, ['resource_not_found'], 'a 404 for the Agent Card')
  }),

  c('a target outside the allowlist is refused before the call', 'POST /a2a', async (ctx) => {
    const peer = requireState(ctx, 'peer')
    const before = peer.stub.byMethod('message/send').length
    // The card is served from the stub, so the fetch is allowed; the endpoint
    // it names is not on the declared list, and that is where the call stops.
    const restricted = await createResource(ctx, 'agent', {
      kind_config: {
        agent: { card_url: peer.stub.cardURL, egress_allowlist: ['example.test'], timeout_ms: 5000 },
      },
    })
    const res = await ctx.rpc(104, 'message/send', messageParams(restricted.id, 'hello'))
    expectRpcError(res, ['sandbox_policy_denied'], 'an endpoint outside the allowlist')
    expectValue(peer.stub.byMethod('message/send').length, before, 'the peer was never called')
  }),

  // ---- credential_env: the Bearer path, in CI -------------------------------
  // The real-endpoint group below is opt-in because it needs a deployed peer.
  // The same credential path is exercised here against a loopback stub that
  // demands a Bearer token, so CI covers `credential_env` without an external
  // service. Both the server and this process must carry the variable.
  c('a peer that requires a credential receives the Bearer token', 'POST /a2a', async (ctx) => {
    const stub = await startPeerStub({ token: peerToken })
    ctx.cleanup('authenticated peer', () => stub.close())
    const agent = await createResource(ctx, 'agent', {
      kind_config: {
        agent: {
          card_url: stub.cardURL,
          credential_env: 'AGENTHUB_E2E_PEER_TOKEN',
          timeout_ms: 10000,
        },
      },
    })
    const res = await ctx.rpc(105, 'message/send', messageParams(agent.id, 'authenticate me'))
    const task = expectRpcOk(res, 'A2A send with a credential')
    expectTaskState(task, 'completed', 'authenticated turn')
    const sends = stub.byMethod('message/send')
    expectValue(sends.length, 1, 'message/send calls the peer saw')
    expectValue(sends[0].authorization, `Bearer ${peerToken}`, 'the credential header on the call')
    const card = stub.calls.find((call) => call.http === 'GET' && call.path === '/.well-known/agent.json')
    expectValue(card?.authorization, `Bearer ${peerToken}`, 'the credential header on the card fetch')
  }, { enabled: authenticatedEnabled }),

  c('a credential the server cannot read fails before the call', 'POST /a2a', async (ctx) => {
    const stub = await startPeerStub({ token: peerToken })
    ctx.cleanup('authenticated peer', () => stub.close())
    const agent = await createResource(ctx, 'agent', {
      kind_config: {
        agent: {
          card_url: stub.cardURL,
          credential_env: 'AGENTHUB_E2E_MISSING_TOKEN',
          timeout_ms: 5000,
        },
      },
    })
    const res = await ctx.rpc(106, 'message/send', messageParams(agent.id, 'hello'))
    expectRpcError(res, ['resource_unreachable'], 'a card protected by a credential we do not hold')
    expectValue(stub.byMethod('message/send').length, 0, 'the peer was never called')
  }, { enabled: authenticatedEnabled }),

  // ---- opt-in: a real deployed agent, not the loopback stub -----------------
  c('a real A2A agent is registered', 'POST /api/resources', async (ctx) => {
    const agent = await createResource(ctx, 'agent', {
      kind_config: {
        agent: {
          card_url: realCardURL,
          credential_env: realCredentialEnv,
          timeout_ms: 120000,
        },
      },
    })
    ctx.reporter.note(`real A2A card: ${realCardURL}`)
    ctx.state.realAgentId = agent.id
  }, { provides: 'realAgentId', enabled: realEnabled }),

  c('message/send reaches the real agent and completes', 'POST /a2a', async (ctx) => {
    const resourceId = requireState(ctx, 'realAgentId')
    const res = await ctx.rpc(105, 'message/send', messageParams(
      resourceId,
      'agenthub e2e real-agent check: answer with READY and nothing else',
    ), { timeoutMs: 120000 })
    const task = expectRpcOk(res, 'real A2A send')
    expectTaskState(task, 'completed', 'real agent turn')
    const artifact = (task.artifacts || []).find((a) => a.name === 'agent.a2a')
    if (!artifact) throw new Error('the real agent turn produced no agent.a2a artifact')
    const dataPart = (artifact.parts || []).find((part) => part.data && typeof part.data === 'object')
    expectValue(dataPart?.data?.card, realCardURL, 'card URL used for the call')
    const provider = artifact.metadata?.provider || ''
    if (!provider.startsWith('a2a:') || provider.includes('mock')) {
      throw new Error(`the answer did not come from a real Agent Card: ${provider || 'none'}`)
    }
    const answer = (task.history || []).at(-1)?.parts?.[0]?.text || ''
    if (!answer.trim()) throw new Error('the real agent returned an empty answer')
    if (/steps=recall|provider=mock/.test(answer)) {
      throw new Error(`the answer came from the in-process mock: ${answer.slice(0, 160)}`)
    }
    ctx.state.realTaskId = task.id
  }, { provides: 'realTaskId', enabled: realEnabled }),

  c('the real agent task can be read back', 'POST /a2a', async (ctx) => {
    const taskId = requireState(ctx, 'realTaskId')
    const res = await ctx.rpc(106, 'tasks/get', { id: taskId })
    const task = expectRpcOk(res, 'real agent tasks/get')
    expectValue(task.id, taskId, 'real task id')
  }, { enabled: realEnabled }),
]
