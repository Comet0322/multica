// Drives the web app against a local Multica server and a local OMA, and
// screenshots each step into this folder. Run from the repo root:
//   WEB=http://localhost:28752 OMA=http://127.0.0.1:28760/v1 \
//   OMA_KEY_FILE=… OMA_ENV=env_… ADMIN=a@pr9.test MEMBER=b@pr9.test \
//   node docs/evidence/pr9/capture.mjs [step ...]
// The OMA key is read from a file and typed into a password field. It is never
// printed and never appears in a screenshot.
import { chromium } from "playwright";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const out = path.dirname(fileURLToPath(import.meta.url));
const WEB = process.env.WEB;
const OMA = process.env.OMA;
const OMA_ENV = process.env.OMA_ENV;
const KEY = fs.readFileSync(process.env.OMA_KEY_FILE, "utf8").trim();
const WS = process.env.WS_SLUG ?? "oma-evidence";

const browser = await chromium.launch({
  executablePath:
    process.env.CHROME ??
    `${process.env.HOME}/.cache/ms-playwright/chromium_headless_shell-1217/chrome-headless-shell-linux64/chrome-headless-shell`,
});

// Optional: a folder that keeps each user's cookies between runs, so a rerun
// does not wait out the one-minute send-code throttle.
// The dev server's error overlay opens on every console.error, including the
// logged 4xx of a failed check. It is not part of the product.
async function hideDevOverlay(page) {
  await page.addInitScript(() => {
    const style = document.createElement("style");
    style.textContent = "nextjs-portal{display:none!important}";
    document.addEventListener("DOMContentLoaded", () => document.head.append(style));
  });
  return page;
}
const STATE = process.env.STATE_DIR;
async function login(email) {
  const file = STATE && path.join(STATE, `${email}.json`);
  if (file && fs.existsSync(file)) {
    const ctx = await browser.newContext({
      viewport: { width: 1360, height: 860 },
      storageState: file,
    });
    return { ctx, page: await hideDevOverlay(await ctx.newPage()) };
  }
  const ctx = await browser.newContext({ viewport: { width: 1360, height: 860 } });
  // The server throttles send-code to one per minute per address and the dev
  // code is single use, so a second login for the same address has to wait.
  let res;
  for (let attempt = 0; attempt < 3; attempt++) {
    await ctx.request.post(`${WEB}/auth/send-code`, { data: { email } });
    res = await ctx.request.post(`${WEB}/auth/verify-code`, {
      data: { email, code: "888888" },
    });
    if (res.ok()) break;
    await new Promise((r) => setTimeout(r, 61000));
  }
  if (!res.ok()) throw new Error(`login ${email}: ${res.status()}`);
  if (file) await ctx.storageState({ path: file });
  const page = await hideDevOverlay(await ctx.newPage());
  return { ctx, page };
}

const arg = (name, fallback) =>
  process.argv.find((x) => x.startsWith(`--${name}=`))?.split("=")[1] ?? fallback;
// --part=setup connects and binds one agent; --part=manage drives the rest.
const part = arg("part", "all");
let n = Number(arg("n", "0"));
async function shot(page, name) {
  n += 1;
  const file = `${String(n).padStart(2, "0")}-${name}.png`;
  // The Next.js dev overlay badge is not part of the product.
  await page.addStyleTag({ content: "nextjs-portal{display:none!important}" });
  await page.waitForTimeout(600);
  await page.screenshot({ path: path.join(out, file) });
  console.log("shot", file);
}

const dialog = (page) => page.locator("[role=dialog]:not([data-nextjs-dialog]),[role=alertdialog]");

