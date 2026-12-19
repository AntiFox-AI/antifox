"use client";

import * as React from "react";
import { CheckIcon, RefreshCwIcon, ShieldAlertIcon, XIcon } from "lucide-react";
import { toast } from "sonner";
import { useTranslation } from "react-i18next";
import { api } from "@/lib/api";
import type { InterceptApprovalRow } from "@/lib/types";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip";

function fmtTime(s: string) {
  if (!s) return "—";
  return new Date(s).toLocaleString("zh-CN", {
    month: "2-digit", day: "2-digit",
    hour: "2-digit", minute: "2-digit", second: "2-digit",
  });
}

function AgentChip({ name }: { name: string }) {
  if (!name) return <span className="text-muted-foreground text-xs">—</span>;
  const color =
    name === "planner" ? "bg-amber-500" :
    name === "mainagent" ? "bg-primary" :
    "bg-sky-600";
  return (
    <span className={`inline-block rounded px-1.5 py-0.5 text-[10px] font-medium text-white ${color}`}>
      {name}
    </span>
  );
}

function StatusBadge({ status }: { status: string }) {
  const { t } = useTranslation();
  if (status === "pending") return <Badge variant="outline" className="border-amber-400 text-amber-600">{t("taskDetail.intercept.status.pending")}</Badge>;
  if (status === "allowed") return <Badge variant="outline" className="border-emerald-500 text-emerald-600">{t("taskDetail.intercept.status.allowed")}</Badge>;
  if (status === "denied")  return <Badge variant="outline" className="border-red-500 text-red-600">{t("taskDetail.intercept.status.denied")}</Badge>;
  return <Badge variant="outline" className="text-muted-foreground">{t("taskDetail.intercept.status.timeout")}</Badge>;
}

function InputPreview({ input }: { input: Record<string, unknown> }) {
  const full = JSON.stringify(input, null, 2);
  const s = JSON.stringify(input);
  const short = s.length > 100 ? s.slice(0, 100) + "…" : s;
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <code className="block w-full cursor-default truncate font-mono text-[11px] text-muted-foreground">{short}</code>
      </TooltipTrigger>
      <TooltipContent side="top" align="start" className="max-w-sm">
        <pre className="whitespace-pre-wrap break-all font-mono text-xs">{full}</pre>
      </TooltipContent>
    </Tooltip>
  );
}

interface Props {
  taskId: string;
}

