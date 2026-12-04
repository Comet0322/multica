#!/usr/bin/env bash
# Bring up the whole OMA path on kind:
#   sandbox-service (kind) <- OMA (host, fork stack) <- Multica server (host)
#   + sandbox image, git gateway stand-in (in cluster), LLM gateway stand-in (host).
#
# Usage: up.sh [MULTICA_WORKTREE] [--take-kind]
#   MULTICA_WORKTREE  Multica checkout to build the server from (default ../multica-oma-runtime).
#   --take-kind       deploy even though sandbox-service is already on the cluster and
#                     was not deployed by this harness (coordinate first: kind is shared).
# Environment overrides: OMA_E2E_STATE, OMA_E2E_OMA_REF, OMA_E2E_SANDBOX_SERVICE_REF,
# OMA_E2E_TASK_CONTEXT_FAKE (default 1), KIND, KIND_CLUSTER, ANTHROPIC_KEY_FILE.
# Rerunnable: each step reuses what is already there.
. "$(dirname "$0")/lib.sh"

MULTICA_SRC=${OMA_E2E_MULTICA:-$SIBLINGS/multica-oma-runtime}
TAKE_KIND=0
for a in "$@"; do
	case $a in
	--take-kind) TAKE_KIND=1 ;;
	-h|--help) sed -n '2,13p' "$0"; exit 0 ;;
	*) MULTICA_SRC=$(cd "$a" && pwd) ;;
	esac
done

need docker kubectl node pnpm go jq curl git openssl setsid
[ -s "$ANTHROPIC_KEY_FILE" ] || die "model key file $ANTHROPIC_KEY_FILE is missing (the key only, mode 0600)"
[ -d "$MULTICA_SRC/server" ] || die "$MULTICA_SRC is not a Multica checkout"
[ -s "$GITLAB_SIM/secrets/root.token" ] && [ -s "$GITLAB_SIM/secrets/agent.token" ] || die "GitLab sim tokens not found under $GITLAB_SIM/secrets"
curl -fsS -o /dev/null "$GITLAB_LOCAL/-/readiness" 2>/dev/null || curl -fsS -o /dev/null "$GITLAB_LOCAL/users/sign_in" || die "GitLab is not answering at $GITLAB_LOCAL"
"$KIND" get clusters | grep -qx "$KIND_CLUSTER" || die "kind cluster $KIND_CLUSTER not found"
check_context
mkdir -p "$ST"/{src,secrets,run,logs,image}; chmod 700 "$ST" "$ST/secrets"

# ── kind ownership ────────────────────────────────────────────────────────
owner=$(kubectl get ns sandbox-system -o jsonpath='{.metadata.annotations.oma-e2e/owner}' 2>/dev/null || true)
if kubectl get ns sandbox-system >/dev/null 2>&1 && [ "$owner" != "$ST" ] && [ $TAKE_KIND = 0 ]; then
	die "sandbox-service is already deployed on $KIND_CLUSTER by someone else; agree on kind first, then rerun with --take-kind"
fi

# ── refs ──────────────────────────────────────────────────────────────────
newest_of() { # newest_of REPO REF... -> the ref with the latest commit date
	local repo=$1; shift
	for r in "$@"; do git -C "$repo" rev-parse -q --verify "$r^{commit}" >/dev/null && printf '%s %s\n' "$(git -C "$repo" log -1 --format=%ct "$r")" "$r"; done | sort -rn | head -1 | cut -d' ' -f2
}
SS_REF=${OMA_E2E_SANDBOX_SERVICE_REF:-$(newest_of "$SANDBOX_SERVICE_REPO" resolve main)}
OMA_REF=${OMA_E2E_OMA_REF:-$(git -C "$OMA_REPO" for-each-ref --sort=-committerdate --format='%(refname:short)' refs/heads | grep -vx main | head -1)}
SS_SHA=$(git -C "$SANDBOX_SERVICE_REPO" rev-parse "$SS_REF^{commit}")
OMA_SHA=$(git -C "$OMA_REPO" rev-parse "$OMA_REF^{commit}")
MULTICA_SHA=$(git -C "$MULTICA_SRC" rev-parse HEAD)
log "sandbox-service $SS_REF ${SS_SHA:0:9}; OMA $OMA_REF ${OMA_SHA:0:9}; Multica $(git -C "$MULTICA_SRC" branch --show-current) ${MULTICA_SHA:0:9}$(git -C "$MULTICA_SRC" diff --quiet HEAD || echo ' (dirty)')"

