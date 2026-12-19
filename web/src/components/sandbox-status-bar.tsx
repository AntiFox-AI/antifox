"use client";

import * as React from "react";
import { useTranslation } from "react-i18next";
import { LockIcon, ServerIcon } from "lucide-react";

import { api } from "@/lib/api";
import type { SandboxStatus } from "@/lib/types";
import { cn } from "@/lib/utils";

// SandboxStatusBar makes "where is this task's worker executing" explicit — a
// reassurance the frontend otherwise hides. For an anti-pot task it shows the live
// disposable-sandbox status (image, egress lockdown, container, uptime); for a normal
// task it shows that commands run directly on the host. Polls for a live uptime.
export function SandboxStatusBar({ taskId, className }: { readonly taskId: string; readonly className?: string }) {
  const { t } = useTranslation();
  const [st, setSt] = React.useState<SandboxStatus | null>(null);

  React.useEffect(() => {
    let alive = true;
    const load = () => api.sandboxStatus(taskId).then((s) => alive && setSt(s)).catch(() => {});
    load();
    const id = setInterval(load, 5000);
    return () => {
      alive = false;
      clearInterval(id);
    };
  }, [taskId]);

  if (!st) return null;

  // Normal (host) execution — subtle, so users still understand the default.
  if (!st.antipot) {
    return (
      <div className={cn("flex items-center gap-2 rounded-md border bg-muted/40 px-3 py-1.5 text-xs text-muted-foreground", className)}>
        <ServerIcon className="size-3.5 shrink-0" />
        <span>
          <span className="font-medium text-foreground/80">{t("sandbox.hostTitle")}</span>
          <span className="ml-1.5">{t("sandbox.hostDetail")}</span>
        </span>
      </div>
    );
  }

  // Anti-pot. A live container → emerald "sealed" state (egress + uptime). Otherwise a
  // calm, neutral bar that states 蜜罐对抗 is enabled and what it enforces at runtime —
  // correct whether the task is pending, between runs, or finished (never a false "启动中").
  const live = st.active;
  return (
    <div
      className={cn(
        "flex items-start gap-2 rounded-md border px-3 py-2 text-xs",
        live
          ? "border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
          : "bg-muted/40 text-muted-foreground",
        className,
      )}
    >
      <LockIcon className="mt-0.5 size-4 shrink-0" />
      <div className="min-w-0 space-y-0.5">
        <div className={cn("font-medium", !live && "text-foreground/80")}>
          {live ? t("sandbox.sealedTitle") : t("sandbox.pendingTitle")}
        </div>
        {live ? (
          <>
            <div className="opacity-90">{t("sandbox.sealedDetail", { n: st.target_count })}</div>
            <div className="font-mono text-[11px] opacity-70">
              {t("sandbox.container", { uptime: fmtUptime(st.started_unix) })}
            </div>
          </>
        ) : (
          <div className="opacity-90">{t("sandbox.pendingDetail")}</div>
        )}
        {/* MCP 执行位置：隔离容器(入网关 netns、出口锁、内存限额) vs 宿主机。让用户清楚 MCP 在哪跑。 */}
        <div className="text-[11px] opacity-80">
          {st.mcp_contained ? t("sandbox.mcpContained") : t("sandbox.mcpHost")}
        </div>
      </div>
    </div>
  );
}

// fmtUptime renders seconds-since-start compactly (90s → 1m30s, 3700s → 1h1m).
function fmtUptime(startedUnix: number): string {
  if (!startedUnix) return "";
  const s = Math.max(0, Math.floor(Date.now() / 1000) - startedUnix);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m${String(s % 60).padStart(2, "0")}s`;
  const h = Math.floor(m / 60);
  return `${h}h${String(m % 60).padStart(2, "0")}m`;
}
