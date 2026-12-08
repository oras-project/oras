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

set -euo pipefail

# Get the directory of this script
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
K8S_DIR="${SCRIPT_DIR}/../k8s"

echo "Deploying ORAS e2e test registries to Kubernetes..."

# Create namespace
echo "Creating namespace..."
kubectl apply -f "${K8S_DIR}/namespace.yaml"

# Certificates are minted on every deploy so they cannot outlive the cluster.
echo "Generating TLS certificates..."
CERT_DIR="$(mktemp -d)"
trap 'rm -rf "$CERT_DIR"' EXIT

openssl req -x509 -newkey rsa:2048 -nodes \
  -keyout "${CERT_DIR}/ca.key" -out "${CERT_DIR}/ca.crt" -days 2 \
  -subj "/CN=oras-e2e-ca" \
  -addext "basicConstraints=critical,CA:TRUE" \
  -addext "keyUsage=critical,keyCertSign,cRLSign"

openssl req -newkey rsa:2048 -nodes \
  -keyout "${CERT_DIR}/server.key" -out "${CERT_DIR}/server.csr" \
  -subj "/CN=oras-e2e-registry"
cat > "${CERT_DIR}/server.ext" <<'EOF'
subjectAltName=DNS:*.oras-e2e-tests.svc.cluster.local,DNS:tls-registry.oras-e2e-tests.svc.cluster.local,DNS:mtls-registry.oras-e2e-tests.svc.cluster.local
extendedKeyUsage=serverAuth
keyUsage=digitalSignature,keyEncipherment
EOF
openssl x509 -req -in "${CERT_DIR}/server.csr" \
  -CA "${CERT_DIR}/ca.crt" -CAkey "${CERT_DIR}/ca.key" -CAcreateserial \
  -out "${CERT_DIR}/server.crt" -days 2 -extfile "${CERT_DIR}/server.ext"

openssl req -newkey rsa:2048 -nodes \
  -keyout "${CERT_DIR}/client.key" -out "${CERT_DIR}/client.csr" \
  -subj "/CN=oras-e2e-client"
cat > "${CERT_DIR}/client.ext" <<'EOF'
extendedKeyUsage=clientAuth
keyUsage=digitalSignature
EOF
openssl x509 -req -in "${CERT_DIR}/client.csr" \
  -CA "${CERT_DIR}/ca.crt" -CAkey "${CERT_DIR}/ca.key" -CAcreateserial \
  -out "${CERT_DIR}/client.crt" -days 2 -extfile "${CERT_DIR}/client.ext"

echo "Storing certificates as Secrets..."
kubectl -n oras-e2e-tests create secret generic oras-e2e-ca \
  --from-file=ca.crt="${CERT_DIR}/ca.crt" \
  --dry-run=client -o yaml | kubectl apply -f -
kubectl -n oras-e2e-tests create secret tls oras-e2e-server \
  --cert="${CERT_DIR}/server.crt" --key="${CERT_DIR}/server.key" \
  --dry-run=client -o yaml | kubectl apply -f -
kubectl -n oras-e2e-tests create secret tls oras-e2e-client \
  --cert="${CERT_DIR}/client.crt" --key="${CERT_DIR}/client.key" \
  --dry-run=client -o yaml | kubectl apply -f -

# Deploy Docker Registry
echo "Deploying Docker Registry v2..."
kubectl apply -f "${K8S_DIR}/docker-registry.yaml"

# Deploy Fallback Registry
echo "Deploying Fallback Registry..."
kubectl apply -f "${K8S_DIR}/fallback-registry.yaml"

# Deploy Zot Registry
echo "Deploying Zot Registry..."
kubectl apply -f "${K8S_DIR}/zot-registry.yaml"

# Deploy TLS and mTLS registries
echo "Deploying TLS Registry..."
kubectl apply -f "${K8S_DIR}/tls-registry.yaml"
echo "Deploying mTLS Registry..."
kubectl apply -f "${K8S_DIR}/mtls-registry.yaml"
# A secret update does not roll the pods, so a re-deploy would keep the old certs
# while the Job mounts the new CA.
echo "Restarting TLS registries so they load the new certificates..."
kubectl -n oras-e2e-tests rollout restart deployment/tls-registry deployment/mtls-registry
kubectl -n oras-e2e-tests rollout status --timeout=300s deployment/tls-registry
kubectl -n oras-e2e-tests rollout status --timeout=300s deployment/mtls-registry

# Wait for deployments to be ready
echo "Waiting for deployments to be ready..."
kubectl wait --for=condition=available --timeout=300s \
  deployment/docker-registry \
  deployment/fallback-registry \
  deployment/zot-registry \
  deployment/tls-registry \
  deployment/mtls-registry \
  -n oras-e2e-tests

echo ""
echo "Deployment complete!"
echo ""
echo "Registry endpoints (within cluster):"
echo "  Docker Registry:   docker-registry.oras-e2e-tests.svc.cluster.local:5000"
echo "  Fallback Registry: fallback-registry.oras-e2e-tests.svc.cluster.local:5000"
echo "  Zot Registry:      zot-registry.oras-e2e-tests.svc.cluster.local:5000"
echo "  TLS Registry:      tls-registry.oras-e2e-tests.svc.cluster.local:5000"
echo "  mTLS Registry:     mtls-registry.oras-e2e-tests.svc.cluster.local:5000"
echo ""
echo "Check status with:"
echo "  ./test/e2e/scripts/status.sh"
