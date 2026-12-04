#!/usr/bin/env bash
# Run one scenario against what up.sh brought up and print PASS or FAIL with
# the evidence lines. Exit status 0 on PASS, 1 on FAIL.
#
# Usage: run.sh <a|a1|b|c|d|e|f|g|h|i> [--direct]
#   a  issue -> in_review with the agent's comment posted through Multica MCP; time <= 30 s (baseline 15 s)
#   a1 issue -> in_review with the run's reply as the agent's comment (the agent posts nothing itself); time <= 30 s
#   b  follow-up comment reuses the OMA session
#   c  cancel stops a SIGTERM-ignoring tool (trap '' TERM; sleep 300): process gone, OMA session idle, next comment completes
#   d  the agent's Bash environment holds no task token (mat_), provider key or OMA API key
#   e  clone of a project repository goes through the git gateway (logged with the pod IP);
#      a repository outside the project is refused
#   f  the LLM gateway received x-oma-multica-task-id
#   g  an agent with a custom skill answers with the skill's code word (an agent without it does not);
#      an agent with a model override runs the OMA session, and the model calls, on that model  (Multica only)
#   h  an issue with a PNG: the agent reads its size and colours; the agent writes
#      /mnt/session/outputs/e2e-report.md and calls attachment_upload: the file is attached  (Multica only)
#   i  a two-turn chat with the agent: turn 2 recalls turn 1, in one OMA session  (Multica only)
#   --direct  drive OMA sessions directly instead of a Multica issue (no open_managed_agents
#             provider needed); multica_task_id is a generated UUID and, for e, the task
#             context comes from session metadata (the git gateway's fake mode).
. "$(dirname "$0")/lib.sh"
state_env
SCEN=${1:-}; DIRECT=0; [ "${2:-}" = --direct ] && DIRECT=1
case $SCEN in a|a1|b|c|d|e|f|g|h|i) ;; *) sed -n '2,24p' "$0"; exit 2 ;; esac
[ $DIRECT = 1 ] && case $SCEN in g|h|i|a1) echo "scenario $SCEN runs through Multica only" >&2; exit 2 ;; esac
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
has_proc() { local out; out=$(procs "$1") || true; grep -q "$2" <<<"$out"; }   # not "procs | grep -q": grep's early exit makes pipefail fail the test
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

