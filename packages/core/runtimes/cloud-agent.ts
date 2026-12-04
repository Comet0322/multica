import type { RuntimeModelThinkingLevel } from "../types";

export const QODER_PROVIDER = "qoder_cloud";
export const OMA_PROVIDER = "open_managed_agents";

/**
 * Whether agents on this provider run on a cloud agent service's own
 * configuration: no env, args or MCP config of their own. Qoder agents also
 * take no skills, model or thinking level; Open Managed Agents takes all
 * three (`qoderOverrides.validate` in handler/qoder_catalog.go). Mirrors
 * `isCloudAgentProvider` in handler/cloud_agents.go.
 */
export function isCloudAgentProvider(provider: string | null | undefined): boolean {
  return provider === QODER_PROVIDER || provider === OMA_PROVIDER;
}

/**
 * The efforts an Open Managed Agents session takes (`omaruntime` plan.go).
 * OMA has no runtime-side model catalog to read them from.
 */
export const OMA_THINKING_LEVELS: RuntimeModelThinkingLevel[] = [
  { value: "low", label: "Low" },
  { value: "medium", label: "Medium" },
  { value: "high", label: "High" },
  { value: "xhigh", label: "Extra high" },
  { value: "max", label: "Max" },
];
