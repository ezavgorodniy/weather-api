#!/usr/bin/env bash
# Runs the end-to-end suite in test/e2e against a freshly built service.
#
# By default the service talks to the stub upstream in test/e2e/stubupstream, so the run is
# hermetic and can exercise upstream failures. Set E2E_LIVE=1 to use the real Open-Meteo.
# A second instance, whose upstream is unreachable, checks the unhealthy behavior.
#
# Environment:
#   E2E_LIVE=1          use the real Open-Meteo instead of the stub
#   E2E_TARGET          "binary" (default) runs the Go binary; "docker" runs E2E_IMAGE
#   E2E_IMAGE           image to run when E2E_TARGET=docker (default weather-api:local)
#   SERVICE_ADDRESS     where the service listens (default 127.0.0.1:18080)
#   UNHEALTHY_ADDRESS   where the unhealthy instance listens (default 127.0.0.1:18082)
#   STUB_PORT           port the stub listens on (default 18081)
#   MYSQL_PORT          host port of the MySQL container the lookups are logged to
#                       (default 13307, beside a development instance on 13306)
set -euo pipefail

# Assigned before readonly, so a failing command substitution stops the script under set -e.
repository_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly repository_root
readonly service_address="${SERVICE_ADDRESS:-127.0.0.1:18080}"
readonly unhealthy_address="${UNHEALTHY_ADDRESS:-127.0.0.1:18082}"
readonly stub_port="${STUB_PORT:-18081}"
readonly mysql_port="${MYSQL_PORT:-13307}"
# A project of its own, so the run never touches a database started from compose.yaml by hand.
readonly compose_project="weather-api-e2e-$$"
readonly live_mode="${E2E_LIVE:-0}"
readonly target="${E2E_TARGET:-binary}"
readonly image="${E2E_IMAGE:-weather-api:local}"
work_directory="$(mktemp -d)"
readonly work_directory
# Each attempt waits 0.1s. Live mode allows 30s rather than 10s: see the live settings below.
if [[ "${live_mode}" == "1" ]]; then
  readonly startup_attempts=300
else
  readonly startup_attempts=100
fi
# Nothing listens on port 1, so connections to it are refused at once.
readonly unreachable_upstream="http://127.0.0.1:1"

case "${target}" in
  binary)
    readonly stub_listen_address="127.0.0.1:${stub_port}"
    readonly stub_url="http://127.0.0.1:${stub_port}"
    readonly mysql_address="127.0.0.1:${mysql_port}"
    ;;
  docker)
    # Containers reach the host through host.docker.internal, so the stub listens on every
    # interface rather than only loopback. MySQL publishes its port on loopback only, which
    # Docker on Linux does not forward to containers, so the service joins MySQL's compose
    # network and reaches it by service name.
    readonly stub_listen_address="0.0.0.0:${stub_port}"
    readonly stub_url="http://host.docker.internal:${stub_port}"
    readonly mysql_address="mysql:3306"
    ;;
  *)
    echo "E2E_TARGET must be binary or docker, got ${target}" >&2
    exit 2
    ;;
esac

# Arrays that may be empty are expanded as ${array[@]+"${array[@]}"}, because bash 3.2, the
# macOS default, treats an empty "${array[@]}" as unbound under set -u.
process_ids=()
container_names=()

cleanup() {
  local exit_code=$?
  if [[ ${exit_code} -ne 0 ]]; then
    docker compose --project-name "${compose_project}" logs mysql \
      >"${work_directory}/mysql.log" 2>&1 || true
  fi
  for container_name in ${container_names[@]+"${container_names[@]}"}; do
    if [[ ${exit_code} -ne 0 ]]; then
      docker logs "${container_name}" >"${work_directory}/${container_name}.log" 2>&1 || true
    fi
    docker rm --force "${container_name}" >/dev/null 2>&1 || true
  done
  # After the service containers, which use the compose network and would keep it in place.
  MYSQL_PORT="${mysql_port}" docker compose --project-name "${compose_project}" \
    down --volumes >/dev/null 2>&1 || true
  for process_id in ${process_ids[@]+"${process_ids[@]}"}; do
    kill "${process_id}" 2>/dev/null || true
    wait "${process_id}" 2>/dev/null || true
  done
  if [[ ${exit_code} -ne 0 ]]; then
    for log_file in "${work_directory}"/*.log; do
      [[ -e "${log_file}" ]] || continue
      echo "--- ${log_file##*/} ---" >&2
      cat "${log_file}" >&2
    done
  fi
  rm -rf "${work_directory}"
  exit "${exit_code}"
}
trap cleanup EXIT

