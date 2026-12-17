#!/usr/bin/env bash
# Generates a development CA, a control-plane server certificate and one
# client certificate per agent. Existing files are kept, so re-running only
# fills in what is missing (for example after adding an agent name).
#
#   scripts/gen-dev-certs.sh                 # agent, agent-2, agent-desktop
#   AGENT_CERTS="agent agent-2 agent-3" scripts/gen-dev-certs.sh
#   CERT_DIR=/tmp/certs scripts/gen-dev-certs.sh
#
# Each agent identity is bound to its certificate on first connect, so every
# agent needs its own certificate. These certificates are for development only.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CERT_DIR="${CERT_DIR:-$ROOT_DIR/deploy/dev-certs}"
AGENT_CERTS="${AGENT_CERTS:-agent agent-2 agent-desktop}"

mkdir -p "$CERT_DIR"
umask 077
generated=0

if [[ ! -f "$CERT_DIR/ca.crt" || ! -f "$CERT_DIR/ca.key" ]]; then
  openssl req -x509 -newkey rsa:2048 -sha256 -nodes \
    -keyout "$CERT_DIR/ca.key" \
    -out "$CERT_DIR/ca.crt" \
    -days 3650 \
    -subj "/CN=Remote Controller Dev CA" 2>/dev/null
  generated=1
fi

if [[ ! -f "$CERT_DIR/server.crt" ]]; then
  cat > "$CERT_DIR/server.cnf" <<'CNF'
[req]
distinguished_name=req_distinguished_name
prompt=no
req_extensions=req_ext

[req_distinguished_name]
CN=control-plane

[req_ext]
subjectAltName=@alt_names
extendedKeyUsage=serverAuth

[alt_names]
DNS.1=localhost
DNS.2=control-plane
IP.1=127.0.0.1
CNF

  openssl req -new -newkey rsa:2048 -nodes \
    -keyout "$CERT_DIR/server.key" \
    -out "$CERT_DIR/server.csr" \
    -config "$CERT_DIR/server.cnf" 2>/dev/null

  openssl x509 -req \
    -in "$CERT_DIR/server.csr" \
    -CA "$CERT_DIR/ca.crt" \
    -CAkey "$CERT_DIR/ca.key" \
    -CAcreateserial \
    -out "$CERT_DIR/server.crt" \
    -days 825 \
    -sha256 \
    -extensions req_ext \
    -extfile "$CERT_DIR/server.cnf" 2>/dev/null
  generated=1
fi

for name in $AGENT_CERTS; do
  [[ -f "$CERT_DIR/$name.crt" ]] && continue
  cn="$name"
  [[ "$name" == "agent" ]] && cn="agent-dev"
  cat > "$CERT_DIR/$name.cnf" <<CNF
[req]
distinguished_name=req_distinguished_name
prompt=no

[req_distinguished_name]
CN=$cn

[client_ext]
extendedKeyUsage=clientAuth
CNF

  openssl req -new -newkey rsa:2048 -nodes \
    -keyout "$CERT_DIR/$name.key" \
    -out "$CERT_DIR/$name.csr" \
    -config "$CERT_DIR/$name.cnf" 2>/dev/null

  openssl x509 -req \
    -in "$CERT_DIR/$name.csr" \
    -CA "$CERT_DIR/ca.crt" \
    -CAkey "$CERT_DIR/ca.key" \
    -CAcreateserial \
    -out "$CERT_DIR/$name.crt" \
    -days 825 \
    -sha256 \
    -extensions client_ext \
    -extfile "$CERT_DIR/$name.cnf" 2>/dev/null
  generated=1
done

rm -f "$CERT_DIR"/*.csr "$CERT_DIR"/*.srl "$CERT_DIR"/*.cnf
# Certificates are public; keys stay private. Containers read the keys through a
# read-only bind mount, so keep them readable by the container user in dev.
chmod 644 "$CERT_DIR"/*.crt "$CERT_DIR"/*.key
chmod 600 "$CERT_DIR/ca.key"

if [[ $generated -eq 1 ]]; then
  echo "generated development certificates in $CERT_DIR"
else
  echo "dev certs already exist in $CERT_DIR"
fi
