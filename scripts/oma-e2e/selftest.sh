#!/usr/bin/env bash
# Check the two stand-ins on the host, without kind:
#   - git gateway against the real local GitLab, with sandbox-service, OMA and
#     Multica replaced by a mock that resolves 127.0.0.1 to one sandbox:
#     clone of the allowed repository, refusal of the other, push to
#     multica/* allowed, push to main and tag refused, unknown source refused;
#   - LLM gateway against Anthropic: a one-token request carrying
#     x-oma-multica-task-id is logged with it and answered.
# Needs the GitLab sim (up.sh creates the two repositories; this script does
# too) and the model key file. Prints PASS/FAIL per check.
. "$(dirname "$0")/lib.sh"
need node git curl jq
T=$(mktemp -d); trap 'kill $(jobs -p) 2>/dev/null; rm -rf "$T"' EXIT
fails=0; ok() { echo "PASS $*"; }; no() { echo "FAIL $*"; fails=$((fails + 1)); }

# GitLab repositories (same as up.sh).
gl() { curl -fsS -H "PRIVATE-TOKEN: $(cat "$GITLAB_SIM/secrets/root.token")" -H 'content-type: application/json' "$@"; }
group_id=$(gl "$GITLAB_LOCAL/api/v4/groups/$GITLAB_GROUP" | jq -r .id)
bot_id=$(curl -fsS -H "PRIVATE-TOKEN: $(cat "$GITLAB_SIM/secrets/agent.token")" "$GITLAB_LOCAL/api/v4/user" | jq -r .id)
for repo in "$REPO_ALLOWED" "$REPO_DENIED"; do
	pid=$(gl "$GITLAB_LOCAL/api/v4/projects/$GITLAB_GROUP%2F$repo" 2>/dev/null | jq -r .id || true)
	[ -n "$pid" ] && [ "$pid" != null ] || pid=$(gl -X POST "$GITLAB_LOCAL/api/v4/projects" -d "{\"name\":\"$repo\",\"path\":\"$repo\",\"namespace_id\":$group_id,\"initialize_with_readme\":true,\"visibility\":\"private\"}" | jq -r .id)
	gl -X POST "$GITLAB_LOCAL/api/v4/projects/$pid/members" -d "{\"user_id\":$bot_id,\"access_level\":30}" >/dev/null 2>&1 || true
done

# Mock of sandbox-service /v1/resolve, OMA /v1/sessions/{id} and nothing for Multica (fake context).
ALLOWED=http://$GIT_HOST/$GITLAB_GROUP/$REPO_ALLOWED.git
cat >"$T/mock.mjs" <<EOF
import http from "node:http";
const ctx = JSON.stringify({task:{id:"t-1",status:"running"},repositories:[{url:"$ALLOWED",host:"$GIT_HOST"}]});
http.createServer((q, s) => {
  const u = new URL(q.url, "http://x");
  if (u.pathname === "/v1/resolve") {
    if (u.searchParams.get("ip") !== "127.0.0.1" || q.headers["open-sandbox-api-key"] !== "rk") { s.writeHead(404); return s.end("{}"); }
    s.writeHead(200, {"content-type":"application/json"});
    return s.end(JSON.stringify({sandboxId:"sbx-mock",namespace:"sbx-b",pod:"mock-pod",serviceAccount:"oma-sandbox",metadata:{"oma-session-id":"session_mock"},state:"Running"}));
  }
  if (u.pathname === "/v1/sessions/session_mock" && q.headers.authorization === "Bearer ok") {
    s.writeHead(200, {"content-type":"application/json"});
    return s.end(JSON.stringify({id:"session_mock",metadata:{multica_task_id:"t-1",e2e_fake_task_context:ctx}}));
  }
  s.writeHead(404); s.end("{}");
}).listen(0, "127.0.0.1", function () { console.log(this.address().port); });
EOF
node "$T/mock.mjs" >"$T/mock.port" & sleep 1; MP=$(cat "$T/mock.port")
mkdir "$T/secrets"; cp "$GITLAB_SIM/secrets/agent.token" "$T/secrets/bot-token"; printf rk >"$T/secrets/resolver-key"; printf ok >"$T/secrets/oma-key"; printf x >"$T/secrets/task-context-key"
GP=18$((RANDOM % 900 + 100))
PORT=$GP GIT_HOSTS=$GIT_HOST UPSTREAM=$GITLAB_LOCAL SANDBOX_API=http://127.0.0.1:$MP OMA_API=http://127.0.0.1:$MP MULTICA_API=http://127.0.0.1:1 \
	TASK_CONTEXT_FAKE=1 BOT_TOKEN_FILE=$T/secrets/bot-token RESOLVER_KEY_FILE=$T/secrets/resolver-key OMA_KEY_FILE=$T/secrets/oma-key \
	TASK_CONTEXT_KEY_FILE=$T/secrets/task-context-key node "$HERE/gateways/git-gateway.mjs" >"$T/gw.log" 2>&1 &
