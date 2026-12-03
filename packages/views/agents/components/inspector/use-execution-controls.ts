"use client";

import { useCallback, useMemo } from "react";
import { useQuery } from "@tanstack/react-query";
import type { Agent, AgentRuntime } from "@multica/core/types";
import {
  OMA_PROVIDER,
  QODER_PROVIDER,
  isCloudAgentProvider,
  isRuntimeUsableForUser,
  runtimeModelsOptions,
} from "@multica/core/runtimes";
import { buildModelChangeUpdate, type ModelCatalog } from "./model-change-cleanup";

/**
 * Runtime and model editing shared by the properties panel and the General
 * settings form, so both write the same PATCH for the same change.
 */
export function useExecutionControls({
  agent,
  runtime,
  runtimes,
  currentUserId,
  update,
}: {
  agent: Agent;
  runtime: AgentRuntime | null;
  runtimes: AgentRuntime[];
  currentUserId: string | null;
  update: (data: Record<string, unknown>) => Promise<void>;
}) {
  // A cloud agent runtime's agent is bound to an agent on that service, and the
  // model lives there. Moving between such a runtime and any other would need a
  // different configuration the server either rejects or the bridge refuses, so
  // neither direction is offered.
  const qoderRuntime = runtime?.provider === QODER_PROVIDER;
  const omaRuntime = runtime?.provider === OMA_PROVIDER;
  const cloudAgentRuntime = isCloudAgentProvider(runtime?.provider);
  const isOnline = runtime?.status === "online";
  const canReadRuntime =
    runtime != null && isRuntimeUsableForUser(runtime, currentUserId);
  const canDiscoverRuntimeModels =
    isOnline && canReadRuntime && !cloudAgentRuntime;
  const runtimeOptions = useMemo(
    () =>
      cloudAgentRuntime
        ? runtimes
        : runtimes.filter((r) => !isCloudAgentProvider(r.provider)),
    [cloudAgentRuntime, runtimes],
  );

  // Same query the Thinking / Speed fields already use, so switching model
  // costs no extra request. `null` = not authoritative (offline runtime, still
  // loading, or discovery failed) and must not trigger any clearing.
  const modelsQuery = useQuery(
    runtimeModelsOptions(canDiscoverRuntimeModels ? agent.runtime_id : null),
  );
  const modelCatalog = useMemo<ModelCatalog>(
    () =>
      modelsQuery.isSuccess
        ? modelsQuery.data.supported
          ? modelsQuery.data.models
          : []
        : null,
    [modelsQuery.data, modelsQuery.isSuccess],
  );

  const changeModel = useCallback(
    (model: string) =>
      update(
        buildModelChangeUpdate({
          provider: runtime?.provider ?? "",
          model,
          thinkingLevel: agent.thinking_level ?? "",
          serviceTier: agent.service_tier ?? "",
          catalog: modelCatalog,
        }),
      ),
    [agent.service_tier, agent.thinking_level, modelCatalog, runtime?.provider, update],
  );

  // Model, thinking level, and service tier are runtime/model native. Clear
  // them together so the new runtime resolves its own defaults instead of
  // inheriting incompatible tokens.
  const changeRuntime = useCallback(
    (runtimeId: string) =>
      update({
        runtime_id: runtimeId,
        model: "",
        thinking_level: "",
        service_tier: "",
      }),
    [update],
  );

  return {
    qoderRuntime,
    omaRuntime,
    cloudAgentRuntime,
    canDiscoverRuntimeModels,
    runtimeOptions,
    changeModel,
    changeRuntime,
  };
}
