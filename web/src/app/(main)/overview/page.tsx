"use client";
// 跨空间数据看板 —— 「研究空间」之上的全局总览。
//
// 设计取舍：这里只做**聚合展示**，不拉任何明细列表（资产/记录都走各空间自己的页面）。
// 因为资产动辄三万条，看板若带着明细一起拉会把浏览器和内存在内拖死；
// 后端 /api/overview/global 只返回 count 类聚合（几 KB），前端渲染一次即可。

import { useCallback, useEffect, useState } from "react";

import { useRouter } from "next/navigation";

import {
  ActivityIcon,
  AlertTriangleIcon,
  BuildingIcon,
  CheckCircle2Icon,
  CpuIcon,
  GitBranchIcon,
  LayersIcon,
  LightbulbIcon,
  PauseIcon,
  PlayIcon,
  RefreshCwIcon,
  TargetIcon,
} from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { SpaceRunningStamps } from "@/components/space-running-stamp";
import { useSpace } from "@/hooks/use-space";
import {
  type GlobalOverview,
  type GlobalSpaceMetrics,
  type SpaceStat,
  type TokenUsage,
  spacesApi,
} from "@/lib/spaces-api";

// 大数用 万/亿 缩写，避免 token 动辄 9 位数把卡片撑破。
function formatTokens(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "0";
  if (n >= 1e8) return `${(n / 1e8).toFixed(2)} 亿`;
  if (n >= 1e4) return `${(n / 1e4).toFixed(1)} 万`;
  return n.toLocaleString();
}

// 输入/输出/缓存读分别展示：只看总量无法判断是"上下文太长"还是"输出太多"。
function tokenHint(t?: TokenUsage): string {
  if (!t) return "";
  return `入 ${formatTokens(t.input_tokens)} · 出 ${formatTokens(t.output_tokens)} · 缓存 ${formatTokens(
    t.cache_read_tokens,
  )}`;
}

const SEVERITY_TONE: Record<string, string> = {
  critical: "bg-red-600/15 text-red-600 border-red-600/40 dark:text-red-400",
  high: "bg-orange-500/15 text-orange-600 border-orange-500/40 dark:text-orange-400",
  medium: "bg-amber-500/15 text-amber-600 border-amber-500/40 dark:text-amber-400",
  low: "bg-blue-500/15 text-blue-600 border-blue-500/40 dark:text-blue-400",
  info: "bg-muted text-muted-foreground border-border",
};

function Stat({
  icon: Icon,
  label,
  value,
  hint,
  tone,
}: {
  icon: React.ElementType;
  label: string;
  value: string | number;
  hint?: string;
  tone?: string;
}) {
  return (
    <Card className="py-3">
      <CardContent className="flex items-center gap-3 px-4">
        <div className={`flex size-9 shrink-0 items-center justify-center rounded-md border ${tone ?? "bg-muted/50"}`}>
          <Icon className="size-4" />
        </div>
        <div className="min-w-0">
          <div className="text-muted-foreground text-xs">{label}</div>
          <div className="font-semibold text-xl tabular-nums leading-tight">{value}</div>
          {hint && <div className="text-[11px] text-muted-foreground">{hint}</div>}
        </div>
      </CardContent>
    </Card>
  );
}

// 进度条：已测 / 总数。纯 CSS 实现，不引第三方图表库（省内存）。
function Coverage({ tested, total }: { tested: number; total: number }) {
  const pct = total > 0 ? Math.min(100, (tested / total) * 100) : 0;
  return (
    <div className="space-y-1">
      <div className="flex items-baseline justify-between text-xs">
        <span className="text-muted-foreground">测试覆盖</span>
        <span className="font-mono tabular-nums">
          {tested.toLocaleString()} / {total.toLocaleString()}
          <span className="ml-1 text-muted-foreground">({pct.toFixed(1)}%)</span>
        </span>
      </div>
      <div className="h-1.5 overflow-hidden rounded-full bg-muted">
        <div
          className="h-full rounded-full bg-emerald-500 transition-all"
          style={{ width: `${pct}%` }}
        />
      </div>
    </div>
  );
}

