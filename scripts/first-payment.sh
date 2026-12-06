#!/usr/bin/env bash
# TST-OPS-001: `docker compose up` on a clean machine -> first sandbox payment in < 10 min (scripted).
#
# Starts the Docker Compose stack (deploy/compose) in its own compose project, runs
# `paymesh init`, creates a sandbox UPI collect payment that the sandbox approves
# (success@sandbox) and waits until it is `succeeded`. The clock starts before `docker compose
# up` (which builds the image from this checkout) and the run fails when the first payment
# succeeds later than FIRST_PAYMENT_BUDGET seconds (default 600, spec 12 §12.5.7).
#
# It never touches deploy/compose/.env: settings come from .env.example with a fresh pepper,
# written to a temporary env file. Like `make compose-up`, it creates
# deploy/compose/secrets/master.key when missing (git-ignored). The stack and its volumes are
# removed at the end unless KEEP=1.
#
# Usage: scripts/first-payment.sh
# Environment:
#   FIRST_PAYMENT_BUDGET   seconds allowed from `up` to the succeeded payment (default 600)
#   FIRST_PAYMENT_PORT     host port for the API (default 18080, loopback only)
#   FIRST_PAYMENT_PROJECT  compose project name (default paymesh-first-payment)
#   FIRST_PAYMENT_BUILD    1 (default): build the image from this checkout; 0: use PAYMESH_IMAGE as is
#   PAYMESH_IMAGE          image to run (default from .env.example)
#   KEEP                   1: leave the stack running afterwards
set -euo pipefail

budget="${FIRST_PAYMENT_BUDGET:-600}"
port="${FIRST_PAYMENT_PORT:-18080}"
project="${FIRST_PAYMENT_PROJECT:-paymesh-first-payment}"
build="${FIRST_PAYMENT_BUILD:-1}"
keep="${KEEP:-0}"

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
compose_dir="${root}/deploy/compose"
base="http://127.0.0.1:${port}"

log() { printf '[%4ds] %s\n' "$((SECONDS - start))" "$*" >&2; }
die() { log "FAIL: $*"; exit 1; }

for bin in docker curl openssl sed; do
  command -v "${bin}" >/dev/null 2>&1 || { echo "first-payment: ${bin} is required" >&2; exit 2; }
done
docker compose version >/dev/null 2>&1 || { echo "first-payment: the docker compose plugin (v2) is required" >&2; exit 2; }
docker info >/dev/null 2>&1 || { echo "first-payment: the Docker daemon is not reachable" >&2; exit 2; }

workdir="$(mktemp -d "${TMPDIR:-/tmp}/paymesh-first-payment.XXXXXX")"
env_file="${workdir}/compose.env"

compose() {
  docker compose --project-name "${project}" --env-file "${env_file}" \
    --file "${compose_dir}/docker-compose.yml" "$@"
}

cleanup() {
  rc=$?
  if [ "${rc}" -ne 0 ] && [ -f "${env_file}" ]; then
    compose logs --no-color --tail 80 migrate paymesh >&2 || true
  fi
  if [ "${keep}" = "1" ]; then
    echo "KEEP=1: stack '${project}' left running on ${base} (env file ${env_file})" >&2
  else
    if [ -f "${env_file}" ]; then
      compose down --volumes --remove-orphans >/dev/null 2>&1 || true
    fi
    rm -rf "${workdir}"
  fi
  exit "${rc}"
}
trap cleanup EXIT

start=${SECONDS}

# ---------------------------------------------------------------- configuration (clean machine)
pepper="$(openssl rand -base64 32)"
sed -e "s|^PAYMESH_SECRET_PEPPER=.*|PAYMESH_SECRET_PEPPER=${pepper}|" \
    -e "s|^PAYMESH_PORT=.*|PAYMESH_PORT=${port}|" \
    -e "s|^PAYMESH_BIND=.*|PAYMESH_BIND=127.0.0.1|" \
    -e "s|^PAYMESH_PUBLIC_BASE_URL=.*|PAYMESH_PUBLIC_BASE_URL=${base}|" \
    "${compose_dir}/.env.example" >"${env_file}"
if [ -n "${PAYMESH_IMAGE:-}" ]; then
  sed -i.bak -e "s|^PAYMESH_IMAGE=.*|PAYMESH_IMAGE=${PAYMESH_IMAGE}|" "${env_file}"
