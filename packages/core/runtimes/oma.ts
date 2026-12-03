import {
  queryOptions,
  useMutation,
  useQueryClient,
} from "@tanstack/react-query";
import { api } from "../api";
import { runtimeKeys } from "./queries";
import { workspaceKeys } from "../workspace/queries";
import { agentTaskSnapshotKeys } from "../agents/queries";
import type { OMAConnection, OMAInput } from "./oma-schema";
export type { OMAAgent, OMAConnection, OMAInput } from "./oma-schema";
export {
  OMA_DEFAULT_CONCURRENCY,
  OMA_MAX_CONCURRENCY,
} from "./oma-schema";

export { OMA_PROVIDER } from "./cloud-agent";

export const omaKey = (wsId: string) => ["oma", wsId] as const;
// The connection API is admin-only, so members must not poll it: pass
// `enabled: false` for them.
export const omaOptions = (wsId: string, enabled = true) =>
  queryOptions({
    queryKey: omaKey(wsId),
    queryFn: () => api.getOMAConnection(wsId),
    enabled,
    refetchInterval: 5000,
  });

function useConnectionMutation<T>(
  wsId: string,
  mutationFn: (input: T) => Promise<OMAConnection>,
) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn,
    onSuccess: (data) => {
      qc.setQueryData(omaKey(wsId), data);
      void qc.invalidateQueries({ queryKey: ["oma", wsId, "agents"] });
      void qc.invalidateQueries({ queryKey: runtimeKeys.all(wsId) });
    },
  });
}

export function useSaveOMA(wsId: string) {
  return useConnectionMutation(wsId, (input: OMAInput) =>
    api.saveOMAConnection(wsId, input),
  );
}
export function useResumeOMA(wsId: string) {
  return useConnectionMutation(wsId, () => api.resumeOMAConnection(wsId));
}
export function useStopOMA(wsId: string) {
  return useConnectionMutation(wsId, () => api.stopOMAConnection(wsId));
}
export function useCheckOMA(wsId: string) {
  return useMutation({
    mutationFn: (input: OMAInput) => api.checkOMAConnection(wsId, input),
  });
}

export function useDisconnectOMA(wsId: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (expectedActiveAgentIds: string[]) =>
      api.disconnectOMAConnection(wsId, expectedActiveAgentIds),
    onSuccess: (data) => {
      qc.setQueryData(omaKey(wsId), data);
    },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: omaKey(wsId) });
      void qc.invalidateQueries({ queryKey: runtimeKeys.all(wsId) });
      void qc.invalidateQueries({ queryKey: workspaceKeys.agents(wsId) });
      void qc.invalidateQueries({ queryKey: agentTaskSnapshotKeys.all(wsId) });
    },
  });
}

// Member-visible, unlike the connection: any member who may create an agent
// picks the OMA agent to bind.
export const omaAgentsOptions = (wsId: string) =>
  queryOptions({
    queryKey: ["oma", wsId, "agents"],
    queryFn: () => api.listOMAAgents(wsId),
    staleTime: 30_000,
  });
