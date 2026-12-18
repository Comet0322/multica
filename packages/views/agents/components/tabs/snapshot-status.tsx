"use client";

import { useEffect, useState } from "react";
import { cn } from "@multica/ui/lib/utils";
import { useT, useTimeAgo } from "../../../i18n";

// Allow three five-minute verification intervals for retries before warning.
const SNAPSHOT_STALE_MS = 15 * 60_000;

export function SnapshotStatus({
  verifiedAt,
  refreshFailed,
}: {
  verifiedAt: string;
  refreshFailed: boolean;
}) {
  const { t } = useT("agents");
  const timeAgo = useTimeAgo();
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 60_000);
    return () => clearInterval(timer);
  }, []);
  const stale = refreshFailed || now - Date.parse(verifiedAt) >= SNAPSHOT_STALE_MS;
  const time = timeAgo(verifiedAt);
  return (
    <p role="status" className={cn("text-caption", stale ? "text-warning" : "text-muted-foreground")}>
      {stale
        ? t(($) => $.tab_body.skills.snapshot_stale, { time })
        : t(($) => $.tab_body.skills.snapshot_checked, { time })}
    </p>
  );
}
