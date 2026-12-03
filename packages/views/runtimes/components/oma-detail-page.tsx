"use client";

import { useState, type ReactNode } from "react";
import { AlertCircle, KeyRound, Loader2, Pencil, Plus } from "@multica/ui/icons";
import { toast } from "sonner";
import { useQuery } from "@tanstack/react-query";
import type { Agent, AgentRuntime } from "@multica/core/types";
import { useAuthStore } from "@multica/core/auth";
import { useWorkspaceId } from "@multica/core/hooks";
import { useWorkspacePaths } from "@multica/core/paths";
import { useWorkspacePresenceMap } from "@multica/core/agents";
import { isRuntimeUsableForUser } from "@multica/core/runtimes";
import { runtimeListOptions } from "@multica/core/runtimes/queries";
import {
  OMA_PROVIDER,
  omaOptions,
  useCheckOMA,
  useDisconnectOMA,
  useResumeOMA,
  useStopOMA,
  type OMAConnection,
} from "@multica/core/runtimes/oma";
import {
  agentListOptions,
  memberListOptions,
} from "@multica/core/workspace/queries";
import { Badge } from "@multica/ui/components/ui/badge";
import { Button } from "@multica/ui/components/ui/button";
import { Skeleton } from "@multica/ui/components/ui/skeleton";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@multica/ui/components/ui/alert-dialog";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@multica/ui/components/ui/dialog";
import { cn } from "@multica/ui/lib/utils";
import { CollectionPageState } from "../../layout/collection-page";
import {
  OBJECT_PAGE_BODY,
  ObjectIdentity,
  ObjectPage,
  ObjectSection,
} from "../../layout/object-page";
import { AppLink, useNavigation } from "../../navigation";
import { createPathWithParams } from "../../agents/create/squad-param";
import { useT } from "../../i18n";
import { OMAConnectForm } from "./oma-connect-form";
import { ProviderLogo } from "./provider-logo";
import { QoderSection } from "./qoder-connection-cards";
import { ServingAgentList } from "./runtime-detail";
import { UsageSection } from "./usage-section";
import { parseActiveAgentsConflict } from "./delete-runtime-dialog";

/** Route locator of the workspace's Open Managed Agents page. */
export const OMA_RUNTIME_LOCATOR = "open-managed-agents";

const LAYOUT_ID = "multica_runtime_detail_layout";

/**
 * Whether a runtimes route locator names Open Managed Agents: its own
 * locator, the machine id its runtime registers under, or the id of an OMA
 * runtime.
 */
export function isOMALocator(
  locator: string,
  runtimes: AgentRuntime[],
): boolean {
  return (
    locator === OMA_RUNTIME_LOCATOR ||
    locator.startsWith("cloud:oma-managed-") ||
    runtimes.some(
      (runtime) => runtime.id === locator && runtime.provider === OMA_PROVIDER,
    )
  );
}

export type OMAStatus = "stopped" | "online" | "error" | "offline" | "starting";

export function omaStatus(
  connection: Pick<OMAConnection, "enabled" | "status">,
): OMAStatus {
  if (!connection.enabled) return "stopped";
  if (connection.status === "online") return "online";
  if (connection.status === "error") return "error";
  if (connection.status === "offline") return "offline";
  return "starting";
}

export function omaIsOnline(connection: OMAConnection): boolean {
  return (
    connection.configured &&
    connection.enabled &&
    connection.status === "online"
  );
}

/**
 * What a member can see of the connection: the connection API is admin-only,
 * so only the runtime the connection registered is known to them.
 */
export function omaViewFromRuntime(runtime: AgentRuntime): OMAConnection {
  return {
    configured: true,
    available: true,
    name: "",
    baseUrl: "",
    environmentId: "",
    gitGatewayUrl: "",
    hasApiKey: false,
    maxConcurrency: 0,
    enabled: true,
    status: runtime.status === "online" ? "online" : "offline",
    lastError: "",
    runtimeId: runtime.id,
    activeRuns: 0,
    queuedRuns: 0,
  };
}

