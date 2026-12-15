#!/usr/bin/env bash
# e2e-compose.sh — deploy agenthub the way a standalone operator does (docker
# compose, environment taken from .env.example) and run the user-facing suites
# against that container.
#
# It is deliberately not "make up": the deployment in .env.example is what this
# script proves, so it starts its own project instead of reusing a stack the
# developer already runs.
#
#   ./scripts/e2e-compose.sh                    # build, wait, API + UI, tear down
#   E2E_COMPOSE_SCOPE=api ./scripts/e2e-compose.sh
#   E2E_COMPOSE_NO_BUILD=1 ./scripts/e2e-compose.sh   # reuse agenthub-server:e2e
#   E2E_COMPOSE_KEEP=1 ./scripts/e2e-compose.sh       # leave the stack running
#
# Isolation, so this can run next to a normal `make up`:
#   • project name agenthub-e2e  → own networks and named volumes
#   • container names            → agenthub-e2e-* (e2e/compose/e2e.overrides.yml)
#   • image tag                  → agenthub-server:e2e, never the local build
#   • host ports                 → 3510 HTTP / 5440 Postgres (E2E_COMPOSE_* below)
#   • env                        → a scratch copy of .env.example, passed to both
#                                  Compose interpolation (--env-file) and the
#                                  container (AGENTHUB_ENV_FILE). The deployment's
#                                  own .env is never read or written.
#
# The loopback stubs in e2e/lib (A2A peer, MCP, model gateway) listen on 0.0.0.0 and
# advertise host.docker.internal, which docker-compose.yml maps to the host
# gateway, so the container can reach them without a published port.
set -euo pipefail

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"

# The manual endpoint's 200 case writes a SKILL.md under this host directory;
# the e2e override bind-mounts it into the server at AGENTHUB_E2E_SKILL_ROOT.
# Create it before `up` so the bind mount is owned by the invoking user, not
# created as root by Docker on first use.
export AGENTHUB_E2E_SKILLS_HOST_DIR="${AGENTHUB_E2E_SKILLS_HOST_DIR:-$root/e2e/.skills}"
mkdir -p "$AGENTHUB_E2E_SKILLS_HOST_DIR"

scope=${E2E_COMPOSE_SCOPE:-all}
http_port=${E2E_COMPOSE_HTTP_PORT:-3510}
pg_port=${E2E_COMPOSE_PG_PORT:-5440}
project=${E2E_COMPOSE_PROJECT:-agenthub-e2e}
ready_timeout=${E2E_COMPOSE_READY_TIMEOUT:-240}
base_url="http://127.0.0.1:${http_port}"

die() { echo "e2e-compose: $*" >&2; exit 2; }

case "$scope" in
  api|ui|all) ;;
  *) die "E2E_COMPOSE_SCOPE must be api, ui or all (got '$scope')" ;;
esac

command -v docker >/dev/null 2>&1 || die "docker is required"
command -v bun >/dev/null 2>&1 || die "bun >= 1.4.4 is required (see e2e/README.md)"
docker compose version >/dev/null 2>&1 || die "docker compose (v2) is required"
[[ -f .env.example ]] || die ".env.example is missing"
[[ -f e2e/compose/e2e.overrides.yml ]] || die "e2e/compose/e2e.overrides.yml is missing"

# The sample file is the input, never the deployment's own .env: a scratch copy
# carries the scenario's port and the two stub tokens. DATABASE_URL is dropped so
# Compose derives one that points at the moved Postgres port (.env.example pins
# 5434, which is the in-network default this scenario moves to 5440).
scratch_env=$(mktemp "${TMPDIR:-/tmp}/agenthub-e2e-env.XXXXXX")
cp .env.example "$scratch_env"
sed -i.bak '/^DATABASE_URL=/d' "$scratch_env" && rm -f "${scratch_env}.bak"
if grep -q '^POSTGRES_PORT=' "$scratch_env"; then
  sed -i.bak "s|^POSTGRES_PORT=.*|POSTGRES_PORT=${pg_port}|" "$scratch_env" && rm -f "${scratch_env}.bak"
else
  printf '\nPOSTGRES_PORT=%s\n' "$pg_port" >> "$scratch_env"