function SpaceCard({
  s,
  xssRunning,
  aiRunning,
  onEnter,
}: {
  s: GlobalSpaceMetrics;
  /** XSS 扫描是否在跑（纯工具，不烧 token）。 */
  xssRunning: boolean;
  /** AI 测试任务是否在跑（烧 token）。与 XSS 是两个独立状态，分别盖章。 */
  aiRunning: boolean;
  onEnter: () => void;
}) {
  // 优先级剩余：只显示还有未测的档位，避免一排全是 0 干扰视线。
  // 排除 P0 —— 它上面已有独立徽标（红/绿对比更醒目），这里再列一次会重复。
  const prios = Object.entries(s.by_priority ?? {})
    .filter(([p, n]) => n > 0 && p !== "P0")
    .sort(([a], [b]) => a.localeCompare(b));

  return (
    <Card className="relative overflow-hidden transition-colors hover:border-primary/40">
      {/* 与「研究空间」页共用同一套盖章：AI 测试与 XSS 扫描各一枚，互不代表。 */}
      <SpaceRunningStamps xssRunning={xssRunning} aiRunning={aiRunning} />
      <CardHeader className="relative z-10 pb-2">
        <div className="flex items-start justify-between gap-2">
          <div className="min-w-0">
            <CardTitle className="flex items-center gap-2 truncate text-base">
              <BuildingIcon className="size-4 shrink-0 text-muted-foreground" />
              {s.name}
            </CardTitle>
            {s.goal && <p className="mt-1 line-clamp-1 text-muted-foreground text-xs">{s.goal}</p>}
          </div>
          <Button size="sm" variant="outline" className="shrink-0" onClick={onEnter}>
            进入
          </Button>
        </div>
      </CardHeader>
      <CardContent className="relative z-10 space-y-3 pt-0">
        <Coverage tested={s.tested} total={s.assets} />

        <div className="grid grid-cols-2 gap-x-4 gap-y-1.5 text-xs sm:grid-cols-4">
          <div>
            <span className="text-muted-foreground">漏洞</span>
            <div className="font-semibold tabular-nums">{s.findings}</div>
          </div>
          <div>
            <span className="text-muted-foreground">任务</span>
            <div className="font-semibold tabular-nums">
              {s.running > 0 ? <span className="text-emerald-600 dark:text-emerald-400">{s.running} 运行中</span> : s.tasks}
            </div>
          </div>
          <div>
            <span className="text-muted-foreground">线索</span>
            <div className="font-semibold tabular-nums">{s.clues}</div>
          </div>
          <div>
            <span className="text-muted-foreground">半条链</span>
            <div className="font-semibold tabular-nums">{s.chains}</div>
          </div>
        </div>

        {(s.tokens?.input_tokens ?? 0) + (s.tokens?.output_tokens ?? 0) > 0 && (
          <div className="flex items-center gap-1.5 text-muted-foreground text-xs">
            <CpuIcon className="size-3" />
            <span className="font-mono tabular-nums">
              {formatTokens((s.tokens?.input_tokens ?? 0) + (s.tokens?.output_tokens ?? 0))} tokens
            </span>
          </div>
        )}

        <div className="flex flex-wrap items-center gap-1.5">
          {s.p0_left > 0 ? (
            <Badge variant="outline" className="border-red-500/40 bg-red-500/10 font-mono text-[10px] text-red-600 dark:text-red-400">
              P0 剩 {s.p0_left}
            </Badge>
          ) : (
            <Badge variant="outline" className="border-emerald-500/40 bg-emerald-500/10 text-[10px] text-emerald-600 dark:text-emerald-400">
              P0 已清零
            </Badge>
          )}
          {prios.map(([p, n]) => (
            <Badge key={p} variant="secondary" className="font-mono text-[10px]">
              {p} 剩 {n}
            </Badge>
          ))}
        </div>
      </CardContent>
    </Card>
  );
}

