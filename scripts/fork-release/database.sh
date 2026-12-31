#!/usr/bin/env bash
set -euo pipefail
export POSTGRES_PASSWORD
POSTGRES_PASSWORD=$(openssl rand -hex 24)
id=$(docker run --rm -d -e POSTGRES_PASSWORD -e POSTGRES_USER=multica -e POSTGRES_DB=multica -p 127.0.0.1::5432 pgvector/pgvector@sha256:b513c48566e4777cd3370451400000c78eda6a08131d68f4c31d4a76f27bd8fd)
trap 'docker stop "$id" >/dev/null' EXIT
for i in {1..60}; do
    if docker exec "$id" pg_isready -h 127.0.0.1 -U multica >/dev/null; then break; fi
    sleep 1
done
addr=$(docker port "$id" 5432/tcp)
export DATABASE_URL="postgres://multica:$POSTGRES_PASSWORD@$addr/multica?sslmode=disable"
unset POSTGRES_PASSWORD
cd source/server
go run ./cmd/migrate up
go test -p 4 ./...