worktree_at() { # worktree_at REPO DIR SHA: a detached worktree of REPO at SHA in DIR
	local repo=$1 dir=$2 sha=$3
	if [ -d "$dir/.git" ] || [ -f "$dir/.git" ]; then
		[ "$(git -C "$dir" rev-parse HEAD)" = "$sha" ] && return 0
		git -C "$dir" checkout -q --detach -f "$sha"
	else
		git -C "$repo" worktree add -q --detach "$dir" "$sha"
	fi
}

# ── OMA build ─────────────────────────────────────────────────────────────
OMA_SRC=$ST/src/oma
worktree_at "$OMA_REPO" "$OMA_SRC" "$OMA_SHA"
if [ ! -f "$OMA_SRC/.oma-e2e-built-$OMA_SHA" ]; then
	log "OMA: pnpm install and runner build (first time for this commit takes a few minutes)"
	( cd "$OMA_SRC" && git checkout -q -- package.json pnpm-lock.yaml 2>/dev/null || true
	  pnpm install --frozen-lockfile
	  # Optional peer of the OpenSandbox adapter; not installed by default.
	  pnpm add -w '@alibaba-group/opensandbox@1.2.1'
	  pnpm --filter @open-managed-agents/harness-runtime-acp build ) >"$ST/logs/oma-build.log" 2>&1 || die "OMA build failed: $ST/logs/oma-build.log"
	rm -f "$OMA_SRC"/.oma-e2e-built-*; touch "$OMA_SRC/.oma-e2e-built-$OMA_SHA"
fi

# ── sandbox image ─────────────────────────────────────────────────────────
IMG=oma-e2e-sandbox:${OMA_SHA:0:12}
cp "$HERE/image/Dockerfile" "$ST/image/Dockerfile"
cp "$OMA_SRC/packages/sandbox-adapter-opensandbox/template/managed-launcher.mjs" "$ST/image/"
cp "$OMA_SRC/packages/harness-runtime-acp/dist/node-work-item-cli.js" "$ST/image/"
log "image $IMG"
docker build -q -t "$IMG" --build-arg "GIT_GATEWAY_URL=$GIT_GW_URL" --build-arg "GIT_HOST=$GIT_HOST" "$ST/image" >"$ST/logs/image-build.log" 2>&1 \
	|| die "image build failed: $ST/logs/image-build.log"

# ── sandbox-service on kind ───────────────────────────────────────────────
SS_SRC=$ST/src/sandbox-service
worktree_at "$SANDBOX_SERVICE_REPO" "$SS_SRC" "$SS_SHA"
# The oma runtime's image must equal OMA's SANDBOX_IMAGE (only in this worktree).
sed -i -E "s|^( +image: ).*$|\1$IMG|" "$SS_SRC/deploy/dev/oma-pod.yaml"
# A cluster deployed from another checkout holds that checkout's Postgres password
# and keys: this worktree's generated secrets would not match, and the new pods
# would crash-loop on "password authentication failed". --take-kind starts clean.
if kubectl get ns sandbox-system >/dev/null 2>&1 && [ "$owner" != "$ST" ]; then
	log "sandbox-service: removing the deployment of another checkout (--take-kind)"
	( cd "$SS_SRC" && deploy/dev/down.sh ) >"$ST/logs/sandbox-service-takeover.log" 2>&1 || die "takeover failed: $ST/logs/sandbox-service-takeover.log"
