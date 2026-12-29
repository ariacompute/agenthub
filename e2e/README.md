# agenthub E2E suites

Two independent, user-facing suites for an **already running** agenthub. They
only test: nothing is started, stopped or migrated. Everything they create is
removed again, and every case prints `PASS`, `FAIL` or `SKIP` with a reason.

- **API** (`api/`): a declarative case table covering every route documented in
  `docs/docs.md`. Normal and error paths for discovery, identity, resources,
  governance, A2A (including HITL park → resume / cancel and inline/shared-file
  attachments through a stub model gateway), streaming and
  `since` replay, tasks, RBAC, channels/connectors, threads/speech, files,
  sandboxes, schedules/computers/knowledge, router, audit and checkpoints. A
  skill's SKILL.md is pulled over `/manual` (verbatim body with its byte count
  and digest, plus the 404/400/502 refusals). The 200 case **runs on every
  instance**: the fixture writes a real SKILL.md under `e2e/.skills/`, registers
  a `file://` record for it and removes both afterwards, so a seeded or empty
  catalogue no longer turns it into a SKIP. The compose scenario bind-mounts that
  directory into the container at `AGENTHUB_E2E_SKILL_ROOT`; a host-built server
  reads the host path directly.
  The last A2A group is the **outgoing** half — card fetch, contextId reuse,
  park → resume, cancel and four failure modes — driven against a loopback peer
  agent the suite starts itself (see [The A2A peer stub](#the-a2a-peer-stub)).
- **UI** (`ui/`): nine Playwright journeys through the real console — login,
  register a resource (with required-field validation and direct API key
  save/clear), playground trial runs (including attachments in single and chat
  mode and the shared-file upload path), task trace, governance approvals,
  upstream sources, topology, audit trail, self-documentation and administration.

Both share `lib/` (config, HTTP client, identity, assertions, runner, cleanup,
report, coverage guard) and the same login state. They are isolated from the Go
unit tests and from `web/`'s Vitest baseline. Both load `lib/a2a-wire.json`
through `node:fs` rather than a bare JSON import: the API runner is Bun, but
Playwright evaluates `globalSetup` with Node-style ESM, where the same import
needs an explicit `with { type: 'json' }` attribute.

## Prerequisites

| requirement | detail |
| --- | --- |
| running instance | `BASE_URL` must answer `/healthz`. Recommended: `AGENTHUB_SEED_DEMO=true make up` or `make run` |
| bun | >= 1.4.4. No `sh`, `curl` or `python3` is needed, so Windows works too |
| identity | an **owner-equivalent** account or an API key with all scopes (the run writes to every domain) |
| first run | `cd e2e && bun install` — installs only `@playwright/test`, isolated in this directory |
| UI only | `cd e2e && bun x playwright install chromium`; on a bare Ubuntu/WSL2 also `bun x playwright install-deps chromium` |

`AGENTHUB_SEED_DEMO=true` is recommended but no longer required: the fixtures
prefer `demo-*` resources and otherwise create their own equivalents.

The UI browser is pinned: `@playwright/test` in this directory asks for one
specific Chromium / headless-shell build, so a newer Chromium cached by another
Playwright version is **not** a substitute. When every journey fails with
`browserType.launch: Executable doesn't exist at ...chromium_headless_shell-<revision>...`,
run `bun install && bun x playwright install chromium` here. On a minimal
Ubuntu 24.04 / WSL2 image the browser additionally needs `libnspr4`, `libnss3`
and `libasound2t64`; install them once with
`sudo apt-get install -y libnspr4 libnss3 libasound2t64` (or
`sudo npx playwright install-deps chromium`). Without both steps all journeys
fail before a single page is opened.

## Run

From the repository root:

```bash
make e2e-api        # API suite
make e2e-ui         # UI journeys
make e2e            # both
make e2e-coverage   # static endpoint coverage guard, sends no requests
make e2e-compose    # deploy from .env.example with compose, then both suites
```

Or from this directory:

```bash
bun run api                     # API suite
bun run ui                      # UI journeys
bun run all                     # both
bun run api/index.js --coverage-only
```

`./scripts/test-api.sh` is kept as a thin compatibility shim that forwards here.

## Deploying from .env.example

`make e2e-compose` is the one target that starts and stops an instance. It
proves the documented standalone deployment — docker compose with the
environment in `.env.example` — instead of a hand-built binary:

- A scratch copy of `.env.example` is generated and used both for Compose
  interpolation (`--env-file`) and for the container (`AGENTHUB_ENV_FILE`). The
  deployment's own `.env` is never read or written, and the scratch file is
  deleted afterwards.
- The project is isolated from a `make up` stack that may already be running:
  own project name, container names (`agenthub-e2e-*`), named volumes, image tag
  (`agenthub-server:e2e`) and host ports (3510 HTTP, 5440 Postgres).
- `/healthz` must report the database as `up` and the commit this checkout just
  built before either suite starts.
- Two tokens are generated into the scratch environment, so the A2A peer and MCP
  credential cases run on both sides of the wire. A fixed e2e encryption key is
  appended as well, enabling the direct model API key cases. The stubs bind
  `0.0.0.0` and advertise `host.docker.internal`, which `docker-compose.yml` maps
  to the host gateway.

`.env.example` seeds no demo resources (`AGENTHUB_SEED_DEMO=false`), so this
run also proves that the fixtures create everything they need: the API cases and
the playground / trace journeys register an offline (`mock`) model when the
catalogue holds nothing runnable, and remove it again afterwards.

The container sees the docker gateway, not loopback, and the identity endpoints
only allow ten requests a minute per non-loopback address. Both suites therefore
send `X-Forwarded-For: 127.0.0.1`; the console's deliberately anonymous login
journey keeps that header while dropping the stored credentials. The scratch
compose server sets `AGENTHUB_TRUSTED_PROXIES=172.16.0.0/12,192.168.0.0/16` so
that header is trusted; a directly exposed instance ignores it by default.

| knob | default | purpose |
| --- | --- | --- |
| `E2E_COMPOSE_SCOPE` | `all` | `api`, `ui` or `all` |
| `E2E_COMPOSE_HTTP_PORT` | `3510` | host port mapped to the container's 3500 |
| `E2E_COMPOSE_PG_PORT` | `5440` | host/network port for the bundled Postgres |
| `E2E_COMPOSE_PROJECT` | `agenthub-e2e` | Compose project (names volumes and networks) |
| `E2E_COMPOSE_NO_BUILD` | — | `1` reuses `agenthub-server:e2e` instead of rebuilding |
| `E2E_COMPOSE_KEEP` | — | `1` leaves the stack running after the suites |
| `E2E_COMPOSE_READY_TIMEOUT` | `240` | seconds to wait for `/healthz` |
| `E2E_COMPOSE_PEER_TOKEN` / `…_MCP_TOKEN` | generated | overrides for the two stub credentials |
| `E2E_COMPOSE_ENCRYPTION_KEY` | fixed e2e key | `AGENTHUB_ENCRYPTION_KEY` for the scratch server, enabling direct model API key cases |

Prerequisites are `docker compose` (v2) and bun; the UI journeys additionally
need the pinned Chromium described above. The first run builds the image, so it
needs outbound network and takes a few minutes.

## Continuous integration

`.github/workflows/ci.yml` runs both suites in the `e2e` job (alongside `go`,
`go-restricted` and `web`), so the assembled product is verified on every push:
one Postgres service, `make build` for the console and the binary, then the two
suites against that real instance. Nothing here is mocked and no case is skipped
just because it is CI.

What the job does, in order:

1. `make build` — `web-install` + `vite build` into `backend/static`, then the Go
   binary at `bin/agenthub-server`. The UI journeys drive the real console, so a
   stale/absent bundle would fail as a UI bug rather than a missing build.
2. `bun install` in this directory and `bun x playwright install --with-deps
   chromium` (the pinned revision from `package.json`).
3. `docker pull debian:bookworm-slim` — the sandbox default image. Pre-pulling
   keeps the first lease from spending its budget on a pull and failing on a
   timeout instead of on a defect.
4. `make e2e-coverage` **before** the server starts: the static guard needs no
   service and is the cheapest signal. This is the regression the job exists for —
   a route added to `docs/` without a case fails here.
5. Start the server in the background and poll `GET /healthz` for up to 60s
   (dumping `server.log` on failure) instead of sleeping a fixed interval.
6. `make e2e-api`, then `make e2e-ui`.
7. Always stop the server; on failure print `server.log` and upload
   `e2e/reports/`, `e2e/playwright-report/` and `server.log` as the
   `e2e-reports` artifact (7-day retention).

The job's environment is the contract the suites expect:

| variable | value | why |
| --- | --- | --- |
| `DATABASE_URL` | the service's `postgres://agenthub:…@localhost:5432/agenthub` | the binary migrates on start |
| `AGENTHUB_HTTP_PORT` / `BASE_URL` | `3500` / `http://127.0.0.1:3500` | one fixed port for both suites |
| `AGENTHUB_STATIC_DIR` | `./backend/static` | serves the console `make build` produced |
| `AGENTHUB_SEED_DEMO` | `true` | demo fixtures are preferred but no longer required |
| `AGENTHUB_BOOTSTRAP_ADMIN_EMAIL` / `…_PASSWORD` | the `e2e.config.js` defaults | owner-equivalent identity; the suites read the same names |
| `AGENTHUB_FILES_STORE` / `AGENTHUB_FILES_DIR` | `local` / `./.e2e-files` | without a files backend the five `/api/files*` routes answer `files_disabled` and never get tested |
| `AGENTHUB_ENCRYPTION_KEY` | fixed e2e key | enables saving/rotating/clearing console-entered model API keys instead of skipping at `503 credential_encryption_unavailable` |
| `AGENTHUB_E2E_STRICT_COVERAGE` | `1` | a documented route without a case fails the job |
| `AGENTHUB_E2E_SANDBOX_EXEC` | `1` | the runner has Docker, so the execution case runs for real |
| `AGENTHUB_E2E_LANG` | `en` | freezes console copy for the UI selectors |

## Identity and environment

| variable | default | purpose |
| --- | --- | --- |
| `BASE_URL` | `http://127.0.0.1:$AGENTHUB_HTTP_PORT` (port 3500) | target instance |
| `AGENTHUB_HTTP_PORT` | `3500` | used when `BASE_URL` is unset |
| `AGENTHUB_TEST_EMAIL` | `admin@example.com` | login |
| `AGENTHUB_TEST_PASSWORD` | `agenthub-admin-pass` | login |
| `AGENTHUB_SESSION_TOKEN` | — | pass an existing session straight through (no login) |
| `AGENTHUB_API_KEY` | — | bearer `ahk_…` instead of a session (no login) |
| `MAX_TIME` | `20` | per-request timeout, seconds |
| `READY_TIMEOUT` | `30` | `/healthz` readiness wait, seconds |
| `AGENTHUB_E2E_LANG` | `en` | fixed console language for UI selectors |
| `AGENTHUB_E2E_STRICT_COVERAGE` | `1` | fail the run when a documented route has no case |
| `AGENTHUB_E2E_FORWARDED_FOR` | — | `X-Forwarded-For` value for every request; set to `127.0.0.1` when the server runs behind Docker port forwarding **and** that gateway is listed in the server's `AGENTHUB_TRUSTED_PROXIES` |
| `AGENTHUB_E2E_PEER_BIND_HOST` | `127.0.0.1` | interface the A2A peer stub listens on; set to `0.0.0.0` when the server runs in Docker |
| `AGENTHUB_E2E_PEER_ADVERTISE_HOST` | bind host | host name put in the peer's Agent Card; set to `host.docker.internal` when the server runs in Docker |
| `AGENTHUB_E2E_PEER_TOKEN` | — | makes the loopback peer require `Authorization: Bearer <token>`; set it on **the server too**, because the server reads it through a resource's `credential_env`. CI sets it, so the credential path runs there |
| `AGENTHUB_E2E_MCP_BIND_HOST` | `127.0.0.1` | interface the MCP stub listens on; set to `0.0.0.0` when the server runs in Docker |
| `AGENTHUB_E2E_MCP_ADVERTISE_HOST` | bind host | host name put in the resource's `kind_config.mcp.url`; set to `host.docker.internal` when the server runs in Docker |
| `AGENTHUB_E2E_MCP_TOKEN` | — | makes the MCP stub require `Authorization: Bearer <token>`; set it on **the server too**, because a resource names it in `credential_env` |
| `AGENTHUB_E2E_MCP_EGRESS_ALLOW` | advertise host | extra hosts/CIDRs appended to the MCP resource's `egress_allowlist` |
| `AGENTHUB_E2E_MODEL_BIND_HOST` | `127.0.0.1` | interface the model gateway stub listens on; set to `0.0.0.0` when the server runs in Docker |
| `AGENTHUB_E2E_MODEL_ADVERTISE_HOST` | bind host | host name put in the model resource's `kind_config.model.endpoint`; set to `host.docker.internal` when the server runs in Docker |
| `AGENTHUB_E2E_REAL_AGENT_CARD_URL` | — | opt-in Agent Card URL of a deployed A2A agent; adds the real-agent cases to the `A2A peer agent` group |
| `AGENTHUB_E2E_REAL_AGENT_CREDENTIAL_ENV` | `AGENT_REAL_A2A_KEY` | env var on the **agenthub server** holding the Bearer credential for that agent |

If login fails, the suite tries self-registration. On an instance that already
has users this only yields `role-viewer` **and leaves that account behind**, so
always supply the correct bootstrap credentials explicitly instead of relying
on the fallback. A preflight check stops the run with **exit code 2** and one
actionable message instead of dozens of 403 failures. Exit codes: `0` all
green, `1` at least one FAIL (or coverage guard failed / cleanup warning), `2`
preflight failed (service unreachable or read-only identity).

With `AGENTHUB_API_KEY` or `AGENTHUB_SESSION_TOKEN` set, the auth cases still
exercise `POST /api/auth/login`, but the client deliberately does **not** absorb
that response's `Set-Cookie`: only a login-driven run owns a session cookie.
Absorbing it would silently replace the supplied, owner-equivalent credential
with a viewer session for every later request and turn all writes into 403.

## Opt-in switches

Anything that needs a third party, rewinds the database, dials an external URL
or executes real code is **SKIP by default**. Set the switch to `1`/`true` to
run it; the case prepares its own data and cleans up in `finally`.

| switch | what it enables | server-side preparation |
| --- | --- | --- |
| `AGENTHUB_E2E_SESSION_LOGOUT` | a real logout, then a fresh login to restore the session | none |
| `AGENTHUB_E2E_OAUTH` | a real OAuth start redirect | a configured OAuth provider |
| `AGENTHUB_E2E_BACKUP_RESTORE` / `AGENTHUB_TEST_BACKUP_RESTORE` | a real checkpoint restore | backups enabled + a backup directory |
| `AGENTHUB_E2E_S3` | asserts files are served from S3 | S3 credentials |
| `AGENTHUB_E2E_WEBHOOK` | a signed channel webhook | `AGENTHUB_E2E_SIGNING_KEY` set in the **server** environment to the same value as here |
| `AGENTHUB_E2E_DELIVERY` | a real outbound channel delivery | a reachable `target_url` |
| `AGENTHUB_E2E_PUSH_CALLBACK` | registers a real push callback | an HTTPS receiver in `AGENTHUB_E2E_PUSH_URL` |
| `AGENTHUB_E2E_SANDBOX_EXEC` | runs a real command in a live sandbox lease | a container runtime |

## The A2A peer stub

`lib/peer-stub.js` starts a real A2A server on `127.0.0.1:0` inside the suite, and
the `A2A peer agent` group registers a temporary `agent` resource whose
`kind_config.agent.card_url` points at it. That is the only way the outgoing half
is observable at all: the seeded `demo-agent` has no card, so it answers from the
in-process mock and nothing about a card fetch, a peer-assigned `contextId` or a
remote park can be asserted.

It needs no opt-in switch — the rule for switches is *third party, real
filesystem restore, real outbound delivery, real execution*, and none of those
apply: the peer is a loopback socket, it holds no credential, and its resource is
deleted in the same run. Prompts script what the peer does:

| prompt | the peer |
| --- | --- |
| `"ask: ..."` | parks the task in `input-required` and asks a question |
| `"ask: decision ..."` | parks and refuses a free-text answer (`-32602`), so the client must retry with `metadata.decision` |
| `"ask: lost ..."` | parks and then loses the task (`-32001`), so the client must re-run the turn |
| anything else | completes at once with an artifact |

Every JSON-RPC call is recorded, so a case asserts what the client actually sent
(the `contextId`, `metadata.answer`, `metadata.decision`, the peer task id) and
what it never sent (a call outside the resource's `egress_allowlist`).

Two consequences worth knowing:

- `tasks/resume` uses the adapter's production poll interval (`peerPollInterval`,
  one second), so the two resume cases take about a second each. The stub answers
  `working` first and completes on the following `tasks/get` — answering
  `completed` straight away would leave the follow-up path untested.
- The stub's port is ephemeral, so a case that asserts "the peer was never
  called" compares a call counter, never a port or a URL.

The group also pins the four ways a peer is unusable — refused connection
(`resource_unreachable`), a card that is not JSON (`model_provider_malformed`), a card
that is a 404 (`resource_not_found`), and an endpoint outside the allowlist
(`sandbox_policy_denied`) — because the worst outcome here is a task reporting
`completed` for an agent nobody deployed.

## The MCP stub

`lib/mcp-stub.js` starts a Streamable HTTP MCP server inside the suite and the
`MCP tools` group registers a temporary `mcp` resource whose
`kind_config.mcp.url` points at it. The seeded `demo-mcp` record has no endpoint
the connector can reach (its calls become the in-process mock), so this stub is
the only way to observe the wire: which tool name left the process, whether the
caller's arguments arrived unchanged, and whether a credential was attached.

It needs no opt-in switch, for the same reason as the peer stub: it is a
loopback socket, holds only the generated test token, and its resource is
deleted in the same run. The cases cover:

| case | what it proves |
| --- | --- |
| `GET /api/resources/{id}/mcp/tools` | the server's own `tools` are returned with their `inputSchema`, `tools/list` carried the Bearer credential when one was configured, and listing never calls a tool |
| `message/send` with `metadata.mcpTool` / `metadata.mcpArgs` | the named tool and its arguments reach the server, and the `mcp.call` artifact names the same tool |
| `metadata.mcpTool` outside `tool_allowlist` | the call is refused with `sandbox_policy_denied` and the server is never asked |
| a record whose `credential_env` is unset | the stub's 401 surfaces as `resource_unreachable`, never as an empty tool list |
| an SSE `data:` line over 64 KiB (within the 2 MiB budget) | the decoder's fixed line buffer reassembles it instead of failing the listing |
| a reply larger than the 2 MiB frame budget | the listing answers 500 `resource_unreachable` instead of truncating the JSON |

The last two cases are gated: an instance without the sandbox module answers MCP
invocations from its deterministic mock, so the suite reports SKIP for them
instead of comparing the caller's tool with the mock's choice. The tools
endpoint itself works in either shape.

Set `AGENTHUB_E2E_MCP_BIND_HOST=0.0.0.0` and
`AGENTHUB_E2E_MCP_ADVERTISE_HOST=host.docker.internal` when agenthub runs in a
container (the MCP client refuses unlisted private addresses, so the resource
also needs that host in `egress_allowlist`; the cases add the advertised host
automatically). `make e2e-compose` does all of this for you.

## The model gateway stub

`lib/model-stub.js` starts a local OpenAI-compatible chat-completions endpoint.
The `model reasoning` API group and the playground UI journey register a
temporary `openai_compatible` model pointed at it. The stub answers both
non-streamed and SSE calls with `reasoning_content` (and `reasoning`) next to
`content`, so the cases prove that only the visible reply reaches the task
history, the streamed artifact frames and the console card — the chain of
thought never leaks into either path.

Like the other stubs it needs no opt-in switch: it binds `127.0.0.1` and the
temporary resource is removed in the same run. Set
`AGENTHUB_E2E_MODEL_BIND_HOST=0.0.0.0` and
`AGENTHUB_E2E_MODEL_ADVERTISE_HOST=host.docker.internal` when agenthub runs in a
container; `make e2e-compose` sets both for you.

## SKIP semantics

A case is SKIPped, not failed, when a module is not wired up on the target
instance (`feature_unavailable`, `files_disabled`, `speech_disabled`,
`channel_disabled`, `skill_distill_disabled`, `backups_disabled`,
sandbox/router disabled), when a prerequisite object was not produced by an
earlier case (every dependent case reads it through `requireState()`), when demo
resources are absent, when an SSE stream stays quiet until its read budget
expires, or when its opt-in switch is off. Each SKIP line carries the reason.
This follows `requirements.md` §8: a missing capability is reported, never
faked.

When the case that would have produced a state key skips, its reason is carried
forward: the dependent SKIP line ends with that reason in parentheses, for
example `channelId unavailable: no channelId was produced by an earlier case
(channels are disabled: AGENTHUB_CHANNELS_ENABLED=false)`. A derived SKIP
therefore never hides the module-level reason printed above it. The runner
clears the remembered reason once the key is produced or the producing case
fails, so a stale reason cannot leak into a later group.

A sandbox-backed kind that answers `resource_unreachable` with
`data.code=sandbox_unsupported` / `sandbox_disabled` / `sandbox_node_offline` is
the host saying "no container runtime", not the product failing. The per-kind
send case skips that kind and names it in the reason; any other error still
fails the case. When every seeded kind needed a sandbox the whole case is SKIP,
so a developer machine without Docker stays green while a regression in the
same kind still turns red.

## Cleanup

Every created object carries a timestamped `e2e-*` id and is pushed onto a LIFO
cleanup stack. The runner drains it in a `finally` block (also on failure or
preflight abort); deletes are idempotent, so a `404` counts as already clean.
UI journeys delete their objects through the same session in `finally`.
Cleanup warnings appear in the report and make the run exit non-zero.

## Reports

- `e2e/reports/api.json` and `e2e/reports/api.md` — per-group PASS/FAIL/SKIP,
  skip reasons, timings, summary, switch states and cleanup warnings.
- `e2e/playwright-report/` — HTML report for the UI journeys.

All output passes through a redactor: passwords, session cookies, bearer tokens,
API keys, signing secrets and PII are replaced, and failure bodies are
truncated to 512 bytes. The console prints a single `N passed, N failed, N
skipped` summary line.

## Endpoint coverage guard

`lib/coverage.js` parses the generated endpoint tables under `docs/` read-only
and diffs them against the `route` field of every declared case. A newly
documented endpoint without a case — or a case pointing at an undocumented
route — fails the run. `make e2e-coverage` runs only this guard, so it works
without a service. It mirrors the Go-side `tests/docs_endpoints_test.go`
(handlers ↔ docs) without modifying either.

## Adding a case

Cases are plain objects; add one to the relevant file in `api/cases/` (or create
a new file and add it to `api/cases/index.js`):

```js
const c = (id, route, run, extra = {}) => ({ id, group: 'my group', route, ...extra, run })

export default [
  c('my endpoint answers 200', 'GET /api/example/{id}', async (ctx) => {
    const res = await ctx.api('GET', '/api/example/1')
    expectAvailable(res, 'example')
    expectStatus(res, 200, 'example')
  }, { enabled: (ctx) => ctx.config.optin.mySwitch ? true : 'needs my switch' }),
]
```

`ctx` exposes `api` / `anon` / `key` / `cookie` / `rpc` / `stream` request
helpers, shared `state`, `cleanup(label, fn)`, `config` and `reporter`. Use
`route: null` for cases that do not map to a documented endpoint (for example
the console bundle). Cases within a group run in declared order and share
state; a failing case does not abort the rest.

## Layout

```
e2e/
  e2e.config.js          environment, credentials, switches, redacted view
  playwright.config.js   isolated Playwright config (only ui/journeys/*.spec.js)
  lib/                   client, auth, assertions, runner, cleanup, report, coverage
                         peer-stub.js: a loopback A2A agent the peer cases drive
                         mcp-stub.js: a loopback MCP server the MCP cases drive
                         model-stub.js: a loopback OpenAI-compatible reasoning gateway
  api/index.js           suite entry: guard -> ready -> identity -> cases -> cleanup -> report
  api/fixtures.js        payload builders, demo/self-created resources, FormData helper
  api/cases/*.js         declarative case table (00 .. 99, ordered by dependency)
  ui/helpers.js          real DOM selectors, language freeze, confirm handling
  ui/global-setup.js     one shared login -> .auth/state.json
  ui/journeys/*.spec.js  nine Playwright journeys
```

## Troubleshooting

| symptom | cause / fix |
| --- | --- |
| exit 2, "service never answered" | start the instance; check `BASE_URL` and `READY_TIMEOUT` |
| exit 2, "read-only" | use the bootstrap administrator or an owner-scope API key; self-registration only grants `role-viewer` on a populated instance |
| many 401s | the session was invalidated; provide `AGENTHUB_API_KEY` instead |
| resource writes answer `404 not_found` | an all-scopes API key is not the owner: `resource_grants` are checked after scopes. The preflight now proves a created record can be written back and exits 2 with a hint; check `resource_grants` for the creator or use the bootstrap owner session |
| `create a computer card` times out | the sandbox default image is not local yet; `docker pull debian:bookworm-slim`, or set `AGENTHUB_SANDBOX_ENABLED=false` (the sandbox group then SKIPs) |
| `the audit chain is broken at <first event id>` | older builds hashed nanosecond timestamps and could not verify a trail whose oldest rows had been pruned. Upgrade and restart: verify now seeds from the anchor recorded by retention, or from the head's own `prev_hash`. No data reset is needed |
| `the hash chain verifies` fails with `the audit chain is broken at <event id>` on a long-lived database | the trail holds rows whose `metadata` is a JSON array: an older build, or an old test run that wrote into the deployed schema, left them without `prev_hash`/`hash`. Verify answers `200` with `ok: false` and the first broken row instead of the `500 internal_error` earlier releases returned — that verdict is the honest one, since nothing chained those rows. A fresh instance verifies clean. Treat it as data: rebuild a development database, or plan a cleanup on a deployed one. Nothing is recomputed, because `metadata` is part of the digest |
| many SKIPs | optional modules are off; that is expected unless you need those features |
| coverage guard fails | a new route was added to `docs/docs.md`; declare a case for it |
| Windows | use `bun run api` / `bun x playwright test`; `scripts/test-api.sh` requires a POSIX shell |
