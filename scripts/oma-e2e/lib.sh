# Shared settings and helpers for the OMA end-to-end harness. Sourced by
# up.sh, run.sh and down.sh; not executable on its own.
#
# Everything the harness creates at run time (worktrees of the other repos,
# generated secrets, logs, pid files, ids) lives in $ST, outside git.

set -euo pipefail

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# The Multica checkout this harness lives in, and the directory that holds the
# sibling repositories (../sandbox-service, ../oma-opensandbox-managed, ...).
REPO_ROOT=$(cd "$HERE/../.." && pwd)
SIBLINGS=${OMA_E2E_SIBLINGS:-$(cd "$REPO_ROOT/.." && pwd)}
ST=${OMA_E2E_STATE:-$SIBLINGS/oma-e2e-state}

SANDBOX_SERVICE_REPO=${SANDBOX_SERVICE_REPO:-$SIBLINGS/sandbox-service}
OMA_REPO=${OMA_REPO:-$SIBLINGS/oma-opensandbox-managed}
GITLAB_SIM=${GITLAB_SIM:-$(cd "$SIBLINGS/.." && pwd)/multica-gitlab-sim}
KIND_CLUSTER=${KIND_CLUSTER:-sandbox-dev}
# The kind CLI, or sandbox-manager's stand-in for an existing cluster.
if [ -z "${KIND:-}" ]; then
	if command -v kind >/dev/null; then KIND=kind
	else KIND=$SIBLINGS/sandbox-manager/.claude/skills/verify-sandbox-manager/scripts/kind; fi
fi
ANTHROPIC_KEY_FILE=${ANTHROPIC_KEY_FILE:-$HOME/.config/multica-sandbox/anthropic-key}

# Host ports. Sandbox pods may reach the kind gateway only on 8792 and 8796
# (sandbox-service deploy/dev/up.sh egress-host.yaml), so OMA takes 8792.
OMA_PORT=8792
MULTICA_PORT=${MULTICA_PORT:-28090}
LLM_GW_PORT=${LLM_GW_PORT:-18795}
GITLAB_RELAY_PORT=${GITLAB_RELAY_PORT:-18929}
SANDBOX_GW_FWD_PORT=18091            # sandbox-service config.yaml gateway_host
OMA_PG_PORT=${OMA_PG_PORT:-25443}
MULTICA_PG_PORT=${MULTICA_PG_PORT:-25444}
OMA_PG=oma-e2e-pg
MULTICA_PG=multica-e2e-pg

# The local GitLab (multica-gitlab-sim): its URLs say gitlab.sim:8929; the
# host reaches it at 127.0.0.1:8929.
GIT_HOST=gitlab.sim:8929
GITLAB_LOCAL=http://127.0.0.1:8929
GITLAB_GROUP=company
REPO_ALLOWED=oma-e2e-allowed
REPO_DENIED=oma-e2e-denied

# In-cluster names.
E2E_NS=oma-e2e
SANDBOX_NS=sbx-b
GIT_GW_SVC=git-gateway
GIT_GW_URL=http://$GIT_GW_SVC.$E2E_NS.svc.cluster.local:8080

ts() { date +%H:%M:%S; }
log() { printf '%s %s\n' "$(ts)" "$*" >&2; }
die() { printf '%s FATAL %s\n' "$(ts)" "$*" >&2; exit 1; }
need() { for c in "$@"; do command -v "$c" >/dev/null || die "missing command: $c"; done; }

# wait_until SECONDS DESCRIPTION CMD...: retry CMD every 2 s.
wait_until() {
	local limit=$1 what=$2; shift 2
	local end=$((SECONDS + limit))
	until "$@" >/dev/null 2>&1; do
		[ $SECONDS -lt $end ] || { log "timed out after ${limit}s: $what"; return 1; }
		sleep 2
	done
}

# Generated secret: created once (0600) and reused.
secret() {
	local f=$ST/secrets/$1
	if [ ! -s "$f" ]; then (umask 077 && mkdir -p "$ST/secrets" && openssl rand -hex "${2:-32}" >"$f"); fi
	cat "$f"
}

secret_b64() { # 32 random bytes, base64 (for keys that must decode to 32 bytes)
	local f=$ST/secrets/$1
	if [ ! -s "$f" ]; then (umask 077 && mkdir -p "$ST/secrets" && openssl rand -base64 32 | tr -d '\n' >"$f"); fi
	cat "$f"
}

# kubectl and sandbox-service's scripts use the current context; refuse to
# run anywhere but the kind cluster rather than switch a shared context.
check_context() {
	local want=kind-$KIND_CLUSTER cur; cur=$(kubectl config current-context 2>/dev/null || true)
	[ "$cur" = "$want" ] || die "kubectl context is '$cur', expected '$want' (run: kubectl config use-context $want)"
}