fi
log "sandbox-service: deploy/dev/up.sh"
( cd "$SS_SRC" && KIND="$KIND" KIND_CLUSTER="$KIND_CLUSTER" deploy/dev/up.sh ) >"$ST/logs/sandbox-service-up.log" 2>&1 \
	|| die "sandbox-service up failed: $ST/logs/sandbox-service-up.log"
kubectl annotate ns sandbox-system "oma-e2e/owner=$ST" --overwrite >/dev/null
"$KIND" load docker-image --name "$KIND_CLUSTER" "$IMG" >/dev/null
kubectl -n "$SANDBOX_NS" delete pods -l sandbox-service/runtime=oma --wait=false >/dev/null 2>&1 || true
kubectl -n sandbox-system rollout status deploy/sandbox-service --timeout=180s >/dev/null
GW=$(kind_gw); NODE=$(kind_node_ip)
stop_bg sandbox-gateway-pf
start_bg sandbox-gateway-pf kubectl -n sandbox-system port-forward svc/sandbox-gateway "$SANDBOX_GW_FWD_PORT:8081"
wait_until 30 "sandbox gateway port-forward" bash -c "exec 3<>/dev/tcp/127.0.0.1/$SANDBOX_GW_FWD_PORT"

# ── Postgres for OMA and Multica ──────────────────────────────────────────
pg_up() { # pg_up NAME IMAGE PORT USER PASSWORD
	if ! docker inspect "$1" >/dev/null 2>&1; then
		docker run -d --name "$1" -e "POSTGRES_USER=$4" -e "POSTGRES_PASSWORD=$5" -e "POSTGRES_DB=$4" -p "127.0.0.1:$3:5432" "$2" >/dev/null
	else docker start "$1" >/dev/null; fi
	wait_until 60 "$1 ready" docker exec "$1" pg_isready -U "$4" -d "$4"
}
pg_up "$OMA_PG" postgres:16-alpine "$OMA_PG_PORT" oma "$(secret oma-pg-password 16)"
pg_up "$MULTICA_PG" pgvector/pgvector:pg17 "$MULTICA_PG_PORT" multica "$(secret multica-pg-password 16)"

# ── GitLab: the two e2e repositories ──────────────────────────────────────
gl() { curl -fsS -H "PRIVATE-TOKEN: $(cat "$GITLAB_SIM/secrets/root.token")" -H 'content-type: application/json' "$@"; }
group_id=$(gl "$GITLAB_LOCAL/api/v4/groups/$GITLAB_GROUP" | jq -r .id)
bot_id=$(curl -fsS -H "PRIVATE-TOKEN: $(cat "$GITLAB_SIM/secrets/agent.token")" "$GITLAB_LOCAL/api/v4/user" | jq -r .id)
for repo in "$REPO_ALLOWED" "$REPO_DENIED"; do
	pid=$(gl "$GITLAB_LOCAL/api/v4/projects/$GITLAB_GROUP%2F$repo" 2>/dev/null | jq -r .id || true)
	if [ -z "$pid" ] || [ "$pid" = null ]; then
		pid=$(gl -X POST "$GITLAB_LOCAL/api/v4/projects" -d "{\"name\":\"$repo\",\"path\":\"$repo\",\"namespace_id\":$group_id,\"initialize_with_readme\":true,\"visibility\":\"private\"}" | jq -r .id)
		log "GitLab: created $GITLAB_GROUP/$repo ($pid)"
	fi
	gl -X POST "$GITLAB_LOCAL/api/v4/projects/$pid/members" -d "{\"user_id\":$bot_id,\"access_level\":30}" >/dev/null 2>&1 || true
done

# ── host stand-ins ────────────────────────────────────────────────────────
stop_bg gitlab-relay; stop_bg llm-gateway
start_bg gitlab-relay node "$HERE/gateways/tcp-relay.mjs" "$GW" "$GITLAB_RELAY_PORT" 127.0.0.1 8929
start_bg llm-gateway env "ANTHROPIC_KEY_FILE=$ANTHROPIC_KEY_FILE" "PORT=$LLM_GW_PORT" node "$HERE/gateways/llm-gateway.mjs"
wait_until 20 "gitlab relay" bash -c "exec 3<>/dev/tcp/$GW/$GITLAB_RELAY_PORT"
wait_until 20 "llm gateway" bash -c "exec 3<>/dev/tcp/127.0.0.1/$LLM_GW_PORT"