fi
chmod 0600 "${env_file}"

if [ ! -f "${compose_dir}/secrets/master.key" ]; then
  mkdir -p "${compose_dir}/secrets"
  (umask 077; openssl rand -out "${compose_dir}/secrets/master.key" 32)
  chmod 0400 "${compose_dir}/secrets/master.key"
  if [ "$(uname -s)" = "Linux" ]; then
    # The container runs as UID 65532 (distroless nonroot).
    if [ "$(id -u)" = "0" ]; then chown 65532:65532 "${compose_dir}/secrets/master.key"
    else sudo chown 65532:65532 "${compose_dir}/secrets/master.key"; fi
  fi
  log "created ${compose_dir}/secrets/master.key"
fi

# ---------------------------------------------------------------- docker compose up
# Not `up --wait`: the one-shot migrate service exits, which some compose versions report as a
# failure of --wait. Readiness is polled below instead.
up_args=(up --detach)
if [ "${build}" = "1" ]; then
  up_args+=(--build)
fi
log "docker compose ${up_args[*]} (project ${project})"
compose "${up_args[@]}" paymesh
until curl --silent --fail --max-time 5 "${base}/health/ready" >/dev/null 2>&1; do
  [ $((SECONDS - start)) -lt "${budget}" ] || die "${base}/health/ready not 200 within ${budget}s"
  if [ "$(compose ps --all --format '{{.Service}} {{.State}} {{.ExitCode}}' migrate | awk '$2 == "exited" && $3 != 0')" != "" ]; then
    die "the migrate service failed"
  fi
  sleep 2
done
log "stack ready"

# ---------------------------------------------------------------- first tenant and test key
init_out="$(compose exec -T paymesh paymesh init --tenant-name "First Payment" \
  --admin-email admin@example.com)" || die "paymesh init failed"
key="$(printf '%s\n' "${init_out}" | sed -n 's/^ *Test secret key: *\(sk_test_[^ ]*\).*/\1/p' | head -n 1)"
[ -n "${key}" ] || die "paymesh init printed no test secret key"
log "initialised (test key ${key:0:12}...)"

# ---------------------------------------------------------------- the first sandbox payment
idem="$(openssl rand -hex 16)"
body='{"amount":10000,"currency":"INR","order_id":"first_payment_'"${idem:0:8}"'",
  "payment_method":{"type":"upi","upi":{"flow":"collect","vpa":"success@sandbox"}},
  "description":"TST-OPS-001 first sandbox payment"}'
created="$(curl --silent --show-error --fail-with-body --max-time 30 -X POST "${base}/v1/payments" \
  -H "Authorization: Bearer ${key}" -H "Content-Type: application/json" \
  -H "Idempotency-Key: ${idem}" -H "PayMesh-Version: 2026-12-01" --data "${body}")" \
  || die "POST /v1/payments failed: ${created:-no response}"
payment_id="$(printf '%s' "${created}" | sed -n 's/^{"id":"\(pay_[A-Za-z0-9]*\)".*/\1/p')"
if [ -z "${payment_id}" ]; then
  payment_id="$(printf '%s' "${created}" | grep -o '"id":"pay_[A-Za-z0-9]*"' | head -n 1 | cut -d'"' -f4)"
fi
[ -n "${payment_id}" ] || die "no payment id in: ${created}"
log "payment ${payment_id} created"

status=""
while [ $((SECONDS - start)) -lt "${budget}" ]; do
  got="$(curl --silent --show-error --fail --max-time 10 "${base}/v1/payments/${payment_id}" \
    -H "Authorization: Bearer ${key}" -H "PayMesh-Version: 2026-12-01")" || got=""
  status="$(printf '%s' "${got}" | grep -o '"status":"[a-z_]*"' | head -n 1 | cut -d'"' -f4)"
  case "${status}" in
    succeeded) break ;;
    failed | cancelled | expired) die "payment ${payment_id} ended ${status}" ;;
  esac
  sleep 1
done

elapsed=$((SECONDS - start))
[ "${status}" = "succeeded" ] || die "payment ${payment_id} not succeeded within ${budget}s (last status '${status}')"
[ "${elapsed}" -lt "${budget}" ] || die "first payment took ${elapsed}s (budget ${budget}s)"
log "PASS: first sandbox payment ${payment_id} succeeded ${elapsed}s after 'docker compose up' (budget ${budget}s)"
