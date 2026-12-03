"use client";

import { useEffect, useState } from "react";
import { toast } from "sonner";
import type { Agent } from "@multica/core/types";
import { omaAgentId } from "@multica/core/agents";
import { Button } from "@multica/ui/components/ui/button";
import { OMAAgentSelect } from "../oma-agent-select";
import { useT } from "../../../i18n";

export function OMAAgentTab({
  agent,
  onSave,
  onDirtyChange,
  canEdit = true,
}: {
  agent: Agent;
  canEdit?: boolean;
  onSave: (updates: {
    runtime_config: Record<string, unknown>;
  }) => Promise<void>;
  onDirtyChange?: (dirty: boolean) => void;
}) {
  const { t } = useT("runtimes");
  const savedAgentId = omaAgentId(agent.runtime_config);
  const [draft, setDraft] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const value = draft ?? savedAgentId;
  const dirty = value !== savedAgentId;
  useEffect(() => {
    onDirtyChange?.(dirty);
  }, [dirty, onDirtyChange]);
  const disabled = saving || !canEdit;
  return (
    <form
      className="space-y-5"
      onSubmit={async (event) => {
        event.preventDefault();
        if (!dirty || !value || disabled) return;
        setSaving(true);
        try {
          await onSave({
            runtime_config: { ...agent.runtime_config, oma_agent_id: value },
          });
          setDraft(null);
          toast.success(t(($) => $.oma.agent_saved));
        } catch (error) {
          toast.error(
            error instanceof Error
              ? error.message
              : t(($) => $.oma.agent_save_failed),
          );
        } finally {
          setSaving(false);
        }
      }}
    >
      <OMAAgentSelect value={value} onChange={setDraft} disabled={disabled} />
      <Button type="submit" disabled={!dirty || !value || disabled}>
        {saving ? t(($) => $.oma.working) : t(($) => $.oma.save_agent)}
      </Button>
    </form>
  );
}