# ── OMA server ────────────────────────────────────────────────────────────
(umask 077; cat >"$ST/oma.env" <<EOF
PORT=$OMA_PORT
PUBLIC_BASE_URL=http://$GW:$OMA_PORT
DATABASE_URL=postgres://oma:$(secret oma-pg-password 16)@127.0.0.1:$OMA_PG_PORT/oma
SANDBOX_WORKDIR=$ST/oma-data/sandboxes
MEMORY_BLOB_DIR=$ST/oma-data/memory-blobs
FILES_BLOB_DIR=$ST/oma-data/files-blobs
SESSION_OUTPUTS_DIR=$ST/oma-data/session-outputs
BETTER_AUTH_SECRET=$(secret oma-better-auth)
PLATFORM_ROOT_SECRET=$(secret oma-platform-root)
SANDBOX_PROVIDER=opensandbox
OPENSANDBOX_DOMAIN=$NODE:30890
OPENSANDBOX_RUNTIME=kubernetes
OPENSANDBOX_API_KEY=$(cat "$SS_SRC/deploy/dev/.state/client-oma")
OPENSANDBOX_MANAGED_LAUNCHER=/opt/oma-managed/launcher.mjs
SANDBOX_IMAGE=$IMG
OPENMA_WORK_RUNNER_COMMAND=/usr/local/bin/node
OPENMA_WORK_RUNNER_ARGS='["/opt/oma-managed/worker/node-work-item-cli.js"]'
OPENMA_ACP_HARNESSES='[{"id":"claude-acp","version":"0.94.0","command":"/usr/local/bin/node","args":["/usr/local/lib/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js"]}]'
EOF
)
stop_bg oma
start_bg oma bash -c "cd '$OMA_SRC' && set -a && . '$ST/oma.env' && set +a && exec pnpm --filter @open-managed-agents/main-node start"
wait_until 120 "OMA health" curl -fsS "http://127.0.0.1:$OMA_PORT/health" || die "OMA did not start: $ST/logs/oma.log"

# OMA user, API key, model card (through the LLM gateway), environment, agent.
O=http://127.0.0.1:$OMA_PORT
if [ ! -s "$ST/secrets/oma-api-key" ]; then
	jar=$ST/run/oma-cookies; pw=$(secret oma-user-password 16)
	body="{\"email\":\"e2e@example.test\",\"password\":\"$pw\",\"name\":\"OMA e2e\"}"
	curl -fsS -c "$jar" -H "origin: $O" -H 'content-type: application/json' -X POST "$O/auth/sign-up/email" -d "$body" >/dev/null 2>&1 \
		|| curl -fsS -c "$jar" -H "origin: $O" -H 'content-type: application/json' -X POST "$O/auth/sign-in/email" -d "$body" >/dev/null
	key=$(curl -fsS -b "$jar" -H "origin: $O" -H 'content-type: application/json' -X POST "$O/v1/oma/api_keys" -d '{"name":"oma-e2e"}' | jq -r .key)
	[ -n "$key" ] && [ "$key" != null ] || die "could not mint an OMA API key"
	(umask 077; printf '%s' "$key" >"$ST/secrets/oma-api-key"); rm -f "$jar"
fi
MODEL=${OMA_E2E_MODEL:-claude-sonnet-5-5}
ensure_model_card "$MODEL"
OMA_ENV_ID=$(state_get OMA_ENV_ID); OMA_AGENT_ID=$(state_get OMA_AGENT_ID)   # only these two survive a rerun
if [ -z "${OMA_ENV_ID:-}" ] || [ "$(oma GET "/v1/environments/$OMA_ENV_ID" | jq -r .id)" != "$OMA_ENV_ID" ]; then
	OMA_ENV_ID=$(oma POST /v1/environments '{"name":"oma-e2e","config":{"type":"cloud","networking":{"type":"unrestricted"}}}' | jq -r .id)