export function OMAStatusBadge({
  connection,
}: {
  connection: OMAConnection;
}) {
  const { t } = useT("runtimes");
  const status = connection.configured ? omaStatus(connection) : "not_configured";
  const tone =
    status === "online"
      ? "bg-success/10 text-success"
      : status === "error"
        ? "bg-destructive/10 text-destructive"
        : status === "starting"
          ? "bg-warning/10 text-warning"
          : "bg-muted text-muted-foreground";
  return (
    <Badge variant="secondary" className={tone}>
      <span aria-hidden="true" className="size-1.5 rounded-full bg-current" />
      {t(($) => $.oma[status])}
    </Badge>
  );
}

/**
 * The workspace's Open Managed Agents: one shared connection, so the page
 * manages the connection directly instead of listing harnesses on a machine.
 * Only admins can read the connection; a member sees the runtime and its
 * agents.
 */
export function OMADetailPage() {
  const { t } = useT("runtimes");
  const wsId = useWorkspaceId();
  const paths = useWorkspacePaths();
  const navigation = useNavigation();
  const userId = useAuthStore((state) => state.user?.id ?? null);
  const { data: members = [], isPending: membersPending } = useQuery(
    memberListOptions(wsId),
  );
  const member = members.find((m) => m.user_id === userId);
  const isAdmin = member?.role === "owner" || member?.role === "admin";
  const connection = useQuery(omaOptions(wsId, isAdmin));
  const { data: runtimes = [], isLoading: runtimesLoading } = useQuery(
    runtimeListOptions(wsId),
  );
  const { data: agents = [] } = useQuery(agentListOptions(wsId));
  const { byAgent: presenceMap } = useWorkspacePresenceMap(wsId);

  const title = t(($) => $.oma.cloud_title);
  const segments = [{ href: paths.runtimes(), label: t(($) => $.page.title) }];
  const leaf = (
    <span className="flex min-w-0 items-center gap-1.5">
      <ProviderLogo provider={OMA_PROVIDER} className="size-3.5 shrink-0" />
      <span className="truncate">{title}</span>
    </span>
  );

  if (membersPending || runtimesLoading || (isAdmin && connection.isPending)) {
    return (
      <ObjectPage type="runtime" layoutId={LAYOUT_ID} segments={segments} leaf={leaf}>
        <OMABodySkeleton />
      </ObjectPage>
    );
  }

  const omaRuntimes = runtimes.filter((runtime) => runtime.provider === OMA_PROVIDER);
  const runtime =
    omaRuntimes.find((item) => item.status === "online") ?? omaRuntimes[0] ?? null;

  const adminData = isAdmin ? connection.data : undefined;
  if (isAdmin && (connection.isError || adminData?.available !== true)) {
    return (
      <ObjectPage type="runtime" layoutId={LAYOUT_ID} segments={segments} leaf={leaf}>
        <CollectionPageState
          icon={AlertCircle}
          tone="destructive"
          title={
            connection.isError
              ? connection.error.message
              : t(($) => $.oma.unavailable)
          }
          actions={
            <Button
              size="sm"
              variant="outline"
              render={<AppLink href={paths.runtimes()} />}
              nativeButton={false}
            >
              {t(($) => $.detail.all_runtimes)}
            </Button>
          }
        />
      </ObjectPage>
    );
  }
  const data: OMAConnection | null = adminData ?? (runtime ? omaViewFromRuntime(runtime) : null);
  if (!data) {
    return (
      <ObjectPage type="runtime" layoutId={LAYOUT_ID} segments={segments} leaf={leaf}>
        <CollectionPageState
          icon={AlertCircle}
          title={t(($) => $.oma.page.not_connected_title)}
          description={t(($) => $.oma.page.not_connected_hint)}
          actions={
            <Button
              size="sm"
              variant="outline"
              render={<AppLink href={paths.runtimes()} />}
              nativeButton={false}
            >
              {t(($) => $.detail.all_runtimes)}
            </Button>
          }
        />
      </ObjectPage>
    );
  }

  const boundAgents = agents.filter(
    (agent) =>
      !agent.archived_at && omaRuntimes.some((item) => item.id === agent.runtime_id),
  );
  const ready = data.configured && data.status === "online" && data.enabled && runtime?.status === "online";
  const failing = data.enabled && data.status === "error" && !!data.lastError;

  return (
    <ObjectPage
      type="runtime"
      layoutId={LAYOUT_ID}
      segments={segments}
      leaf={leaf}
      actions={
        ready && runtime ? (
          <Button
            size="sm"
            onClick={() =>
              navigation.push(
                createPathWithParams(paths.newAgentManual(), {
                  runtime: runtime.id,
                }),
              )
            }
          >
            <Plus aria-hidden="true" className="size-3.5" />
            {t(($) => $.oma.create_agent)}
          </Button>
        ) : undefined
      }
    >
      <div className={cn(OBJECT_PAGE_BODY, "space-y-8")}>
        <div className="space-y-3">
          <ObjectIdentity
            media={
              <div className="flex size-12 items-center justify-center rounded-xl border bg-muted/50">
                <ProviderLogo provider={OMA_PROVIDER} className="size-6" />
              </div>
            }
            title={title}
            trailing={<OMAStatusBadge connection={data} />}
            description={
              data.configured ? (
                <OMASummary
                  data={data}
                  agentCount={boundAgents.length}
                  showUsage={isAdmin}
                />
              ) : undefined
            }
          />
          {failing && (
            <p
              role="alert"
              className="rounded-lg border border-destructive/20 bg-destructive/5 px-3 py-2 text-caption text-destructive"
            >
              {data.lastError}
            </p>
          )}
        </div>

        {isAdmin &&
          (data.configured ? (
            <OMAConnectionCard wsId={wsId} data={data} />
          ) : (
            <QoderSection title={t(($) => $.oma.page.connection_title)}>
              <div className="p-4">
                <OMAConnectForm
                  wsId={wsId}
                  connection={data}
                  submitLabel={t(($) => $.oma.connect)}
                />
              </div>
            </QoderSection>
          ))}

        {data.configured && (
          <ObjectSection
            title={t(($) => $.page.columns.agents)}
            count={boundAgents.length}
          >
            <ServingAgentList
              agents={boundAgents}
              presenceMap={presenceMap}
              agentHref={(id) => paths.agentDetail(id)}
            />
          </ObjectSection>
        )}

        {runtime && isRuntimeUsableForUser(runtime, userId) && (
          <ObjectSection title={t(($) => $.detail.usage_title)}>
            <UsageSection runtime={runtime} />
          </ObjectSection>
        )}
        {isAdmin && data.configured && (
          <OMAManageCard
            wsId={wsId}
            data={data}
            boundAgents={boundAgents}
            onDisconnected={() => {
              navigation.replace(paths.runtimes());
              toast.success(t(($) => $.oma.disconnect_confirm.done));
            }}
          />
        )}
      </div>
    </ObjectPage>
  );
}

