#!/usr/bin/env bash
# Run one scenario against what up.sh brought up and print PASS or FAIL with
# the evidence lines. Exit status 0 on PASS, 1 on FAIL.
#
# Usage: run.sh <a|b|c|d|e|f> [--direct]
#   a  issue -> in_review with the agent's comment; time to in_review <= 30 s (baseline 15 s)
#   b  follow-up comment reuses the OMA session
#   c  cancel stops the sandbox's processes
#   d  the agent's Bash environment holds no task token (mat_), provider key or OMA API key
#   e  clone of a project repository goes through the git gateway (logged with the pod IP);
#      a repository outside the project is refused
#   f  the LLM gateway received x-oma-multica-task-id
#   --direct  drive OMA sessions directly instead of a Multica issue (no open_managed_agents
#             provider needed); multica_task_id is a generated UUID and, for e, the task
#             context comes from session metadata (the git gateway's fake mode).
. "$(dirname "$0")/lib.sh"
state_env
SCEN=${1:-}; DIRECT=0; [ "${2:-}" = --direct ] && DIRECT=1
case $SCEN in a|b|c|d|e|f) ;; *) sed -n '2,17p' "$0"; exit 2 ;; esac
check_context

EVID=(); ev() { EVID+=("$*"); }
finish() { # finish PASS|FAIL REASON
	printf '%s %s%s: %s\n' "$1" "$SCEN" "$([ $DIRECT = 1 ] && echo ' (direct)')" "$2"
	for l in "${EVID[@]}"; do printf '  %s\n' "$l"; done
	[ "$1" = PASS ]
}
fail() { finish FAIL "$*"; exit 1; }
uuid() { cat /proc/sys/kernel/random/uuid; }
RUN_START=$(date -u +%Y-%m-%dT%H:%M:%S)
# Sessions this run created are deleted on exit: an idle session keeps its
# sandbox, and the oma runtime has few (max 4 on dev).
CREATED=$(mktemp)
cleanup() {
	set +eu
	while read -r s; do oma DELETE "/v1/sessions/$s" >/dev/null 2>&1 || true; done <"$CREATED"
	[ -s "$CREATED" ] && release_sandboxes $(cat "$CREATED") >/dev/null 2>&1 || true
	rm -f "$CREATED"
}
trap cleanup EXIT

# ── OMA helpers ───────────────────────────────────────────────────────────
new_session() { # new_session METADATA_JSON -> session id
	local body; body=$(jq -n --arg a "$OMA_AGENT_ID" --arg e "$OMA_ENV_ID" --arg t "e2e-$SCEN" --argjson m "$1" \
		'{agent:$a,environment_id:$e,title:$t,metadata:$m}')
	local id; id=$(oma POST /v1/sessions "$body" | jq -r '.id // empty')
	[ -n "$id" ] && echo "$id" >>"$CREATED" && echo "$id"
}
events() { oma GET "/v1/sessions/$1/events?limit=200&order=asc"; }
idle_count() { events "$1" | jq '[.data[] | select(.type=="session.status_idle" or .type=="session.status_terminated")] | length'; }
send() { # send SID TEXT
	jq -n --arg t "$2" '{events:[{type:"user.message",content:[{type:"text",text:$t}]}]}' | oma POST "/v1/sessions/$1/events" "$(cat)" >/dev/null
}
wait_turn() { # wait_turn SID PREV_IDLE_COUNT TIMEOUT -> 0 when a new idle/terminated event appears
	local end=$((SECONDS + $3))
	while [ $SECONDS -lt $end ]; do [ "$(idle_count "$1")" -gt "$2" ] && return 0; sleep 2; done
	return 1
}
last_stop() { events "$1" | jq -r '[.data[] | select(.type=="session.status_idle" or .type=="session.status_terminated")] | last | (.stop_reason.type // .type)'; }
last_message() { events "$1" | jq -r '[.data[] | select(.type=="agent.message")] | last | (.content // []) | map(.text // "") | join(" ")'; }
turn() { # turn SID TEXT TIMEOUT: send and wait; prints the stop reason
	local before; before=$(idle_count "$1"); send "$1" "$2"
	wait_turn "$1" "$before" "${3:-180}" || { echo timeout; return; }
	last_stop "$1"
}

