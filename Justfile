export PATH := x'${PATH}:${PWD}/node_modules/.bin'

###

default:
    @just -l

###

build: build-backend build-frontend generate

build-backend: build-clean generate-backend
    @mkdir -p dist/backend
    go build -o ./dist/backend/e2clicker-backend ./cmd/e2clicker-backend

build-frontend: build-clean generate-frontend
    @mkdir -p dist/frontend
    vite build --logLevel error

[private]
build-clean:
    @rm -rf dist

###

export BACKEND_HTTP_ADDRESS := "http://127.0.0.1:8000"

dev: generate-vapid
    #!/usr/bin/env bash
    set -euo pipefail
    if [ ! -d node_modules ]; then
        just pnpm
    fi
    exec concurrently \
        --kill-others \
        --success first \
        --names pg,be,fe \
        --prefix-colors cyan,blue,magenta \
        "just dev-postgres" \
        "just dev-backend" \
        "just dev-frontend"

[private]
dev-vm *$E2CLICKER_DEVFLAGS: generate
    #!/bin/sh
    system=$(nix eval --impure --raw --expr 'builtins.currentSystem')
    nix run --impure ".#nixosConfigurations.dev-vm-${system}.config.system.build.vm"

[private]
dev-postgres:
    #!/usr/bin/env bash
    set -euo pipefail
    mkdir -p .dev/pgsock
    if [ ! -d .dev/pgdata ]; then
        rm -rf .dev/pgdata.tmp
        initdb -D .dev/pgdata.tmp --username=postgres --auth=trust --no-sync
        pg_ctl -D .dev/pgdata.tmp -o "-k ${PWD}/.dev/pgsock -h ''" -w start
        createdb -h "${PWD}/.dev/pgsock" -U postgres e2clicker-backend
        pg_ctl -D .dev/pgdata.tmp -m fast -w stop
        mv .dev/pgdata.tmp .dev/pgdata
    fi

    postgres -D .dev/pgdata -k "${PWD}/.dev/pgsock" -h 127.0.0.1 -p 5433 &
    pg_pid=$!
    trap 'kill -INT "$pg_pid" 2>/dev/null || true' TERM INT
    wait "$pg_pid"

[private]
dev-backend:
    #!/usr/bin/env bash
    set -euo pipefail
    mkdir -p .dev

    until pg_isready -h 127.0.0.1 -p 5433 -d e2clicker-backend -U postgres >/dev/null 2>&1; do
        sleep 0.5
    done

    exec reflex \
        -d none \
        -s \
        -t 2s \
        -r '(\.go$|^internal/sqlc/postgresqlc/schema/.*\.sql$|^secrets/.*\.json$|^config\.dev\.json$|^go\.(mod|sum)$)' \
        -R '^(dist|node_modules|\.dev|\.direnv|\.svelte-kit|\.git)/' \
        -- sh -c 'go build -o .dev/e2clicker-backend ./cmd/e2clicker-backend && exec .dev/e2clicker-backend -c config.dev.json'

[private]
dev-frontend:
    vite --port 8080

dev-sql:
    psql "postgresql://postgres@127.0.0.1:5433/e2clicker-backend?sslmode=disable"

###

generate: openapi generate-backend generate-frontend generate-docs generate-vapid

[private]
generate-go:
    go generate -x ./...

[private]
generate-backend: openapi-backend generate-go generate-backend-config
    go mod tidy
    go mod download
    gomod2nix --outdir nix

[private]
generate-backend-config:
    #!/bin/sh
    flakePath=$(jq -n --arg path "$PWD" '$path')
    nixmod2go \
        -P e2clickermodule \
        -T BackendConfig \
        -O services.e2clicker.backend \
        -c ./nix/modules/nixmod2go.json \
        .#nixosModules.e2clicker \
        ./nix/modules/e2clicker/config.go

[private]
generate-frontend: openapi-frontend

[private]
generate-docs: openapi-docs

[private]
generate-vapid:
    #!/bin/sh
    if [ ! -f secrets/vapid-keys.json ]; then
        mkdir -p secrets
        go run ./cmd/vapid-generate > secrets/vapid-keys.json
    fi

###

openapi: openapi-schema openapi-backend openapi-frontend openapi-docs

[private]
openapi-schema:
    ./openapi/generate.sh schema

[private]
openapi-backend: openapi-schema
    ./openapi/generate.sh backend

[private]
openapi-frontend: openapi-schema pnpm
    ./openapi/generate.sh frontend

[private]
openapi-docs: openapi-schema pnpm
    ./openapi/generate.sh docs &> /dev/null

###

test: test-backend test-api

[private]
test-backend: generate-backend
    go test -v ./...

[private]
test-api: generate-backend
    ./tests/api/run.sh

[private]
test-frontend: generate-frontend
    # jest

###

format:
    @nixfmt $(find . -name '*.nix')
    @prettier --log-level warn -w .
    @goimports -w $(go list -f '{{{{.Dir}}' ./...)
    @just --unstable --fmt 2> /dev/null

###

[private]
pnpm:
    pnpm i --prefer-offline --prefer-frozen-lockfile --use-stderr