runtime_id() { multica GET "/api/workspaces/$MULTICA_WORKSPACE_ID/open-managed-agents" | jq -r '.runtime_id // empty'; }
agent_reply() { # the last agent comment of an issue
	multica GET "/api/issues/$1/comments" | jq -r '[.[] | select(.author_type=="agent")] | last | .content // ""'
}
release_session() { # delete a finished run's OMA session now: an idle session keeps its sandbox and the runtime holds only 4
	oma DELETE "/v1/sessions/$1" >/dev/null 2>&1 || true; release_sandboxes "$1" >/dev/null 2>&1 || true
}
mk_agent() { # mk_agent NAME [EXTRA_JSON] -> id of a Multica agent on the OMA runtime (reused by name; EXTRA is applied when it is created)
	local name=$1 extra=${2:-'{}'} id
	id=$(multica GET /api/agents | jq -r --arg n "$name" '(if type=="array" then . else (.data // .items // .agents // []) end)[] | select(.name==$n and .archived_at==null) | .id' | head -1)
	if [ -z "$id" ]; then
		id=$(multica POST /api/agents "$(jq -n --arg n "$name" --arg r "$(runtime_id)" --arg a "$OMA_AGENT_ID" --argjson x "$extra" \
			'{name:$n,description:"",instructions:"",runtime_id:$r,runtime_config:{oma_agent_id:$a},visibility:"workspace",max_concurrent_tasks:2} + $x')" | jq -r '.id // empty')
	fi
	[ -n "$id" ] && echo "$id"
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
		[ -n "$SID" ] && echo "$SID" >>"$CREATED"   # an idle session keeps its sandbox: delete it on exit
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
a1)
	tok=e2e-ok-$RANDOM
	run_task "Run \`echo $tok\` with your Bash tool and reply with its output only."
	st=$(multica GET "/api/issues/$ISSUE_ID" | jq -r .status); ev "issue status $st"
	cs=$(multica GET "/api/issues/$ISSUE_ID/comments" | jq -c '[.[] | select(.author_type=="agent") | .content[0:120]]'); ev "agent comments: $cs"
	ev "perf: ${SECS}s to done (baseline 15 s, limit 30 s)"
	[ "$st" = in_review ] || fail "issue not in_review"
	echo "$cs" | jq -e --arg t "$tok" 'any(.[]; contains($t))' >/dev/null || fail "the agent's reply comment does not carry the output"
	[ "$SECS" -le 30 ] || fail "slower than 30 s"
	finish PASS "one run end to end, the reply posted by the bridge" ;;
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
	# A tool that ignores SIGTERM: only SIGKILL stops it. After the interrupt the
	# process must be gone, the OMA session back to idle, and the next message must complete.
	cmd="trap '' TERM; sleep 300; echo done"
	if [ $DIRECT = 1 ]; then
		TASK_ID=$(uuid); SID=$(new_session "$(jq -cn --arg t "$TASK_ID" '{multica_task_id:$t}')"); send "$SID" "Run exactly this with your Bash tool: $cmd"
	else
		ISSUE_ID=$(new_issue "$AGENT" "e2e c $(date +%T)" "Run exactly this with your Bash tool: $cmd")
	fi
	pod=; for _ in $(seq 1 60); do for p in $(oma_pods); do has_proc "$p" '^sleep 300' && pod=$p; done; [ -n "$pod" ] && break; sleep 3; done
	[ -n "$pod" ] || fail "sleep 300 never started in a sandbox"
	oma_log_from=$(wc -c <"$ST/logs/oma.log"); cancel_at=$SECONDS
	ev "sleep 300 (under trap '' TERM) running in pod $pod"
	if [ $DIRECT = 1 ]; then
		ir=$(oma POST "/v1/sessions/$SID/events" '{"events":[{"type":"user.interrupt"}]}' | jq -c '{type:(.data[0].type // .type), error:(.error.message // null)}')
		ev "sent user.interrupt to $SID: $ir"
	else
		TASK_ID=$(latest_task "$ISSUE_ID" | cut -d'|' -f1)
		SID=$(session_of_task "$TASK_ID"); [ -n "$SID" ] && echo "$SID" >>"$CREATED"
		code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "http://127.0.0.1:$MULTICA_PORT/api/issues/$ISSUE_ID/tasks/$TASK_ID/cancel" \
			-H "authorization: Bearer $(cat "$ST/secrets/multica-jwt")" -H "X-Workspace-ID: $MULTICA_WORKSPACE_ID")
		ev "cancel task $TASK_ID: HTTP $code"
	fi
	# Gone: neither the sleep nor the shell that started it (its command line holds "sleep 300").
	t0=$SECONDS; gone=0
	for _ in $(seq 1 30); do has_proc "$pod" 'sleep 300' || { gone=1; break; }; sleep 2; done
	ev "process with 'sleep 300' gone after $((SECONDS - t0))s: $([ $gone = 1 ] && echo yes || echo no)"
	# Idle: the session settles to idle (not terminated, not stuck running).
	t0=$SECONDS; sst=; for _ in $(seq 1 30); do sst=$(oma GET "/v1/sessions/$SID" | jq -r .status); [ "$sst" = idle ] && break; sleep 2; done
	ev "session $SID status $sst after $((SECONDS - t0))s more, last stop $(last_stop "$SID")"
	# How the stop went: interrupts OMA recorded, and how each work finalization of the session ended.
	ev "idle $((SECONDS - cancel_at))s after the cancel; user.interrupt events in the session: $(events "$SID" | jq '[.data[] | select(.type=="user.interrupt")] | length')"
	ev "work-finalize outcomes (OMA log): $(tail -c +$((oma_log_from + 1)) "$ST/logs/oma.log" | grep -F "\"session_id\":\"$SID\"" | grep -F '"action":"work-finalize"' | jq -c 'select(.msg=="Work finalization HTTP response") | {action, status, result_type, reason}' | tr '\n' ' ')"
	[ $DIRECT = 0 ] && ev "task status $(latest_task "$ISSUE_ID" | cut -d'|' -f2)"
	[ "$sst" = idle ] || ev "session events: $(events "$SID" | jq -c '[.data[] | .type + (if .stop_reason then ":" + .stop_reason.type else "" end) + (if .error then ":" + .error.message else "" end)]')"
	if [ "$sst" != idle ]; then # what the runner and OMA did after the interrupt, before the cleanup deletes the session
		ev "OMA log for the session since the cancel (polls left out):"; tail -c +$((oma_log_from + 1)) "$ST/logs/oma.log" | grep -F "$SID" | grep -vF 'management.current' | cut -c1-260 | sed 's/^/    /'
		ev "pod $pod, containers' last lines:"; for c in $(kubectl -n "$SANDBOX_NS" get pod "$pod" -o jsonpath='{.spec.containers[*].name}'); do echo "    [$c]"; kubectl -n "$SANDBOX_NS" logs "$pod" -c "$c" --tail=15 2>&1 | cut -c1-260 | sed 's/^/    /'; done
	fi
	[ $gone = 1 ] || fail "sandbox process survived the interrupt"
	[ "$sst" = idle ] || fail "the OMA session did not return to idle (status $sst)"
	# The next message on the same issue (or session) completes.
	if [ $DIRECT = 1 ]; then
		STOP=$(turn "$SID" "Reply with the word pong only." 180); msg=$(last_message "$SID")
		ev "next message: stop=$STOP agent: ${msg:0:100}"
		[ "$STOP" = end_turn ] && [[ $msg == *pong* ]] || fail "the next message did not complete"
	else
		# The follow-up prompt carries the issue's description: a description that still says "run sleep 300" sends the agent into it again.
		multica PUT "/api/issues/$ISSUE_ID" "$(jq -n '{description:"The sleep test was cancelled. There is nothing left to run."}')" >/dev/null
		multica POST "/api/issues/$ISSUE_ID/comments" "$(jq -n '{content:"Reply with the word pong only."}')" >/dev/null
		r=$(wait_task "$ISSUE_ID" "$TASK_ID" 240) || true; has_proc "$pod" 'sleep 300' && ev "sleep 300 runs again in $pod"; SID2=$(echo "$r" | cut -d'|' -f3); [ -n "$SID2" ] || SID2=$(session_of_task "${r%%|*}"); [ -n "$SID2" ] && echo "$SID2" >>"$CREATED"
		msg=$(last_message "$SID2"); ev "next comment: task ${r%%|*} $(echo "$r" | cut -d'|' -f2) session $SID2 agent: ${msg:0:100}"
		[ "$(echo "$r" | cut -d'|' -f2)" = completed ] && [[ $msg == *pong* ]] || fail "the next comment did not complete"
		[ "$SID2" = "$SID" ] && ev "same OMA session as the interrupted run" || ev "a different OMA session ($SID2) than the interrupted run"
	fi
	finish PASS "interrupt killed a SIGTERM-ignoring tool, the session returned to idle, the next message completed" ;;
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
g)
	ensure_model_card claude-haiku-4-5
	word=ZEPHYR-$RANDOM
	# Part 1: a custom skill. The control agent has none and must not know the word.
	skill_body="---\nname: e2e-code-word\ndescription: The e2e code word. Use when asked for the e2e code word.\n---\n# E2E code word\n\nWhen asked for the e2e code word, answer with exactly: $word\n"
	skill_json=$(jq -n --arg c "$(printf %b "$skill_body")" '{name:"e2e-code-word",description:"The e2e code word. Use when asked for the e2e code word.",content:$c}')
	skill_id=$(multica GET /api/skills | jq -r '(if type=="array" then . else (.data // .items // .skills // []) end)[] | select(.name=="e2e-code-word") | .id' | head -1)
	if [ -n "$skill_id" ]; then multica PUT "/api/skills/$skill_id" "$skill_json" >/dev/null
	else skill_id=$(multica POST /api/skills "$skill_json" | jq -r '.id // empty'); fi
	[ -n "$skill_id" ] || fail "could not create the skill"
	SK_AGENT=$(mk_agent "OMA e2e skill") || fail "could not create the skill agent"
	multica PUT "/api/agents/$SK_AGENT/skills" "$(jq -n --arg s "$skill_id" '{skill_ids:[$s]}')" >/dev/null
	Q="What is the e2e code word? Answer only from a skill of your own that covers it. Do not use Bash or any Multica tool to look for it, and do not guess: if you have no such skill, reply exactly: no skill. Otherwise reply with the word only."
	AGENT=$SK_AGENT run_task "$Q"; r1=$(agent_reply "$ISSUE_ID"); ev "skill agent replied: ${r1:0:120}; its OMA session skills: $(oma GET "/v1/sessions/$SID" | jq -c '[(.skills // .agent.skills // [])[] | (.name // .skill_id // .id)]')"; release_session "$SID"
	AGENT=$(multica_agent) run_task "$Q"; r0=$(agent_reply "$ISSUE_ID"); ev "control agent (no skill) replied: ${r0:0:120}"; release_session "$SID"
	[[ $r1 == *"$word"* ]] || fail "the agent with the skill did not answer with the code word"
	[[ $r0 != *"$word"* ]] || fail "the agent without the skill knew the code word"
	# Part 2: a model override.
	MD_AGENT=$(mk_agent "OMA e2e haiku" '{"model":"claude-haiku-4-5"}') || fail "could not create the model agent"
	since=$(date -u +%Y-%m-%dT%H:%M:%S)
	AGENT=$MD_AGENT run_task "Reply with the word pong only."
	sm=$(oma GET "/v1/sessions/$SID" | jq -c '{model, agent_model: .agent.model}'); ev "OMA session: $sm"
	gm=$(awk -v s="$since" 'index($0,"\"ts\":\"")>0 { t=substr($0, index($0,"\"ts\":\"")+6, 19); if (t >= s) print }' "$ST/logs/llm-gateway.log" | jq -r --arg t "$TASK_ID" 'select(.x_oma_multica_task_id==$t) | .model' | sort | uniq -c | tr '\n' ' ')
	ev "model of the LLM requests for task $TASK_ID (count model): ${gm:-none}"
	echo "$sm" | jq -e '(.model.id // .agent_model.id // .agent_model)=="claude-haiku-4-5"' >/dev/null || fail "the OMA session does not show the model override"
	[[ $gm == *claude-haiku-4-5* && $gm != *sonnet* ]] || fail "the model calls did not all go to the override"
	finish PASS "the skill's code word came back (control did not); the OMA session and its model calls ran on claude-haiku-4-5" ;;
