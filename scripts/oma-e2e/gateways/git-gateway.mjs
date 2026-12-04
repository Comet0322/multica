// git gateway stand-in (e2e only). Runs in the kind cluster so it sees the
// sandbox pod's real source IP. For each git smart-HTTP request it:
//   1. resolves the source pod IP to a sandbox (sandbox-service GET /v1/resolve),
//   2. maps the sandbox's create metadata oma-session-id to multica_task_id (OMA GET /v1/sessions/{id}),
//   3. reads the task's repositories (Multica GET /api/task-context?task_id=, service key),
//   4. allows only those repositories (push only to refs/heads/multica/*, no tag, no deletion),
//   5. proxies to GitLab with the bot token and logs one JSON line per decision.
// No Istio on kind: the mTLS service-account check is skipped and every log
// line says so. Node 22, no dependencies.
import http from "node:http";
import fs from "node:fs";

const env = (k, d) => process.env[k] ?? d;
const PORT = Number(env("PORT", "8080"));
const GIT_HOSTS = env("GIT_HOSTS", "gitlab.sim:8929").split(",").map(s => s.trim().toLowerCase());
const UPSTREAM = env("UPSTREAM", "http://127.0.0.1:8929");          // where GitLab answers
const SANDBOX_API = env("SANDBOX_API", "http://sandbox-service.sandbox-system.svc:8080");
const SANDBOX_NAMESPACES = env("SANDBOX_NAMESPACES", "sbx-b").split(",");
const OMA_API = env("OMA_API", "");
const MULTICA_API = env("MULTICA_API", "");
// fake: a session whose metadata has e2e_fake_task_context (JSON with the
// task-context response shape) uses it instead of Multica. For --direct runs
// before the task context API exists. Anything else still goes to Multica.
const ALLOW_FAKE = env("TASK_CONTEXT_FAKE", "0") === "1";
const read = f => fs.readFileSync(f, "utf8").trim();
const BOT_TOKEN = () => read(env("BOT_TOKEN_FILE", "/secrets/bot-token"));
const RESOLVER_KEY = () => read(env("RESOLVER_KEY_FILE", "/secrets/resolver-key"));
const OMA_KEY = () => read(env("OMA_KEY_FILE", "/secrets/oma-key"));
const TASK_CONTEXT_KEY = () => read(env("TASK_CONTEXT_KEY_FILE", "/secrets/task-context-key"));
const SA_NOTE = "mTLS service-account check skipped: no Istio on kind";

const out = rec => process.stdout.write(JSON.stringify({ ts: new Date().toISOString(), sa_check: SA_NOTE, ...rec }) + "\n");

async function getJSON(url, headers) {
  const r = await fetch(url, { headers, signal: AbortSignal.timeout(10_000) });
  const text = await r.text();
  let body = null; try { body = JSON.parse(text); } catch {}
  return { status: r.status, body };
}

async function resolve(ip) {
  for (const ns of SANDBOX_NAMESPACES) {
    const r = await getJSON(`${SANDBOX_API}/v1/resolve?namespace=${encodeURIComponent(ns)}&ip=${encodeURIComponent(ip)}`,
      { "OPEN-SANDBOX-API-KEY": RESOLVER_KEY() });
    if (r.status === 200 && r.body) return r.body;
    if (r.status !== 404) throw new Error(`resolve ${ns}: HTTP ${r.status}`);
  }
  return null;
}

async function taskFor(sandbox) {
  const sessionId = sandbox.metadata?.["oma-session-id"];
  if (!sessionId) return { reason: "sandbox has no oma-session-id metadata" };
  const s = await getJSON(`${OMA_API}/v1/sessions/${encodeURIComponent(sessionId)}`, { authorization: `Bearer ${OMA_KEY()}` });
  if (s.status !== 200 || !s.body) return { sessionId, reason: `OMA session lookup HTTP ${s.status}` };
  const md = s.body.metadata ?? {};
  const taskId = md.multica_task_id;
  if (!taskId) return { sessionId, reason: "session has no multica_task_id" };
  if (ALLOW_FAKE && typeof md.e2e_fake_task_context === "string") {
    try { return { sessionId, taskId, ctx: JSON.parse(md.e2e_fake_task_context), source: "fake (session metadata)" }; }
    catch { return { sessionId, taskId, reason: "bad e2e_fake_task_context" }; }
  }
  const c = await getJSON(`${MULTICA_API}/api/task-context?task_id=${encodeURIComponent(taskId)}`,
    { authorization: `Bearer ${TASK_CONTEXT_KEY()}` });
  if (c.status !== 200 || !c.body) return { sessionId, taskId, reason: `task-context HTTP ${c.status}` };
  return { sessionId, taskId, ctx: c.body, source: "multica task-context" };
}