kind_gw() { docker network inspect kind -f '{{range .IPAM.Config}}{{if .Gateway}}{{.Gateway}} {{end}}{{end}}' | tr ' ' '\n' | grep -m1 '\.'; }
kind_node_ip() { docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$KIND_CLUSTER-control-plane"; }

# Background host process in its own session (process group) with a pid file;
# stop_bg signals the whole group, so pnpm -> tsx -> node trees go too.
start_bg() {
	local name=$1; shift
	mkdir -p "$ST/run" "$ST/logs"
	# OMA_E2E_OWNER marks the process as this harness's; stop_bg checks it, so a
	# stale pid file can never signal someone else's process.
	OMA_E2E_OWNER="$ST:$name" setsid nohup "$@" >>"$ST/logs/$name.log" 2>&1 </dev/null &
	echo $! >"$ST/run/$name.pid"
}
owned_bg() { # owned_bg NAME PID: PID carries this harness's owner marker for NAME
	tr '\0' '\n' <"/proc/$2/environ" 2>/dev/null | grep -qxF "OMA_E2E_OWNER=$ST:$1"
}
running_bg() { [ -f "$ST/run/$1.pid" ] && owned_bg "$1" "$(cat "$ST/run/$1.pid")"; }
stop_bg() {
	local f=$ST/run/$1.pid
	[ -f "$f" ] || return 0
	local pid; pid=$(cat "$f")
	if ! owned_bg "$1" "$pid"; then rm -f "$f"; return 0; fi   # gone, or not ours
	if kill -0 -- "-$pid" 2>/dev/null; then
		kill -TERM -- "-$pid" 2>/dev/null || true
		for _ in $(seq 1 15); do kill -0 -- "-$pid" 2>/dev/null || break; sleep 1; done
		kill -KILL -- "-$pid" 2>/dev/null || true
	fi
	rm -f "$f"
}

# State written by up.sh: ids and URLs, no secret values.
state_env() { [ -f "$ST/env" ] || die "no $ST/env: run up.sh first"; . "$ST/env"; }
state_get() { [ -f "$ST/env" ] && (. "$ST/env"; eval "printf %s \"\${$1:-}\"") || true; }
state_set() {
	mkdir -p "$ST"; touch "$ST/env"
	grep -v "^$1=" "$ST/env" >"$ST/env.tmp" || true
	printf '%s=%q\n' "$1" "$2" >>"$ST/env.tmp"
	mv "$ST/env.tmp" "$ST/env"
}

sbx() { # sbx METHOD PATH: sandbox-service API as the oma client (deploy/dev key)
	curl -sS -X "$1" "http://${NODE:-$(kind_node_ip)}:30890$2" -H "OPEN-SANDBOX-API-KEY: $(cat "$ST/src/sandbox-service/deploy/dev/.state/client-oma")"
}
# OMA does not delete a session's sandbox when the session is deleted, and the
# oma runtime has few sandboxes: free the ones whose session is gone.
release_sandboxes() { # release_sandboxes [SESSION_ID...]: all e2e ones when none given
	local live; live=$(oma GET "/v1/sessions?limit=100" | jq -r '.data[].id')
	sbx GET "/v1/sandboxes?limit=100" | jq -r '(.items // .data // [])[] | [.id, (.metadata["oma-session-id"] // "")] | @tsv' |
	while IFS=$'\t' read -r id sid; do
		[ -n "$sid" ] || continue
		if [ $# -gt 0 ]; then printf '%s\n' "$@" | grep -qxF "$sid" || continue
		else printf '%s\n' $live | grep -qxF "$sid" && continue; fi
		sbx DELETE "/v1/sandboxes/$id" >/dev/null 2>&1 && echo "$id"
	done
}
oma() { # oma METHOD PATH [JSON]
	local m=$1 p=$2; shift 2
	curl -sS -X "$m" "http://127.0.0.1:$OMA_PORT$p" -H "authorization: Bearer $(cat "$ST/secrets/oma-api-key")" \
		-H 'content-type: application/json' ${1:+--data-binary "$1"}
}
multica() { # multica METHOD PATH [JSON]  (as the e2e user, in the e2e workspace)
	local m=$1 p=$2; shift 2
	curl -sS -X "$m" "http://127.0.0.1:$MULTICA_PORT$p" -H "authorization: Bearer $(cat "$ST/secrets/multica-jwt")" \
		-H "X-Workspace-ID: ${MULTICA_WORKSPACE_ID:-}" -H 'content-type: application/json' ${1:+--data-binary "$1"}
}

# ensure_model_card MODEL: an OMA model card for MODEL that goes through the LLM gateway.
ensure_model_card() {
	local m=$1 card r
	if oma GET /v1/oma/model_cards | jq -e --arg m "$m" '(if type=="array" then . else (.data // .items // []) end)[] | select(.model_id==$m and .archived_at==null)' >/dev/null; then return 0; fi
	card=$(jq -n --arg m "$m" --arg b "http://127.0.0.1:$LLM_GW_PORT" \
		'{model_id:$m,provider:"ant",api_key:"key-is-held-by-the-llm-gateway",base_url:$b,display_name:"e2e via LLM gateway",
		  custom_headers:{"x-oma-multica-task-id":"{{session.metadata.multica_task_id}}"}}')
	r=$(oma POST /v1/oma/model_cards "$card"); echo "$r" | jq -e '.probe.ok == true' >/dev/null || die "model card $m probe failed: $(echo "$r" | jq -c '{error,probe}')"
	log "OMA model card $m -> LLM gateway"
}
