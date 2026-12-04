// @vitest-environment node
import { describe, it, expect } from "vitest";
import { parseOMAAgents, parseOMAConnection } from "./oma-schema";

const FIXTURE_VALUE_1 = "must-not-surface";

describe("Open Managed Agents response boundary", () => {
  it("disables configuration for malformed responses", () => {
    for (const input of [null, {}, { available: "true" }, "bad"]) {
      expect(parseOMAConnection(input).available).toBe(false);
    }
  });

  it("maps the connection view and drops anything else", () => {
    const result = parseOMAConnection({
      configured: true,
      available: true,
      name: "OMA",
      base_url: "http://oma.test/v1",
      environment_id: "env_a",
      git_gateway_url: "http://git.test",
      has_api_key: true,
      max_concurrency: 5,
      enabled: true,
      status: "online",
      last_error: "",
      runtime_id: "rt-1",
      active_runs: 2,
      queued_runs: 1,
      api_key: FIXTURE_VALUE_1,
    });
    expect(result).toEqual({
      configured: true,
      available: true,
      name: "OMA",
      baseUrl: "http://oma.test/v1",
      environmentId: "env_a",
      gitGatewayUrl: "http://git.test",
      hasApiKey: true,
      maxConcurrency: 5,
      enabled: true,
      status: "online",
      lastError: "",
      runtimeId: "rt-1",
      activeRuns: 2,
      queuedRuns: 1,
    });
    expect(JSON.stringify(result)).not.toContain(FIXTURE_VALUE_1);
  });

  it("defaults a malformed limit and a negative count", () => {
    expect(
      parseOMAConnection({
        available: true,
        max_concurrency: 0,
        active_runs: -1,
        queued_runs: "2",
      }),
    ).toMatchObject({
      available: true,
      maxConcurrency: 3,
      activeRuns: 0,
      queuedRuns: 0,
    });
  });
});

describe("Open Managed Agents agent list boundary", () => {
  it("keeps identity and name only", () => {
    expect(
      parseOMAAgents({
        items: [{ id: "agent_a", name: "Pi", config: { secret: "x" } }],
      }),
    ).toEqual([{ id: "agent_a", name: "Pi" }]);
  });

  it("falls back to an empty list for malformed responses", () => {
    for (const malformed of [
      null,
      {},
      { items: "bad" },
      { items: [{ id: 1, name: "bad" }] },
      { items: [{ id: "", name: "empty id" }] },
    ]) {
      expect(parseOMAAgents(malformed)).toEqual([]);
    }
  });
});
