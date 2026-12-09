"use client";

// 扫描参数面板（供二级弹窗复用）。
//
// 从看板页拆出来单独放：15 个参数每个都要"标题+控件+说明+范围+代价"五行内容，
// 塞在页面里会把主逻辑淹掉。这里只负责渲染与草稿状态，保存/重置由调用方决定。

import { useEffect, useMemo, useState } from "react";

import {
  AlertTriangleIcon,
  CheckCircle2Icon,
  GaugeIcon,
  LayersIcon,
  RotateCcwIcon,
  SaveIcon,
  ShieldIcon,
  TimerIcon,
} from "lucide-react";

import { Button } from "@/components/ui/button";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import type { XScanConfig, XScanConfigField } from "@/lib/types";
import { cn } from "@/lib/utils";

// 分组图标：让人按"我想解决什么问题"扫视，而不是逐行读 15 个参数。
const GROUP_ICON: Record<string, React.ComponentType<{ className?: string }>> = {
  速度: GaugeIcon,
  覆盖: LayersIcon,
  稳定性: TimerIcon,
  覆盖率: ShieldIcon,
};

type Draft = Record<string, number | boolean | string>;

export function XScanConfigPanel({
  cfg,
  saving,
  notice,
  onSave,
  onReset,
  onDirtyChange,
  automation,
  onAutomationChange,
}: {
  cfg: XScanConfig | null;
  saving: boolean;
  notice: { kind: "ok" | "err"; text: string } | null;
  onSave: (draft: Draft) => void;
  onReset: () => void;
  onDirtyChange?: (dirty: boolean) => void;
  /** 两个自动化开关（自动登记 / 自动 AI 验证）。必须在这里可见：
   *  只存在数据库里的话，被关掉之后用户没有任何办法改回来。 */
  automation?: { autoRegister: boolean; autoVerify: boolean };
  onAutomationChange?: (key: "autoRegister" | "autoVerify", next: boolean) => void;
}) {
  const [draft, setDraft] = useState<Draft>({});

  useEffect(() => {
    setDraft({ ...(cfg?.overrides ?? {}) });
  }, [cfg]);

  const dirty = useMemo(
    () => JSON.stringify(draft) !== JSON.stringify(cfg?.overrides ?? {}),
    [draft, cfg],
  );
  useEffect(() => {
    onDirtyChange?.(dirty);
  }, [dirty, onDirtyChange]);

  const valueOf = (f: XScanConfigField): number | boolean | string =>
    draft[f.key] !== undefined ? draft[f.key] : (cfg?.effective[f.key] ?? f.default);

  const set = (k: string, v: number | boolean | string) => setDraft((d) => ({ ...d, [k]: v }));
  const clearOne = (k: string) =>
    setDraft((d) => {
      const next = { ...d };
      delete next[k];
      return next;
    });

  const groups = useMemo(() => {
    if (!cfg) return [] as { name: string; fields: XScanConfigField[] }[];
    const order = ["速度", "覆盖", "稳定性", "覆盖率"];
    const byGroup = new Map<string, XScanConfigField[]>();
    for (const f of cfg.fields) {
      const list = byGroup.get(f.group) ?? [];
      list.push(f);
      byGroup.set(f.group, list);
    }
    return [...byGroup.entries()]
      .sort((a, b) => {
        const ia = order.indexOf(a[0]);
        const ib = order.indexOf(b[0]);
        return (ia < 0 ? 99 : ia) - (ib < 0 ? 99 : ib);
      })
      .map(([name, fields]) => ({ name, fields }));
  }, [cfg]);

  const overridden = Object.keys(draft).length;

  if (!cfg) {
    return (
      <div className="grid gap-3 sm:grid-cols-2">
        {[0, 1, 2, 3].map((i) => (
          <Skeleton key={i} className="h-32 w-full" />
        ))}
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-4">
      {notice ? (
        <div
          className={cn(
            "flex items-center gap-2 rounded-md border px-3 py-2 text-xs",
            notice.kind === "ok"
              ? "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
              : "border-destructive/40 bg-destructive/10 text-destructive",
          )}
        >
          {notice.kind === "ok" ? (
            <CheckCircle2Icon className="size-3.5 shrink-0" />
          ) : (
            <AlertTriangleIcon className="size-3.5 shrink-0" />
          )}
          {notice.text}
        </div>
      ) : null}

      <div className="flex flex-wrap items-center gap-x-5 gap-y-1 rounded-md border border-dashed px-3 py-2 text-muted-foreground text-[11px]">
        <span>
          <span className="font-medium text-foreground">作用范围</span>：所有空间共用一套
        </span>
        <span>
          <span className="font-medium text-foreground">生效时机</span>：下一次开始扫描
        </span>
        <span>
          <span className="font-medium text-foreground">基线不动</span>：config.yaml 保持原样
        </span>
        {overridden > 0 ? (
          <span className="text-primary">已自定义 {overridden} 项</span>
        ) : (
          <span>全部使用默认值</span>
        )}
      </div>

      {automation ? (
        <section className="flex flex-col gap-2">
          <h3 className="flex items-center gap-1.5 font-medium text-muted-foreground text-xs">
            <ShieldIcon className="size-3.5" />
            自动化
          </h3>
          <div className="grid gap-2.5 sm:grid-cols-2">
            <div className="flex items-start justify-between gap-2 rounded-lg border p-2.5">
              <div className="flex min-w-0 flex-col gap-0.5">
                <span className="font-medium text-xs">扫完自动登记</span>
                <span className="break-words text-muted-foreground text-[11px] leading-relaxed">
                  扫描途中每 20 秒把扫出的命中用确定性判据登记成漏洞（不调用大模型）。
                </span>
              </div>
              <Switch
                checked={automation.autoRegister}
                onCheckedChange={(v) => onAutomationChange?.("autoRegister", v)}
                disabled={saving}
              />
            </div>
            <div className="flex items-start justify-between gap-2 rounded-lg border p-2.5">
              <div className="flex min-w-0 flex-col gap-0.5">
                <span className="font-medium text-xs">扫完自动 AI 验证</span>
                <span className="break-words text-muted-foreground text-[11px] leading-relaxed">
                  全部扫完后统一调用你选的模型裁决；想提前验某一条，用列表里的「AI验证」。
                </span>
              </div>
              <Switch
                checked={automation.autoVerify}
                onCheckedChange={(v) => onAutomationChange?.("autoVerify", v)}
                disabled={saving}
              />
            </div>
          </div>
        </section>
      ) : null}

      {groups.map((g) => {
        const Icon = GROUP_ICON[g.name] ?? ShieldIcon;
        return (
          <section key={g.name} className="flex flex-col gap-2">
            <h3 className="flex items-center gap-1.5 font-medium text-muted-foreground text-xs">
              <Icon className="size-3.5" />
              {g.name}
              <span className="font-normal text-muted-foreground/70">{g.fields.length} 项</span>
            </h3>
            {/* 两列：每项要放说明+范围+代价三行文字，三列会把中文挤成竖排 */}
            <div className="grid gap-2.5 sm:grid-cols-2">
              {g.fields.map((f) => {
                const changed = draft[f.key] !== undefined;
                return (
                  <div
                    key={f.key}
                    className={cn(
                      "flex flex-col gap-1.5 rounded-lg border p-2.5 transition-colors",
                      changed ? "border-primary/40 bg-primary/[0.03]" : "border-border",
                    )}
                  >
                    <div className="flex flex-wrap items-start justify-between gap-2">
                      <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                        <span className="flex items-center gap-1.5 font-medium text-xs">
                          {f.label}
                          {changed ? (
                            <span className="rounded bg-primary/10 px-1 py-px text-[10px] text-primary">
                              已改
                            </span>
                          ) : null}
                        </span>
                        <span className="break-words text-muted-foreground text-[11px] leading-relaxed">
                          {f.help}
                        </span>
                      </div>
                      <div className="shrink-0">
                        {f.type === "bool" ? (
                          <Switch checked={Boolean(valueOf(f))} onCheckedChange={(v) => set(f.key, v)} />
                        ) : f.type === "enum" ? (
                          <Select value={String(valueOf(f))} onValueChange={(v) => set(f.key, v)}>
                            <SelectTrigger className="h-7 w-32 text-xs">
                              <SelectValue />
                            </SelectTrigger>
                            <SelectContent>
                              {(f.options ?? []).map((o) => (
                                <SelectItem key={o} value={o}>
                                  {o}
                                </SelectItem>
                              ))}
                            </SelectContent>
                          </Select>
                        ) : (
                          <input
                            type="number"
                            min={f.min}
                            max={f.max}
                            value={Number(valueOf(f))}
                            onChange={(e) => set(f.key, Number(e.target.value))}
                            className="h-7 w-20 rounded-md border bg-background px-2 text-right font-mono text-xs tabular-nums"
                          />
                        )}
                      </div>
                    </div>
                    <div className="flex flex-wrap items-center gap-2 text-[10px] text-muted-foreground/80">
                      {f.type === "int" ? (
                        <span className="font-mono">
                          范围 {f.min} ~ {f.max}｜默认 {String(f.default)}
                        </span>
                      ) : f.type === "bool" ? (
                        <span className="font-mono">默认 {f.default ? "开" : "关"}</span>
                      ) : (
                        <span className="font-mono">默认 {String(f.default)}</span>
                      )}
                      {changed ? (
                        <button
                          type="button"
                          onClick={() => clearOne(f.key)}
                          className="text-primary hover:underline"
                        >
                          重置该项
                        </button>
                      ) : null}
                    </div>
                    {f.danger ? (
                      <div className="flex items-start gap-1 rounded bg-amber-500/10 px-1.5 py-1 text-[10px] text-amber-700 dark:text-amber-300">
                        <AlertTriangleIcon className="mt-px size-2.5 shrink-0" />
                        <span>{f.danger}</span>
                      </div>
                    ) : null}
                  </div>
                );
              })}
            </div>
          </section>
        );
      })}

      <div className="flex items-center gap-2">
        <Button size="sm" onClick={() => onSave(draft)} disabled={saving || !dirty}>
          <SaveIcon /> 保存参数
        </Button>
        <Button variant="outline" size="sm" onClick={onReset} disabled={saving || overridden === 0}>
          <RotateCcwIcon /> 恢复默认
        </Button>
        {dirty ? <span className="text-amber-600 text-xs dark:text-amber-400">有未保存的修改</span> : null}
      </div>
    </div>
  );
}
