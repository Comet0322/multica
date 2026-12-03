#!/usr/bin/env bash
# Stop everything up.sh started: OMA, Multica, the stand-ins, the port-forward,
# the git gateway namespace, sandbox-service on kind (its down.sh) and the two
# Postgres containers. Port-forwards this harness did not start (for example
# multica-test's) are left alone.
#
# Usage: down.sh [--purge]
#   --purge  also delete the Postgres containers, the worktrees under the state
#            directory and the state directory itself (secrets, logs, ids).
. "$(dirname "$0")/lib.sh"
PURGE=0; [ "${1:-}" = --purge ] && PURGE=1

for p in oma multica llm-gateway gitlab-relay sandbox-gateway-pf; do stop_bg "$p"; done

if [ "$(kubectl config current-context 2>/dev/null)" = "kind-$KIND_CLUSTER" ]; then
	kubectl delete namespace "$E2E_NS" --ignore-not-found --wait=false >/dev/null
	kubectl -n "$SANDBOX_NS" delete networkpolicy oma-e2e-git-gateway-egress --ignore-not-found >/dev/null 2>&1 || true
	owner=$(kubectl get ns sandbox-system -o jsonpath='{.metadata.annotations.oma-e2e/owner}' 2>/dev/null || true)
	if [ "$owner" = "$ST" ] && [ -x "$ST/src/sandbox-service/deploy/dev/down.sh" ]; then
		( cd "$ST/src/sandbox-service" && KIND="$KIND" KIND_CLUSTER="$KIND_CLUSTER" deploy/dev/down.sh ) >"$ST/logs/sandbox-service-down.log" 2>&1 \
			|| log "sandbox-service down.sh failed: $ST/logs/sandbox-service-down.log"
	elif kubectl get ns sandbox-system >/dev/null 2>&1; then
		log "sandbox-service on $KIND_CLUSTER was not deployed by this harness; left running"
	fi
else
	log "kubectl context is not kind-$KIND_CLUSTER; cluster resources not touched"
fi
[ -d "$ST/src/sandbox-service" ] && git -C "$ST/src/sandbox-service" checkout -q -- deploy/dev/oma-pod.yaml 2>/dev/null || true

for c in "$OMA_PG" "$MULTICA_PG"; do docker stop "$c" >/dev/null 2>&1 || true; done

if [ $PURGE = 1 ]; then
	for c in "$OMA_PG" "$MULTICA_PG"; do docker rm -f "$c" >/dev/null 2>&1 || true; done
	[ -d "$ST/src/oma" ] && git -C "$OMA_REPO" worktree remove --force "$ST/src/oma" 2>/dev/null || true
	[ -d "$ST/src/sandbox-service" ] && git -C "$SANDBOX_SERVICE_REPO" worktree remove --force "$ST/src/sandbox-service" 2>/dev/null || true
	rm -rf "$ST"
	log "purged $ST"
fi

# What is still listening on the harness's host ports (should be nothing).
left=$(ss -ltnp 2>/dev/null | grep -E ":($OMA_PORT|$MULTICA_PORT|$LLM_GW_PORT|$GITLAB_RELAY_PORT|$SANDBOX_GW_FWD_PORT) " || true)
if [ -n "$left" ]; then log "still listening:"; echo "$left" >&2; exit 1; fi
log "OMA e2e is down"
