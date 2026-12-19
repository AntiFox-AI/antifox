"use client";

import * as React from "react";
import { useTranslation } from "react-i18next";
import { TriangleAlertIcon } from "lucide-react";

import { api } from "@/lib/api";
import type { PotAlert } from "@/lib/types";
import { cn } from "@/lib/utils";

// PotAlertsPanel is a READ-ONLY strip summarising the honeypot/decoy signals this
// task's agents识破 (report_suspected_pot → pot_signal facts). The ACTION — 人工裁决
// 继续挖/放弃 — lives in the approval flow (the inline 审批卡 in the transcript + the
// 拦截审批 tab + 审批记录 page), not here, so there is one decision path, not two.
// Renders nothing for a task that never tripped a decoy.
export function PotAlertsPanel({ taskId, className }: { readonly taskId: string; readonly className?: string }) {
  const { t } = useTranslation();
  const [alerts, setAlerts] = React.useState<PotAlert[]>([]);

  React.useEffect(() => {
    let alive = true;
    const load = () => api.potAlerts(taskId).then((a) => alive && setAlerts(a)).catch(() => {});
    load();
    const id = setInterval(load, 5000);
    return () => {
      alive = false;
      clearInterval(id);
    };
  }, [taskId]);

  if (!alerts.length) return null;

  const signalLabel = (sig: string) => {
    const k = `potAlerts.signal.${sig}`;
    const v = t(k);
    return v === k ? sig : v; // fall back to the raw signal if unlabeled
  };

  return (
    <div
      className={cn(
        "flex items-center gap-2 rounded-md border border-amber-500/30 bg-amber-500/10 px-3 py-1.5 text-xs text-amber-800 dark:text-amber-300",
        className,
      )}
    >
      <TriangleAlertIcon className="size-3.5 shrink-0" />
      <span className="shrink-0 font-medium">{t("potAlerts.readonlyTitle", { n: alerts.length })}</span>
      <span className="min-w-0 flex-1 truncate opacity-80">
        {alerts.slice(0, 4).map((a) => signalLabel(a.signal)).join(" · ")}
        {alerts.length > 4 ? " …" : ""}
      </span>
      <span className="shrink-0 opacity-70">{t("potAlerts.gotoApprovals")}</span>
    </div>
  );
}