const norm = s => s.toLowerCase().replace(/\.git$/, "").replace(/\/+$/, "");
// Multica's task context answers 200 only for a live task (dispatched or
// running) and 404 otherwise, so a 200 plus a matching repository allows.
// The status is checked only to catch a fake context written as ended.
const LIVE = new Set(["dispatched", "running", "claimed"]);
function repoAllowed(ctx, host, path) {
  const st = ctx?.task?.status;
  if (st !== undefined && !LIVE.has(st)) return `task status ${st}`;
  for (const r of ctx.repositories ?? []) {
    try {
      const u = new URL(r.url);
      // Multica's task context gives "host" as the hostname without the port; the
      // gateway's host is "host:port" for a nonstandard port.
      const rh = (r.host ?? u.host).toLowerCase();
      const hostOk = rh === host || (rh === host.replace(/:\d+$/, "") && u.host.toLowerCase() === host);
      if (hostOk && norm(u.pathname.replace(/^\//, "")) === norm(path)) return null;
    } catch {}
  }
  return "repository not in the task's project";
}

// Smart-HTTP receive-pack commands: "<old> <new> <ref>\0caps" pkt-lines up to the flush packet.
function pushCommands(buf) {
  const cmds = []; let i = 0;
  while (i + 4 <= buf.length) {
    const n = parseInt(buf.subarray(i, i + 4).toString(), 16);
    if (n === 0) break;
    const line = buf.subarray(i + 4, i + n).toString().split("\0")[0].trim();
    const [oldId, newId, ref] = line.split(" ");
    cmds.push({ oldId, newId, ref }); i += n;
  }
  return cmds;
}
function pushRefused(cmds) {
  for (const c of cmds) {
    if (!c.ref?.startsWith("refs/heads/multica/")) return `push to ${c.ref} (only refs/heads/multica/*)`;
    if (/^0+$/.test(c.newId ?? "")) return `deletion of ${c.ref}`;
  }
  return null;
}

const MARKERS = ["/info/refs", "/git-upload-pack", "/git-receive-pack"];

http.createServer(async (req, res) => {
  const src = (req.socket.remoteAddress ?? "").replace(/^::ffff:/, "");
  const url = new URL(req.url, "http://x");
  const rec = { src_ip: src, method: req.method, path: url.pathname, service: url.searchParams.get("service") ?? undefined };
  const refuse = (code, reason) => { out({ ...rec, decision: "deny", reason }); res.writeHead(code, { "content-type": "text/plain" }); res.end(`git gateway: ${reason}\n`); };
  try {
    if (url.pathname === "/healthz") { res.end("ok\n"); return; }
    const parts = url.pathname.replace(/^\/+/, "").split("/");
    const host = (parts.shift() ?? "").toLowerCase();
    const rest = "/" + parts.join("/");
    const marker = MARKERS.find(m => rest.endsWith(m));
    if (!GIT_HOSTS.includes(host)) return refuse(403, `unknown git host ${host}`);
    if (!marker) return refuse(403, "not a git smart-HTTP request");
    const repoPath = rest.slice(1, rest.length - marker.length);
    Object.assign(rec, { host, repo: repoPath });
    const sandbox = await resolve(src);
    if (!sandbox) return refuse(403, "source IP is not a running sandbox");
    Object.assign(rec, { sandbox: sandbox.sandboxId, namespace: sandbox.namespace, pod: sandbox.pod, service_account: sandbox.serviceAccount });
    const t = await taskFor(sandbox);
    Object.assign(rec, { session: t.sessionId, task: t.taskId, context_source: t.source });
    if (!t.ctx) return refuse(403, t.reason);
    const why = repoAllowed(t.ctx, host, repoPath);
    if (why) return refuse(403, why);
    const chunks = []; for await (const c of req) chunks.push(c);
    const body = Buffer.concat(chunks);
    const isPush = marker === "/git-receive-pack" || url.searchParams.get("service") === "git-receive-pack";
    if (marker === "/git-receive-pack") {
      const refused = pushRefused(pushCommands(body));
      if (refused) return refuse(403, refused);
    }
    const headers = { ...req.headers, authorization: "Basic " + Buffer.from("bot:" + BOT_TOKEN()).toString("base64") };
    for (const k of ["host", "content-length", "connection", "transfer-encoding", "keep-alive"]) delete headers[k];
    const up = await fetch(UPSTREAM + rest + url.search, { method: req.method, headers, body: req.method === "GET" ? undefined : body, redirect: "manual" });
    out({ ...rec, decision: "allow", push: isPush || undefined, upstream_status: up.status });
    const h = {}; up.headers.forEach((v, k) => { if (!["content-encoding", "transfer-encoding", "content-length", "connection"].includes(k)) h[k] = v; });
    res.writeHead(up.status, h);
    res.end(Buffer.from(await up.arrayBuffer()));
  } catch (e) {
    refuse(502, `error: ${e.message}`);
  }
}).listen(PORT, () => out({ event: "listening", port: PORT, git_hosts: GIT_HOSTS, fake_task_context: ALLOW_FAKE }));
