#!/usr/bin/env bash
set -euo pipefail

# A fixed upstream MinIO revision is built outside the candidate.
minio_dir=$PWD/tools/bin
minio_revision=07c3a429bfed433e49018cb0f78a52145d4bedeb
git init -q tools/minio-source
git -C tools/minio-source fetch -q --no-tags --depth=1 https://github.com/minio/minio.git "$minio_revision"
[[ $(git -C tools/minio-source rev-parse FETCH_HEAD) == "$minio_revision" ]]
git -C tools/minio-source checkout -q --detach "$minio_revision"
(cd tools/minio-source && GOTOOLCHAIN=go1.27.1 go build -mod=readonly -o "$minio_dir/minio" .)
export MINIO_ROOT_USER MINIO_ROOT_PASSWORD
MINIO_ROOT_USER=$(openssl rand -hex 12)
MINIO_ROOT_PASSWORD=$(openssl rand -hex 24)
minio_port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
"$minio_dir/minio" server "$PWD/objects" --address "127.0.0.1:$minio_port" >minio.log 2>&1 &
minio_pid=$!
trap 'kill "$minio_pid" 2>/dev/null || true' EXIT
export AWS_ENDPOINT_URL=http://127.0.0.1:$minio_port S3_BUCKET=fork-snapshot S3_USE_PATH_STYLE=true
export AWS_ACCESS_KEY_ID=$MINIO_ROOT_USER AWS_SECRET_ACCESS_KEY=$MINIO_ROOT_PASSWORD
unset MINIO_ROOT_USER MINIO_ROOT_PASSWORD
for _ in {1..30}; do
    if curl -fsS "$AWS_ENDPOINT_URL/minio/health/ready" >/dev/null 2>&1; then break; fi
    sleep 1
done
cp source/server/internal/storage/fork_upgrade_test.go reference/server/internal/storage/fork_upgrade_test.go
(cd reference/server && MULTICA_FORK_STORAGE_TEST=seed go test -p 2 ./internal/storage -run '^TestForkUpgradeObjectStorage$' -count=1) >storage-seed.log 2>&1

(cd source/server && MULTICA_FORK_STORAGE_TEST=check go test -p 2 ./internal/storage -run '^TestForkUpgradeObjectStorage$' -count=1) >storage-check.log 2>&1
echo 'MinIO retained object read passed'
