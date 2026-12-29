#!/usr/bin/env bash
# Runs the end-to-end suite in test/e2e against a freshly built service.
#
# By default the service talks to the stub upstream in test/e2e/stubupstream, so the run is
# hermetic and can exercise upstream failures. Set E2E_LIVE=1 to use the real Open-Meteo.
#
# Environment:
#   E2E_LIVE=1          use the real Open-Meteo instead of the stub
#   SERVICE_ADDRESS     where the service listens (default 127.0.0.1:18080)
#   STUB_ADDRESS        where the stub listens (default 127.0.0.1:18081)
#   UNHEALTHY_ADDRESS   where a second service whose upstream is unreachable listens
#                       (default 127.0.0.1:18082)
set -euo pipefail

readonly repository_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly service_address="${SERVICE_ADDRESS:-127.0.0.1:18080}"
readonly stub_address="${STUB_ADDRESS:-127.0.0.1:18081}"
readonly unhealthy_address="${UNHEALTHY_ADDRESS:-127.0.0.1:18082}"
# Nothing listens on port 1, so connections to it are refused at once.
readonly unreachable_upstream="http://127.0.0.1:1"
readonly live_mode="${E2E_LIVE:-0}"
readonly work_directory="$(mktemp -d)"
readonly startup_attempts=50

process_ids=()

cleanup() {
  local exit_code=$?
  for process_id in "${process_ids[@]}"; do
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

cd "${repository_root}"
go build -o "${work_directory}/weather-api" ./cmd/weather-api

# Against the stub, the budgets are shorter than its 3s slow response so the Slowtown case
# gets a 504 after its retries. Against the real API, they are the service defaults.
service_environment=("HTTP_ADDRESS=${service_address}")
if [[ "${live_mode}" != "1" ]]; then
  service_environment+=(
    "UPSTREAM_TIMEOUT=1500ms"
    "UPSTREAM_ATTEMPT_TIMEOUT=400ms"
  )
fi

if [[ "${live_mode}" == "1" ]]; then
  echo "e2e: live mode, using the real Open-Meteo"
else
  go build -o "${work_directory}/stubupstream" ./test/e2e/stubupstream
  "${work_directory}/stubupstream" -address "${stub_address}" \
    >"${work_directory}/stub.log" 2>&1 &
  process_ids+=($!)
  wait_for_http "http://${stub_address}/v1/search"
  service_environment+=(
    "OPEN_METEO_GEOCODING_URL=http://${stub_address}/v1/search"
    "OPEN_METEO_FORECAST_URL=http://${stub_address}/v1/forecast"
  )
fi

env "${service_environment[@]}" "${work_directory}/weather-api" \
  >"${work_directory}/service.log" 2>&1 &
process_ids+=($!)
wait_for_http "http://${service_address}/ready"

env "HTTP_ADDRESS=${unhealthy_address}" \
  "OPEN_METEO_GEOCODING_URL=${unreachable_upstream}/v1/search" \
  "OPEN_METEO_FORECAST_URL=${unreachable_upstream}/v1/forecast" \
  "HEALTH_CHECK_FAILURE_THRESHOLD=1" \
  "${work_directory}/weather-api" >"${work_directory}/unhealthy-service.log" 2>&1 &
process_ids+=($!)
wait_for_http "http://${unhealthy_address}/livez"

E2E_BASE_URL="http://${service_address}" \
  E2E_UNHEALTHY_BASE_URL="http://${unhealthy_address}" \
  E2E_LIVE="${live_mode}" \
  go test -tags e2e -count=1 -v ./test/e2e/
