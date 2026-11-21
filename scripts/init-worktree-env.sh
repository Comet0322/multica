#!/usr/bin/env bash
set -euo pipefail

ENV_FILE="${1:-.env.worktree}"

if [ -f "$ENV_FILE" ] && [ "${FORCE:-0}" != "1" ]; then
  echo "Refusing to overwrite existing $ENV_FILE. Re-run with FORCE=1 if you want to regenerate it."
  exit 1
fi

worktree_name="${WORKTREE_NAME:-$(basename "$PWD")}"
slug="$(printf '%s' "$worktree_name" | tr '[:upper:]' '[:lower:]' | sed 's/[^a-z0-9]/_/g; s/__*/_/g; s/^_//; s/_$//')"
if [ -z "$slug" ]; then
  slug="multica"
fi

hash_value="$(printf '%s' "$PWD" | cksum | awk '{print $1}')"
offset=$((hash_value % 1000))

postgres_db="multica_${slug}_${offset}"
postgres_port=5432
backend_port=$((18080 + offset))
frontend_port=$((13000 + offset))
frontend_origin="http://localhost:${frontend_port}"

# The worktree selects its own database in the existing shared service.
postgres_password="${POSTGRES_PASSWORD:-}"
if [[ -z $postgres_password ]]; then
  common_dir=$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null || true)
  if [[ -n $common_dir && -f ${common_dir%/*}/.env ]]; then
    postgres_password=$(sed -n 's/^POSTGRES_PASSWORD=//p' "${common_dir%/*}/.env" | tail -n 1)
  fi
fi
if [[ -z $postgres_password && -n ${DATABASE_URL:-} ]]; then
  postgres_password=$(node -e '
    try {
      const connection = new URL(process.env.DATABASE_URL);
      if (["postgres:", "postgresql:"].includes(connection.protocol)) {
        process.stdout.write(decodeURIComponent(connection.password));
      }
    } catch {
      process.exitCode = 1;
    }
  ' || true)
fi
if [[ ! $postgres_password =~ ^[a-zA-Z0-9._~-]+$ ]]; then
  echo "Set POSTGRES_PASSWORD to the shared Postgres credential before generating the worktree environment." >&2
  exit 1
fi
jwt_signing_key=$(openssl rand -hex 32)

umask 077
temporary=$(mktemp "${ENV_FILE}.XXXXXX")
trap 'rm -f -- "$temporary"' EXIT
cat > "$temporary" <<EOF
POSTGRES_DB=${postgres_db}
POSTGRES_USER=multica
POSTGRES_PASSWORD=${postgres_password}
POSTGRES_PORT=${postgres_port}
DATABASE_URL=postgres://multica:${postgres_password}@localhost:${postgres_port}/${postgres_db}?sslmode=disable

PORT=${backend_port}
APP_ENV=development
JWT_SECRET=${jwt_signing_key}
MULTICA_DEV_VERIFICATION_CODE=888888
MULTICA_SERVER_URL=ws://localhost:${backend_port}/ws
MULTICA_PUBLIC_URL=http://localhost:${backend_port}
MULTICA_APP_URL=${frontend_origin}

GOOGLE_CLIENT_ID=
GOOGLE_CLIENT_SECRET=
GOOGLE_REDIRECT_URI=${frontend_origin}/auth/callback

FRONTEND_PORT=${frontend_port}
FRONTEND_ORIGIN=${frontend_origin}
NEXT_PUBLIC_API_URL=http://localhost:${backend_port}
NEXT_PUBLIC_WS_URL=ws://localhost:${backend_port}/ws
EOF

if [[ ${FORCE:-0} == 1 ]]; then
  mv -f -- "$temporary" "$ENV_FILE"
else
  ln -- "$temporary" "$ENV_FILE"
fi

echo "Generated $ENV_FILE for worktree '$worktree_name'"
echo "  Shared Postgres: localhost:${postgres_port}"
echo "  Database: ${postgres_db}"
echo "  Backend:  http://localhost:${backend_port}"
echo "  Frontend: ${frontend_origin}"
echo ""
echo "Next steps:"
echo "  make setup-worktree"
echo "  make start-worktree"