fi
agent_body=$(jq -n --arg m "$MODEL" '{name:"oma-e2e claude-code",model:$m,
	system:"You are a coding agent working on Multica issues. Be brief.",
	tools:[{type:"agent_toolset_20260401",default_config:{permission_policy:{type:"always_allow"}}}],
	_oma:{harness:"acp-sandbox",acp:{agent:{id:"claude-acp",command:"/usr/local/bin/node",
	  args:["/usr/local/lib/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js"],
	  env:{CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC:"1"}}}}}')
if [ -z "${OMA_AGENT_ID:-}" ] || [ "$(oma GET "/v1/agents/$OMA_AGENT_ID" | jq -r .id)" != "$OMA_AGENT_ID" ]; then
	OMA_AGENT_ID=$(oma POST /v1/agents "$agent_body" | jq -r .id)
fi

# ── Multica server ────────────────────────────────────────────────────────
log "Multica: build from $MULTICA_SRC"
mkdir -p "$ST/multica-bin"
# /api/mcp runs the CLI that sits next to the server binary, so build it too.
( cd "$MULTICA_SRC/server" && go build -o "$ST/multica-bin/server" ./cmd/server && go build -o "$ST/multica-bin/migrate" ./cmd/migrate \
	  && go build -o "$ST/multica-bin/multica" ./cmd/multica ) \
	>"$ST/logs/multica-build.log" 2>&1 || die "Multica build failed: $ST/logs/multica-build.log"
TC_KEY=$(secret task-context-key)
(umask 077; cat >"$ST/multica.env" <<EOF
DATABASE_URL=postgres://multica:$(secret multica-pg-password 16)@127.0.0.1:$MULTICA_PG_PORT/multica?sslmode=disable
PORT=$MULTICA_PORT
JWT_SECRET=$(secret multica-jwt-secret)
MULTICA_VCS_SECRET_KEY=$(secret_b64 multica-vcs-key)
MULTICA_DEV_VERIFICATION_CODE=888888
FRONTEND_ORIGIN=http://localhost:$MULTICA_PORT
MULTICA_APP_URL=http://localhost:$MULTICA_PORT
# PR6: Multica MCP for OMA sessions is <MULTICA_PUBLIC_URL>/api/mcp; OMA's MCP
# proxy runs on the host, so loopback reaches it.
MULTICA_PUBLIC_URL=http://127.0.0.1:$MULTICA_PORT
# Attachments (scenario h): the local file store, not ./data/uploads of whatever directory up.sh ran in.
LOCAL_UPLOAD_DIR=$ST/multica-uploads
LOCAL_UPLOAD_BASE_URL=http://127.0.0.1:$MULTICA_PORT
MULTICA_TASK_CONTEXT_SERVICE_KEYS=$(printf '%s' "$TC_KEY" | sha256sum | cut -d' ' -f1)
EOF
)
# migrate finds the migrations directory from its working directory: run it in the checkout being built.
( cd "$MULTICA_SRC/server" && set -a && . "$ST/multica.env" && set +a && "$ST/multica-bin/migrate" up ) >"$ST/logs/multica-migrate.log" 2>&1 || die "Multica migrate failed: $ST/logs/multica-migrate.log"
stop_bg multica
start_bg multica bash -c "set -a && . '$ST/multica.env' && set +a && exec '$ST/multica-bin/server'"
wait_until 60 "Multica health" curl -fsS "http://127.0.0.1:$MULTICA_PORT/health" || die "Multica did not start: $ST/logs/multica.log"

