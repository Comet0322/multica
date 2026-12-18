// @vitest-environment node
import { describe, expect, it } from "vitest";
import { parseWithFallback } from "./schema";
import {
  MALFORMED_RUNTIME_LOCAL_SKILL_LIST_REQUEST,
  RuntimeLocalSkillListRequestSchema,
} from "./schemas";

const completed = { id: "request", runtime_id: "runtime", status: "completed", supported: true };
const snapshot = {
  ...completed,
  generation: 2,
  verified_at: "2026-01-01T00:00:00Z",
  skills: [{
    key: "plugin:tool", name: "tool", source_path: "~/skills/tool",
    provider: "claude", root: "plugin", plugin: "plugin", can_disable: true, file_count: 1,
  }],
};

describe("runtime local skill responses", () => {
  it("keeps snapshot identity and accepts omitted empty skills on live responses", () => {
    expect(RuntimeLocalSkillListRequestSchema.parse(snapshot)).toMatchObject(snapshot);
    const live = { ...completed, mcp_supported: true, mcp_servers: [{ name: "server", enabled: true }] };
    expect(RuntimeLocalSkillListRequestSchema.parse(live)).toMatchObject(live);
  });

  it.each([{ mcp_supported: true }, { mcp_servers: [] }, { mcp_supported: false },
    { mcp_supported: false, mcp_servers: [{ name: "a", enabled: true }] },
    { mcp_supported: true, mcp_servers: [{ name: "a" }] },
    { mcp_supported: true, mcp_servers: [{ name: "", enabled: true }] },
    { mcp_supported: true, mcp_servers: Array(2).fill({ name: "duplicated", enabled: true }) },
    { verified_at: "broken" }, { skills: undefined }, { skills: [{}] }, { supported: null }, { status: "unknown" }])(
    "fails discovery for malformed snapshots %j",
    (fields) => {
      const result = parseWithFallback(
        { ...snapshot, ...fields },
        RuntimeLocalSkillListRequestSchema,
        MALFORMED_RUNTIME_LOCAL_SKILL_LIST_REQUEST,
        { endpoint: "local-skills" },
      );
      expect(result.status).toBe("failed");
    },
  );
});