export function InterceptTab({ taskId }: Props) {
  const { t: tr } = useTranslation();
  const [rows, setRows] = React.useState<InterceptApprovalRow[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [deciding, setDeciding] = React.useState<number | null>(null);

  const load = React.useCallback(async () => {
    try {
      setRows(await api.interceptTask(taskId));
    } catch {
      // ignore
    } finally {
      setLoading(false);
    }
  }, [taskId]);

  React.useEffect(() => {
    load();
    const t = setInterval(load, 5000);
    return () => clearInterval(t);
  }, [load]);

  async function decide(id: number, decision: "allowed" | "denied") {
    if (deciding !== null) return;
    setDeciding(id);
    try {
      await api.interceptDecide(id, decision);
      toast.success(decision === "allowed" ? tr("taskDetail.intercept.toast.allowed") : tr("taskDetail.intercept.toast.denied"));
      setRows((prev) =>
        prev.map((r) => r.id === id ? { ...r, status: decision, decided_at: new Date().toISOString() } : r),
      );
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setDeciding(null);
    }
  }

  const pending = rows.filter((r) => r.status === "pending");

  if (!loading && rows.length === 0) {
    return (
      <div className="flex flex-col items-center justify-center gap-3 py-20 text-center">
        <ShieldAlertIcon className="h-8 w-8 text-muted-foreground/30" />
        <p className="text-sm text-muted-foreground">{tr("taskDetail.intercept.empty")}</p>
      </div>
    );
  }

  return (
    <TooltipProvider delayDuration={300}>
    <div className="flex flex-col gap-4">
      {/* header */}
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2 text-sm font-medium">
          <ShieldAlertIcon className="h-4 w-4 text-muted-foreground" />
          {tr("taskDetail.intercept.title")}
          {pending.length > 0 && (
            <Badge className="rounded-full bg-amber-500 text-white text-[10px] px-1.5">
              {tr("taskDetail.intercept.pendingCount", { count: pending.length })}
            </Badge>
          )}
        </div>
        <Button variant="outline" size="sm" onClick={load} disabled={loading}>
          <RefreshCwIcon className="mr-1 h-3.5 w-3.5" />
          {tr("taskDetail.intercept.refresh")}
        </Button>
      </div>

      {/* pending block */}
      {pending.length > 0 && (
        <div className="rounded-lg border border-amber-400/40 bg-amber-50/30 dark:bg-amber-950/10">
          <div className="flex items-center gap-2 border-b border-amber-400/30 px-4 py-2.5 text-xs font-medium text-amber-700 dark:text-amber-400">
            <ShieldAlertIcon className="h-3.5 w-3.5" />
            {tr("taskDetail.intercept.pendingHeader", { count: pending.length })}
          </div>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-12">#</TableHead>
                <TableHead className="w-28">Agent</TableHead>
                <TableHead>{tr("taskDetail.intercept.col.tool")}</TableHead>
                <TableHead>{tr("taskDetail.intercept.col.rule")}</TableHead>
                <TableHead className="w-48">{tr("taskDetail.intercept.col.params")}</TableHead>
                <TableHead>{tr("taskDetail.intercept.col.time")}</TableHead>
                <TableHead className="w-32 text-right">{tr("common.actions")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {pending.map((row) => (
                <TableRow key={row.id}>
                  <TableCell className="text-muted-foreground text-xs">{row.id}</TableCell>
                  <TableCell><AgentChip name={row.agent_name} /></TableCell>
                  <TableCell>
                    <code className="rounded bg-muted px-1.5 py-0.5 text-xs font-mono">{row.tool_name}</code>
                  </TableCell>
                  <TableCell className="text-xs text-muted-foreground">{row.rule_name || "—"}</TableCell>
                  <TableCell className="w-48 max-w-[12rem]"><InputPreview input={row.tool_input} /></TableCell>
                  <TableCell className="whitespace-nowrap text-xs text-muted-foreground">{fmtTime(row.created_at)}</TableCell>
                  <TableCell className="text-right">
                    <div className="flex justify-end gap-1">
                      <Button size="sm" className="h-7 px-2 text-xs" disabled={deciding === row.id} onClick={() => decide(row.id, "allowed")}>
                        <CheckIcon className="mr-1 h-3 w-3" />{tr(row.tool_name === "report_suspected_pot" ? "taskDetail.intercept.potContinue" : row.tool_name === "egress_target" ? "taskDetail.intercept.egressAllow" : "taskDetail.intercept.allow")}
                      </Button>
                      <Button size="sm" variant="destructive" className="h-7 px-2 text-xs" disabled={deciding === row.id} onClick={() => decide(row.id, "denied")}>
                        <XIcon className="mr-1 h-3 w-3" />{tr(row.tool_name === "report_suspected_pot" ? "taskDetail.intercept.potAbandon" : row.tool_name === "egress_target" ? "taskDetail.intercept.egressDeny" : "taskDetail.intercept.deny")}
                      </Button>
                    </div>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}

      {/* history table */}
      <div className="rounded-lg border">
        <div className="border-b px-4 py-2.5 text-xs font-medium text-muted-foreground">
          {tr("taskDetail.intercept.allRecords", { count: rows.length })}
        </div>
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead className="w-12">#</TableHead>
              <TableHead className="w-28">Agent</TableHead>
              <TableHead>{tr("taskDetail.intercept.col.tool")}</TableHead>
              <TableHead>{tr("taskDetail.intercept.col.rule")}</TableHead>
              <TableHead className="w-48">{tr("taskDetail.intercept.col.params")}</TableHead>
              <TableHead>{tr("common.status")}</TableHead>
              <TableHead>{tr("taskDetail.intercept.col.appliedAt")}</TableHead>
              <TableHead>{tr("taskDetail.intercept.col.decidedAt")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((row) => (
              <TableRow key={row.id} className={row.status === "pending" ? "opacity-40" : ""}>
                <TableCell className="text-muted-foreground text-xs">{row.id}</TableCell>
                <TableCell><AgentChip name={row.agent_name} /></TableCell>
                <TableCell>
                  <code className="rounded bg-muted px-1.5 py-0.5 text-xs font-mono">{row.tool_name}</code>
                </TableCell>
                <TableCell className="text-xs text-muted-foreground">{row.rule_name || "—"}</TableCell>
                <TableCell className="w-48 max-w-[12rem]"><InputPreview input={row.tool_input} /></TableCell>
                <TableCell><StatusBadge status={row.status} /></TableCell>
                <TableCell className="whitespace-nowrap text-xs text-muted-foreground">{fmtTime(row.created_at)}</TableCell>
                <TableCell className="whitespace-nowrap text-xs text-muted-foreground">
                  {row.decided_at ? fmtTime(row.decided_at) : "—"}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
    </div>
    </TooltipProvider>
  );
}
