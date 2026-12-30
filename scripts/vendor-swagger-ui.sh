#!/usr/bin/env bash
# Vendors one swagger-ui-dist release from npm into internal/httpapi/static/swagger-ui, which
# the binary embeds. The tarball is accepted only if it matches the integrity hash the npm
# registry publishes for that version.
#
# Usage: scripts/vendor-swagger-ui.sh VERSION
#
# Afterwards, copy the printed version and hashes into documentationPage in
# internal/httpapi/docs.go; the tests fail until they match.
set -euo pipefail

if [[ $# -ne 1 ]]; then
  echo "usage: $0 VERSION, such as 5.36.0" >&2
  exit 2
fi
readonly version=$1

repository_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly repository_root
readonly destination="${repository_root}/internal/httpapi/static/swagger-ui"
# The served assets, plus the licence and notices Apache-2.0 requires to ship with them.
readonly files=(
  swagger-ui.css
  swagger-ui-bundle.js
  swagger-ui-bundle.js.LICENSE.txt
  LICENSE
  NOTICE
)
work_directory="$(mktemp -d)"
readonly work_directory
trap 'rm -rf "${work_directory}"' EXIT

metadata="$(curl --silent --fail "https://registry.npmjs.org/swagger-ui-dist/${version}")"
tarball_url="$(python3 -c 'import json,sys; print(json.load(sys.stdin)["dist"]["tarball"])' \
  <<<"${metadata}")"
expected_integrity="$(python3 -c \
  'import json,sys; print(json.load(sys.stdin)["dist"]["integrity"])' <<<"${metadata}")"

curl --silent --fail --location --output "${work_directory}/package.tgz" "${tarball_url}"
actual_integrity="sha512-$(openssl dgst -sha512 -binary "${work_directory}/package.tgz" \
  | openssl base64 -A)"
if [[ "${actual_integrity}" != "${expected_integrity}" ]]; then
  echo "integrity mismatch: registry says ${expected_integrity}, got ${actual_integrity}" >&2
  exit 1
fi

tar -xzf "${work_directory}/package.tgz" -C "${work_directory}"
rm -rf "${destination}"
mkdir -p "${destination}"
for file in "${files[@]}"; do
  cp "${work_directory}/package/${file}" "${destination}/${file}"
done
echo "${version}" >"${destination}/VERSION"

echo "vendored swagger-ui-dist ${version} into ${destination#"${repository_root}"/}"
for asset in swagger-ui.css swagger-ui-bundle.js; do
  echo "${asset}: sha384-$(openssl dgst -sha384 -binary "${destination}/${asset}" \
    | openssl base64 -A)"
done