# wait_for_http polls url until it answers with a 2xx status, so tests never race the server
# start or its first health probe.
wait_for_http() {
  local url=$1
  for ((attempt = 1; attempt <= startup_attempts; attempt++)); do
    if curl --silent --fail --output /dev/null "${url}"; then
      return 0
    fi
    sleep 0.1
  done
  echo "timed out waiting for ${url}" >&2
  return 1
}

# start_service starts one service instance listening on address, with the given
# VARIABLE=value settings, as a process or a container depending on E2E_TARGET.
start_service() {
  local name=$1 address=$2
  shift 2
  if [[ "${target}" == "docker" ]]; then
    local container_name="weather-api-e2e-${name}-$$"
    local docker_environment=()
    for setting in "$@"; do
      docker_environment+=(--env "${setting}")
    done
    # Recorded before the run: a container whose port binding fails still exists and must
    # be removed.
    container_names+=("${container_name}")
    # The same hardening as make docker-run, so the suite proves the service works under it.
    docker run --detach --name "${container_name}" \
      --read-only --cap-drop=ALL --security-opt=no-new-privileges \
      --publish "${address}:8080" \
      --add-host=host.docker.internal:host-gateway \
      --network "${compose_project}_default" \
      --env HTTP_ADDRESS=:8080 \
      ${docker_environment[@]+"${docker_environment[@]}"} \
      "${image}" >/dev/null
  else
    env "HTTP_ADDRESS=${address}" "$@" "${work_directory}/weather-api" \
      >"${work_directory}/${name}.log" 2>&1 &
    process_ids+=($!)
  fi
}

cd "${repository_root}"
echo "e2e: starting MySQL"
MYSQL_PORT="${mysql_port}" docker compose --project-name "${compose_project}" \
  up --detach --wait mysql >"${work_directory}/compose.log" 2>&1
readonly mysql_dsn_from_host="weather:weather@tcp(127.0.0.1:${mysql_port})/weather"

if [[ "${target}" == "binary" ]]; then
  go build -o "${work_directory}/weather-api" ./cmd/weather-api
fi

# The main instance logs every lookup to MySQL; the unhealthy one does not need to.
service_settings=("MYSQL_DSN=weather:weather@tcp(${mysql_address})/weather")
if [[ "${live_mode}" == "1" ]]; then
  echo "e2e: live mode, using the real Open-Meteo"
  # One slow first probe leaves a dependency unknown, and so the service not ready, until the
  # next round. Probing every 5s rather than every minute lets that round come within the
  # startup wait, so a moment of Open-Meteo latency delays the run instead of failing it.
  service_settings+=("HEALTH_CHECK_INTERVAL=5s")
else
  go build -o "${work_directory}/stubupstream" ./test/e2e/stubupstream
  "${work_directory}/stubupstream" -address "${stub_listen_address}" \
    >"${work_directory}/stub.log" 2>&1 &
  process_ids+=($!)
  wait_for_http "http://127.0.0.1:${stub_port}/v1/search"
  # The budgets are shorter than the stub's 3s slow response, so the Slowtown case gets a 504
  # after its retries.
  service_settings+=(
    "OPEN_METEO_GEOCODING_URL=${stub_url}/v1/search"
    "OPEN_METEO_FORECAST_URL=${stub_url}/v1/forecast"
    "UPSTREAM_TIMEOUT=1500ms"
    "UPSTREAM_ATTEMPT_TIMEOUT=400ms"
  )
fi

echo "e2e: target ${target}"
start_service service "${service_address}" ${service_settings[@]+"${service_settings[@]}"}
start_service unhealthy-service "${unhealthy_address}" \
  "OPEN_METEO_GEOCODING_URL=${unreachable_upstream}/v1/search" \
  "OPEN_METEO_FORECAST_URL=${unreachable_upstream}/v1/forecast" \
  "HEALTH_CHECK_FAILURE_THRESHOLD=1"
wait_for_http "http://${service_address}/ready"
wait_for_http "http://${unhealthy_address}/livez"

E2E_BASE_URL="http://${service_address}" \
  E2E_UNHEALTHY_BASE_URL="http://${unhealthy_address}" \
  E2E_MYSQL_DSN="${mysql_dsn_from_host}" \
  E2E_LIVE="${live_mode}" \
  go test -tags e2e -count=1 -v ./test/e2e/
