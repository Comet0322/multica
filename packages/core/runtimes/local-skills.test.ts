// @vitest-environment node
import { afterEach, expect, it, vi } from "vitest";
import { api } from "../api";
import { resolveRuntimeLocalSkills } from "./local-skills";

vi.mock("../api", () => ({
  api: {
    initiateListLocalSkills: vi.fn(),
    getListLocalSkillsResult: vi.fn(),
  },
}));

const request = {
  id: "request",
  runtime_id: "runtime",
  supported: false,
  created_at: "",
  updated_at: "",
};

afterEach(() => {
  vi.useRealTimers();
  vi.resetAllMocks();
});

it("times out before the first publication without interpreting pending defaults as an empty list", async () => {
  vi.useFakeTimers();
  vi.mocked(api.initiateListLocalSkills).mockResolvedValue({ ...request, status: "pending" });
  vi.mocked(api.getListLocalSkillsResult).mockResolvedValue({ ...request, status: "running" });
  const result = expect(resolveRuntimeLocalSkills("runtime")).rejects.toThrow("discovery timed out");
  await vi.advanceTimersByTimeAsync(31_000);
  await result;
  expect(api.getListLocalSkillsResult).toHaveBeenCalledWith("runtime", "request");
});

it("uses the server verification time and preserves the snapshot identity without polling", async () => {
  const verifiedAt = "2026-01-01T00:00:00Z";
  const imageDigest = "sha256:" + "a".repeat(64);
  vi.mocked(api.initiateListLocalSkills).mockResolvedValue({
    ...request,
    status: "completed",
    supported: true,
    skills: [],
    generation: 3,
    verified_at: verifiedAt,
    image_digest: imageDigest,
  });
  await expect(resolveRuntimeLocalSkills("runtime")).resolves.toMatchObject({
    snapshot: { generation: 3, verifiedAt, imageDigest },
    supported: true,
    skills: [],
  });
  expect(api.getListLocalSkillsResult).not.toHaveBeenCalled();
});
