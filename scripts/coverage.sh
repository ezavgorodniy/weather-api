#!/usr/bin/env bash
# Runs the unit tests with coverage and fails unless total statement coverage is 100%.
# cmd/weather-api is excluded: it only connects signals and os.Exit to internal/app.Run.
set -euo pipefail

readonly coverage_profile="${COVERAGE_PROFILE:-coverage.out}"
readonly required_coverage="100.0%"

go test -race -covermode=atomic -coverprofile="${coverage_profile}" ./internal/...

total_coverage="$(go tool cover -func="${coverage_profile}" | awk '/^total:/ {print $NF}')"
echo "total coverage: ${total_coverage}"

if [[ "${total_coverage}" != "${required_coverage}" ]]; then
  echo "coverage ${total_coverage} is below the required ${required_coverage}; uncovered:" >&2
  go tool cover -func="${coverage_profile}" | grep -v '100.0%' >&2
  exit 1
fi