h)
	# Part 1: an issue with a PNG.
	png=$(mktemp --suffix=.png); trap 'rm -f "$png"; cleanup' EXIT
	python3 - "$png" <<'PY'
import struct, sys, zlib
w, h = 40, 30
raw = b"".join(b"\x00" + (b"\xff\x00\x00" * (w // 2) + b"\x00\x00\xff" * (w // 2)) for _ in range(h))
def chunk(t, d): return struct.pack(">I", len(d)) + t + d + struct.pack(">I", zlib.crc32(t + d) & 0xffffffff)
open(sys.argv[1], "wb").write(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0)) + chunk(b"IDAT", zlib.compress(raw)) + chunk(b"IEND", b""))
PY
	att=$(curl -sS -X POST "http://127.0.0.1:$MULTICA_PORT/api/upload-file" -H "authorization: Bearer $(cat "$ST/secrets/multica-jwt")" \
		-H "X-Workspace-ID: $MULTICA_WORKSPACE_ID" -F "file=@$png;filename=e2e-probe.png;type=image/png" | jq -r '.id // empty')
	[ -n "$att" ] || fail "could not upload the PNG to Multica (is file storage configured?)"
	ev "PNG e2e-probe.png (40x30, left half red, right half blue), attachment $att"
	resp=$(multica POST /api/issues "$(jq -n --arg a "$AGENT" --arg p "$MULTICA_PROJECT_ID" --arg i "$att" \
		'{title:("e2e h image " + (now|strftime("%H:%M:%S"))),description:"Describe the attached image e2e-probe.png: its width and height in pixels as WxH, and its two colours. Read the file at /data/attachments/e2e-probe.png with your tools; do not use the attachment_download tool. One sentence.",status:"todo",priority:"medium",assignee_type:"agent",assignee_id:$a,project_id:$p,attachment_ids:[$i]}')")
	ISSUE_ID=$(echo "$resp" | jq -r '.id // empty'); [ -n "$ISSUE_ID" ] || fail "issue create failed: ${resp:0:200}"
	t0=$SECONDS; r=$(wait_task "$ISSUE_ID" "" 300) || true; SID=$(echo "$r" | cut -d'|' -f3); TASK_ID=${r%%|*}
	ev "image run: session $SID task $TASK_ID $(echo "$r" | cut -d'|' -f2) in $((SECONDS - t0))s"
	[ -n "$SID" ] && echo "$SID" >>"$CREATED"
	rep=$(agent_reply "$ISSUE_ID"); ev "agent: ${rep:0:240}"
	ev "OMA session resources: $(oma GET "/v1/sessions/$SID/resources" | jq -c '[(.data // [])[] | {type, mount_path, file_id}]' 2>/dev/null)"
	pod=$(pod_for_session "$SID"); [ -n "$pod" ] && ev "pod $pod: ls /data/attachments: $(pod_exec "$pod" 'ls -la /data/attachments 2>&1' | tr '\n' ' ' | cut -c1-200)"
	# The agent must have read the file where OMA placed it, not fetched it through the Multica tool.
	tools=$(events "$SID" | jq -c '[.data[] | select(.type | test("tool_use")) | {t: .type, n: (.name // .tool_name // ""), i: ((.input // {}) | tostring | .[0:120])}]')
	ev "tool calls of the image run: $tools"
	n_dl=$(echo "$tools" | jq '[.[] | select((.n + .i) | test("attachment_download"))] | length')
	n_rd=$(echo "$tools" | jq '[.[] | select(.i | test("/data/attachments"))] | length')
	ev "calls to attachment_download: $n_dl; calls that touch /data/attachments: $n_rd"
	release_session "$SID"
	[ "$n_rd" -ge 1 ] || fail "the agent never read /data/attachments"
	[ "$n_dl" = 0 ] || fail "the agent fetched the PNG with attachment_download instead of reading /data/attachments"
	[[ $rep == *40x30* || $rep == *"40 x 30"* || ( $rep == *40* && $rep == *30* ) ]] || fail "the reply does not give the size 40x30"
	shopt -s nocasematch; [[ $rep == *red* && $rep == *blue* ]] || { shopt -u nocasematch; fail "the reply does not name red and blue"; }; shopt -u nocasematch
	# Part 2: a file the agent writes and attaches.
	tok=e2e-report-$RANDOM
	ISSUE2=$(multica POST /api/issues "$(jq -n --arg p "$MULTICA_PROJECT_ID" '{title:("e2e h report " + (now|strftime("%H:%M:%S"))),description:"pending",status:"todo",priority:"medium",project_id:$p}')" | jq -r '.id // empty')
	[ -n "$ISSUE2" ] || fail "second issue create failed"
	desc="Write a file /mnt/session/outputs/e2e-report.md whose only line is $tok. Then call the Multica tool attachment_upload with path /mnt/session/outputs/e2e-report.md, target issue and target_id $ISSUE2 (this issue). Then reply with the single word done."
	multica PUT "/api/issues/$ISSUE2" "$(jq -n --arg d "$desc" --arg a "$AGENT" '{description:$d,assignee_type:"agent",assignee_id:$a}')" >/dev/null
	t0=$SECONDS; r=$(wait_task "$ISSUE2" "" 300) || true; SID2=$(echo "$r" | cut -d'|' -f3); [ -n "$SID2" ] && echo "$SID2" >>"$CREATED"
	ev "report run: session $SID2 task ${r%%|*} $(echo "$r" | cut -d'|' -f2) in $((SECONDS - t0))s"
	atts=""; for _ in $(seq 1 15); do atts=$(multica GET "/api/issues/$ISSUE2/attachments"); echo "$atts" | jq -e 'any(.[]?; .filename=="e2e-report.md")' >/dev/null 2>&1 && break; sleep 2; done
	ev "issue attachments: $(echo "$atts" | jq -c '[.[]? | {filename, uploader_type, size_bytes}]' 2>/dev/null)"
	aid=$(echo "$atts" | jq -r '[.[]? | select(.filename=="e2e-report.md")] | first | .id // empty')
	[ -n "$aid" ] || fail "no e2e-report.md attached to the issue"
	body=$(curl -sS -L "http://127.0.0.1:$MULTICA_PORT/api/attachments/$aid/download" -H "authorization: Bearer $(cat "$ST/secrets/multica-jwt")" -H "X-Workspace-ID: $MULTICA_WORKSPACE_ID")
	ev "attachment content: ${body:0:100}"
	[[ $body == *"$tok"* ]] || fail "the attached file does not hold the token"
	finish PASS "the agent read the PNG's size and colours; its file landed on the issue" ;;
i)
	word=tangerine$RANDOM
	cs=$(multica POST /api/chat/sessions "$(jq -n --arg a "$AGENT" '{agent_id:$a,title:"e2e i"}')" | jq -r '.id // empty')
	[ -n "$cs" ] || fail "chat session create failed"
	ev "chat session $cs"
	chat_turn() { # chat_turn TEXT -> waits for a new assistant message; prints it
		local n; n=$(multica GET "/api/chat/sessions/$cs/messages" | jq '[(if type=="array" then . else (.data // .messages // []) end)[] | select(.role=="assistant")] | length')
		multica POST "/api/chat/sessions/$cs/messages" "$(jq -n --arg c "$1" '{content:$c}')" >/dev/null
		local end=$((SECONDS + 240)) cur
		while [ $SECONDS -lt $end ]; do
			cur=$(multica GET "/api/chat/sessions/$cs/messages" | jq '[(if type=="array" then . else (.data // .messages // []) end)[] | select(.role=="assistant")] | length')
			[ "$cur" -gt "$n" ] && break; sleep 2
		done
		multica GET "/api/chat/sessions/$cs/messages" | jq -r '[(if type=="array" then . else (.data // .messages // []) end)[] | select(.role=="assistant")] | last | .content // ""'
	}
	t0=$SECONDS; a1=$(chat_turn "My secret word is $word. Reply with just: OK"); ev "turn 1 ($((SECONDS - t0))s): ${a1:0:100}"
	t0=$SECONDS; a2=$(chat_turn "What was the secret word I told you? Reply with just the word."); ev "turn 2 ($((SECONDS - t0))s): ${a2:0:100}"
	tasks=$(pg_multica "select id||'|'||status||'|'||coalesce(result->>'session_id','') from agent_task_queue where chat_session_id='$cs' order by created_at")
	ev "chat tasks: $(echo "$tasks" | tr '\n' ' ')"
	sids=$(echo "$tasks" | cut -d'|' -f3 | sort -u | grep -c . || true); for x in $(echo "$tasks" | cut -d'|' -f3 | sort -u); do echo "$x" >>"$CREATED"; done
	ev "OMA sessions used by the chat: $sids"
	[[ $a2 == *"$word"* ]] || fail "turn 2 did not recall the word"
	[ "$sids" = 1 ] || fail "the two turns did not share one OMA session"
	finish PASS "turn 2 recalled turn 1 in one OMA session" ;;
esac