export default function OverviewPage() {
  const router = useRouter();
  const { setSpaceId } = useSpace();
  const [data, setData] = useState<GlobalOverview | null>(null);
  const [loading, setLoading] = useState(true);
  const [controlling, setControlling] = useState(false);
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");

  // XSS 运行态：总览接口不含这个信息，单独取一次。
  // 失败时保持空表——盖章只是提示，不能因为拿不到就把整个总览报错。
  // 两个运行态（AI 测试 / XSS 扫描）分开存：总览原来只有一个布尔，无法区分谁在跑。
  const [runState, setRunState] = useState<Record<string, { ai: boolean; xss: boolean }>>({});
  const loadXSS = useCallback(async () => {
    try {
      const st = await spacesApi.stats();
      setRunState(
        Object.fromEntries(
          st.map((x: SpaceStat) => [String(x.space_id), { ai: x.task_running, xss: x.xss_running }]),
        ),
      );
    } catch {
      /* 忽略：不影响总览主数据 */
    }
  }, []);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const [ov] = await Promise.all([spacesApi.globalOverview(), loadXSS()]);
      setData(ov);
      setError("");
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setLoading(false);
    }
  }, [loadXSS]);

  // 每 15 秒刷新一次 XSS 运行态，让盖章能自己亮/灭，不必手动刷新页面。
  useEffect(() => {
    const timer = setInterval(() => void loadXSS(), 15000);
    return () => clearInterval(timer);
  }, [loadXSS]);

  useEffect(() => {
    void load();
  }, [load]);

  // 全空间批量暂停/继续：完成后刷新看板，让"运行中任务"立即反映真实状态。
  const controlAll = useCallback(
    async (action: "pause" | "resume") => {
      setControlling(true);
      setNotice("");
      try {
        const r = await spacesApi.controlAllTasks(action);
        setNotice(
          `${action === "pause" ? "已暂停" : "已继续"} ${r.changed} 个任务` +
            (r.skipped > 0 ? `（跳过 ${r.skipped} 个已结束任务）` : ""),
        );
        setData(await spacesApi.globalOverview());
        setError("");
      } catch (e) {
        setError((e as Error).message);
      } finally {
        setControlling(false);
      }
    },
    [],
  );

  const enter = useCallback(
    (id: string) => {
      setSpaceId(id);
      // 进空间默认落在仪表盘（原来跳空间维度页，那里是结论层、不是进度全局视图）
      router.push(`/dashboard?space=${encodeURIComponent(id)}`);
    },
    [router, setSpaceId],
  );

  const t = data?.totals;

  return (
    <div className="mx-auto w-full max-w-7xl space-y-5 px-4 py-5 lg:px-6">
      <div className="flex items-center justify-between gap-3">
        <div>
          <h1 className="flex items-center gap-2 font-semibold text-xl">
            <LayersIcon className="size-5 text-muted-foreground" />
            数据看板
          </h1>
          <p className="mt-0.5 text-muted-foreground text-xs">
            汇总所有研究空间的测试进度、漏洞产出与正在进行的任务
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            size="sm"
            variant="outline"
            onClick={() => void controlAll("pause")}
            disabled={controlling}
            title="暂停所有空间中未完成的任务"
          >
            <PauseIcon className="size-3.5" />
            全部暂停
          </Button>
          <Button
            size="sm"
            variant="outline"
            onClick={() => void controlAll("resume")}
            disabled={controlling}
            title="继续所有空间中已暂停的任务"
          >
            <PlayIcon className="size-3.5" />
            全部继续
          </Button>
          <Button size="sm" variant="outline" onClick={() => void load()} disabled={loading}>
            <RefreshCwIcon className={`size-3.5 ${loading ? "animate-spin" : ""}`} />
            刷新
          </Button>
        </div>
      </div>

      {error && (
        <Card className="border-destructive/40">
          <CardContent className="py-3 text-destructive text-sm">加载失败：{error}</CardContent>
        </Card>
      )}

      {notice && (
        <Card className="border-emerald-500/40">
          <CardContent className="py-3 text-emerald-600 text-sm dark:text-emerald-400">{notice}</CardContent>
        </Card>
      )}

      {/* 全局指标 */}
      <div className="grid grid-cols-2 gap-3 md:grid-cols-3 xl:grid-cols-6">
        <Stat icon={BuildingIcon} label="研究空间" value={t?.spaces ?? "—"} />
        <Stat icon={TargetIcon} label="资产总数" value={(t?.assets ?? 0).toLocaleString()} />
        <Stat
          icon={CheckCircle2Icon}
          label="已测试"
          value={(t?.tested ?? 0).toLocaleString()}
          tone="bg-emerald-500/10 border-emerald-500/30 text-emerald-600 dark:text-emerald-400"
        />
        <Stat
          icon={AlertTriangleIcon}
          label="未测 P0"
          value={t?.untested_p0 ?? "—"}
          hint={t?.untested_p0 ? "渗透进度关键指标" : "全部已清零"}
          tone={
            t?.untested_p0
              ? "bg-red-500/10 border-red-500/30 text-red-600 dark:text-red-400"
              : "bg-emerald-500/10 border-emerald-500/30 text-emerald-600 dark:text-emerald-400"
          }
        />
        <Stat icon={ActivityIcon} label="确认漏洞" value={t?.findings ?? "—"} />
        <Stat
          icon={TargetIcon}
          label="运行中任务"
          value={t?.running_tasks ?? "—"}
          hint={`共 ${t?.tasks ?? 0} 个任务`}
          tone={
            t?.running_tasks
              ? "bg-emerald-500/10 border-emerald-500/30 text-emerald-600 dark:text-emerald-400"
              : undefined
          }
        />
      </div>

      {/* 跨任务积累 + 成本 */}
      <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
        <Stat icon={LightbulbIcon} label="线索（等条件）" value={t?.clues ?? "—"} />
        <Stat icon={GitBranchIcon} label="半条链" value={t?.chains ?? "—"} />
        <Stat
          icon={CpuIcon}
          label="Token 总用量（全部空间）"
          value={formatTokens((t?.tokens?.input_tokens ?? 0) + (t?.tokens?.output_tokens ?? 0))}
          hint={tokenHint(t?.tokens)}
        />
      </div>

      {/* 各空间 */}
      <div>
        <h2 className="mb-2 font-medium text-sm">各空间进度</h2>
        {loading && !data ? (
          <Card>
            <CardContent className="py-10 text-center text-muted-foreground text-sm">加载中…</CardContent>
          </Card>
        ) : (data?.spaces?.length ?? 0) === 0 ? (
          <Card>
            <CardContent className="py-10 text-center text-muted-foreground text-sm">
              还没有研究空间，先去「研究空间」创建一个。
            </CardContent>
          </Card>
        ) : (
          <div className="grid gap-3 lg:grid-cols-2">
            {(data?.spaces ?? []).map((s) => (
              <SpaceCard
                key={s.id}
                s={s}
                xssRunning={!!runState[String(s.id)]?.xss}
                aiRunning={!!runState[String(s.id)]?.ai}
                onEnter={() => enter(s.id)}
              />
            ))}
          </div>
        )}
      </div>

      {/* 最近漏洞 */}
      <div>
        <h2 className="mb-2 font-medium text-sm">最近确认的漏洞</h2>
        <Card>
          <CardContent className="p-0">
            {(data?.recent_findings?.length ?? 0) === 0 ? (
              <div className="py-8 text-center text-muted-foreground text-sm">暂无漏洞记录</div>
            ) : (
              <ul className="divide-y">
                {(data?.recent_findings ?? []).map((f) => (
                  <li key={`${f.space_id}-${f.id}`} className="flex items-start gap-3 px-4 py-2.5 text-sm">
                    <Badge
                      variant="outline"
                      className={`mt-0.5 shrink-0 font-mono text-[10px] ${SEVERITY_TONE[f.severity] ?? SEVERITY_TONE.info}`}
                    >
                      {f.severity || "info"}
                    </Badge>
                    <div className="min-w-0 flex-1">
                      <div className="line-clamp-2">{f.summary || f.vulnclass || "（无描述）"}</div>
                      <div className="mt-0.5 flex items-center gap-2 text-muted-foreground text-xs">
                        <span>{f.space}</span>
                        {f.vulnclass && <span className="truncate">· {f.vulnclass}</span>}
                        <span className="ml-auto shrink-0 font-mono">{String(f.created_at).slice(5, 16)}</span>
                      </div>
                    </div>
                  </li>
                ))}
              </ul>
            )}
          </CardContent>
        </Card>
      </div>
    </div>
  );
}