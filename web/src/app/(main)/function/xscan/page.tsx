"use client";
// XScan 模块 —— XSS 基线扫描的独立看板。
//
// 为什么单独一个模块而不是继续放在大模型工具里：
//   1. 基线扫描是纯机械动作（爬虫 + 反射探测），不需要模型参与决策；
//      交给模型只会引入"漏派/传错空间/把候选当漏洞"的不确定性。
//   2. 扫描是小时级长任务，塞进 worker 意图生命周期会被步数上限截断。
//   3. 进度必须与数据库一致：扫描器把 xss_scanned_at 写回资产表，看板读同一份数据，
//      所以"平台显示扫过哪些 host"和"工具实际扫过哪些"永远对得上。
//
// 本页面只做展示与控制：开始/停止 + 各状态计数 + 四列看板 + 运行日志。
// 默认扫描对象就是「xss_scanned_at 为空」的 host（即 progress.unscanned_hosts）。

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import Link from "next/link";

import {
  AlertTriangleIcon,
  CheckCircle2Icon,
  CircleSlashIcon,
  Loader2Icon,
  PlayIcon,
  RadarIcon,
  ShieldCheckIcon,
  RefreshCwIcon,
  RotateCcwIcon,
  ScanSearchIcon,
  BotIcon,
  FileTextIcon,
  SquareIcon,
  TerminalIcon,
  SettingsIcon,
} from "lucide-react";

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Dialog } from "@/components/ui/dialog";
import { DialogPanel } from "@/components/ui/dialog-panel";
import { XScanConfigPanel } from "@/components/xscan-config-panel";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Separator } from "@/components/ui/separator";
import { Switch } from "@/components/ui/switch";
import { useSpace } from "@/hooks/use-space";
import { cn } from "@/lib/utils";
import { api } from "@/lib/api";
import type {
  XScanJob,
  XScanProgress,
  XScanStatus,
  XScanVerifyJob,
  XScanVerifyModel,
  XSSCandidate,
  XSSResetCounts,
  XScanConfig,
  XScanConfigField,
} from "@/lib/types";

const EMPTY_PROGRESS: XScanProgress = {
  total_hosts: 0,
  scanned_hosts: 0,
  unscanned_hosts: 0,
  found: 0,
  clean: 0,
  failed: 0,
  pending_candidates: 0,
};

const STATE_LABEL: Record<XScanJob["state"], string> = {
  idle: "未开始",
  running: "扫描中",
  stopped: "已停止",
  finished: "已完成",
  error: "出错",
};

// 候选状态的中文名。
// 注意：status='verified' 只表示"已经登记成漏洞"（可能是工具判据登记的，
// 也可能 AI 确认的），绝不能直接写"已确认漏洞"——那会让还没跑 AI 的也显示成已确认。
function candLabel(c: { status: string; finding_verify_state?: string }): string {
  if (c.status === "pending") return "待验证";
  if (c.status === "rejected") return "否证";
  if (c.finding_verify_state === "ai_confirmed") return "AI 确认漏洞";
  if (c.finding_verify_state === "ai_unverified") return "已登记·待 AI 验证";
  return "已登记";
}

function candTone(c: { status: string; finding_verify_state?: string }): string {
  if (c.status === "pending") return "border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300";
  if (c.status === "rejected") return "border-slate-400/40 bg-slate-500/10 text-slate-600 dark:text-slate-300";
  if (c.finding_verify_state === "ai_confirmed")
    return "border-red-500/40 bg-red-500/10 text-red-700 dark:text-red-300";
  return "border-sky-500/40 bg-sky-500/10 text-sky-700 dark:text-sky-300";
}

const STATE_TONE: Record<XScanJob["state"], string> = {
  idle: "bg-muted text-muted-foreground border-border",
  running: "bg-emerald-500/15 text-emerald-600 border-emerald-500/40 dark:text-emerald-400",
  stopped: "bg-amber-500/15 text-amber-600 border-amber-500/40 dark:text-amber-400",
  finished: "bg-sky-500/15 text-sky-600 border-sky-500/40 dark:text-sky-400",
  error: "bg-red-500/15 text-red-600 border-red-500/40 dark:text-red-400",
};

function pct(done: number, total: number): number {
  if (total <= 0) return 0;
  return Math.min(100, Math.max(0, Math.round((done / total) * 100)));
}

function Stat({
  label,
  value,
  hint,
  tone,
}: {
  label: string;
  value: number | string;
  hint?: string;
  tone?: string;
}) {
  return (
    <Card>
      <CardContent className="flex flex-col gap-1 p-4">
        <span className="text-muted-foreground text-xs">{label}</span>
        <span className={`font-semibold text-2xl tabular-nums ${tone ?? ""}`}>{value}</span>
        {hint ? <span className="text-muted-foreground text-xs">{hint}</span> : null}
      </CardContent>
    </Card>
  );
}