wait_until 10 "git gateway" curl -fsS "http://127.0.0.1:$GP/healthz"
G=(git -c "url.http://127.0.0.1:$GP/$GIT_HOST/.insteadOf=http://$GIT_HOST/" -c credential.helper= -c core.askPass=/bin/false)
export GIT_TERMINAL_PROMPT=0
"${G[@]}" clone -q "$ALLOWED" "$T/a" 2>/dev/null && [ -f "$T/a/README.md" ] && ok "git gateway: clone of the project's repository" || no "git gateway: clone of the project's repository"
"${G[@]}" clone -q "http://$GIT_HOST/$GITLAB_GROUP/$REPO_DENIED.git" "$T/d" 2>/dev/null && no "git gateway: repository outside the project was cloned" || ok "git gateway: repository outside the project refused"
cd "$T/a" && git -c user.name=e2e -c user.email=e2e@example.test commit -q --allow-empty -m "e2e selftest"
b=multica/selftest-$RANDOM
"${G[@]}" push -q origin "HEAD:refs/heads/$b" 2>/dev/null && ok "git gateway: push to $b" || no "git gateway: push to $b"
"${G[@]}" push -q origin "HEAD:refs/heads/main" 2>/dev/null && no "git gateway: push to main went through" || ok "git gateway: push to main refused"
"${G[@]}" push -q origin "HEAD:refs/tags/e2e-$RANDOM" 2>/dev/null && no "git gateway: tag push went through" || ok "git gateway: tag push refused"
"${G[@]}" push -q origin ":refs/heads/$b" 2>/dev/null && no "git gateway: branch deletion went through" || ok "git gateway: branch deletion refused"
cd - >/dev/null
curl -fsS -o /dev/null "http://[::1]:$GP/$GIT_HOST/$GITLAB_GROUP/$REPO_ALLOWED.git/info/refs?service=git-upload-pack" 2>/dev/null \
	&& no "git gateway: a request from [::1] was served" || ok "git gateway: a source that is not a sandbox refused"
echo "  git gateway log (decisions):"; grep '"decision"' "$T/gw.log" | jq -c '{decision,src_ip,repo,service,reason,sandbox,task,context_source}' | sed 's/^/    /'
# Clean the test branch (with the root token, not through the gateway).
gl -X DELETE "$GITLAB_LOCAL/api/v4/projects/$GITLAB_GROUP%2F$REPO_ALLOWED/repository/branches/$(printf %s "$b" | jq -sRr @uri)" >/dev/null 2>&1 || true

# LLM gateway.
LP=18$((RANDOM % 900 + 100))
ANTHROPIC_KEY_FILE=$ANTHROPIC_KEY_FILE PORT=$LP node "$HERE/gateways/llm-gateway.mjs" >"$T/llm.log" 2>&1 &
wait_until 10 "llm gateway" bash -c "exec 3<>/dev/tcp/127.0.0.1/$LP"
r=$(curl -sS "http://127.0.0.1:$LP/v1/messages" -H 'content-type: application/json' -H 'anthropic-version: 2023-06-01' \
	-H 'x-api-key: placeholder-not-a-key' -H 'x-oma-multica-task-id: selftest-task' \
	-d "{\"model\":\"${OMA_E2E_MODEL:-claude-sonnet-5-5}\",\"max_tokens\":5,\"messages\":[{\"role\":\"user\",\"content\":\"Say hi\"}]}")
line=$(grep '"path"' "$T/llm.log" | tail -1)
echo "$line" | jq -e '.x_oma_multica_task_id=="selftest-task" and .status==200' >/dev/null && echo "$r" | jq -e '.type=="message"' >/dev/null \
	&& ok "LLM gateway: logged the task id and got an answer ($line)" || no "LLM gateway: $line $(echo "$r" | jq -c '.error // empty')"

[ $fails = 0 ] && echo "selftest: all PASS" || { echo "selftest: $fails FAIL"; exit 1; }