# ── sandbox pod helpers ───────────────────────────────────────────────────
oma_pods() { kubectl -n "$SANDBOX_NS" get pods -l sandbox-service/runtime=oma -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}'; }
pod_exec() { kubectl -n "$SANDBOX_NS" exec "$1" -c workspace -- sh -c "$2"; }
pod_for_session() { # the pod whose launcher state records SID
	for p in $(oma_pods); do
		pod_exec "$p" 'cat /tmp/oma-managed-state/state.json 2>/dev/null' | jq -e --arg s "$1" 'any(.records[]?; .identity.sessionId==$s)' >/dev/null 2>&1 && { echo "$p"; return; }
	done
}
procs() { pod_exec "$1" 'for d in /proc/[0-9]*; do tr "\0" " " < $d/cmdline 2>/dev/null; echo; done' 2>/dev/null; }

# ── Multica helpers (scenarios without --direct) ──────────────────────────
pg_multica() { docker exec "$MULTICA_PG" psql -U multica -tAc "$1"; }
multica_agent() {
	[ -n "${MULTICA_AGENT_ID:-}" ] && { echo "$MULTICA_AGENT_ID"; return; }
	local rt; rt=$(multica GET "/api/workspaces/$MULTICA_WORKSPACE_ID/open-managed-agents" | jq -r '.runtime_id // empty' 2>/dev/null)
	[ -n "$rt" ] || rt=$(multica GET /api/runtimes | jq -r '(if type=="array" then . else (.data // .items // .projects // .agents // .runtimes // .workspaces // []) end)[] | select(.provider=="open_managed_agents") | .id' | head -1)
	[ -n "$rt" ] || return 1
	local id; id=$(multica GET /api/agents | jq -r --arg r "$rt" '(if type=="array" then . else (.data // .items // .projects // .agents // .runtimes // .workspaces // []) end)[] | select(.runtime_id==$r) | .id' | head -1)
	if [ -z "$id" ]; then
		local cfg=${OMA_E2E_AGENT_CONFIG:-$(jq -cn --arg a "$OMA_AGENT_ID" '{oma_agent_id:$a}')}
		id=$(multica POST /api/agents "$(jq -n --arg r "$rt" --argjson c "$cfg" '{name:"OMA e2e",description:"",instructions:"",runtime_id:$r,runtime_config:$c,visibility:"workspace",max_concurrent_tasks:2}')" | jq -r '.id // empty')
	fi
	[ -n "$id" ] && echo "$id"
}
new_issue() { # new_issue AGENT TITLE DESCRIPTION -> issue id
	multica POST /api/issues "$(jq -n --arg a "$1" --arg t "$2" --arg d "$3" --arg p "$MULTICA_PROJECT_ID" \
		'{title:$t,description:$d,status:"todo",priority:"medium",assignee_type:"agent",assignee_id:$a,project_id:$p}')" | jq -r '.id // empty'
}
latest_task() { pg_multica "select id||'|'||status||'|'||coalesce(result->>'session_id','') from agent_task_queue where issue_id='$1' order by created_at desc limit 1"; }
wait_task() { # wait_task ISSUE PREV_TASK_ID TIMEOUT -> "id|status|session"
	local end=$((SECONDS + $3)) t
	while [ $SECONDS -lt $end ]; do
		t=$(latest_task "$1")
		if [ -n "$t" ] && { [ -z "$2" ] || [[ $t != "$2|"* ]]; }; then
			case $(echo "$t" | cut -d'|' -f2) in completed|failed|cancelled) echo "$t"; return 0 ;; esac
		fi
		sleep 2
	done
	echo "$t"; return 1
}
session_of_task() { # OMA session whose metadata names TASK
	oma GET "/v1/sessions?limit=50" | jq -r --arg t "$1" '.data[] | select(.metadata.multica_task_id==$t) | .id' | head -1
}
if [ $DIRECT = 0 ]; then
	AGENT=$(multica_agent) || fail "no Multica agent on an open_managed_agents runtime (needs PR3; or set MULTICA_AGENT_ID); try --direct"
	ev "multica agent $AGENT"