// CandidateList —— 扫描产出的候选（= 待验证的漏洞线索）与验证入口。
//
// 为什么必须有这块：扫描只证明"参数值被原样反射了"，不证明"可利用"。把候选直接当漏洞
// 展示就是误报；只放在日志里又会随日志滚掉。所以单独成表，每条都能单独验证，
// 验证通过才写进漏洞列表（finding）。
function CandidateList({
  cands,
  verifyJob,
  verifying,
  onVerify,
  onVerifyAll,
  onStop,
  busy,
  models,
  modelId,
  onModelChange,
  onEvidence,
}: {
  cands: XSSCandidate[];
  verifyJob?: XScanVerifyJob;
  verifying: boolean;
  onVerify: (id: number) => void;
  onVerifyAll: () => void;
  onStop: () => void;
  busy: boolean;
  models: XScanVerifyModel[];
  modelId: number;
  onModelChange: (id: number) => void;
  onEvidence: (c: XSSCandidate) => void;
}) {
  // 状态筛选：候选一多，"哪些还没验、哪些被判否"就没法一眼看完，
  // 所以在列表上方放一组带计数的筛选按钮（计数始终按全量算，不随筛选变化）。
  const [filter, setFilter] = useState<"all" | "pending" | "verified" | "rejected">("all");
  const pending = cands.filter((c) => c.status === "pending").length;
  const verified = cands.filter((c) => c.status === "verified").length;
  const rejected = cands.filter((c) => c.status === "rejected").length;
  const shown = filter === "all" ? cands : cands.filter((c) => c.status === filter);
  const vpct = verifyJob && verifyJob.total > 0 ? pct(verifyJob.done, verifyJob.total) : 0;

  return (
    <Card className="min-h-0">
      <CardHeader className="py-3">
        <CardTitle className="flex flex-wrap items-center gap-2 text-sm">
          <ShieldCheckIcon className="size-4" /> 扫描产出与验证
          <Badge variant="secondary" className="font-mono text-xs">待验证 {pending}</Badge>
          <Badge variant="secondary" className="font-mono text-xs">已确认 {verified}</Badge>
          <Badge variant="secondary" className="font-mono text-xs">否证 {rejected}</Badge>
          <span className="ml-auto flex flex-wrap items-center gap-2">
            <span className="text-muted-foreground flex items-center gap-1 text-xs">
              验证模型（本功能总选项）
              <Select
                value={String(modelId)}
                onValueChange={(v) => onModelChange(Number(v))}
                disabled={verifying || busy}
              >
                <SelectTrigger className="h-7 w-[190px] text-xs" aria-label="验证模型">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="0">自动（按可用性轮换）</SelectItem>
                  {models.map((m) => (
                    <SelectItem key={m.id} value={String(m.id)}>
                      {m.name} · {m.model}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </span>
            {verifying ? (
              <Button size="sm" variant="destructive" onClick={onStop} disabled={busy}>
                <SquareIcon /> 停止验证
              </Button>
            ) : (
              <Button size="sm" onClick={onVerifyAll} disabled={busy || pending === 0}>
                <ShieldCheckIcon /> 一键验证全部
              </Button>
            )}
          </span>
        </CardTitle>
        <p className="text-muted-foreground text-xs">
          扫描全程纯工具执行，不经过大模型；只有「验证」这一步会调用你挑选的模型：先由工具重放取证
          （真发一次请求、截取响应命中片段），再让模型基于证据裁决。未验证的候选不会出现在漏洞列表与报告里。
        </p>
      </CardHeader>
      <CardContent className="pt-0">
        {verifying && verifyJob ? (
          <div className="mb-3 flex flex-col gap-1">
            <div className="flex items-center justify-between text-xs">
              <span className="truncate">{verifyJob.last_line || "验证中…"}</span>
              <span className="ml-2 shrink-0 font-mono tabular-nums">
                {verifyJob.done}/{verifyJob.total}
              </span>
            </div>
            <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
              <div className="h-full rounded-full bg-sky-500 transition-all" style={{ width: `${vpct}%` }} />
            </div>
          </div>
        ) : null}

        {cands.length > 0 ? (
          <div className="mb-2 flex flex-wrap items-center gap-1">
            {([
              ["all", "全部", cands.length],
              ["pending", "待验证", pending],
              ["verified", "已确认", verified],
              ["rejected", "否证", rejected],
            ] as const).map(([key, label, count]) => (
              <button
                key={key}
                type="button"
                onClick={() => setFilter(key)}
                aria-pressed={filter === key}
                className={`rounded-md border px-2 py-0.5 text-xs transition-colors ${
                  filter === key
                    ? "border-primary/40 bg-primary/10 font-medium text-primary"
                    : "text-muted-foreground hover:bg-muted"
                }`}
              >
                {label}
                <span className="ml-1 font-mono tabular-nums opacity-70">{count}</span>
              </button>
            ))}
            {filter !== "all" ? (
              <span className="ml-1 text-muted-foreground text-[11px]">
                已筛选 {shown.length} 条
              </span>
            ) : null}
          </div>
        ) : null}

        {cands.length === 0 ? (
          <p className="py-4 text-muted-foreground text-xs">
            还没有候选。先执行一次扫描：扫出反射点后会自动进入这张表等待验证。
          </p>
        ) : shown.length === 0 ? (
          <p className="py-4 text-muted-foreground text-xs">
            当前筛选「{filter === "pending" ? "待验证" : filter === "verified" ? "已确认" : "否证"}」下没有候选。
            切到「全部」看其余条目。
          </p>
        ) : (
          <div className="flex flex-col divide-y">
            {shown.map((c) => (
              <div key={c.id} className="flex flex-wrap items-center gap-2 py-2">
                <span
                  className={`inline-flex shrink-0 items-center rounded border px-1.5 py-0.5 text-[11px] ${candTone(c)}`}
                >
                  {candLabel(c)}
                </span>
                <span className="min-w-0 flex-1 truncate font-mono text-xs" title={c.url}>
                  {c.url}
                </span>
                <span className="shrink-0 rounded bg-muted px-1.5 py-0.5 font-mono text-[11px]">
                  {c.param || "—"} · {c.position || "—"} · {c.xss_type || "—"}
                </span>
                {/* 判断依据：AI 判是漏洞还是否证，都要能点开看它凭什么这么判。
                    判否的候选不会进发现列表，所以这里是复核否证结论的唯一入口。 */}
                <Button
                  size="sm"
                  variant="ghost"
                  onClick={() => onEvidence(c)}
                  disabled={!c.reason && !c.evidence && !c.finding_id}
                  title={c.status === "pending" ? "还没有结论" : "查看 AI 判定依据"}
                >
                  <FileTextIcon /> 判断依据
                </Button>
                {/* 已验过的也能再验：换模型复核、或目标站点改过之后复验。 */}
                <Button size="sm" variant="outline" onClick={() => onVerify(c.id)} disabled={busy || verifying}>
                  AI验证
                </Button>
                {c.reason ? (
                  <span className="w-full truncate text-muted-foreground text-[11px]" title={c.reason}>
                    结论：{c.reason}
                  </span>
                ) : null}
              </div>
            ))}
          </div>
        )}
      </CardContent>
    </Card>
  );
}

// EvidenceBody 把候选的 evidence（JSON）与 reason 摊成人能读的依据。
//
// evidence 是工具重放取证的原始记录（probe + verdict），字段可能随版本变化，
// 所以这里逐项按需取、取不到就不显示——绝不因为某个字段缺失而整块崩掉。
function EvidenceBody({ cand }: { cand: XSSCandidate }) {
  const parsed = useMemo(() => {
    if (!cand.evidence) return null;
    try {
      return JSON.parse(cand.evidence) as {
        probe?: {
          ran?: boolean;
          method?: string;
          req_url?: string;
          payload?: string;
          status_code?: number;
          reflected?: boolean;
          encoded?: boolean;
          snippet?: string;
          content_type?: string;
          csp?: string;
          context?: string;
          error?: string;
        };
        verdict?: { verdict?: string; severity?: string; reason?: string; poc?: string };
      };
    } catch {
      return null;
    }
  }, [cand.evidence]);

  const probe = parsed?.probe;
  const verdict = parsed?.verdict;
  // 历史取证记录里这个字段曾导出成 "Ran"（漏了 json tag）。存量数据还在库里边，
  // 所以两种键名都要认，否则老记录会显示成"没实测"，与模型理由自相矛盾。
  const probed = probe ? Boolean(probe.ran ?? (probe as { Ran?: boolean }).Ran) : false;
  const ctxLabel: Record<string, string> = {
    html_text: "HTML 文本节点",
    attr_unquoted: "无引号属性值",
    attr_quoted: "带引号属性值内",
    script: "script 内部",
    html_comment: "HTML 注释内",
    rawtext: "textarea/title 等不解析标签处",
    in_tag: "标签内部",
    encoded: "被转义",
    absent: "未反射",
  };

  const row = (k: string, v: React.ReactNode) =>
    v === undefined || v === null || v === "" ? null : (
      <div className="grid grid-cols-[7rem_1fr] gap-2 py-1 text-xs">
        <span className="text-muted-foreground">{k}</span>
        <span className="min-w-0 break-all">{v}</span>
      </div>
    );

  return (
    <div className="flex flex-col gap-3">
      <section className="rounded-md border p-3">
        <div className="mb-1 flex items-center gap-1.5 font-medium text-xs">
          <BotIcon className="size-3.5" /> AI 裁决理由
        </div>
        <p className="whitespace-pre-wrap text-xs leading-relaxed">{cand.reason || "（没有记录理由）"}</p>
        {verdict?.poc ? (
          <div className="mt-2">
            <div className="mb-1 text-muted-foreground text-xs">可复现请求 / payload</div>
            <pre className="max-h-40 overflow-auto rounded bg-muted p-2 font-mono text-[11px]">{verdict.poc}</pre>
          </div>
        ) : null}
      </section>

      <section className="rounded-md border p-3">
        <div className="mb-1 flex items-center gap-1.5 font-medium text-xs">
          <TerminalIcon className="size-3.5" /> 工具实测取证
        </div>
        {!probe ? (
          <p className="text-muted-foreground text-xs">没有结构化取证记录（可能是早期数据或非重放结论）。</p>
        ) : (
          <div className="divide-y">
            {row("是否实测", probed ? "是（真实发出了请求）" : "否（无法机械重放该注入位置）")}
            {row("请求", probe.method && probe.req_url ? `${probe.method} ${probe.req_url}` : undefined)}
            {row("payload", probe.payload ? <code className="font-mono">{probe.payload}</code> : undefined)}
            {row("响应", probe.status_code ? `HTTP ${probe.status_code}` : undefined)}
            {row("响应类型", probe.content_type)}
            {row(
              "payload 落点",
              probe.context ? (ctxLabel[probe.context] ?? probe.context) : undefined,
            )}
            {row(
              "是否原样反射",
              probe.reflected ? "是（未被转义）" : probe.encoded ? "否（被转义/改写）" : "否（未出现）",
            )}
            {row("CSP", probe.csp ? <code className="break-all font-mono">{probe.csp}</code> : undefined)}
            {row("错误", probe.error)}
          </div>
        )}
        {probe?.snippet ? (
          <div className="mt-2">
            <div className="mb-1 text-muted-foreground text-xs">命中位置上下文</div>
            <pre className="max-h-48 overflow-auto whitespace-pre-wrap rounded bg-muted p-2 font-mono text-[11px]">
              {probe.snippet}
            </pre>
          </div>
        ) : null}
      </section>

      {cand.finding_id ? (
        <div className="flex items-center gap-2 text-xs">
          <span className="text-muted-foreground">已登记为漏洞 #{cand.finding_id}</span>
          <Button size="sm" variant="outline" asChild>
            <a href="/function/findings">去发现页查看</a>
          </Button>
        </div>
      ) : (
        <p className="text-muted-foreground text-xs">
          这条没有登记为漏洞（AI 判否或还没判），所以不会出现在发现列表里。
        </p>
      )}
    </div>
  );
}

// 本轮上限的档位。"0" 必须是显式选项：它是默认值（一次跑完队列），
// 如果只留 50/100/200，默认 0 会落到「自定义」上，看起来像"没设置"。
const PRESETS = ["0", "50", "100", "200"];
const PRESET_LABEL: Record<string, string> = { "0": "全部" };
const CUSTOM = "custom";

export default function XScanPage() {
  const { spaceId } = useSpace();
  const [status, setStatus] = useState<XScanStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState("");
  const [cands, setCands] = useState<XSSCandidate[]>([]);
  const [verifyJob, setVerifyJob] = useState<XScanVerifyJob | undefined>(undefined);
  const [verifying, setVerifying] = useState(false);
  const [resetPreview, setResetPreview] = useState<XSSResetCounts | undefined>(undefined);
  // 「判断依据」弹窗：展示 AI 判定这条候选是漏洞/否证的具体理由与工具取证。
  const [evidence, setEvidence] = useState<XSSCandidate | null>(null);
  const [cfgOpen, setCfgOpen] = useState(false);
  const [cfgNotice, setCfgNotice] = useState<{ kind: "ok" | "err"; text: string } | null>(null);
  const [autoVerify, setAutoVerify] = useState(true);
  // 纯工具判据自动登记（默认开）：扫完直接把工具确认的命中写成漏洞，不经过大模型。
  // 扫完自动登记默认开启且不再暴露开关：这里只读一次用于在提示里如实说明当前状态。
  const [autoReg, setAutoReg] = useState(true);
  const [cfg, setCfg] = useState<XScanConfig | null>(null);
  const [models, setModels] = useState<XScanVerifyModel[]>([]);
  const [modelId, setModelId] = useState(0);
  const [maxTargets, setMaxTargets] = useState("0");
  const [retryFailed, setRetryFailed] = useState(false);
  const logRef = useRef<HTMLDivElement | null>(null);

  const progress = status?.progress ?? EMPTY_PROGRESS;
  const job = status?.job;
  const running = Boolean(status?.running);
  const done = running || job?.state === "running";

  const load = useCallback(async () => {
    if (!spaceId) {
      setStatus(null);
      return;
    }
    try {
      const st = await api.xscanStatus();
      setStatus(st);
      // 候选与验证进度一起拉：列表本身是"扫出来什么、验过没有"的唯一入口。
      const [cres, vst] = await Promise.all([
        api.xscanCandidates("all", 200).catch(() => null),
        api.xscanVerifyStatus().catch(() => null),
      ]);
      if (cres) setCands(cres.candidates ?? []);
      if (vst) {
        setVerifyJob(vst.job);
        setVerifying(Boolean(vst.running));
      }
    } catch (e) {
      setNotice((e as Error).message);
    }
  }, [spaceId]);

  useEffect(() => {
    void load();
  }, [load]);

  // 扫描中每 3 秒刷新：进度来自数据库（扫描器自己写回），因此刷新即可看到真实推进。
  // 可选验证模型只拉一次：供应商清单变化不频繁，没必要跟着 2.5s 轮询。
  useEffect(() => {
    let alive = true;
    void api
      .xscanConfig()
      .then((r) => alive && setCfg(r))
      .catch(() => undefined);
    void api
      .xscanAutoVerifyGet()
      .then((r) => alive && setAutoVerify(Boolean(r.enabled)))
      .catch(() => undefined);
    void api
      .xscanAutoGet()
      .then((r) => alive && setAutoReg(Boolean(r.enabled)))
      .catch(() => undefined);
    void api
      .xscanVerifyModels()
      .then((r) => {
        if (!alive) return;
        setModels(r.models ?? []);
        // 总选项：页面打开时直接回显上次保存的选择，而不是每次都要重选。
        setModelId(r.selected_profile_id ?? 0);
      })
      .catch(() => undefined);
    return () => {
      alive = false;
    };
  }, []);

  useEffect(() => {
    if (!done && !verifying) return;
    const timer = setInterval(() => void load(), 2500);
    return () => clearInterval(timer);
  }, [done, verifying, load]);

  // 日志自动滚到底部，运行中能直接看到当前扫到哪个域名。
  useEffect(() => {
    const el = logRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [job?.logs]);

  async function start() {
    setBusy(true);
    setNotice("");
    try {
      const max = Number.parseInt(maxTargets || "0", 10);
      await api.xscanStart({ max: Number.isFinite(max) ? max : 0, retry_failed: retryFailed });
      await load();
    } catch (e) {
      setNotice((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  // 选择验证模型 = 改这个功能的总选项（存服务端，之后一直生效）。
  async function saveModel(id: number) {
    const prev = modelId;
    setModelId(id);
    try {
      await api.xscanVerifySetModel(id);
    } catch (e) {
      setModelId(prev); // 保存失败要回滚，不能让界面显示一个没生效的选项
      setNotice((e as Error).message);
    }
  }

  async function verifyOne(id: number) {
    setBusy(true);
    setNotice("");
    try {
      await api.xscanVerify({ ids: [id], profile_id: modelId || undefined });
      setVerifying(true);
      await load();
    } catch (e) {
      setNotice((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function verifyAll() {
    setBusy(true);
    setNotice("");
    try {
      await api.xscanVerify({ all: true, profile_id: modelId || undefined });
      setVerifying(true);
      await load();
    } catch (e) {
      setNotice((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function stopVerify() {
    setBusy(true);
    try {
      await api.xscanVerifyStop();
      setVerifying(false);
      await load();
    } catch (e) {
      setNotice((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function runAutoReg() {
    setBusy(true);
    setNotice("");
    try {
      const r = await api.xscanAutoRun();
      const x = r.result;
      setNotice(
        x.total === 0
          ? "没有待判定的候选。"
          : `工具判据：共 ${x.total} 条候选 → 登记漏洞 ${x.registered} 条、否证 ${x.rejected} 条、判不了 ${x.inconclusive} 条。`,
      );
      await load();
    } catch (e) {
      setNotice((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  // 打开确认弹窗前先拉一次"会清掉多少"，让用户看到具体数字再决定。
  async function openRescan() {
    try {
      const r = await api.xscanResetPreview();
      setResetPreview(r.preview);
    } catch (e) {
      setNotice((e as Error).message);
    }
  }

  async function doRescan() {
    setBusy(true);
    setNotice("");
    try {
      const r = await api.xscanRescan({
        max: Number(maxTargets) || 0,
        retry_failed: retryFailed,
      });
      const c = r.cleared;
      setNotice(
        `已清空：扫描标记 ${c.assets} 条、候选 ${c.candidates} 条、本功能漏洞 ${c.findings} 条，重新开始扫描。`,
      );
      if (r.error) setNotice(`已清空数据，但扫描未能启动：${r.error}`);
      await load();
    } catch (e) {
      setNotice((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function toggleAutomation(key: "autoRegister" | "autoVerify", next: boolean) {
    // 先乐观更新再请求：开关点下去要立刻有反馈，失败再回滚。
    if (key === "autoRegister") setAutoReg(next);
    else setAutoVerify(next);
    try {
      if (key === "autoRegister") await api.xscanAutoSet(next);
      else await api.xscanAutoVerifySet(next);
    } catch (e) {
      if (key === "autoRegister") setAutoReg(!next);
      else setAutoVerify(!next);
      setCfgNotice({ kind: "err", text: (e as Error).message });
    }
  }

  async function saveConfig(draft: Record<string, number | boolean | string>) {
    setBusy(true);
    setCfgNotice(null);
    try {
      const r = await api.xscanConfigSet(draft);
      setCfg(r);
      setCfgNotice({ kind: "ok", text: "已保存，下一次扫描生效。" });
    } catch (e) {
      setCfgNotice({ kind: "err", text: (e as Error).message });
    } finally {
      setBusy(false);
    }
  }

  async function resetConfig() {
    setBusy(true);
    setCfgNotice(null);
    try {
      const r = await api.xscanConfigReset();
      setCfg(r);
      setCfgNotice({ kind: "ok", text: "已恢复全部默认值。" });
    } catch (e) {
      setCfgNotice({ kind: "err", text: (e as Error).message });
    } finally {
      setBusy(false);
    }
  }

  async function stop() {
    setBusy(true);
    setNotice("");
    try {
      await api.xscanStop();
      await load();
    } catch (e) {
      setNotice((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  // 进度按**本轮目标**算：用 --max 限制 50 个时，进度条也要从 0% 走到 100%，
  // 而不是在整个空间的 3252 个里显得纹丝不动。
  const runTarget = Math.max(0, job?.target_hosts ?? 0);
  const runStart = Math.max(0, job?.start_scanned ?? 0);
  const runDone = Math.max(0, progress.scanned_hosts - runStart);
  const percent = useMemo(() => {
    if (runTarget > 0) return pct(runDone, runTarget);
    return pct(progress.scanned_hosts, progress.total_hosts);
  }, [runTarget, runDone, progress.scanned_hosts, progress.total_hosts]);
  const elapsedSec = job?.started_at
    ? Math.max(0, Math.floor(Date.now() / 1000) - job.started_at)
    : 0;
  const etaSec =
    runDone > 0 && elapsedSec > 0 && runTarget > runDone
      ? Math.round((elapsedSec / runDone) * (runTarget - runDone))
      : 0;
  const fmtDur = (sec: number): string => {
    if (sec <= 0) return "—";
    const h = Math.floor(sec / 3600);
    const m = Math.floor((sec % 3600) / 60);
    const s = sec % 60;
    return h > 0 ? `${h}h ${m}m` : m > 0 ? `${m}m ${s}s` : `${s}s`;
  };

  if (!spaceId) {
    return (
      <div className="flex flex-1 items-center justify-center p-10 text-muted-foreground text-sm">
        请先在顶部选择一个研究空间：XSS 基线扫描按空间隔离执行。
      </div>
    );
  }

  return (
    <div className="flex flex-1 flex-col gap-4 p-4 lg:p-6">
      <header className="flex flex-wrap items-center gap-3">
        <div className="flex items-center gap-2">
          <ScanSearchIcon className="size-5" />
          <h1 className="font-semibold text-lg">XSS 基线扫描</h1>
          {job ? (
            <span className={`inline-flex items-center rounded border px-2 py-0.5 text-xs ${STATE_TONE[job.state]}`}>
              {done && job.state === "running" ? <Loader2Icon className="mr-1 size-3 animate-spin" /> : null}
              {STATE_LABEL[job.state]}
            </span>
          ) : null}
        </div>
        <span className="text-muted-foreground text-xs">
          扫描全程工具驱动、不经过大模型；仅「验证」调用你选择的模型 · 空间 #{spaceId}
        </span>
        <div className="ml-auto flex flex-wrap items-center gap-2">
          {/* 本轮上限：这一次最多处理多少个站点（从"全量未测试"里按优先级取前 N）。
              扫过的会打标记离开队列，所以下一轮自动接着拉后面的——填 60 就是"60 个 60 个地推"。
              填 0 = 不限，一次把队列跑完。做成可输入而不是固定几档：批量大小该由用户按
              目标规模决定，写死 20/50/200 反而逼人凑合。 */}
          {/* 本轮上限：这一次最多处理多少个站点（从"全量未测试"里按优先级取前 N）。
              扫过的会打标记离开队列，所以下一轮自动接着拉后面的——选 50 就是"50 个 50 个地推"。
              「自定义」允许填任意值，0 = 不限（一次把队列跑完）。 */}
          <div className="flex items-center gap-1.5">
            <span className="text-muted-foreground text-xs">本轮上限</span>
            <Select
              value={PRESETS.includes(maxTargets) ? maxTargets : CUSTOM}
              onValueChange={(v) => {
                if (v === CUSTOM) {
                  setMaxTargets(maxTargets === "0" ? "60" : maxTargets);
                } else {
                  setMaxTargets(v);
                }
              }}
            >
              <SelectTrigger className="h-8 w-24">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {PRESETS.map((v) => (
                  <SelectItem key={v} value={v}>
                    {PRESET_LABEL[v] ?? v}
                  </SelectItem>
                ))}
                <SelectItem value={CUSTOM}>自定义</SelectItem>
              </SelectContent>
            </Select>
            {!PRESETS.includes(maxTargets) ? (
              <input
                type="number"
                min={0}
                value={maxTargets}
                onChange={(e) => setMaxTargets(e.target.value)}
                placeholder="0"
                title="填 0 = 不限（一次跑完队列）；填 60 = 这一轮只跑 60 个，剩下的留在队列里等下一轮"
                className="h-8 w-20 rounded-md border bg-background px-2 text-right font-mono text-xs tabular-nums"
              />
            ) : null}
            <span className="text-muted-foreground text-xs">
              {Number(maxTargets) > 0
                ? `个 / 剩 ${progress.unscanned_hosts}，约 ${Math.ceil(progress.unscanned_hosts / Math.max(1, Number(maxTargets)))} 轮`
                : "一次跑完队列"}
            </span>
          </div>
          {/* 「重试不可达」默认关闭、「扫完自动登记」默认开启，都不再占用工具栏：
              前者是补扫时才用的例外开关，后者是默认行为——把默认行为做成可见开关
              只会增加"我是不是该动它"的犹豫。需要时在扫描参数弹窗里调。 */}
          <Button
            variant="outline"
            size="sm"
            onClick={() => setCfgOpen(true)}
            title="调整爬取深度、并发、限速、相似页去重等扫描参数"
          >
            <SettingsIcon /> 扫描参数
          </Button>
          <Button variant="outline" size="sm" onClick={() => void load()} disabled={busy}>
            <RefreshCwIcon /> 刷新
          </Button>
          {running ? (
            <Button variant="destructive" size="sm" onClick={() => void stop()} disabled={busy}>
              <SquareIcon /> 停止
            </Button>
          ) : (
            <>
              <Button size="sm" onClick={() => void start()} disabled={busy || progress.unscanned_hosts === 0}>
                <PlayIcon /> 开始扫描
              </Button>
              <AlertDialog>
                <AlertDialogTrigger asChild>
                  <Button variant="outline" size="sm" onClick={() => void openRescan()} disabled={busy}>
                    <RotateCcwIcon /> 重扫
                  </Button>
                </AlertDialogTrigger>
                <AlertDialogContent>
                  <AlertDialogHeader>
                    <AlertDialogTitle>重扫空间 #{spaceId} 的 XSS 基线？</AlertDialogTitle>
                    <AlertDialogDescription asChild>
                      <div className="flex flex-col gap-2 text-sm">
                        <span>会先清空下列数据，然后对全部资产重新扫描一遍：</span>
                        <ul className="list-disc pl-5">
                          <li>扫描标记：{resetPreview?.assets ?? 0} 条资产（清空后重新进入待扫队列）</li>
                          <li>候选：{resetPreview?.candidates ?? 0} 条</li>
                          <li>本功能生成的漏洞：{resetPreview?.findings ?? 0} 条</li>
                        </ul>
                        <span className="text-muted-foreground text-xs">
                          只清除本功能（xscan-verify）产生的数据：智能体上报的漏洞、资产本身、
                          以及 reviewed_at（模型测试标记）都不受影响。
                        </span>
                      </div>
                    </AlertDialogDescription>
                  </AlertDialogHeader>
                  <AlertDialogFooter>
                    <AlertDialogCancel>取消</AlertDialogCancel>
                    <AlertDialogAction onClick={() => void doRescan()}>确认重扫</AlertDialogAction>
                  </AlertDialogFooter>
                </AlertDialogContent>
              </AlertDialog>
            </>
          )}
        </div>
      </header>

      {/* 判断依据：把 AI 的裁决理由 + 工具实测取证摊开给人看。
          否证的候选不会进发现列表，所以这里是复核"AI 判得对不对"的唯一入口。 */}
      <Dialog open={Boolean(evidence)} onOpenChange={(o) => !o && setEvidence(null)}>
        <DialogPanel
          title={
            <>
              判断依据
              {evidence ? (
                <span
                  className={`inline-flex items-center rounded border px-1.5 py-0.5 font-normal text-[11px] ${candTone(evidence)}`}
                >
                  {candLabel(evidence)}
                </span>
              ) : null}
            </>
          }
          description={evidence?.url}
          footer={
            <>
              {evidence?.finding_id ? (
                <>
                  <span className="text-muted-foreground text-xs">已登记为漏洞 #{evidence.finding_id}</span>
                  <Button size="sm" variant="outline" asChild>
                    <a href="/function/findings">去发现页查看</a>
                  </Button>
                </>
              ) : (
                <span className="text-muted-foreground text-xs">
                  这条没有登记为漏洞（AI 判否或还没判），所以不会出现在发现列表里。
                </span>
              )}
              <Button size="sm" variant="ghost" className="ml-auto" onClick={() => setEvidence(null)}>
                关闭
              </Button>
            </>
          }
        >
          {evidence ? <EvidenceBody cand={evidence} /> : null}
        </DialogPanel>
      </Dialog>

      {/* 扫描参数：与判断依据同一套二级弹窗外壳，宽度 4xl（两列参数卡片需要更宽）。 */}
      <Dialog open={cfgOpen} onOpenChange={setCfgOpen}>
        <DialogPanel
          title={
            <>
              <SettingsIcon className="size-4 text-muted-foreground" /> 扫描参数
            </>
          }
          description="只影响本平台后续扫描，仓库里的 config.yaml 不会被改动。"
          width="sm:max-w-4xl"
          footer={
            <>
              <span className="text-muted-foreground text-xs">改完点「保存参数」，下一次扫描生效。</span>
              <Button variant="ghost" size="sm" className="ml-auto" onClick={() => setCfgOpen(false)}>
                关闭
              </Button>
            </>
          }
        >
          <XScanConfigPanel
            cfg={cfg}
            saving={busy}
            notice={cfgNotice}
            onSave={(draft) => void saveConfig(draft)}
            onReset={() => void resetConfig()}
            automation={{ autoRegister: autoReg, autoVerify }}
            onAutomationChange={(key, next) => void toggleAutomation(key, next)}
          />
        </DialogPanel>
      </Dialog>

      {notice ? (
        <div className="rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-amber-700 text-xs dark:text-amber-300">
          {notice}
        </div>
      ) : null}

      <div className="grid grid-cols-2 gap-3 lg:grid-cols-5">
        <Stat
          label="待扫 host"
          value={progress.unscanned_hosts}
          hint={`共 ${progress.total_hosts} 个 host｜队列来自资产列表里 XSS 基线未测试的`}
        />
        <Stat
          label="已扫 host"
          value={progress.scanned_hosts}
          tone="text-emerald-600 dark:text-emerald-400"
          hint={`无候选 ${progress.clean} · 有候选 ${progress.found} · 不可达 ${progress.failed}`}
        />
        <Stat label="有候选" value={progress.found} tone="text-red-600 dark:text-red-400" hint="需验证后才能算漏洞" />
        <Stat label="不可达" value={progress.failed} tone="text-amber-600 dark:text-amber-400" />
        <Stat
          label="候选待验证"
          value={progress.pending_candidates}
          hint="AI 未验证，尚未计入漏洞"
          tone="text-sky-600 dark:text-sky-400"
        />
      </div>

      <Card>
        <CardContent className="flex flex-col gap-3 p-4">
          <div className="flex flex-wrap items-end justify-between gap-3">
            <div className="flex items-baseline gap-3">
              <span className="font-semibold text-3xl tabular-nums">{percent}%</span>
              <span className="font-mono text-muted-foreground text-sm tabular-nums">
                {runTarget > 0 ? `${runDone} / ${runTarget}` : `${progress.scanned_hosts} / ${progress.total_hosts}`}
                <span className="text-xs"> host</span>
              </span>
            </div>
            <div className="flex flex-wrap items-center gap-3 font-mono text-muted-foreground text-xs tabular-nums">
              <span>已用 {fmtDur(elapsedSec)}</span>
              <span>预计剩余 {running ? fmtDur(etaSec) : "—"}</span>
              <span>空间已扫 {progress.scanned_hosts}/{progress.total_hosts}</span>
            </div>
          </div>
          <div className="h-3 w-full overflow-hidden rounded-full bg-muted">
            <div
              className={`h-full rounded-full transition-all duration-500 ${running ? "bg-emerald-500" : "bg-emerald-600/70"}`}
              style={{ width: `${percent}%` }}
            />
          </div>
          {job?.last_line ? (
            <div className="truncate font-mono text-muted-foreground text-xs" title={job.last_line}>
              {job.last_line}
            </div>
          ) : null}
        </CardContent>
      </Card>

      <CandidateList
        cands={cands}
        onEvidence={(c) => setEvidence(c)}
        verifyJob={verifyJob}
        verifying={verifying}
        onVerify={(id) => void verifyOne(id)}
        onVerifyAll={() => void verifyAll()}
        onStop={() => void stopVerify()}
        busy={busy}
        models={models}
        modelId={modelId}
        onModelChange={(id) => void saveModel(id)}
      />

      <Card className="min-h-0">
        <CardHeader className="py-3">
          <CardTitle className="flex items-center gap-2 text-sm">
            <TerminalIcon className="size-4" /> 运行日志
            <span className="text-muted-foreground font-normal text-xs">
              平台扫描输出（最后 {job?.logs?.length ?? 0} 行）
            </span>
          </CardTitle>
        </CardHeader>
        <CardContent className="pt-0">
          <Separator className="mb-2" />
          <div ref={logRef} className="max-h-56 overflow-y-auto rounded bg-muted/40 p-2 font-mono text-[11px] leading-relaxed">
            {(job?.logs ?? []).length === 0 ? (
              <p className="text-muted-foreground">
                还没有日志。点「开始扫描」后，扫描器的输出会实时出现在这里；服务重启后，上一轮的日志与结果也会保留。
              </p>
            ) : (
              (job?.logs ?? []).map((line, i) => (
                <div key={i} className="whitespace-pre-wrap break-all">
                  {line}
                </div>
              ))
            )}
          </div>
        </CardContent>
      </Card>
    </div>
  );
}
