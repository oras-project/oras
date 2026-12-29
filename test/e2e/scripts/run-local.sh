#!/bin/bash
# Copyright The ORAS Authors.
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
# http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Run the e2e suite against registries started with docker run, without
# Kubernetes. Arguments are passed to ginkgo, for example:
#
#   ./test/e2e/scripts/run-local.sh --focus "TLS registry connection"

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
E2E_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
REPO_ROOT="$(cd "${E2E_DIR}/../.." && pwd)"
# The work directory is in the repository because some Docker setups on macOS
# only share the home directory with containers.
WORK_DIR="${E2E_DIR}/.local"
CERT_DIR="${WORK_DIR}/certs"
LABEL="oras-e2e-local"

# Keep the images in sync with test/e2e/k8s.
DISTRIBUTION_IMAGE="ghcr.io/oras-project/registry:v1.0.0-rc.4"
FALLBACK_IMAGE="registry:2.8.1"
ZOT_IMAGE="ghcr.io/project-zot/zot:v2.1.11"

clean() {
  local ids
  ids="$(docker ps -aq --filter "label=${LABEL}")"
  if [ -n "$ids" ]; then
    # shellcheck disable=SC2086 # one argument for each container ID
    docker rm -f $ids > /dev/null
  fi
  rm -rf "$WORK_DIR"
}

# finish runs when the script exits, with the exit status in $?. After a failure
# it keeps the registries for debugging. The next run removes them. An
# interrupted run, with status 130, is not a failure.
finish() {
  local status=$?
  if [ "$status" -ne 0 ] && [ "$status" -ne 130 ]; then
    echo "The registries are kept for debugging. To see the logs of one or remove them all:" >&2
    echo "  docker logs ${LABEL}-zot    # or distribution, fallback, tls, mtls" >&2
    echo "  make teste2e-clean" >&2
    exit "$status"
  fi
  clean
  exit "$status"
}

