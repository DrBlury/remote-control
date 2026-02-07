#!/usr/bin/env bash
set -euo pipefail

if [[ -z "${DATABASE_URL:-}" ]]; then
  echo "DATABASE_URL is required"
  exit 1
fi

psql "$DATABASE_URL" <<'SQL'
INSERT INTO operators (id, display_name)
VALUES ('dev-admin', 'Development Admin')
ON CONFLICT (id) DO NOTHING;

INSERT INTO roles (name)
VALUES ('viewer'), ('operator'), ('admin')
ON CONFLICT (name) DO NOTHING;

INSERT INTO role_bindings (operator_id, role_name)
VALUES ('dev-admin', 'admin')
ON CONFLICT DO NOTHING;
SQL
