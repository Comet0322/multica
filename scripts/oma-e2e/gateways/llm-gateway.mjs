// LLM gateway stand-in (e2e only). OMA's model card points its base_url here.
// Logs one JSON line per request with whether x-oma-multica-task-id arrived,
// drops caller credentials and x-oma-* headers, and forwards to Anthropic with
// the key read from ANTHROPIC_KEY_FILE (never logged), and the request's model.
// Streams responses.
import http from "node:http";
import https from "node:https";
import fs from "node:fs";

const PORT = Number(process.env.PORT ?? "18795");
const HOST = process.env.HOST ?? "127.0.0.1";
const UPSTREAM = new URL(process.env.UPSTREAM ?? "https://api.anthropic.com");
const keyFile = process.env.ANTHROPIC_KEY_FILE;
if (!keyFile) throw new Error("ANTHROPIC_KEY_FILE is required");
const key = () => fs.readFileSync(keyFile, "utf8").trim();

const drop = new Set(["host", "authorization", "x-api-key", "connection", "content-length", "transfer-encoding"]);

http.createServer((req, res) => {
  const taskId = req.headers["x-oma-multica-task-id"];
  const headers = {};
  for (const [k, v] of Object.entries(req.headers)) if (!drop.has(k) && !k.startsWith("x-oma-")) headers[k] = v;
  headers["x-api-key"] = key();
  const started = Date.now();
  const chunks = [];
  req.on("data", c => chunks.push(c));
  req.on("end", () => {
    const body = Buffer.concat(chunks);
    let model = null;
    try { model = JSON.parse(body.toString("utf8")).model ?? null; } catch { /* not a JSON body */ }
    if (body.length) headers["content-length"] = String(body.length);
    const upReq = https.request({ protocol: UPSTREAM.protocol, hostname: UPSTREAM.hostname, port: UPSTREAM.port || 443,
      path: req.url, method: req.method, headers }, up => {
      process.stdout.write(JSON.stringify({ ts: new Date().toISOString(), method: req.method, path: req.url, model,
        x_oma_multica_task_id: typeof taskId === "string" ? taskId : null, status: up.statusCode, ms: Date.now() - started }) + "\n");
      res.writeHead(up.statusCode ?? 502, up.headers);
      up.pipe(res);
    });
    upReq.on("error", e => {
      process.stdout.write(JSON.stringify({ ts: new Date().toISOString(), path: req.url, x_oma_multica_task_id: taskId ?? null, error: e.message }) + "\n");
      if (!res.headersSent) res.writeHead(502); res.end();
    });
    upReq.end(body);
  });
}).listen(PORT, HOST, () => process.stdout.write(JSON.stringify({ event: "listening", host: HOST, port: PORT }) + "\n"));