# start NAME IMAGE [DOCKER_ARGS...] [-- COMMAND...]
# Docker picks a free host port, since macOS uses 5000 and 7000 itself. The
# containers run as the current user, so that the suite can write to the zot
# storage and the files can be deleted afterwards.
start() {
  local name="$1" image="$2" args=()
  shift 2
  while [ $# -gt 0 ] && [ "$1" != "--" ]; do
    args+=("$1")
    shift
  done
  [ $# -eq 0 ] || shift
  docker run -d --name "${LABEL}-${name}" --label "$LABEL" \
    -u "$(id -u):$(id -g)" -p 127.0.0.1::5000 \
    "${args[@]}" "$image" "$@" > /dev/null
}

# host NAME prints the registry address of a container.
host() {
  echo "127.0.0.1:$(docker port "${LABEL}-$1" 5000/tcp | head -1 | sed 's/.*://')"
}

# start_distribution NAME IMAGE TESTDATA
start_distribution() {
  local name="$1" image="$2" src="${E2E_DIR}/testdata/distribution/$3"
  local data="${WORK_DIR}/${name}"
  mkdir -p "$data"
  for layer in "$src"/*.tar.gz; do
    tar -xzf "$layer" -C "$data"
  done
  start "$name" "$image" \
    -e REGISTRY_STORAGE_DELETE_ENABLED=true \
    -e REGISTRY_AUTH_HTPASSWD_REALM=test-basic \
    -e REGISTRY_AUTH_HTPASSWD_PATH=/etc/docker/registry/passwd \
    -v "${data}:/var/lib/registry" \
    -v "${src}/passwd_bcrypt:/etc/docker/registry/passwd:ro"
}

start_zot() {
  mkdir -p "${WORK_DIR}/zot"
  cp -R "${E2E_DIR}/testdata/zot/." "${WORK_DIR}/zot"
  start zot "$ZOT_IMAGE" -v "${WORK_DIR}/zot:/etc/zot" -- serve /etc/zot/config.json
}

# issue_cert NAME EXTENSIONS
issue_cert() {
  openssl req -newkey rsa:2048 -nodes -subj "/CN=oras-e2e-$1" \
    -keyout "${CERT_DIR}/$1.key" -out "${CERT_DIR}/$1.csr"
  printf '%s\n' "$2" > "${CERT_DIR}/$1.ext"
  openssl x509 -req -days 2 -in "${CERT_DIR}/$1.csr" -extfile "${CERT_DIR}/$1.ext" \
    -CA "${CERT_DIR}/ca.crt" -CAkey "${CERT_DIR}/ca.key" -CAserial "${CERT_DIR}/ca.srl" -CAcreateserial \
    -out "${CERT_DIR}/$1.crt"
}

generate_certs() {
  mkdir -p "$CERT_DIR"
  openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=oras-e2e-ca" \
    -addext "basicConstraints=critical,CA:TRUE" \
    -addext "keyUsage=critical,keyCertSign,cRLSign" \
    -keyout "${CERT_DIR}/ca.key" -out "${CERT_DIR}/ca.crt"
  issue_cert server "subjectAltName=IP:127.0.0.1
extendedKeyUsage=serverAuth
keyUsage=digitalSignature,keyEncipherment"
  issue_cert client "extendedKeyUsage=clientAuth
keyUsage=digitalSignature"
}

# start_tls NAME [DOCKER_ARGS...]
start_tls() {
  local name="$1"
  shift
  start "$name" "$FALLBACK_IMAGE" \
    -e REGISTRY_HTTP_TLS_CERTIFICATE=/certs/server.crt \
    -e REGISTRY_HTTP_TLS_KEY=/certs/server.key \
    -v "${CERT_DIR}:/certs:ro" --tmpfs /var/lib/registry:mode=1777 "$@"
}

# wait_for NAME CURL_ARGS...
wait_for() {
  local name="$1"
  shift
  for _ in $(seq 1 60); do
    if curl -fsS -o /dev/null "$@" 2> /dev/null; then
      return
    fi
    sleep 0.5
  done
  echo "Error: ${name} is not ready" >&2
  docker logs --tail 50 "${LABEL}-${name}" >&2
  exit 1
}

if [ "${1:-}" = "clean" ]; then
  clean
  exit
fi

clean
trap finish EXIT
trap 'exit 130' INT
mkdir -p "${WORK_DIR}/docker"

echo "Building oras..."
(cd "$REPO_ROOT" && go build -o "${WORK_DIR}/oras" ./cmd/oras)

echo "Starting registries..."
generate_certs 2> "${WORK_DIR}/openssl.log" || { cat "${WORK_DIR}/openssl.log" >&2; exit 1; }
start_distribution distribution "$DISTRIBUTION_IMAGE" mount
start_distribution fallback "$FALLBACK_IMAGE" mount_fallback
start_zot
start_tls tls
# The registry reads list settings only as YAML.
start_tls mtls -e 'REGISTRY_HTTP_TLS_CLIENTCAS=[/certs/ca.crt]'

ORAS_REGISTRY_HOST="$(host distribution)"
ORAS_REGISTRY_FALLBACK_HOST="$(host fallback)"
ZOT_REGISTRY_HOST="$(host zot)"
TLS_REGISTRY_HOST="$(host tls)"
MTLS_REGISTRY_HOST="$(host mtls)"
export ORAS_REGISTRY_HOST ORAS_REGISTRY_FALLBACK_HOST ZOT_REGISTRY_HOST TLS_REGISTRY_HOST MTLS_REGISTRY_HOST

wait_for distribution -u hello:oras-test "http://${ORAS_REGISTRY_HOST}/v2/"
wait_for fallback -u hello:oras-test "http://${ORAS_REGISTRY_FALLBACK_HOST}/v2/"
wait_for zot -u hello:oras-test "http://${ZOT_REGISTRY_HOST}/v2/"
wait_for tls --cacert "${CERT_DIR}/ca.crt" "https://${TLS_REGISTRY_HOST}/v2/"
wait_for mtls --cacert "${CERT_DIR}/ca.crt" --cert "${CERT_DIR}/client.crt" \
  --key "${CERT_DIR}/client.key" "https://${MTLS_REGISTRY_HOST}/v2/"

echo "Running e2e tests..."
cd "$E2E_DIR"
# The suite logs in to the registries, so give it its own Docker config.
DOCKER_CONFIG="${WORK_DIR}/docker" \
  ORAS_E2E_PLAIN_HTTP=true \
  ORAS_PATH="${WORK_DIR}/oras" \
  ORAS_E2E_ZOT_DATA="${WORK_DIR}/zot" \
  ORAS_E2E_CERT_DIR="$CERT_DIR" \
  go run github.com/onsi/ginkgo/v2/ginkgo -r -p --keep-going "$@" suite
