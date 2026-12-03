export const QODER_PROVIDER = "qoder_cloud";
export const OMA_PROVIDER = "open_managed_agents";

/**
 * Whether agents on this provider run on a cloud agent service's own
 * configuration: issues only, no chat, and no skills, models, env or args of
 * their own. Mirrors `isCloudAgentProvider` in handler/cloud_agents.go.
 */
export function isCloudAgentProvider(provider: string | null | undefined): boolean {
  return provider === QODER_PROVIDER || provider === OMA_PROVIDER;
}