M=http://127.0.0.1:$MULTICA_PORT
curl -fsS -X POST "$M/auth/send-code" -H 'content-type: application/json' -d '{"email":"e2e@example.test"}' >/dev/null
jwt=$(curl -fsS -X POST "$M/auth/verify-code" -H 'content-type: application/json' -d '{"email":"e2e@example.test","code":"888888"}' | jq -r .token)
(umask 077; printf '%s' "$jwt" >"$ST/secrets/multica-jwt")
MULTICA_WORKSPACE_ID=$(multica GET /api/workspaces | jq -r '(if type=="array" then . else (.data // .items // .projects // .agents // .runtimes // .workspaces // []) end)[] | select(.slug=="oma-e2e") | .id' | head -1)
[ -n "$MULTICA_WORKSPACE_ID" ] || MULTICA_WORKSPACE_ID=$(multica POST /api/workspaces '{"name":"OMA e2e","slug":"oma-e2e"}' | jq -r .id)
REPO_ALLOWED_URL=http://$GIT_HOST/$GITLAB_GROUP/$REPO_ALLOWED.git
REPO_DENIED_URL=http://$GIT_HOST/$GITLAB_GROUP/$REPO_DENIED.git
MULTICA_PROJECT_ID=$(multica GET /api/projects | jq -r '(if type=="array" then . else (.data // .items // .projects // .agents // .runtimes // .workspaces // []) end)[] | select(.title=="OMA e2e") | .id' | head -1)
if [ -z "$MULTICA_PROJECT_ID" ]; then
	MULTICA_PROJECT_ID=$(multica POST /api/projects '{"title":"OMA e2e","status":"in_progress","priority":"medium"}' | jq -r .id)
	multica POST "/api/projects/$MULTICA_PROJECT_ID/resources" \
		"{\"resource_type\":\"github_repo\",\"resource_ref\":{\"url\":\"$REPO_ALLOWED_URL\"},\"label\":\"$REPO_ALLOWED\"}" >/dev/null
fi