fi
if grep -q '^AGENTHUB_HTTP_PORT=' "$scratch_env"; then
  sed -i.bak "s|^AGENTHUB_HTTP_PORT=.*|AGENTHUB_HTTP_PORT=${http_port}|" "$scratch_env" && rm -f "${scratch_env}.bak"
fi

# Both stubs need a token on the server side too: the resource names the
# variable in credential_env, so overriding this value from the outside breaks
# the credential cases by design.
peer_token=${E2E_COMPOSE_PEER_TOKEN:-e2e-peer-token}
mcp_token=${E2E_COMPOSE_MCP_TOKEN:-e2e-mcp-token}
encryption_key=${E2E_COMPOSE_ENCRYPTION_KEY:-e2e-test-encryption-key-at-least-32-bytes}
{
  printf '\n# --- appended by scripts/e2e-compose.sh ---\n'
  printf 'AGENTHUB_E2E_PEER_TOKEN=%s\n' "$peer_token"
  printf 'AGENTHUB_E2E_MCP_TOKEN=%s\n' "$mcp_token"
  printf 'AGENTHUB_ENCRYPTION_KEY=%s\n' "$encryption_key"
  # The suites reach the container through Docker port forwarding and send
  # X-Forwarded-For: 127.0.0.1 for the loopback exemption; trust the bridge
  # gateway so that header is accepted in this scratch deployment only.
  printf 'AGENTHUB_TRUSTED_PROXIES=%s\n' "172.16.0.0/12,192.168.0.0/16"
} >> "$scratch_env"

admin_email=$(sed -n 's/^AGENTHUB_BOOTSTRAP_ADMIN_EMAIL=//p' .env.example | tail -n1)
admin_password=$(sed -n 's/^AGENTHUB_BOOTSTRAP_ADMIN_PASSWORD=//p' .env.example | tail -n1)
admin_email=${admin_email:-admin@example.com}
admin_password=${admin_password:-change-me-please}

# The agenthub container mounts the host socket for the docker sandbox provider;
# the supplementary group must match the socket's owner or the provider reports
# unavailable (the suite then skips its opt-in execution case).
if [[ -S /var/run/docker.sock && -z "${DOCKER_GID:-}" ]]; then
  DOCKER_GID=$(stat -c '%g' /var/run/docker.sock 2>/dev/null || true)
fi
export DOCKER_GID="${DOCKER_GID:-}"

# Build stamping, so /healthz reports the tree this scenario deployed instead of
# the Dockerfile's dev/unknown fallback. DIRTY is honest: a local run usually is.
VERSION=$(git describe --tags --abbrev=0 --always 2>/dev/null || echo dev)
COMMIT=$(git rev-parse --short=7 HEAD 2>/dev/null || echo unknown)
DISTANCE=$(git rev-list --count "$(git describe --tags --abbrev=0 2>/dev/null || echo HEAD)..HEAD" 2>/dev/null || echo 0)
DIRTY=$([[ -n "$(git status --porcelain 2>/dev/null)" ]] && echo true || echo false)
export VERSION COMMIT DISTANCE DIRTY

export AGENTHUB_ENV_FILE="$scratch_env"
export AGENTHUB_HTTP_PORT="$http_port"
export POSTGRES_PORT="$pg_port"

# The readiness probe and the suites only talk to loopback, and a developer shell
# with HTTP_PROXY set would route that through the proxy (the proxy answers 502,
# which looks like a broken deployment). Keep the proxy — opt-in cases may use it
# — but exempt the targets this script owns. host.docker.internal is exempted on
# the host side so a containerised checker can reach the loopback stubs.
NO_PROXY="127.0.0.1,localhost,host.docker.internal${NO_PROXY:+,$NO_PROXY}"
no_proxy="$NO_PROXY"
export NO_PROXY no_proxy

compose=(docker compose -p "$project" --env-file "$scratch_env"
  -f "$root/docker-compose.yml" -f "$root/e2e/compose/e2e.overrides.yml")