// ── admin ───────────────────────────────────────────────────────────────
const admin = await login(process.env.ADMIN);
const a = admin.page;
if (part === "all" || part === "setup") {
await a.goto(`${WEB}/${WS}/runtimes`);
await a.getByRole("button", { name: "Add runtime" }).first().waitFor();
await shot(a, "runtimes-empty-workspace");

await a.getByRole("button", { name: "Add runtime" }).first().click();
await a.getByRole("menuitem", { name: /Open Managed Agents/ }).waitFor();
await shot(a, "add-menu");
await a.getByRole("menuitem", { name: /Open Managed Agents/ }).click();
await dialog(a).waitFor();
await shot(a, "connect-dialog-empty");

// Validation without a reachable OMA.
await dialog(a).getByLabel("Server URL").fill("http://127.0.0.1:9/v1");
await dialog(a).getByLabel("API key").fill("not-a-real-key");
await dialog(a).getByLabel("Environment ID").fill("env_missing");
await dialog(a).getByRole("button", { name: "Test connection" }).click();
await dialog(a).getByRole("alert").waitFor();
await shot(a, "check-fails-unreachable");

// Against the real local OMA, with a wrong environment.
await dialog(a).getByLabel("Server URL").fill(OMA);
await dialog(a).getByLabel("API key").fill(KEY);
await dialog(a).getByLabel("Environment ID").fill("env_doesnotexist");
await dialog(a).getByRole("button", { name: "Test connection" }).click();
await dialog(a).getByRole("alert").waitFor();
await shot(a, "check-fails-environment");

// Against the real local OMA.
await dialog(a).getByLabel("Environment ID").fill(OMA_ENV);
await dialog(a).getByRole("button", { name: "Test connection" }).click();
await dialog(a).getByRole("status").waitFor();
await shot(a, "check-passes");

await dialog(a).getByRole("button", { name: "Connect", exact: true }).click();
await dialog(a).waitFor({ state: "hidden" });
await a.waitForTimeout(500);
await shot(a, "runtimes-connected");

await a.getByText("Open Managed Agents").first().click();
await a.getByText("Online").first().waitFor({ timeout: 30000 });
await shot(a, "detail-online");

// Create an agent bound to an OMA agent.
await a.getByRole("button", { name: "Create an agent with it" }).first().click();
await a.getByText("OMA agent").first().waitFor();
await a.getByPlaceholder("e.g. Deep Research Agent").fill("OMA reviewer");
await a.getByPlaceholder(/What does this agent do/).fill("Reviews pull requests on the OMA runtime");
const pick = a.getByRole("combobox").filter({ hasText: /Select an agent/ });
await pick.scrollIntoViewIfNeeded();
await shot(a, "create-agent-form");
await pick.click();
await a.getByRole("option", { name: "pi-reviewer" }).waitFor();
await shot(a, "agent-picker-options");
await a.getByRole("option", { name: "pi-reviewer" }).click();
await shot(a, "agent-picker-chosen");
await a.getByRole("button", { name: "Create agent" }).click();
await a.waitForURL(/\/agents\/new\/done\//);
await a.waitForTimeout(1500);
await shot(a, "agent-created");
console.log("agent url", a.url());
}

if (part === "all" || part === "manage") {
  // The bound agent, its settings tab, and rebinding it.
  await a.goto(`${WEB}/${WS}/agents`);
  await a.getByText("OMA reviewer").first().click();
  await a.waitForURL(/\/agents\/[0-9a-f-]{36}/);
  await a.getByText("OMA agent").first().waitFor();
  await shot(a, "agent-detail");
  const agentUrl = a.url().split("?")[0];
  await a.goto(`${agentUrl}?view=runtime_config`);
  const pick = dialog(a).getByRole("combobox").filter({ hasText: /pi-|Select an agent/ });
  await pick.waitFor();
  await shot(a, "agent-settings-oma-tab");
  const other = /writer/.test(await pick.innerText()) ? "pi-reviewer" : "pi-writer";
  await pick.click();
  await a.getByRole("option", { name: other }).click();
  await dialog(a).getByRole("button", { name: "Save association" }).click();
  await a.getByText("Agent association with Open Managed Agents saved").first().waitFor();
  await shot(a, "agent-rebound");

  // The runtime page with its agent, then pause and resume.
  await a.goto(`${WEB}/${WS}/runtimes/open-managed-agents`);
  await a.getByText("OMA reviewer").first().waitFor();
  await shot(a, "detail-with-agent");
  await a.getByRole("button", { name: "Pause", exact: true }).click();
  await dialog(a).waitFor();
  await shot(a, "pause-confirm");
  await dialog(a).getByRole("button", { name: "Pause" }).click();
  await a.getByRole("button", { name: "Resume" }).waitFor();
  await shot(a, "detail-paused");
  await a.getByRole("button", { name: "Resume" }).click();
  await a.getByRole("button", { name: "Pause", exact: true }).waitFor();
  await shot(a, "detail-resumed");

  // Disconnect asks first and names the agents it unbinds. Cancel keeps it.
  await a.getByRole("button", { name: "Disconnect", exact: true }).click();
  await dialog(a).waitFor();
  await shot(a, "disconnect-confirm");
  await dialog(a).getByRole("button", { name: "Cancel" }).click();
}

if (part === "all" || part === "member") {
  // A member sees the runtime and can pick an OMA agent, but cannot manage it.
  const member = await login(process.env.MEMBER);
  const m = member.page;
  await m.goto(`${WEB}/${WS}/runtimes`);
  await m.getByText("Open Managed Agents").first().waitFor();
  await shot(m, "member-runtimes");
  await m.goto(`${WEB}/${WS}/runtimes/open-managed-agents`);
  await m.getByText("Open Managed Agents").first().waitFor();
  await shot(m, "member-detail");
  await m.getByRole("button", { name: "Create an agent with it" }).first().click();
  await m.getByText("OMA agent").first().waitFor();
  const pickM = m.getByRole("combobox").filter({ hasText: /Select an agent/ });
  await pickM.scrollIntoViewIfNeeded();
  await pickM.click();
  await m.getByRole("option", { name: "pi-writer" }).waitFor();
  await shot(m, "member-agent-picker");
}

if (part === "all" || part === "disconnect") {
  // Disconnect for real; the bound agent is unbound and the form comes back.
  await a.goto(`${WEB}/${WS}/runtimes/open-managed-agents`);
  await a.getByRole("button", { name: "Disconnect", exact: true }).click();
  await dialog(a).waitFor();
  await dialog(a).getByRole("button", { name: "Disconnect" }).click();
  await a.getByText("Open Managed Agents disconnected").first().waitFor();
  await shot(a, "disconnected");
}

await browser.close();