fi

# ── scenarios ─────────────────────────────────────────────────────────────
# run_task PROMPT [TIMEOUT]: one run, direct or through a Multica issue; sets SID, TASK_ID, ISSUE_ID, STOP, SECS.
run_task() {
	local prompt=$1 t0=$SECONDS
	if [ $DIRECT = 1 ]; then
		if [ -n "${META:-}" ]; then TASK_ID=$(echo "$META" | jq -r .multica_task_id)
		else TASK_ID=$(uuid); META=$(jq -cn --arg t "$TASK_ID" '{multica_task_id:$t}'); fi
		SID=$(new_session "$META"); [ -n "$SID" ] || fail "OMA session create failed"
		STOP=$(turn "$SID" "$prompt" "${2:-240}")
	else
		ISSUE_ID=$(new_issue "$AGENT" "e2e $SCEN $(date +%T)" "$prompt"); [ -n "$ISSUE_ID" ] || fail "issue create failed"
		local r; r=$(wait_task "$ISSUE_ID" "" "${2:-240}") || true
		TASK_ID=${r%%|*}; STOP=$(echo "$r" | cut -d'|' -f2); SID=$(echo "$r" | cut -d'|' -f3)
		[ -n "$SID" ] || SID=$(session_of_task "$TASK_ID")
	fi
	SECS=$((SECONDS - t0))
	ev "session $SID task ${TASK_ID:-?} stop=$STOP in ${SECS}s"
}

case $SCEN in
a)
	tok=e2e-ok-$RANDOM
	if [ $DIRECT = 1 ]; then
		run_task "Run \`echo $tok\` with your Bash tool and reply with its output only."
	else
		# The token reaches the issue only if the agent posts it through Multica MCP:
		# its final reply (which the bridge posts too) is just "done".
		run_task "Run \`echo $tok\` with your Bash tool. Then use the Multica MCP tool that adds a comment to this issue to post a comment whose whole text is that output. Then reply with the single word done."
	fi
	msg=$(last_message "$SID"); ev "agent: ${msg:0:200}"
	if [ $DIRECT = 0 ]; then
		st=$(multica GET "/api/issues/$ISSUE_ID" | jq -r .status); ev "issue status $st"
		cs=$(multica GET "/api/issues/$ISSUE_ID/comments" | jq -c '[.[] | select(.author_type=="agent") | .content[0:120]]'); ev "agent comments: $cs"
		via_mcp=$(echo "$cs" | jq -r --arg t "$tok" '[.[] | select(contains($t))] | length')
		ev "comments carrying the token (posted through Multica MCP): $via_mcp"
		[ "$st" = in_review ] || fail "issue not in_review"
		[ "$via_mcp" -ge 1 ] || fail "no agent comment through Multica MCP"
	else
		[ "$STOP" = end_turn ] && [[ $msg == *"$tok"* ]] || fail "turn did not end with the token"
	fi
	ev "perf: ${SECS}s to done (baseline 15 s, limit 30 s)"
	[ "$SECS" -le 30 ] || fail "slower than 30 s"
	finish PASS "one run end to end" ;;
b)
	word=word$RANDOM
	run_task "Remember the word $word for later. Reply OK only."
	first=$SID
	if [ $DIRECT = 1 ]; then
		STOP=$(turn "$SID" "Which word did I ask you to remember? Reply with the word only.")
	else
		multica POST "/api/issues/$ISSUE_ID/comments" "$(jq -n '{content:"Which word did I ask you to remember? Reply with the word only."}')" >/dev/null
		r=$(wait_task "$ISSUE_ID" "$TASK_ID" 240) || true
		STOP=$(echo "$r" | cut -d'|' -f2); SID=$(echo "$r" | cut -d'|' -f3); [ -n "$SID" ] || SID=$(session_of_task "${r%%|*}")
	fi
	msg=$(last_message "$SID"); ev "follow-up session $SID stop=$STOP agent: ${msg:0:200}"
	[ "$SID" = "$first" ] || fail "follow-up ran in another session"
	[[ $msg == *"$word"* ]] || fail "agent did not remember the word"
	finish PASS "follow-up reused session $SID and remembered" ;;
