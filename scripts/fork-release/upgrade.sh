#!/usr/bin/env bash
# Runs only on a disposable Docker host. Uses its own kubeconfig and fresh data.
set -euo pipefail
export KUBECONFIG=$PWD/kubeconfig
kind=$PWD/tools/bin/kind
curl --retry 3 -fsSL https://github.com/kubernetes-sigs/kind/releases/download/v0.31.0/kind-linux-amd64 -o "$kind"
echo "eb244cbafcc157dff60cf68693c14c9a75c4e6e6fedaf9cd71c58117cb93e3fa  $kind" | sha256sum -c -
chmod +x "$kind"
curl --retry 3 -fsSL https://get.helm.sh/helm-v3.18.4-linux-amd64.tar.gz -o helm.tgz
echo 'f8180838c23d7c7d797b208861fecb591d9ce1690d8704ed1e4cb8e2add966c1  helm.tgz' | sha256sum -c -
tar -xzf helm.tgz linux-amd64/helm
helm=$PWD/linux-amd64/helm
cluster="fork-$(openssl rand -hex 6)"
db_container=
minio_pid=
cleanup() {
    [[ -z $minio_pid ]] || kill "$minio_pid" 2>/dev/null || true
    [[ -z $db_container ]] || docker rm -f "$db_container" >/dev/null || true
    "$kind" delete cluster --name "$cluster" >/dev/null || true
}
trap cleanup EXIT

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
export AWS_ENDPOINT_URL=http://127.0.0.1:$minio_port S3_BUCKET=fork-snapshot S3_USE_PATH_STYLE=true
export AWS_ACCESS_KEY_ID=$MINIO_ROOT_USER AWS_SECRET_ACCESS_KEY=$MINIO_ROOT_PASSWORD
unset MINIO_ROOT_USER MINIO_ROOT_PASSWORD
for _ in {1..30}; do
    if curl -fsS "$AWS_ENDPOINT_URL/minio/health/ready" >/dev/null 2>&1; then break; fi
    sleep 1
done
(cd source/server && MULTICA_FORK_STORAGE_TEST=seed go test -p 2 ./internal/storage -run '^TestForkUpgradeObjectStorage$' -count=1) >storage-seed.log 2>&1

"$kind" create cluster --name "$cluster" --image kindest/node:v1.35.0@sha256:452d707d4862f52530247495d180205e029056831160e22870e37e3f6c1ac31f --wait 140s
export POSTGRES_PASSWORD
POSTGRES_PASSWORD=$(openssl rand -hex 24)
db_container=$(docker run --rm -d --network kind --network-alias "$cluster-db"     -e POSTGRES_PASSWORD -e POSTGRES_USER=multica -e POSTGRES_DB=multica     pgvector/pgvector@sha256:b513c48566e4777cd3370451400000c78eda6a08131d68f4c31d4a76f27bd8fd)
for _ in {1..60}; do
    if docker exec "$db_container" pg_isready -h 127.0.0.1 -U multica >/dev/null; then break; fi
    sleep 1
done
docker exec "$db_container" psql -U multica -v ON_ERROR_STOP=1 -c     "CREATE TABLE fork_upgrade_marker (value text NOT NULL); INSERT INTO fork_upgrade_marker VALUES ('retained before upgrade');" >/dev/null
# CoreDNS does not resolve the Docker alias on all Docker distributions.
db_ip=$(docker inspect --format '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$db_container")
jwt=$(openssl rand -hex 32)
kubectl create secret generic external-settings     --from-literal="DATABASE_URL=postgres://multica:$POSTGRES_PASSWORD@$db_ip:5432/multica?sslmode=disable"     --from-literal="JWT_SECRET=$jwt" >/dev/null
unset POSTGRES_PASSWORD jwt
candidate=$(git -C source rev-parse --short=12 HEAD)
backend="fork-ci-backend:$candidate"
docker build -f source/Dockerfile -t "$backend" source >backend.log 2>&1
"$kind" load docker-image --name "$cluster" "$backend" "$1"
"$helm" upgrade --install probe source/deploy/helm/multica --wait --timeout 12m     --set postgres.external.enabled=true --set existingSecret=external-settings     --set backend.config.s3Bucket="$S3_BUCKET" --set collab.enabled=false     --set-string images.backend.repository=fork-ci-backend --set-string images.backend.tag="$candidate"     --set-string images.frontend.repository=fork-ci-web --set-string images.frontend.tag="$candidate"
[[ $(kubectl get --raw /api/v1/namespaces/default/services/http:probe-backend:http/proxy/healthz) == *ok* ]]
[[ $(docker exec "$db_container" psql -U multica -Atc 'SELECT value FROM fork_upgrade_marker') == 'retained before upgrade' ]]
(cd source/server && MULTICA_FORK_STORAGE_TEST=check go test -p 2 ./internal/storage -run '^TestForkUpgradeObjectStorage$' -count=1) >storage-check.log 2>&1
echo 'kind readiness, backend health, PostgreSQL upgrade and MinIO object read passed'
