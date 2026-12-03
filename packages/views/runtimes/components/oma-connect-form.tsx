"use client";

import { useId, useState } from "react";
import { toast } from "sonner";
import {
  OMA_MAX_CONCURRENCY,
  useCheckOMA,
  useSaveOMA,
  type OMAConnection,
  type OMAInput,
} from "@multica/core/runtimes/oma";
import { Button } from "@multica/ui/components/ui/button";
import { Input } from "@multica/ui/components/ui/input";
import { Loader2 } from "@multica/ui/icons";
import { useT } from "../../i18n";

/** The saved connection as a save payload. A blank key keeps the saved one. */
export function savedOMAInput(
  data: OMAConnection,
  fallbackName: string,
): OMAInput {
  return {
    name: data.name || fallbackName,
    baseUrl: data.baseUrl,
    apiKey: "",
    environmentId: data.environmentId,
    gitGatewayUrl: data.gitGatewayUrl,
    maxConcurrency: data.maxConcurrency,
  };
}

/**
 * Connects the workspace to an Open Managed Agents server, or edits its
 * connection. The server checks the environment before it saves, so a failed
 * save leaves the old connection as it was.
 */
export function OMAConnectForm({
  wsId,
  connection,
  submitLabel,
  onSaved,
  onCancel,
}: {
  wsId: string;
  connection: OMAConnection;
  submitLabel: string;
  onSaved?: () => void;
  onCancel?: () => void;
}) {
  const { t } = useT("runtimes");
  const save = useSaveOMA(wsId);
  const check = useCheckOMA(wsId);
  const ids = {
    name: useId(),
    baseUrl: useId(),
    apiKey: useId(),
    environment: useId(),
    gateway: useId(),
    concurrency: useId(),
  };
  const [name, setName] = useState(connection.name || t(($) => $.oma.cloud_title));
  const [baseUrl, setBaseUrl] = useState(connection.baseUrl);
  const [apiKey, setApiKey] = useState("");
  const [environmentId, setEnvironmentId] = useState(connection.environmentId);
  const [gitGatewayUrl, setGitGatewayUrl] = useState(connection.gitGatewayUrl);
  const [maxConcurrency, setMaxConcurrency] = useState(connection.maxConcurrency);

  const busy = save.isPending || check.isPending;
  const input: OMAInput = {
    name: name.trim(),
    baseUrl: baseUrl.trim(),
    apiKey: apiKey.trim(),
    environmentId: environmentId.trim(),
    gitGatewayUrl: gitGatewayUrl.trim(),
    maxConcurrency,
  };
  const ready =
    !!input.name &&
    !!input.baseUrl &&
    !!input.environmentId &&
    (!!input.apiKey || connection.hasApiKey) &&
    Number.isInteger(maxConcurrency) &&
    maxConcurrency >= 1 &&
    maxConcurrency <= OMA_MAX_CONCURRENCY;
  const error = check.error ?? save.error;

  return (
    <form
      className="space-y-4"
      onSubmit={(event) => {
        event.preventDefault();
        if (!ready || busy) return;
        save.mutate(input, {
          onSuccess: () => {
            setApiKey("");
            toast.success(t(($) => $.oma.saved));
            onSaved?.();
          },
        });
      }}
    >
      <div className="space-y-1.5">
        <label htmlFor={ids.name} className="text-caption font-medium">
          {t(($) => $.oma.name)}
        </label>
        <Input
          id={ids.name}
          value={name}
          disabled={busy}
          onChange={(event) => setName(event.target.value)}
        />
      </div>
      <div className="space-y-1.5">
        <label htmlFor={ids.baseUrl} className="text-caption font-medium">
          {t(($) => $.oma.base_url)}
        </label>
        <Input
          id={ids.baseUrl}
          type="url"
          placeholder="https://oma.example.com/v1"
          autoComplete="off"
          spellCheck={false}
          value={baseUrl}
          disabled={busy}
          onChange={(event) => setBaseUrl(event.target.value)}
        />
      </div>
      <div className="space-y-1.5">
        <label htmlFor={ids.apiKey} className="text-caption font-medium">
          {t(($) => $.oma.api_key)}
        </label>
        <Input
          id={ids.apiKey}
          type="password"
          autoComplete="off"
          placeholder={
            connection.hasApiKey ? t(($) => $.oma.keep_secret) : undefined
          }
          value={apiKey}
          disabled={busy}
          onChange={(event) => setApiKey(event.target.value)}
        />
      </div>
      <div className="space-y-1.5">
        <label htmlFor={ids.environment} className="text-caption font-medium">
          {t(($) => $.oma.environment)}
        </label>
        <Input
          id={ids.environment}
          // eslint-disable-next-line no-restricted-syntax -- the environment ID prefix, a technical value
          placeholder="env_…"
          autoComplete="off"
          spellCheck={false}
          value={environmentId}
          disabled={busy}
          onChange={(event) => setEnvironmentId(event.target.value)}
        />
      </div>
      <div className="space-y-1.5">
        <label htmlFor={ids.gateway} className="text-caption font-medium">
          {t(($) => $.oma.git_gateway)}
        </label>
        <Input
          id={ids.gateway}
          type="url"
          autoComplete="off"
          spellCheck={false}
          value={gitGatewayUrl}
          disabled={busy}
          onChange={(event) => setGitGatewayUrl(event.target.value)}
        />
        <p className="text-caption text-muted-foreground">
          {t(($) => $.oma.git_gateway_hint)}
        </p>
      </div>
      <div className="space-y-1.5">
        <label htmlFor={ids.concurrency} className="block text-caption font-medium">
          {t(($) => $.oma.concurrency)}
        </label>
        <Input
          id={ids.concurrency}
          type="number"
          min={1}
          max={OMA_MAX_CONCURRENCY}
          className="w-28"
          value={maxConcurrency}
          disabled={busy}
          onChange={(event) => setMaxConcurrency(Number(event.target.value))}
        />
        <p className="text-caption text-muted-foreground">
          {t(($) => $.oma.concurrency_hint)}
        </p>
      </div>
      {error && (
        <p role="alert" className="text-caption text-destructive">
          {error.message}
        </p>
      )}
      {check.isSuccess && !error && (
        <p role="status" className="text-caption text-muted-foreground">
          {t(($) => $.oma.check_passed)}
        </p>
      )}
      <div className="flex flex-wrap justify-end gap-2">
        {onCancel && (
          <Button type="button" variant="ghost" disabled={busy} onClick={onCancel}>
            {t(($) => $.oma.cancel)}
          </Button>
        )}
        <Button
          type="button"
          variant="outline"
          disabled={!ready || busy}
          aria-busy={check.isPending}
          onClick={() => check.mutate(input)}
        >
          {check.isPending && <Loader2 aria-hidden="true" className="animate-spin" />}
          {t(($) => $.oma.check)}
        </Button>
        <Button type="submit" disabled={!ready || busy} aria-busy={save.isPending}>
          {save.isPending && <Loader2 aria-hidden="true" className="animate-spin" />}
          {submitLabel}
        </Button>
      </div>
    </form>
  );
}