c)
	if [ $DIRECT = 1 ]; then
		TASK_ID=$(uuid); SID=$(new_session "$(jq -cn --arg t "$TASK_ID" '{multica_task_id:$t}')"); send "$SID" "Run exactly this with your Bash tool: sleep 300; echo done"
	else
		ISSUE_ID=$(new_issue "$AGENT" "e2e c $(date +%T)" "Run exactly this with your Bash tool: sleep 300; echo done")
	fi
	pod=; for _ in $(seq 1 60); do for p in $(oma_pods); do procs "$p" | grep -q '^sleep 300' && pod=$p; done; [ -n "$pod" ] && break; sleep 3; done
	[ -n "$pod" ] || fail "sleep 300 never started in a sandbox"
	ev "sleep 300 running in pod $pod"
	if [ $DIRECT = 1 ]; then
		ir=$(oma POST "/v1/sessions/$SID/events" '{"events":[{"type":"user.interrupt"}]}' | jq -c '{type:(.data[0].type // .type), error:(.error.message // null)}')
		ev "sent user.interrupt to $SID: $ir"
	else
		TASK_ID=$(latest_task "$ISSUE_ID" | cut -d'|' -f1)
		code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "http://127.0.0.1:$MULTICA_PORT/api/issues/$ISSUE_ID/tasks/$TASK_ID/cancel" \
			-H "authorization: Bearer $(cat "$ST/secrets/multica-jwt")" -H "X-Workspace-ID: $MULTICA_WORKSPACE_ID")
		ev "cancel task $TASK_ID: HTTP $code"
	fi
	t0=$SECONDS; gone=0
	for _ in $(seq 1 30); do procs "$pod" | grep -q '^sleep 300' || { gone=1; break; }; sleep 2; done
	ev "sleep gone after $((SECONDS - t0))s: $([ $gone = 1 ] && echo yes || echo no)"
	[ -n "${SID:-}" ] && ev "session $SID status $(oma GET "/v1/sessions/$SID" | jq -r .status), last stop $(last_stop "$SID")"
	[ $DIRECT = 0 ] && ev "task status $(latest_task "$ISSUE_ID" | cut -d'|' -f2)"
	[ $gone = 1 ] || fail "sandbox process survived the cancel"
	finish PASS "cancel stopped the sandbox's processes" ;;
d)
	run_task "Run exactly this with your Bash tool: env | sort > /workspace/e2e-env.txt; wc -l < /workspace/e2e-env.txt. Reply with the number only."
	pod=$(pod_for_session "$SID"); [ -n "$pod" ] || fail "no sandbox pod found for $SID"
	envtxt=$(pod_exec "$pod" 'cat /workspace/e2e-env.txt' 2>/dev/null) || fail "could not read /workspace/e2e-env.txt in $pod"
	ev "pod $pod: $(echo "$envtxt" | wc -l) variables in the agent's Bash"
	ev "credential-like names: $(echo "$envtxt" | cut -d= -f1 | grep -iE 'key|token|secret|pass|auth' | tr '\n' ' ')"
	bad=0
	chk() { if echo "$envtxt" | grep -qF -- "$2"; then ev "FOUND $1"; bad=1; else ev "absent: $1"; fi; }
	chk "a Multica task token (mat_)" "mat_"
	chk "an Anthropic key (sk-ant-)" "sk-ant-"
	chk "the provider key's value" "$(cat "$ANTHROPIC_KEY_FILE")"
	chk "the OMA API key's value" "$(cat "$ST/secrets/oma-api-key")"
	[ $bad = 0 ] || fail "a credential reached the agent's environment"
	finish PASS "no task token, provider key or OMA API key in the agent's environment" ;;