# ── connect the workspace to OMA (PR3) ────────────────────────────────────
# PR3's connection API (admin-only). Overridable; {ws}, {base_url}, {api_key}
# and {environment_id} are substituted. A Multica without PR3 answers 404,
# which is logged and leaves scenarios to --direct.
OMA_E2E_CONNECT_ROUTE=${OMA_E2E_CONNECT_ROUTE-'PUT /api/workspaces/{ws}/open-managed-agents'}
OMA_E2E_CONNECT_BODY=${OMA_E2E_CONNECT_BODY-'{"name":"OMA e2e","base_url":"{base_url}","api_key":"{api_key}","environment_id":"{environment_id}","max_concurrency":4}'}
if [ -n "${OMA_E2E_CONNECT_ROUTE:-}" ]; then
	read -r cm cp <<<"$OMA_E2E_CONNECT_ROUTE"
	cp=${cp//\{ws\}/$MULTICA_WORKSPACE_ID}
	cb=${OMA_E2E_CONNECT_BODY//\{base_url\}/http://127.0.0.1:$OMA_PORT/v1}
	cb=${cb//\{environment_id\}/$OMA_ENV_ID}
	cb=${cb//\{api_key\}/$(cat "$ST/secrets/oma-api-key")}
	code=$(curl -s -o "$ST/logs/oma-connect.json" -w '%{http_code}' -X "$cm" "$M$cp" -H "authorization: Bearer $(cat "$ST/secrets/multica-jwt")" \
		-H "X-Workspace-ID: $MULTICA_WORKSPACE_ID" -H 'content-type: application/json' --data-binary "$cb")
	log "OMA connection $cm $cp: HTTP $code $(jq -c '{runtime_id, error}' "$ST/logs/oma-connect.json" 2>/dev/null)"
else
	log "OMA connection: skipped (PR3 API not defined yet; set OMA_E2E_CONNECT_ROUTE/OMA_E2E_CONNECT_BODY)"
fi

# ── git gateway in the cluster ────────────────────────────────────────────
kubectl create namespace "$E2E_NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$E2E_NS" create secret generic git-gateway-secrets \
	--from-file=bot-token="$GITLAB_SIM/secrets/agent.token" \
	--from-file=resolver-key="$SS_SRC/deploy/dev/.state/client-resolver" \
	--from-file=oma-key="$ST/secrets/oma-api-key" \
	--from-file=task-context-key="$ST/secrets/task-context-key" \
	--dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$E2E_NS" create configmap git-gateway-script --from-file="$HERE/gateways/git-gateway.mjs" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
sed -e "s|@E2E_NS@|$E2E_NS|g" -e "s|@SANDBOX_NS@|$SANDBOX_NS|g" -e "s|@GIT_GW_SVC@|$GIT_GW_SVC|g" \
	-e "s|@GIT_HOST@|$GIT_HOST|g" -e "s|@UPSTREAM@|http://$GW:$GITLAB_RELAY_PORT|g" \
	-e "s|@OMA_API@|http://$GW:$OMA_PORT|g" -e "s|@MULTICA_API@|http://$GW:$MULTICA_PORT|g" \
	-e "s|@TASK_CONTEXT_FAKE@|${OMA_E2E_TASK_CONTEXT_FAKE:-1}|g" \
	-e "s|@SCRIPT_SHA@|$(sha256sum "$HERE/gateways/git-gateway.mjs" | cut -c1-12)|g" \
	"$HERE/k8s/git-gateway.yaml.in" | kubectl apply -f - >/dev/null
kubectl -n "$E2E_NS" rollout status deploy/git-gateway --timeout=120s >/dev/null || die "git gateway not ready: kubectl -n $E2E_NS logs deploy/git-gateway"

# ── state ─────────────────────────────────────────────────────────────────
for kv in "GW=$GW" "NODE=$NODE" "IMG=$IMG" "OMA_REF=$OMA_REF" "OMA_SHA=$OMA_SHA" "SS_REF=$SS_REF" "SS_SHA=$SS_SHA" \
	"MULTICA_SRC=$MULTICA_SRC" "MULTICA_SHA=$MULTICA_SHA" "OMA_ENV_ID=$OMA_ENV_ID" "OMA_AGENT_ID=$OMA_AGENT_ID" \
	"MULTICA_WORKSPACE_ID=$MULTICA_WORKSPACE_ID" "MULTICA_PROJECT_ID=$MULTICA_PROJECT_ID" \
	"REPO_ALLOWED_URL=$REPO_ALLOWED_URL" "REPO_DENIED_URL=$REPO_DENIED_URL"; do state_set "${kv%%=*}" "${kv#*=}"; done

oma_runtime=$(multica GET "/api/workspaces/$MULTICA_WORKSPACE_ID/open-managed-agents" 2>/dev/null | jq -r '.runtime_id // empty' 2>/dev/null)
[ -n "$oma_runtime" ] || oma_runtime=$(multica GET /api/runtimes 2>/dev/null | jq -r '(if type=="array" then . else (.data // .items // .projects // .agents // .runtimes // .workspaces // []) end)[] | select(.provider=="open_managed_agents") | .id' 2>/dev/null | head -1 || true)
cat <<EOF

OMA e2e is up.
  sandbox-service  $SS_REF ${SS_SHA:0:9}   API http://$NODE:30890, gateway 127.0.0.1:$SANDBOX_GW_FWD_PORT
  OMA              $OMA_REF ${OMA_SHA:0:9}   http://127.0.0.1:$OMA_PORT (pods: http://$GW:$OMA_PORT)  agent $OMA_AGENT_ID  env $OMA_ENV_ID
  sandbox image    $IMG
  Multica          ${MULTICA_SHA:0:9}   http://127.0.0.1:$MULTICA_PORT  workspace $MULTICA_WORKSPACE_ID  project $MULTICA_PROJECT_ID
  git gateway      $GIT_GW_URL  (task context: $([ "${OMA_E2E_TASK_CONTEXT_FAKE:-1}" = 1 ] && echo "Multica, or fake from session metadata" || echo Multica))
  LLM gateway      http://127.0.0.1:$LLM_GW_PORT
  repositories     allowed $REPO_ALLOWED_URL   denied $REPO_DENIED_URL
  Multica runtime  ${oma_runtime:-none with provider open_managed_agents (scenarios a-f without --direct need PR3)}
Logs: $ST/logs   State: $ST/env
EOF