function OMASummary({
  data,
  agentCount,
  showUsage,
}: {
  data: OMAConnection;
  agentCount: number;
  showUsage: boolean;
}) {
  const { t } = useT("runtimes");
  return (
    <span className="flex flex-wrap items-center gap-x-1.5">
      <span>{t(($) => $.oma.agent_count, { count: agentCount })}</span>
      {showUsage && (
        <>
          <span aria-hidden="true">·</span>
          <span className="tabular-nums">
            {data.enabled && data.status === "online"
              ? t(($) => $.oma.usage, {
                  active: data.activeRuns,
                  limit: data.maxConcurrency,
                  queued: data.queuedRuns,
                })
              : t(($) => $.oma.page.workload_idle)}
          </span>
        </>
      )}
    </span>
  );
}

function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex min-w-0 items-center justify-between gap-4 px-4 py-2.5">
      <dt className="shrink-0 text-caption text-muted-foreground">{label}</dt>
      <dd className="min-w-0 truncate text-body">{children}</dd>
    </div>
  );
}

function OMAConnectionCard({ wsId, data }: { wsId: string; data: OMAConnection }) {
  const { t } = useT("runtimes");
  const check = useCheckOMA(wsId);
  const [editing, setEditing] = useState(false);

  const test = () =>
    check.mutate(
      {
        name: data.name || t(($) => $.oma.cloud_title),
        baseUrl: data.baseUrl,
        apiKey: "",
        environmentId: data.environmentId,
        gitGatewayUrl: data.gitGatewayUrl,
        maxConcurrency: data.maxConcurrency,
      },
      {
        onSuccess: () => toast.success(t(($) => $.oma.check_passed)),
        onError: (err) =>
          toast.error(t(($) => $.oma.check_failed), { description: err.message }),
      },
    );

  return (
    <QoderSection
      title={t(($) => $.oma.page.connection_title)}
      actions={
        <>
          <Button
            size="xs"
            variant="outline"
            disabled={check.isPending}
            aria-busy={check.isPending}
            onClick={test}
          >
            {check.isPending && (
              <Loader2 aria-hidden="true" className="animate-spin" />
            )}
            {t(($) => $.oma.check)}
          </Button>
          <Button size="xs" variant="outline" onClick={() => setEditing(true)}>
            <Pencil aria-hidden="true" />
            {t(($) => $.oma.page.edit)}
          </Button>
        </>
      }
    >
      <dl className="divide-y">
        <Fact label={t(($) => $.oma.base_url)}>{data.baseUrl}</Fact>
        <Fact label={t(($) => $.oma.environment)}>{data.environmentId}</Fact>
        <Fact label={t(($) => $.oma.api_key)}>
          <span className="inline-flex items-center gap-1.5">
            <KeyRound aria-hidden="true" className="size-3.5 text-muted-foreground" />
            {data.hasApiKey ? t(($) => $.oma.page.key_saved) : "—"}
          </span>
        </Fact>
        <Fact label={t(($) => $.oma.git_gateway)}>{data.gitGatewayUrl || "—"}</Fact>
        <Fact label={t(($) => $.oma.concurrency)}>{data.maxConcurrency}</Fact>
      </dl>
      {editing && (
        <Dialog
          open
          onOpenChange={(open) => {
            if (!open) setEditing(false);
          }}
        >
          <DialogContent className="max-h-[85%] overflow-y-auto sm:max-w-lg">
            <DialogHeader>
              <DialogTitle>{t(($) => $.oma.page.edit_connection_title)}</DialogTitle>
              <DialogDescription>
                {t(($) => $.oma.page.edit_connection_hint)}
              </DialogDescription>
            </DialogHeader>
            <OMAConnectForm
              wsId={wsId}
              connection={data}
              submitLabel={t(($) => $.oma.page.save)}
              onSaved={() => setEditing(false)}
              onCancel={() => setEditing(false)}
            />
          </DialogContent>
        </Dialog>
      )}
    </QoderSection>
  );
}