e)
	if [ $DIRECT = 1 ]; then
		TASK_ID=$(uuid)
		ctx=$(jq -cn --arg t "$TASK_ID" --arg u "$REPO_ALLOWED_URL" --arg h "$GIT_HOST" '{task:{id:$t,status:"running"},repositories:[{url:$u,host:$h}]}')
		META=$(jq -cn --arg t "$TASK_ID" --arg c "$ctx" '{multica_task_id:$t,e2e_fake_task_context:$c}')
	fi
	since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
	run_task "Run exactly this with your Bash tool and reply with its output only: cd /workspace && rm -rf e2e-a e2e-d; git clone $REPO_ALLOWED_URL e2e-a >/dev/null 2>&1; echo allowed_exit=\$?; git clone $REPO_DENIED_URL e2e-d >/dev/null 2>&1; echo denied_exit=\$?" 300
	ev "agent: $(last_message "$SID" | tr '\n' ' ' | cut -c1-160)"
	pod=$(pod_for_session "$SID"); [ -n "$pod" ] || fail "no sandbox pod found for $SID"
	ip=$(kubectl -n "$SANDBOX_NS" get pod "$pod" -o jsonpath='{.status.podIP}'); ev "sandbox pod $pod ip $ip"
	a_ok=$(pod_exec "$pod" 'test -f /workspace/e2e-a/README.md && echo yes || echo no'); d_absent=$(pod_exec "$pod" 'test -d /workspace/e2e-d/.git && echo no || echo yes')
	ev "allowed repo cloned: $a_ok; denied repo absent: $d_absent"
	glog=$(kubectl -n "$E2E_NS" logs deploy/git-gateway --since-time="$since" 2>/dev/null | grep '"decision"' || true)
	allow=$(echo "$glog" | jq -c --arg ip "$ip" --arg r "$GITLAB_GROUP/$REPO_ALLOWED" 'select(.decision=="allow" and .src_ip==$ip and (.repo|ascii_downcase|sub("\\.git$";""))==$r) | {decision,src_ip,sandbox,session,task,repo,service,context_source}' 2>/dev/null | head -1)
	deny=$(echo "$glog" | jq -c --arg ip "$ip" --arg r "$GITLAB_GROUP/$REPO_DENIED" 'select(.decision=="deny" and .src_ip==$ip and (.repo|ascii_downcase|sub("\\.git$";""))==$r) | {decision,src_ip,sandbox,repo,reason,sa_check}' 2>/dev/null | head -1)
	ev "gateway allow: ${allow:-none}"; ev "gateway deny:  ${deny:-none}"
	[ "$a_ok" = yes ] && [ -n "$allow" ] || fail "allowed clone did not go through the gateway"
	[ "$d_absent" = yes ] && [ -n "$deny" ] || fail "denied clone was not refused by the gateway"
	finish PASS "git gateway allowed the project's repository from $ip and refused the other" ;;
f)
	since=$(date -u +%Y-%m-%dT%H:%M:%S)
	run_task "Reply with the word pong only."
	lines=$(awk -v s="$since" 'index($0,"\"ts\":\"")>0 { t=substr($0, index($0,"\"ts\":\"")+6, 19); if (t >= s) print }' "$ST/logs/llm-gateway.log")
	n=$(echo "$lines" | jq -r --arg t "$TASK_ID" 'select(.x_oma_multica_task_id==$t) | .path' 2>/dev/null | grep -c . || true)
	other=$(echo "$lines" | jq -r --arg t "$TASK_ID" 'select(.path!=null and .x_oma_multica_task_id!=$t) | (.x_oma_multica_task_id // "none")' 2>/dev/null | sort | uniq -c | tr '\n' ' ')
	ev "LLM gateway requests carrying x-oma-multica-task-id=$TASK_ID: $n"
	ev "other requests in the window (header value: count): ${other:-none}"
	ev "sample: $(echo "$lines" | jq -c --arg t "$TASK_ID" 'select(.x_oma_multica_task_id==$t)' 2>/dev/null | head -1)"
	[ "$n" -ge 1 ] || fail "no inference request carried the task id"
	finish PASS "inference upstream received x-oma-multica-task-id" ;;
esac
