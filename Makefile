SHELL := /bin/bash

.PHONY: proto lint test test-web webui webui-dev build dev-up dev-down builder-init builder-render builder-build-agent builder-build-remote-host builder-build-all

proto:
	./scripts/gen-proto.sh

lint: web/node_modules
	go run github.com/bufbuild/buf/cmd/buf@v1.44.0 lint
	go vet ./...
	cd control-plane && go vet ./...
	cd agent && cargo fmt --check && cargo clippy --all-targets --locked -- -D warnings \
		&& cargo clippy --all-targets --locked --no-default-features -- -D warnings
	cd web && npm run check

test:
	go test ./...
	cd control-plane && go test ./...
	cd agent && cargo test --locked

# Type-check the web client (svelte-check, warnings fail the build).
test-web: web/node_modules
	cd web && npm run check

web/node_modules: web/package.json web/package-lock.json
	cd web && npm ci --no-audit --no-fund
	@touch $@

# Build the web client into control-plane/internal/webui/dist, where it is
# embedded into the control-plane binary.
webui: web/node_modules
	cd web && npm run build

# Vite dev server with hot reload on :5173, proxying /api to API_URL
# (default http://localhost:8080, a running control plane).
webui-dev: web/node_modules
	cd web && npm run dev

# Build release binaries (with the embedded web client) into bin/.
build: webui
	mkdir -p bin
	cd control-plane && CGO_ENABLED=0 go build -trimpath -o ../bin/control-plane ./cmd/control-plane
	cd agent && cargo build --release --locked && cp target/release/remote-controller-agent ../bin/agent

dev-up:
	./scripts/dev-up.sh

dev-down:
	./scripts/dev-down.sh

builder-init:
	go run ./builder/cmd/builder init --output builder/profile.json

builder-render:
	go run ./builder/cmd/builder render --profile builder/profile.json --out build/custom/artifacts

builder-build-agent:
	go run ./builder/cmd/builder build-agent --profile builder/profile.json

builder-build-remote-host:
	go run ./builder/cmd/builder build-remote-host --profile builder/profile.json

builder-build-all:
	go run ./builder/cmd/builder build-all --profile builder/profile.json