cleanup() {
  code=$?
  trap - EXIT INT TERM
  if [[ $code -ne 0 ]]; then
    echo "e2e-compose: stack state at failure" >&2
    "${compose[@]}" ps >&2 || true
    "${compose[@]}" logs --no-color --tail=200 agenthub postgres >&2 || true
  fi
  if [[ "${E2E_COMPOSE_KEEP:-0}" == "1" ]]; then
    echo "e2e-compose: keeping the stack at ${base_url} (project ${project})" >&2
    echo "  stop it with: docker compose -p ${project} -f docker-compose.yml -f e2e/compose/e2e.overrides.yml down -v" >&2
  else
    "${compose[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
  fi
  rm -f "$scratch_env"
  exit "$code"
}
trap cleanup EXIT INT TERM

echo "e2e-compose: building and starting the .env.example deployment (project ${project})"
if [[ "${E2E_COMPOSE_NO_BUILD:-0}" == "1" ]]; then
  "${compose[@]}" up -d --remove-orphans
else
  "${compose[@]}" up -d --build --remove-orphans
fi

ready=false
for _ in $(seq 1 "$ready_timeout"); do
  if bun -e 'const r = await fetch(process.argv[1]); process.exit(r.ok ? 0 : 1)' "${base_url}/healthz" >/dev/null 2>&1; then
    ready=true
    break
  fi
  sleep 1
done
if [[ "$ready" != "true" ]]; then
  echo "e2e-compose: ${base_url}/healthz did not answer within ${ready_timeout}s" >&2
  exit 1
fi

# The container must be the build this checkout just produced, and it must see
# its database; a health check that only proved the listener is up would let a
# half-started stack through to the suites.
bun -e '
const [url, wantCommit] = process.argv.slice(1)
const res = await fetch(url + "/healthz")
const body = await res.json()
if (body.database !== "up") { console.error(`healthz database=${body.database}`); process.exit(1) }
if (wantCommit !== "unknown" && body.commit !== wantCommit) {
  console.error(`healthz commit=${body.commit}, want ${wantCommit}`)
  process.exit(1)
}' "${base_url}" "${COMMIT}" || exit 1
echo "e2e-compose: ${base_url} is healthy (version ${VERSION}, commit ${COMMIT})"

suite_env=(
  env
  "BASE_URL=${base_url}"
  "AGENTHUB_HTTP_PORT=${http_port}"
  "AGENTHUB_TEST_EMAIL=${admin_email}"
  "AGENTHUB_TEST_PASSWORD=${admin_password}"
  "AGENTHUB_E2E_STRICT_COVERAGE=1"
  "AGENTHUB_E2E_LANG=${AGENTHUB_E2E_LANG:-en}"
  # The container sees the host gateway, not loopback; the limiter exempts
  # 127.0.0.1, so tell it the caller is local.
  "AGENTHUB_E2E_FORWARDED_FOR=127.0.0.1"
  # The container sees the bind-mounted SKILL.md fixture here, not at the host
  # path the suite wrote it to.
  "AGENTHUB_E2E_SKILL_ROOT=/var/lib/agenthub/e2e-skills"
  # Both stubs live on the host and advertise the compose host-gateway alias.
  "AGENTHUB_E2E_PEER_BIND_HOST=0.0.0.0"
  "AGENTHUB_E2E_PEER_ADVERTISE_HOST=host.docker.internal"
  "AGENTHUB_E2E_PEER_TOKEN=${peer_token}"
  "AGENTHUB_E2E_MCP_BIND_HOST=0.0.0.0"
  "AGENTHUB_E2E_MCP_ADVERTISE_HOST=host.docker.internal"
  "AGENTHUB_E2E_MCP_TOKEN=${mcp_token}"
  # The local model gateway stub follows the same host-side convention.
  "AGENTHUB_E2E_MODEL_BIND_HOST=0.0.0.0"
  "AGENTHUB_E2E_MODEL_ADVERTISE_HOST=host.docker.internal"
)

cd e2e
if [[ "$scope" == "api" || "$scope" == "all" ]]; then
  echo "e2e-compose: API suite"
  "${suite_env[@]}" bun run api/index.js
fi
if [[ "$scope" == "ui" || "$scope" == "all" ]]; then
  echo "e2e-compose: UI suite"
  "${suite_env[@]}" bun x playwright test --config playwright.config.js
fi
