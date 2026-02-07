#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CERT_DIR="$ROOT_DIR/deploy/dev-certs"

mkdir -p "$CERT_DIR"

if [[ -f "$CERT_DIR/ca.crt" && -f "$CERT_DIR/server.crt" && -f "$CERT_DIR/agent.crt" ]]; then
  echo "dev certs already exist in $CERT_DIR"
  exit 0
fi

openssl req -x509 -newkey rsa:2048 -sha256 -nodes \
  -keyout "$CERT_DIR/ca.key" \
  -out "$CERT_DIR/ca.crt" \
  -days 3650 \
  -subj "/CN=Remote Controller Dev CA"

cat > "$CERT_DIR/server.cnf" <<'CNF'
[req]
distinguished_name=req_distinguished_name
prompt=no
req_extensions=req_ext

[req_distinguished_name]
CN=control-plane

[req_ext]
subjectAltName=@alt_names

[alt_names]
DNS.1=localhost
DNS.2=control-plane
IP.1=127.0.0.1
CNF

openssl req -new -newkey rsa:2048 -nodes \
  -keyout "$CERT_DIR/server.key" \
  -out "$CERT_DIR/server.csr" \
  -config "$CERT_DIR/server.cnf"

openssl x509 -req \
  -in "$CERT_DIR/server.csr" \
  -CA "$CERT_DIR/ca.crt" \
  -CAkey "$CERT_DIR/ca.key" \
  -CAcreateserial \
  -out "$CERT_DIR/server.crt" \
  -days 3650 \
  -sha256 \
  -extensions req_ext \
  -extfile "$CERT_DIR/server.cnf"

cat > "$CERT_DIR/agent.cnf" <<'CNF'
[req]
distinguished_name=req_distinguished_name
prompt=no

[req_distinguished_name]
CN=agent-dev
CNF

openssl req -new -newkey rsa:2048 -nodes \
  -keyout "$CERT_DIR/agent.key" \
  -out "$CERT_DIR/agent.csr" \
  -config "$CERT_DIR/agent.cnf"

openssl x509 -req \
  -in "$CERT_DIR/agent.csr" \
  -CA "$CERT_DIR/ca.crt" \
  -CAkey "$CERT_DIR/ca.key" \
  -CAcreateserial \
  -out "$CERT_DIR/agent.crt" \
  -days 3650 \
  -sha256

rm -f "$CERT_DIR"/*.csr "$CERT_DIR"/*.srl "$CERT_DIR"/*.cnf

echo "generated development certificates in $CERT_DIR"