function OMAManageCard({
  wsId,
  data,
  boundAgents,
  onDisconnected,
}: {
  wsId: string;
  data: OMAConnection;
  boundAgents: Agent[];
  onDisconnected: () => void;
}) {
  const { t } = useT("runtimes");
  const stop = useStopOMA(wsId);
  const resumeConnection = useResumeOMA(wsId);
  const [pauseOpen, setPauseOpen] = useState(false);
  const [disconnectOpen, setDisconnectOpen] = useState(false);
  const busy = stop.isPending || resumeConnection.isPending;

  const resume = () =>
    resumeConnection.mutate(undefined, {
      onSuccess: () => toast.success(t(($) => $.oma.page.resumed)),
      onError: (err) => toast.error(err.message),
    });

  return (
    <QoderSection title={t(($) => $.oma.page.manage_title)}>
      <div className="divide-y">
        {data.enabled ? (
          <ManageRow
            title={t(($) => $.oma.page.pause_title)}
            hint={t(($) => $.oma.page.pause_hint)}
          >
            <Button
              variant="outline"
              size="xs"
              disabled={busy}
              onClick={() => setPauseOpen(true)}
            >
              {t(($) => $.oma.stop)}
            </Button>
          </ManageRow>
        ) : (
          <ManageRow title={t(($) => $.oma.page.resume_title)}>
            <Button
              variant="outline"
              size="xs"
              disabled={busy}
              aria-busy={resumeConnection.isPending}
              onClick={resume}
            >
              {t(($) => $.oma.page.resume)}
            </Button>
          </ManageRow>
        )}
        <ManageRow
          title={t(($) => $.oma.page.disconnect_title)}
          hint={t(($) => $.oma.page.disconnect_hint)}
          destructive
        >
          <Button
            variant="destructive"
            size="xs"
            disabled={busy}
            onClick={() => setDisconnectOpen(true)}
          >
            {t(($) => $.oma.page.disconnect)}
          </Button>
        </ManageRow>
      </div>

      <AlertDialog
        open={pauseOpen}
        onOpenChange={(open) => {
          if (!open && !stop.isPending) setPauseOpen(false);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t(($) => $.oma.stop_confirm.title)}</AlertDialogTitle>
            <AlertDialogDescription>
              {boundAgents.length > 0
                ? t(($) => $.oma.stop_confirm.description_agents, {
                    count: boundAgents.length,
                  })
                : t(($) => $.oma.stop_confirm.description)}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AgentNames agents={boundAgents} />
          <AlertDialogFooter>
            <AlertDialogCancel disabled={stop.isPending}>
              {t(($) => $.oma.cancel)}
            </AlertDialogCancel>
            <AlertDialogAction
              disabled={stop.isPending}
              onClick={() =>
                stop.mutate(undefined, {
                  onError: (err) => toast.error(err.message),
                  onSettled: () => setPauseOpen(false),
                })
              }
            >
              {t(($) => $.oma.stop)}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
      {disconnectOpen && (
        <DisconnectOMADialog
          wsId={wsId}
          agents={boundAgents}
          onClose={() => setDisconnectOpen(false)}
          onDisconnected={onDisconnected}
        />
      )}
    </QoderSection>
  );
}

function ManageRow({
  title,
  hint,
  destructive,
  children,
}: {
  title: string;
  hint?: string;
  destructive?: boolean;
  children: ReactNode;
}) {
  return (
    <div className="space-y-1 px-4 py-3">
      <div className="flex items-center justify-between gap-3">
        <p
          className={cn(
            "min-w-0 text-body font-medium",
            destructive && "text-destructive",
          )}
        >
          {title}
        </p>
        <div className="shrink-0">{children}</div>
      </div>
      {hint ? (
        <p className="text-pretty text-caption text-muted-foreground">{hint}</p>
      ) : null}
    </div>
  );
}

function AgentNames({ agents }: { agents: Agent[] }) {
  if (agents.length === 0) return null;
  return (
    <ul className="max-h-40 space-y-1 overflow-y-auto rounded-md bg-muted/60 px-3 py-2 text-caption">
      {agents.map((agent) => (
        <li key={agent.id} className="truncate">
          {agent.name}
        </li>
      ))}
    </ul>
  );
}

/**
 * Confirms the agents that lose their runtime. The server refuses when that
 * set changed since the dialog opened; the dialog then shows the new set and
 * asks again.
 */
export function DisconnectOMADialog({
  wsId,
  agents,
  onClose,
  onDisconnected,
}: {
  wsId: string;
  agents: Agent[];
  onClose: () => void;
  onDisconnected: () => void;
}) {
  const { t } = useT("runtimes");
  const disconnect = useDisconnectOMA(wsId);
  const [planAgents, setPlanAgents] = useState(agents);
  const [notice, setNotice] = useState<string | null>(null);

  const confirm = () =>
    disconnect.mutate(
      planAgents.map((agent) => agent.id),
      {
        onSuccess: onDisconnected,
        onError: (err) => {
          const conflict = parseActiveAgentsConflict(err);
          if (conflict?.code === "runtime_delete_plan_changed") {
            setPlanAgents(conflict.activeAgents);
            setNotice(t(($) => $.oma.disconnect_confirm.plan_changed));
            return;
          }
          toast.error(err.message);
        },
      },
    );

  return (
    <AlertDialog
      open
      onOpenChange={(open) => {
        if (!open && !disconnect.isPending) onClose();
      }}
    >
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>
            {t(($) => $.oma.disconnect_confirm.title)}
          </AlertDialogTitle>
          <AlertDialogDescription>
            {t(($) => $.oma.disconnect_confirm.description)}
          </AlertDialogDescription>
        </AlertDialogHeader>
        {planAgents.length > 0 && (
          <div className="space-y-2">
            <p className="text-caption text-muted-foreground">
              {t(($) => $.oma.disconnect_confirm.description_agents, {
                count: planAgents.length,
              })}
            </p>
            <AgentNames agents={planAgents} />
          </div>
        )}
        {notice && (
          <p role="alert" className="text-caption text-warning">
            {notice}
          </p>
        )}
        <AlertDialogFooter>
          <AlertDialogCancel disabled={disconnect.isPending}>
            {t(($) => $.oma.cancel)}
          </AlertDialogCancel>
          <AlertDialogAction
            variant="destructive"
            disabled={disconnect.isPending}
            aria-busy={disconnect.isPending}
            onClick={confirm}
          >
            {disconnect.isPending
              ? t(($) => $.oma.disconnect_confirm.working)
              : t(($) => $.oma.disconnect_confirm.confirm)}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}

/** First-time connection; an existing one is managed on its runtime page. */
export function OMAConnectDialog({
  onClose,
  onConnected,
}: {
  onClose: () => void;
  onConnected?: () => void;
}) {
  const { t } = useT("runtimes");
  const wsId = useWorkspaceId();
  const connection = useQuery(omaOptions(wsId));
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <DialogContent className="max-h-[85%] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t(($) => $.oma.connect_title)}</DialogTitle>
          <DialogDescription>{t(($) => $.oma.connect_description)}</DialogDescription>
        </DialogHeader>
        {connection.isError ? (
          <p role="alert" className="text-body text-destructive">
            {connection.error.message}
          </p>
        ) : connection.data?.available === false ? (
          <p role="alert" className="text-body text-destructive">
            {t(($) => $.oma.unavailable)}
          </p>
        ) : connection.data ? (
          <OMAConnectForm
            wsId={wsId}
            connection={connection.data}
            submitLabel={t(($) => $.oma.connect)}
            onSaved={() => {
              onConnected?.();
              onClose();
            }}
            onCancel={onClose}
          />
        ) : (
          <p role="status" className="text-caption text-muted-foreground">
            {t(($) => $.oma.loading)}
          </p>
        )}
      </DialogContent>
    </Dialog>
  );
}

function OMABodySkeleton() {
  return (
    <div className={cn(OBJECT_PAGE_BODY, "space-y-8")}>
      <div className="flex items-center gap-3">
        <Skeleton className="size-12 rounded-xl" />
        <div className="flex-1 space-y-2">
          <Skeleton className="h-5 w-56" />
          <Skeleton className="h-4 w-40" />
        </div>
      </div>
      <Skeleton className="h-64 w-full rounded-lg" />
    </div>
  );
}
