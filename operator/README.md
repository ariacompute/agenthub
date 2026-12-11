# agenthub-operator

A Kubernetes **operator** (controller-runtime) that deploys and manages
[agenthub](https://github.com/agenthub/agenthub) from a declarative custom
resource. It follows the same shape as
[rustfs/operator](https://github.com/rustfs/operator): the chart installs the
operator controller **and** the `AgentHub` CRD, then you create an `AgentHub`
custom resource and the controller reconciles it into a running
agenthub-server Deployment/Service/ConfigMap/Secret/ServiceAccount/Role set.

agenthub itself is unchanged — its `/healthz` probe and `AGENTHUB_*`
environment-driven configuration (see `internal/config/config.go`) are exactly
what the operator feeds it.

## Architecture

```
helm install  ──►  operator Deployment (+ CRD via crds/)
kubectl apply  ──►  AgentHub CR  ──►  controller reconciles  ──►
   Deployment / Service / ConfigMap / Secret / SA / Role  ──►  agenthub-server
```

The operator is a **real controller**: it owns the child resources (deleting
an `AgentHub` cascades the workload), and it patches `status` with
`ObservedGeneration`, `ReadyReplicas` and `Available`/`Progressing`
conditions.

## Prerequisites

- Kubernetes **≥ 1.25** and a `kubectl` / `helm` ≥ 3.
- An **external PostgreSQL** (the operator never provisions a database).
- Two container images:
  - `agenthub-operator` — built from `operator/Dockerfile`.
  - `agenthub` — the application image (your existing build, e.g. `docker build -f Dockerfile -t agenthub .`).

## Build & install

```bash
# 1. Build the operator image (static, distroless).
cd operator
make docker-build IMG=agenthub-operator:latest
# push it to your registry, or load it into kind/k3d.

# 2. Install the operator + CRD into a dedicated namespace.
helm install agenthub-operator operator/deploy/agenthub-operator --namespace agenthub-operator --create-namespace

# 3. Create an AgentHub CR (the operator only watches its own namespace).
kubectl apply -f operator/examples/agenthub-sample.yaml -n agenthub-operator

# 4. Watch it come up.
kubectl -n agenthub-operator get agenthub
kubectl -n agenthub-operator get pods,svc,deploy
```

## The `AgentHub` resource

Every field of `spec` maps to an `AGENTHUB_*` environment variable of the
server (defaults mirror `config.go`):

| spec field | env var | notes |
|---|---|---|
| `image` | — | agenthub container image |
| `replicas` | — | default **1** (see multi-replica migrations) |
| `env` | `AGENTHUB_ENV` | `dev` / `staging` / `prod` |
| `httpPort` | `AGENTHUB_HTTP_PORT` | default 3500 |
| `staticDir` | `AGENTHUB_STATIC_DIR` | default `/app/backend/static` |
| `bootstrapAdmin.email` | `AGENTHUB_BOOTSTRAP_ADMIN_EMAIL` | **prod required** |
| `bootstrapAdmin.password` | `AGENTHUB_BOOTSTRAP_ADMIN_PASSWORD` | secret |
| `sessionTTL` | `AGENTHUB_SESSION_TTL` | e.g. `12h` |
| `cookieSecure` | `AGENTHUB_COOKIE_SECURE` | |
| `publicBaseURL` | `AGENTHUB_PUBLIC_BASE_URL` | |
| `database.url` | `DATABASE_URL` | **mandatory** |
| `database.existingSecret` | `DATABASE_URL` | preferred over `url` |
| `encryptionKey` | `AGENTHUB_ENCRYPTION_KEY` | **prod requires ≥32 bytes** |
| `pushSecret` | `AGENTHUB_PUSH_SECRET` | secret |
| `oauth.*` | `AGENTHUB_OAUTH_*` | client IDs / secrets |
| `seedDemo` | `AGENTHUB_SEED_DEMO` | |
| `maxParallel` | `AGENTHUB_MAX_PARALLEL` | |
| `cliTimeout` / `cliAllowlist` | `AGENTHUB_CLI_*` | |
| `maxOutputBytes` / `eventBuffer` | `AGENTHUB_*` | |
| `pushEnabled` / `pushRecordLimit` | `AGENTHUB_PUSH_*` | |
| `modelRouterMode` / `speechMode` | `AGENTHUB_*` | |
| `channelsEnabled` | `AGENTHUB_CHANNELS_ENABLED` | |
| `audioMaxBytes` | `AGENTHUB_AUDIO_MAX_BYTES` | |
| `registrySync.*` | `AGENTHUB_REGISTRY_SYNC_*` | |
| `backup.*` | `AGENTHUB_BACKUP_*` | |
| `rls` | `AGENTHUB_RLS` | `enforce` (default) / `off`; `off` + `env: prod` also needs `rlsAck` |
| `rlsAck` | `AGENTHUB_RLS_ACK` | the second signature on turning the policies off |
| `migrateDatabaseURL` | `AGENTHUB_MIGRATE_DATABASE_URL` | DDL role; secret (`existingSecret` preferred) |
| `agentTimeout` | `AGENTHUB_AGENT_TIMEOUT` | |
| `a2aLegacyMethods` | `AGENTHUB_A2A_LEGACY_METHODS` | |
| `audit.enabled` / `audit.retention` | `AGENTHUB_AUDIT_ENABLED` / `_RETENTION` | the API trail |
| `audit.queue` / `audit.batch` | `AGENTHUB_AUDIT_QUEUE` / `_BATCH` | |
| `sandbox.enabled` / `sandbox.provider` | `AGENTHUB_SANDBOX_ENABLED` / `_PROVIDER` | execution is **off** unless enabled |
| `sandbox.defaultImage` | `AGENTHUB_SANDBOX_DEFAULT_IMAGE` | |
| `sandbox.idleTTL` / `maxTTL` / `sweepInterval` | `AGENTHUB_SANDBOX_*` | Go durations |
| `sandbox.maxPerOwner` / `maxTotal` | `AGENTHUB_SANDBOX_MAX_*` | must fit `router.maxTickets` |
| `sandbox.egressAllowlist` | `AGENTHUB_SANDBOX_EGRESS_ALLOWLIST` | recorded, **not enforced** (no provider filters hosts) |
| `sandbox.dockerHost` / `sandbox.socketHostPath` | `AGENTHUB_SANDBOX_DOCKER_HOST` + hostPath | a container provider needs one of them; the socket is mounted into the Pod |
| `sandbox.binDir` / `sandbox.socketGID` | `AGENTHUB_SANDBOX_BIN_DIR` + hostPath / supplemental group | the image ships no docker CLI; `socketGID` is the socket's owning group on the host |
| `router.enabled` / `router.interval` | `AGENTHUB_ROUTER_*` | |
| `router.maxTickets` | `AGENTHUB_ROUTER_MAX_TICKETS` | |
| `router.assessMode` / `assessResource` / `resource` | `AGENTHUB_ROUTER_*` | |
| `persistence.enabled` | — | mounts a PVC at `/var/lib/agenthub/backups` and sets `AGENTHUB_BACKUP_DIR` |

Non-secret values land in a ConfigMap; inline secret values (database DSN,
bootstrap password, encryption/push keys, OAuth secrets) land in a
controller-managed Secret. Any field backed by `existingSecret` is injected
straight from your pre-created Secret via `secretKeyRef` and is **never**
copied into the managed Secret.

## Constraints you must honour

### Sandbox on Kubernetes is opt-in and needs the host
`spec.sandbox.enabled: true` with a container provider (`docker`, `podman`,
`gvisor`, `kata`, or the default) makes the Pod talk to a Docker daemon. The
agenthub image ships no docker CLI and the Pod has no socket unless the CR says
so, therefore the controller **refuses** such a CR with
`reason=SandboxSocketUnset` until one of these is set:

- `spec.sandbox.socketHostPath` — the host socket path (mounted read-write), or
- `spec.sandbox.dockerHost` — a socket-proxy endpoint (`tcp://…` or `unix://…`).

A Docker-backed Pod also needs the binary: set `spec.sandbox.binDir` to a host
directory containing `docker` (mounted read-only and passed as
`AGENTHUB_SANDBOX_BIN_DIR`), or use an image that bundles one. When the socket is
owned by `root:docker`, set `spec.sandbox.socketGID` to that group id so the
non-root process (UID 10001) can open it. Provider `local` / `bwrap` needs none
of this. Managed Kubernetes clusters usually do not expose a Docker socket;
leave the sandbox off there, or run the remote-node provider.

### External PostgreSQL is mandatory
agenthub refuses to start without `DATABASE_URL`. The controller validates this
*before* creating any workload: if neither `spec.database.url` nor
`spec.database.existingSecret` is set, reconciliation stops with
`status.conditions[Available]=False, reason=MissingDatabase`. Always provide a
real database — the operator does not deploy one.

### Production requires two things
With `spec.env: prod` (`config.go` enforces this):
- `spec.bootstrapAdmin.email` must be set, and
- `spec.encryptionKey` must be ≥ 32 bytes (or reference an `existingSecret`).

A prod CR missing either fails fast with `reason=MissingAdminEmail` or
`reason=WeakEncryptionKey` — the Pod is never created, so you get a clear
status condition instead of a silent CrashLoop.

### Multi-replica migrations
agenthub runs its embedded schema migration at startup, and `store.Migrate`
serialises it: the `schema_migrations` bootstrap and every file are taken
under a transaction-scoped advisory lock (`pg_advisory_xact_lock`), with the
ledger re-checked inside the lock. Several Pods starting together therefore
queue up instead of racing on DDL, and `replicas > 1` is safe from the first
boot. A dedicated migration Job is still out of scope — the lock is what
replaces it.

### Namespace scoping
The operator is granted a **namespaced `Role`** (not a `ClusterRole`) limited
to its release namespace, and `WATCH_NAMESPACE` is set to that namespace.
Create your `AgentHub` CR **in the same namespace** as the operator. To watch
multiple namespaces, edit the chart to a `ClusterRole`/`ClusterRoleBinding`
and drop `WATCH_NAMESPACE`.

### Turning row level security off
`spec.rls: enforce` is the default and the only value a `prod` CR may use unless
it also sets `spec.rlsAck: true`. The controller refuses the combination at
reconcile time (`status.conditions[Available]=False, reason=RLSOffNotAcknowledged`)
for the same reason `config.go` refuses it at boot: `AGENTHUB_RLS=off` makes
every per-owner policy a no-op, and a staging value copied into production must
not widen row visibility by accident. An unknown value is refused everywhere
(`reason=InvalidRLSMode`), rather than being handed to a Pod that would exit.

## RBAC: what the operator grants, and what it does not

There are **two unrelated RBAC layers** here, and only the first one is the
operator's to manage. Conflating them is the usual mistake when somebody asks
whether the operator's RBAC "matches the service".

**1. Kubernetes RBAC — the operator's own credentials.** Declared as
`+kubebuilder:rbac` markers on the reconciler and generated into
`config/rbac/role.yaml` (`make manifests`). The Helm chart ships the equivalent
namespaced `Role` in `deploy/agenthub-operator/templates/role.yaml`. The two must
grant the same verbs for the same objects, because they are two ways to install
one controller:

| object | verbs | why |
|---|---|---|
| `agenthubs` + `/status` + `/finalizers` | get, list, watch, create, update, patch, delete | the CR itself |
| `deployments` (apps) | get, list, watch, create, update, patch, delete | the workload |
| `services`, `configmaps`, `secrets`, `serviceaccounts` | same | the children |
| `persistentvolumeclaims` | same | **only when persistence is enabled** — `buildPVC` creates one per CR |
| `roles`, `rolebindings` (rbac) | same | the minimal per-app `Role` |
| `leases` (coordination) | same | leader election |
| `events` (core **and** `events.k8s.io`) | create, patch | the recorder writes `core/v1` events; `events.k8s.io` is its newer sibling and both are granted so it works under either |

The generated `ClusterRole` used to be missing `persistentvolumeclaims` and core
`events` while the chart's `Role` had both, so an install from `config/rbac`
failed to create the backup PVC (403) and the recorder could not publish. Both
are fixed and the two manifests now agree; `controller-gen` merges the two
`events` groups into one rule, which is equivalent.

**2. agenthub application RBAC — the service's own authorisation.** The
`permissions` / `roles` / `grants` tables, the fourteen permission codes
(`tasks:read`, `resources:write`, `audit:read`, …) and group membership. This is
**not** expressible in a CR, and the operator deliberately does not try:

- the vocabulary lives in `internal/authz` and is versioned with the server, not
  with the CRD; a CRD enum here would have to be released in lockstep with every
  permission the service ever adds;
- a grant is a per-user row, not desired state — a controller reconciling them
  would fight the console, and would need a `users` CRD to attach them to;
- the only identity the operator creates is the bootstrap administrator, which
  the service marks as the owner (`IsOwner`) exactly as it does when
  `AGENTHUB_BOOTSTRAP_ADMIN_*` is set out of band.

Application-layer RBAC therefore belongs in the console, and only there; the
CR has no user-permission fields and never will.

## Local cluster walkthrough (kind / k3d)

This section runs the whole stack on a local cluster — including PostgreSQL
**inside** the cluster. The operator does not manage a database, but "external"
only means "not reconciled by the operator"; a Postgres workload in the same
namespace works fine and is reachable via in-cluster DNS.

### 1. Create the cluster

```bash
# kind
kind create cluster --name agenthub
# or k3d
k3d cluster create agenthub --wait
```

### 2. Build and load the images

The operator and agenthub images must be present in the cluster. Build them on
the local Docker daemon and import them:

```bash
# from the agenthub repo root
docker build -f Dockerfile -t agenthub:latest .
# from operator/
make -C operator docker-build IMG=agenthub-operator:latest

# kind: import from the local daemon
kind load docker-image agenthub:latest agenthub-operator:latest --name agenthub
# k3d: import from the local daemon
k3d image import agenthub:latest agenthub-operator:latest -n agenthub
```

> The image tags here must match what `helm install` expects. The chart default
> is `agenthub-operator:latest` (see `values.yaml`), and the sample CR
> (`examples/agenthub-sample.yaml`) uses `agenthub:latest`. If you build a
> different tag, override it with `--set operator.image.tag=<tag>` at install
> time and set `spec.image.tag` on the `AgentHub` CR accordingly — otherwise the
> operator/agenthub pods stay in `ImagePullBackOff`.

If you push the images to a registry instead, set `image.repository`/`tag` in
the chart `values.yaml` (or the `AgentHub` spec) accordingly.

### 3. Start PostgreSQL inside the cluster

Apply the Postgres manifest shipped at `examples/postgres.yaml` — a Namespace
plus Deployment + Service in the operator namespace. The full resource
definitions live in that file:

```bash
kubectl apply -f operator/examples/postgres.yaml
kubectl -n agenthub-operator wait --for=condition=Ready pod -l app=postgres --timeout=120s
```

The in-cluster DSN is then
`postgres://agenthub:agenthub@postgres.agenthub-operator.svc.cluster.local:5432/agenthub`
(service DNS `<name>.<namespace>.svc.cluster.local`). Match the host/user/db/password
to whatever you set in the manifest.

> For a more production-like Postgres use the Bitnami chart —
> `helm install pg oci://registry-1.docker.io/bitnamicharts/postgresql -n agenthub-operator`
> — and read its generated password from the released Secret instead of
> hard-coding it.

### 4. Install the operator and create the `AgentHub`

```bash
helm install agenthub-operator operator/deploy/agenthub-operator --namespace agenthub-operator --create-namespace

kubectl -n agenthub-operator apply -f operator/examples/agenthub-sample.yaml
```

The sample file `operator/examples/agenthub-sample.yaml` ships with the
`database.url` pointing at an in-cluster Postgres
(`postgres://agenthub:changeme@postgres:5432/agenthub?sslmode=disable`).
Edit it to match the DSN from
[step 3](#3-start-postgresql-inside-the-cluster) if your Postgres differs
(e.g. `postgres://agenthub:agenthub@postgres.agenthub-operator.svc.cluster.local:5432/agenthub`).

If you would rather not put the DSN inline, pre-create a Secret and reference
it instead of `spec.database.url`:

```bash
kubectl -n agenthub-operator create secret generic agenthub-db \
  --from-literal=DATABASE_URL='postgres://agenthub:agenthub@postgres.agenthub-operator.svc.cluster.local:5432/agenthub'
# then set spec.database.existingSecret: agenthub-db (optionally
# spec.database.secretKey: DATABASE_URL) and omit spec.database.url.
```

### 5. Verify

```bash
kubectl -n agenthub-operator get agenthub
kubectl -n agenthub-operator get pods,svc,deploy
kubectl -n agenthub-operator port-forward svc/agenthub 8080:3500 &
curl -s localhost:8080/healthz
```

`status.conditions[Available]=True` with `readyReplicas: 1` means the operator
reconciled successfully. Once the database is migrated you may scale up with
`kubectl -n agenthub-operator scale agenthub agenthub --replicas=3` (or edit the
CR's `spec.replicas`) — see [Multi-replica migrations](#multi-replica-migrations).

### Cleanup

```bash
kind delete cluster --name agenthub  # or: k3d cluster delete agenthub
```

## Status & observability

```bash
kubectl -n agenthub-operator get agenthub agenthub -o yaml
```

`status.conditions` carries `Available` and `Progressing`;
`status.readyReplicas` reflects the Deployment. The operator itself exposes
`/healthz` and `/readyz` on `:8081` and Prometheus metrics on `:8080`.

## Layout

```
operator/
  api/v1alpha1/        AgentHub CRD Go types + generated deepcopy
  internal/controller/ AgentHubReconciler (tests included)
  cmd/agenthub-operator/main.go  manager entrypoint
  config/crd, config/rbac        generated CRD + operator RBAC
  deploy/agenthub-operator/      Helm chart (operator + CRD install)
  examples/agenthub-sample.yaml  sample AgentHub CR
  Dockerfile, Makefile           build + codegen
```

`operator/` is an **independent Go module** (`github.com/agenthub/operator`)
with its own `go.mod`; the parent agenthub module and its zero-extra-dependency
`go.mod` are untouched.

## Regenerate manifests

```bash
cd operator && make manifests
```

On first use `make manifests` installs the pinned `./bin/controller-gen`
(`v0.19.0`, matching the `controller-gen.kubebuilder.io/version` annotation in
the CRD) via `go install`; `go.mod` / `go.sum` are untouched and `operator/bin/`
is ignored by Git. Override with `CONTROLLER_TOOLS_VERSION=<version> make manifests`
only when deliberately migrating the generated manifests to a newer generator.
