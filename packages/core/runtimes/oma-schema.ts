import { z } from "zod";
import { parseWithFallback } from "../api/schema";

// Mirrors the defaults and bounds in handler/oma_connection.go and
// omaruntime.MaxConcurrencyLimit.
export const OMA_DEFAULT_CONCURRENCY = 3;
export const OMA_MAX_CONCURRENCY = 10;

const schema = z
  .object({
    configured: z.boolean().catch(false),
    available: z.boolean().catch(false),
    name: z.string().catch(""),
    base_url: z.string().catch(""),
    environment_id: z.string().catch(""),
    git_gateway_url: z.string().catch(""),
    has_api_key: z.boolean().catch(false),
    max_concurrency: z.number().int().positive().catch(OMA_DEFAULT_CONCURRENCY),
    enabled: z.boolean().catch(false),
    status: z.string().catch(""),
    last_error: z.string().catch(""),
    runtime_id: z.string().catch(""),
    active_runs: z.number().int().nonnegative().catch(0),
    queued_runs: z.number().int().nonnegative().catch(0),
  })
  .transform((v) => ({
    configured: v.configured,
    available: v.available,
    name: v.name,
    baseUrl: v.base_url,
    environmentId: v.environment_id,
    gitGatewayUrl: v.git_gateway_url,
    hasApiKey: v.has_api_key,
    maxConcurrency: v.max_concurrency,
    enabled: v.enabled,
    status: v.status,
    lastError: v.last_error,
    runtimeId: v.runtime_id,
    activeRuns: v.active_runs,
    queuedRuns: v.queued_runs,
  }));
export type OMAConnection = z.output<typeof schema>;
export type OMAInput = {
  name: string;
  baseUrl: string;
  // Empty keeps the saved key.
  apiKey: string;
  environmentId: string;
  gitGatewayUrl: string;
  maxConcurrency: number;
};
export function parseOMAConnection(data: unknown): OMAConnection {
  return parseWithFallback(
    data,
    schema,
    {
      configured: false,
      available: false,
      name: "",
      baseUrl: "",
      environmentId: "",
      gitGatewayUrl: "",
      hasApiKey: false,
      maxConcurrency: OMA_DEFAULT_CONCURRENCY,
      enabled: false,
      status: "",
      lastError: "",
      runtimeId: "",
      activeRuns: 0,
      queuedRuns: 0,
    },
    { endpoint: "open-managed-agents" },
  );
}

const catalogSchema = z.object({
  items: z.array(z.object({ id: z.string().min(1), name: z.string() })),
});
export type OMAAgent = z.output<typeof catalogSchema>["items"][number];
export function parseOMAAgents(data: unknown): OMAAgent[] {
  return parseWithFallback(
    data,
    catalogSchema,
    { items: [] },
    { endpoint: "open-managed-agents/agents" },
  ).items;
}
