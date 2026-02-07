SHELL := /bin/bash

.PHONY: proto lint test dev-up dev-down builder-init builder-render builder-build-agent builder-build-remote-host builder-build-all

proto:
	./scripts/gen-proto.sh

lint:
	go run github.com/bufbuild/buf/cmd/buf@v1.44.0 lint
	go vet ./...
	cd agent && go vet ./...
	cd control-plane && go vet ./...
	cd console && go vet ./...

test:
	go test ./...
	cd agent && go test ./...
	cd control-plane && go test ./...
	cd console && go test ./...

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
