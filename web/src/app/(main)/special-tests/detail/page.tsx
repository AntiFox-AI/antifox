"use client";

import { useCallback, useEffect, useRef, useState } from "react";

import Link from "next/link";
import { useSearchParams } from "next/navigation";

import {
  ArrowLeftIcon,
  DownloadIcon,
  FileArchiveIcon,
  Loader2Icon,
  PlayIcon,
  PlusIcon,
  RefreshCwIcon,
  SquareIcon,
  Trash2Icon,
  UploadIcon,
} from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { downloadApi } from "@/lib/api";
import {
  type CollectJob,
  type ScanJob,
  type SpecialTest,
  type SpecialTestAsset,
  type SpecialTestCandidate,
  type SpecialTestRun,
  specialEvidencePath,
  specialExportPath,
  specialTestsApi,
} from "@/lib/special-tests-api";

const STATUS_LABEL: Record<string, string> = {
  draft: "草稿",
  ready: "就绪",
  collecting: "收集中",
  running: "检测中",
  finished: "已完成",
  stopped: "已停止",
  error: "出错",
  pending: "待测",
  hit: "命中",
  clean: "未命中",
  unreachable: "不可达",
  skipped: "跳过",
  new: "新增",
  duplicate: "重复",
  excluded: "排除",
  invalid: "无效",
};

function fmtTime(v?: string | null) {
  if (!v) return "—";
  const d = new Date(v);
  return Number.isNaN(d.getTime()) ? v : d.toLocaleString();
}

function pct(done: number, total: number) {
  if (total <= 0) return 0;
  return Math.min(100, Math.max(0, Math.round((done / total) * 100)));
}

function Stat({ label, value, tone }: { label: string; value: number | string; tone?: string }) {
  return (
    <Card>
      <CardContent className="flex flex-col gap-1 p-3">
        <span className="text-muted-foreground text-xs">{label}</span>
        <span className={`font-semibold text-xl tabular-nums ${tone ?? ""}`}>{value}</span>
      </CardContent>
    </Card>
  );
}

export default function SpecialTestDetailPage() {
  const params = useSearchParams();
  const id = Number(params.get("id") || 0);

  const [test, setTest] = useState<SpecialTest | null>(null);
  const [assetCounts, setAssetCounts] = useState<Record<string, number>>({});
  const [candidateCounts, setCandidateCounts] = useState<Record<string, number>>({});
  const [runs, setRuns] = useState<SpecialTestRun[]>([]);
  const [collect, setCollect] = useState<CollectJob | null>(null);
  const [scan, setScan] = useState<ScanJob | null>(null);
  const [models, setModels] = useState<{ id: number; name: string; model: string }[]>([]);
  const [error, setError] = useState("");

  // 资产
  const [assets, setAssets] = useState<SpecialTestAsset[]>([]);
  const [assetTotal, setAssetTotal] = useState(0);
  const [assetStatus, setAssetStatus] = useState("all");
  const [page, setPage] = useState(0);
  const pageSize = 50;
  const [selected, setSelected] = useState<number[]>([]);
  const [importText, setImportText] = useState("");

  // 收集：多数据源，每个源各自一份查询模板与插件配置
  type CollectorEdit = { plugin: string; query_template: string; config: string; enabled: boolean };
  const [scopeSyntax, setScopeSyntax] = useState("");
  const [collectors, setCollectors] = useState<CollectorEdit[]>([]);
  const [candidates, setCandidates] = useState<SpecialTestCandidate[]>([]);
  const [candState, setCandState] = useState("all");

  // POC
  const [pocKind, setPocKind] = useState("python");
  const [pocScript, setPocScript] = useState("");
  const [pocConfig, setPocConfig] = useState("{}");
  const [pocName, setPocName] = useState("");
  const [testTarget, setTestTarget] = useState("");
  const [testResult, setTestResult] = useState<string>("");
  const fileRef = useRef<HTMLInputElement>(null);

  // 结果
  const [results, setResults] = useState<SpecialTestAsset[]>([]);
  const [resultTotal, setResultTotal] = useState(0);
  const [resultStatus, setResultStatus] = useState("all");
  const [runMode, setRunMode] = useState("pending");

  const loadOverview = useCallback(async () => {
    if (!id) return;
    try {
      const r = await specialTestsApi.get(id);
      setTest(r.test);
      setAssetCounts(r.asset_counts ?? {});
      setCandidateCounts(r.candidate_counts ?? {});
      setRuns(r.runs ?? []);
      setError("");
    } catch (e) {
      setError((e as Error).message);
    }
  }, [id]);

  const loadStatus = useCallback(async () => {
    if (!id) return;
    try {
      const s = await specialTestsApi.status(id);
      setCollect(s.collect);
      setScan(s.scan);
    } catch {
      /* 忽略 */
    }
  }, [id]);

  const loadAssets = useCallback(async () => {
    if (!id) return;
    try {
      const r = await specialTestsApi.assets(id, {
        status: assetStatus === "all" ? "" : assetStatus,
        limit: pageSize,
        offset: page * pageSize,
      });
      setAssets(r.items);
      setAssetTotal(r.total);
      setSelected([]);
      setAssetCounts(r.counts ?? {});
    } catch (e) {
      toast.error((e as Error).message);
    }
  }, [id, assetStatus, page]);

  const loadResults = useCallback(async () => {
    if (!id) return;
    try {
      const r = await specialTestsApi.results(id, {
        status: resultStatus === "all" ? "" : resultStatus,
        limit: pageSize,
        offset: 0,
      });
      setResults(r.items);
      setResultTotal(r.total);
    } catch (e) {
      toast.error((e as Error).message);
    }
  }, [id, resultStatus]);

  const loadCandidates = useCallback(async () => {
    if (!id) return;
    try {
      const r = await specialTestsApi.candidates(id, { state: candState === "all" ? "" : candState, limit: 200, offset: 0 });
      setCandidates(r.items);
      setCandidateCounts(r.counts ?? {});
    } catch {
      /* ignore */
    }
  }, [id, candState]);

  useEffect(() => {
    if (!id) {
      setError("缺少专项 id");
      return;
    }
    void loadOverview();
    void loadStatus();
    void loadAssets();
    void loadResults();
    void loadCandidates();
    specialTestsApi.getPoc(id).then((p) => {
      setPocKind(p.poc_kind || "python");
      setPocScript(p.poc_script_text || "");
      setPocConfig(JSON.stringify(p.poc_config ?? {}, null, 2));
      setPocName(p.poc_script_name || "");
    }).catch(() => undefined);
    specialTestsApi.models(id).then((m) => setModels(m.models)).catch(() => undefined);
  }, [id, loadOverview, loadStatus, loadAssets, loadResults, loadCandidates]);

  // 运行/收集时高频刷新状态，同时刷新列表与台账。
  useEffect(() => {
    if (!id) return;
    const t = setInterval(() => {
      void loadStatus();
      void loadOverview();
      void loadAssets();
      void loadResults();
      void loadCandidates();
    }, 4000);
    return () => clearInterval(t);
  }, [id, loadStatus, loadOverview, loadAssets, loadResults, loadCandidates]);

  useEffect(() => {
    if (!test) return;
    setScopeSyntax(test.scope_syntax ?? "");
    const legacy = test.collector_plugin
      ? [{ plugin: test.collector_plugin, config: { ...(test.collector_config ?? {}) }, query_template: test.collector_query_template ?? "", enabled: true }]
      : [];
    const list = (test.collectors?.length ? test.collectors : legacy).map((c) => {
      // query 由查询模板按根域渲染注入，配置 JSON 里不回显，避免"两个查询"的误解。
      const cfg = { ...(c.config ?? {}) };
      delete cfg.query;
      return {
        plugin: c.plugin,
        query_template: c.query_template || "",
        config: JSON.stringify(cfg, null, 2),
        enabled: c.enabled !== false,
      };
    });
    setCollectors(list);
    setPocKind(test.poc_kind || "python");
  }, [test?.id]); // eslint-disable-line react-hooks/exhaustive-deps

  const running = scan?.state === "running";
  const collecting = collect?.state === "running";

  function updateCollector(index: number, patch: Partial<CollectorEdit>) {
    setCollectors((list) => list.map((c, i) => (i === index ? { ...c, ...patch } : c)));
  }

  function addCollector() {
    setCollectors((list) => [...list, { plugin: "", query_template: 'domain="{{root_domain}}"', config: "{}", enabled: true }]);
  }

  function removeCollector(index: number) {
    setCollectors((list) => list.filter((_, i) => i !== index));
  }

  async function saveCollector() {
    if (!test) return;
    try {
      const parsed = collectors.map((c) => {
        const cfg = JSON.parse(c.config || "{}");
        // 查询由「根域查询模板」按根域逐个渲染后注入插件，配置里再存一份 query 只会误导。
        delete cfg.query;
        return {
          plugin: c.plugin.trim().toLowerCase(),
          query_template: c.query_template.trim(),
          config: cfg,
          enabled: c.enabled,
        };
      });
      const first = parsed.find((c) => c.enabled) ?? parsed[0];
      await specialTestsApi.update(test.id, {
        ...test,
        scope_syntax: scopeSyntax,
        collectors: parsed,
        collector_plugin: first?.plugin ?? "",
        collector_config: first?.config ?? {},
        collector_query_template: first?.query_template ?? "",
      });
      setCollectors(parsed.map((c) => ({ ...c, config: JSON.stringify(c.config, null, 2) })));
      toast.success("收集配置已保存");
      await loadOverview();
    } catch (e) {
      toast.error((e as Error).message);
    }
  }

  async function startCollect() {
    if (!test) return;
    try {
      await specialTestsApi.collect(test.id);
      toast.success("已开始收集");
      await loadStatus();
    } catch (e) {
      toast.error((e as Error).message);
    }
  }

  async function stopCollect() {
    if (!test) return;
    await specialTestsApi.collectStop(test.id);
    await loadStatus();
  }

  async function confirmCandidates() {
    if (!test) return;
    try {
      const r = await specialTestsApi.confirmCandidates(test.id);
      toast.success(`已入库 ${r.inserted} 条资产`);
      await Promise.all([loadCandidates(), loadAssets(), loadOverview()]);
    } catch (e) {
      toast.error((e as Error).message);
    }
  }

  async function importAssets() {
    if (!test || !importText.trim()) return;
    try {
      const r = await specialTestsApi.importAssets(test.id, importText);
      toast.success(`新增 ${r.inserted}，重复 ${r.duplicates}，无效 ${r.invalid}`);
      setImportText("");
      await Promise.all([loadAssets(), loadOverview()]);
    } catch (e) {
      toast.error((e as Error).message);
    }
  }

  async function deleteSelectedAssets() {
    if (!test || selected.length === 0) return;
    if (!window.confirm(`确认删除选中的 ${selected.length} 条资产？`)) return;
    try {
      await specialTestsApi.deleteAssets(test.id, selected);
      toast.success("已删除");
      await Promise.all([loadAssets(), loadOverview()]);
    } catch (e) {
      toast.error((e as Error).message);
    }
  }

  async function savePoc() {
    if (!test) return;
    try {
      const cfg = JSON.parse(pocConfig || "{}");
      await specialTestsApi.savePoc(test.id, {
        poc_kind: pocKind,
        poc_config: cfg,
        poc_script_name: pocName || "poc.py",
        poc_script_text: pocKind === "python" ? pocScript : undefined,
      });
      toast.success("POC 已保存");
      await loadOverview();
    } catch (e) {
      toast.error((e as Error).message);
    }
  }

  async function uploadPocFile(f: File | undefined) {
    if (!test || !f) return;
    try {
      await specialTestsApi.uploadPoc(test.id, f);
      const p = await specialTestsApi.getPoc(test.id);
      setPocScript(p.poc_script_text || "");
      setPocName(p.poc_script_name || f.name);
      toast.success("脚本已上传");
      await loadOverview();
    } catch (e) {
      toast.error((e as Error).message);
    }
  }

  async function runPocTest() {
    if (!test || !testTarget.trim()) return;
    setTestResult("执行中…");
    try {
      const r = await specialTestsApi.testPoc(test.id, testTarget.trim());
      setTestResult(JSON.stringify(r, null, 2));
    } catch (e) {
      setTestResult("失败：" + (e as Error).message);
    }
  }

  async function startScan() {
    if (!test) return;
    try {
      await specialTestsApi.run(test.id, { mode: runMode });
      toast.success("已开始检测");
      await loadStatus();
    } catch (e) {
      toast.error((e as Error).message);
    }
  }

  async function stopScan() {
    if (!test) return;
    await specialTestsApi.stop(test.id);
    await loadStatus();
  }

  async function exportExcel() {
    if (!test) return;
    try {
      await downloadApi(specialExportPath(test.id), `special-test-${test.id}-results.xlsx`);
    } catch (e) {
      toast.error((e as Error).message);
    }
  }

  async function exportEvidence() {
    if (!test) return;
    try {
      await downloadApi(specialEvidencePath(test.id), `special-test-${test.id}-evidence.zip`);
    } catch (e) {
      toast.error((e as Error).message);
    }
  }

  const totalAssets = "pending" in assetCounts || Object.keys(assetCounts).length ? Object.values(assetCounts).reduce((a, b) => a + b, 0) : test?.asset_total ?? 0;
  const testedAssets = Object.entries(assetCounts).filter(([k]) => k !== "pending" && k !== "running").reduce((a, [, v]) => a + v, 0);
  const hitAssets = assetCounts["hit"] ?? 0;

  if (!id) {
    return <div className="p-6 text-muted-foreground">缺少专项 id。<Link className="underline" href="/special-tests">返回列表</Link></div>;
  }
  if (error && !test) {
    return <div className="p-6 text-destructive">加载失败：{error} <Link className="underline" href="/special-tests">返回列表</Link></div>;
  }
  if (!test) {
    return <div className="p-6 text-muted-foreground">加载中…</div>;
  }

  return (
    <div className="mx-auto w-full max-w-7xl space-y-4 px-4 py-5 lg:px-6">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <Link href="/special-tests" className="mb-2 inline-flex items-center gap-1 text-muted-foreground text-xs hover:underline">
            <ArrowLeftIcon className="size-3.5" /> 专项列表
          </Link>
          <h1 className="flex items-center gap-2 font-semibold text-xl">
            {test.name}
            <Badge variant="outline" className="text-[10px]">{STATUS_LABEL[test.status] ?? test.status}</Badge>
            {test.vuln_name && <Badge variant="secondary" className="text-[10px]">{test.vuln_name}</Badge>}
          </h1>
          <p className="mt-0.5 text-muted-foreground text-xs">
            POC：{test.poc_kind} · 资产 {totalAssets} · 已测 {testedAssets} · 命中 {hitAssets}
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button size="sm" variant="outline" onClick={() => { void loadOverview(); void loadStatus(); }}>
            <RefreshCwIcon className="size-3.5" /> 刷新
          </Button>
          {running ? (
            <Button size="sm" variant="destructive" onClick={() => void stopScan()}>
              <SquareIcon className="size-3.5" /> 停止检测
            </Button>
          ) : (
            <Button size="sm" onClick={() => void startScan()}>
              <PlayIcon className="size-3.5" /> 开始检测
            </Button>
          )}
        </div>
      </div>

      {error && <Card className="border-destructive/40"><CardContent className="py-2 text-destructive text-sm">{error}</CardContent></Card>}

      <Tabs defaultValue="overview">
        <TabsList>
          <TabsTrigger value="overview">概览</TabsTrigger>
          <TabsTrigger value="assets">资产表 ({totalAssets})</TabsTrigger>
          <TabsTrigger value="collect">资产收集</TabsTrigger>
          <TabsTrigger value="poc">POC</TabsTrigger>
          <TabsTrigger value="results">结果 ({hitAssets})</TabsTrigger>
        </TabsList>

        {/* 概览 */}
        <TabsContent value="overview" className="space-y-3 pt-3">
          <div className="grid grid-cols-2 gap-2 md:grid-cols-5">
            <Stat label="资产总数" value={totalAssets} />
            <Stat label="已测" value={testedAssets} />
            <Stat label="命中" value={hitAssets} tone="text-red-600 dark:text-red-400" />
            <Stat label="未命中" value={assetCounts["clean"] ?? 0} />
            <Stat label="不可达/出错" value={(assetCounts["unreachable"] ?? 0) + (assetCounts["error"] ?? 0)} />
          </div>
          <Card>
            <CardHeader className="py-3">
              <CardTitle className="flex flex-wrap items-center justify-between gap-2 text-sm">
                <span>检测进度</span>
                <span className="flex items-center gap-2">
                  <Select value={runMode} onValueChange={setRunMode}>
                    <SelectTrigger className="h-7 w-[130px] text-xs"><SelectValue /></SelectTrigger>
                    <SelectContent>
                      <SelectItem value="pending">只跑未测</SelectItem>
                      <SelectItem value="retry_failed">重跑失败</SelectItem>
                      <SelectItem value="all">全量重跑</SelectItem>
                    </SelectContent>
                  </Select>
                  <Select
                    value={String(test.model_profile_id)}
                    onValueChange={(v) => {
                      const pid = Number(v);
                      void specialTestsApi.setModel(test.id, pid).then(() => { setTest({ ...test, model_profile_id: pid }); toast.success("验证模型已保存"); });
                    }}
                  >
                    <SelectTrigger className="h-7 w-[190px] text-xs"><SelectValue placeholder="验证模型" /></SelectTrigger>
                    <SelectContent>
                      <SelectItem value="0">自动（按可用性轮换）</SelectItem>
                      {models.map((m) => <SelectItem key={m.id} value={String(m.id)}>{m.name} · {m.model}</SelectItem>)}
                    </SelectContent>
                  </Select>
                </span>
              </CardTitle>
            </CardHeader>
            <CardContent className="space-y-2 pt-0">
              <div className="flex items-center justify-between text-xs">
                <span className="truncate">{scan?.last_line || (scan?.state === "running" ? "检测中…" : "尚未开始")}</span>
                <span className="ml-2 shrink-0 font-mono tabular-nums">{scan?.done ?? 0}/{scan?.total ?? totalAssets}</span>
              </div>
              <div className="h-1.5 overflow-hidden rounded-full bg-muted">
                <div className="h-full rounded-full bg-emerald-500 transition-all" style={{ width: `${pct(scan?.done ?? 0, scan?.total ?? totalAssets)}%` }} />
              </div>
              <div className="grid grid-cols-4 gap-2 text-xs text-muted-foreground">
                <span>命中 {scan?.hit ?? 0}</span>
                <span>未命中 {scan?.clean ?? 0}</span>
                <span>不可达 {scan?.unreachable ?? 0}</span>
                <span>出错 {scan?.errors ?? 0}</span>
              </div>
              {scan?.logs?.length ? (
                <pre className="max-h-64 overflow-auto rounded bg-muted/50 p-2 text-[11px] leading-relaxed">{scan.logs.slice(-120).join("\n")}</pre>
              ) : null}
            </CardContent>
          </Card>
          <Card>
            <CardHeader className="py-3"><CardTitle className="text-sm">运行历史</CardTitle></CardHeader>
            <CardContent className="pt-0">
              {runs.length === 0 ? <div className="py-4 text-center text-muted-foreground text-xs">暂无运行记录</div> : (
                <table className="w-full text-xs">
                  <thead><tr className="text-muted-foreground"><th className="text-left">#</th><th className="text-left">类型</th><th className="text-left">状态</th><th className="text-right">总数</th><th className="text-right">完成</th><th className="text-right">命中</th><th className="text-left">开始</th></tr></thead>
                  <tbody>
                    {runs.map((r) => (
                      <tr key={r.id} className="border-t">
                        <td className="py-1 font-mono">{r.id}</td>
                        <td>{r.kind}</td>
                        <td>{STATUS_LABEL[r.status] ?? r.status}</td>
                        <td className="text-right tabular-nums">{r.total}</td>
                        <td className="text-right tabular-nums">{r.done}</td>
                        <td className="text-right tabular-nums">{r.hit}</td>
                        <td>{fmtTime(r.started_at)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
            </CardContent>
          </Card>
        </TabsContent>

        {/* 资产表 */}
        <TabsContent value="assets" className="space-y-3 pt-3">
          <Card>
            <CardHeader className="py-3"><CardTitle className="text-sm">导入资产（粘贴 URL / 域名清单，一行一个）</CardTitle></CardHeader>
            <CardContent className="space-y-2 pt-0">
              <Textarea value={importText} onChange={(e) => setImportText(e.target.value)} rows={3} className="font-mono text-xs" placeholder={"https://a.example.com\nexample.com\nb.example.com:8080"} />
              <div className="flex items-center gap-2">
                <Button size="sm" onClick={() => void importAssets()} disabled={!importText.trim()}>
                  <UploadIcon className="size-3.5" /> 导入
                </Button>
                <span className="text-muted-foreground text-xs">域名按 host 级去重；上传的资源不再触发收集。</span>
              </div>
            </CardContent>
          </Card>
          <div className="flex flex-wrap items-center gap-2">
            <Select value={assetStatus} onValueChange={(v) => { setAssetStatus(v); setPage(0); }}>
              <SelectTrigger className="h-8 w-[130px] text-xs"><SelectValue /></SelectTrigger>
              <SelectContent>
                {["all", "pending", "hit", "clean", "unreachable", "error", "running"].map((s) => <SelectItem key={s} value={s}>{STATUS_LABEL[s] ?? s}</SelectItem>)}
              </SelectContent>
            </Select>
            <Button size="sm" variant="outline" onClick={() => void deleteSelectedAssets()} disabled={!selected.length}>删除所选 ({selected.length})</Button>
            <span className="ml-auto text-muted-foreground text-xs">共 {assetTotal} 条</span>
          </div>
          <Card><CardContent className="p-0">
            <table className="w-full text-xs">
              <thead><tr className="border-b text-muted-foreground">
                <th className="w-8 p-2"><Checkbox checked={assets.length > 0 && selected.length === assets.length} onCheckedChange={(v) => setSelected(v ? assets.map((a) => a.id) : [])} /></th>
                <th className="p-2 text-left">Host</th><th className="p-2 text-left">端口</th><th className="p-2 text-left">根域</th><th className="p-2 text-left">来源</th><th className="p-2 text-left">状态</th><th className="p-2 text-right">尝试</th>
              </tr></thead>
              <tbody>
                {assets.map((a) => (
                  <tr key={a.id} className="border-b hover:bg-muted/30">
                    <td className="p-2"><Checkbox checked={selected.includes(a.id)} onCheckedChange={(v) => setSelected(v ? [...selected, a.id] : selected.filter((x) => x !== a.id))} /></td>
                    <td className="p-2 font-mono">{a.host || a.asset_key}</td>
                    <td className="p-2 font-mono">{a.port || "—"}</td>
                    <td className="p-2">{a.root_domain || "—"}</td>
                    <td className="p-2">{a.source || "—"}</td>
                    <td className="p-2">{STATUS_LABEL[a.status] ?? a.status}</td>
                    <td className="p-2 text-right tabular-nums">{a.attempts}</td>
                  </tr>
                ))}
                {!assets.length && <tr><td colSpan={7} className="p-6 text-center text-muted-foreground">暂无资产</td></tr>}
              </tbody>
            </table>
          </CardContent></Card>
          <div className="flex items-center justify-end gap-2">
            <Button size="sm" variant="outline" disabled={page === 0} onClick={() => setPage((p) => Math.max(0, p - 1))}>上一页</Button>
            <span className="text-xs text-muted-foreground">{page + 1} / {Math.max(1, Math.ceil(assetTotal / pageSize))}</span>
            <Button size="sm" variant="outline" disabled={(page + 1) * pageSize >= assetTotal} onClick={() => setPage((p) => p + 1)}>下一页</Button>
          </div>
        </TabsContent>

        {/* 收集 */}
        <TabsContent value="collect" className="space-y-3 pt-3">
          <Card>
            <CardHeader className="py-3"><CardTitle className="text-sm">收集配置（复用资产订阅插件）</CardTitle></CardHeader>
            <CardContent className="space-y-2 pt-0">
              <label className="block space-y-1 text-xs">
                <span className="text-muted-foreground">根域语法</span>
                <Textarea value={scopeSyntax} onChange={(e) => setScopeSyntax(e.target.value)} rows={3} className="font-mono" />
              </label>
              <div className="space-y-2">
                <div className="flex items-center justify-between">
                  <span className="font-medium text-xs">数据源（可多个，每个源各自查询模板）</span>
                  <Button size="sm" variant="outline" onClick={addCollector}>
                    <PlusIcon className="size-3.5" /> 添加数据源
                  </Button>
                </div>
                {!collectors.length && <div className="text-muted-foreground text-xs">暂无数据源</div>}
                {collectors.map((c, idx) => (
                  <div key={idx} className="space-y-2 rounded border p-2">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-[11px] text-muted-foreground">#{idx + 1}</span>
                      <Input
                        value={c.plugin}
                        onChange={(e) => updateCollector(idx, { plugin: e.target.value })}
                        placeholder="fofa / hunter / quake / custom"
                        className="h-8 w-[200px] font-mono text-xs"
                      />
                      <Input
                        value={c.query_template}
                        onChange={(e) => updateCollector(idx, { query_template: e.target.value })}
                        placeholder={'domain="{{root_domain}}"'}
                        className="h-8 min-w-[220px] flex-1 font-mono text-xs"
                      />
                      <span className="flex items-center gap-1 text-[11px] text-muted-foreground">
                        <Switch checked={c.enabled} onCheckedChange={(v) => updateCollector(idx, { enabled: v })} /> 启用
                      </span>
                      <Button size="icon" variant="ghost" className="size-7 text-destructive" onClick={() => removeCollector(idx)} aria-label="移除数据源">
                        <Trash2Icon className="size-3.5" />
                      </Button>
                    </div>
                    <Textarea
                      value={c.config}
                      onChange={(e) => updateCollector(idx, { config: e.target.value })}
                      rows={4}
                      className="font-mono text-xs"
                      placeholder={'{"api_key":"","base_url":"https://fofa.info","size":100,"pages":1}'}
                    />
                    <div className="text-[10px] text-muted-foreground">配置只填凭据/分页等，不要填 query；查询模板会按根域渲染后注入。</div>
                  </div>
                ))}
              </div>
              <div className="flex items-center gap-2">
                <Button size="sm" variant="outline" onClick={() => void saveCollector()}>保存配置</Button>
                {collecting ? (
                  <Button size="sm" variant="destructive" onClick={() => void stopCollect()}><SquareIcon className="size-3.5" /> 停止收集</Button>
                ) : (
                  <Button size="sm" onClick={() => void startCollect()}><PlayIcon className="size-3.5" /> 开始收集</Button>
                )}
                <span className="text-xs text-muted-foreground">
                  {collect ? `${STATUS_LABEL[collect.state] ?? collect.state} · 根域 ${collect.roots_done}/${collect.roots_total} · 新增 ${collect.new} · 重复 ${collect.duplicate} · 排除 ${collect.excluded} · 失败 ${collect.failed}` : "尚未收集"}
                </span>
              </div>
              {collect?.logs?.length ? (
                <pre className="max-h-56 overflow-auto rounded bg-muted/50 p-2 text-[11px]">{collect.logs.slice(-100).join("\n")}</pre>
              ) : null}
            </CardContent>
          </Card>
          <Card>
            <CardHeader className="py-3">
              <CardTitle className="flex flex-wrap items-center gap-2 text-sm">
                <span>收集候选</span>
                <Badge variant="secondary" className="text-[10px]">新增 {candidateCounts["new"] ?? 0}</Badge>
                <Badge variant="secondary" className="text-[10px]">重复 {candidateCounts["duplicate"] ?? 0}</Badge>
                <Badge variant="secondary" className="text-[10px]">排除 {candidateCounts["excluded"] ?? 0}</Badge>
                <span className="ml-auto flex items-center gap-2">
                  <Select value={candState} onValueChange={setCandState}>
                    <SelectTrigger className="h-7 w-[110px] text-xs"><SelectValue /></SelectTrigger>
                    <SelectContent>
                      {["all", "new", "duplicate", "excluded", "invalid"].map((s) => <SelectItem key={s} value={s}>{STATUS_LABEL[s] ?? s}</SelectItem>)}
                    </SelectContent>
                  </Select>
                  <Button size="sm" onClick={() => void confirmCandidates()} disabled={!candidateCounts["new"]}>
                    确认入库 ({candidateCounts["new"] ?? 0})
                  </Button>
                </span>
              </CardTitle>
            </CardHeader>
            <CardContent className="p-0">
              <table className="w-full text-xs">
                <thead><tr className="border-b text-muted-foreground"><th className="p-2 text-left">Host</th><th className="p-2 text-left">端口</th><th className="p-2 text-left">根域</th><th className="p-2 text-left">来源</th><th className="p-2 text-left">状态</th></tr></thead>
                <tbody>
                  {candidates.map((c) => (
                    <tr key={c.id} className="border-b">
                      <td className="p-2 font-mono">{c.host}</td><td className="p-2 font-mono">{c.port || "—"}</td>
                      <td className="p-2">{c.root_domain}</td><td className="p-2">{c.source}</td>
                      <td className="p-2">{STATUS_LABEL[c.state] ?? c.state}</td>
                    </tr>
                  ))}
                  {!candidates.length && <tr><td colSpan={5} className="p-6 text-center text-muted-foreground">暂无候选（先开始收集）</td></tr>}
                </tbody>
              </table>
            </CardContent>
          </Card>
        </TabsContent>

        {/* POC */}
        <TabsContent value="poc" className="space-y-3 pt-3">
          <Card>
            <CardHeader className="py-3"><CardTitle className="text-sm">POC 配置</CardTitle></CardHeader>
            <CardContent className="space-y-2 pt-0">
              <label className="block space-y-1 text-xs">
                <span className="text-muted-foreground">类型</span>
                <Select value={pocKind} onValueChange={setPocKind}>
                  <SelectTrigger className="h-8 w-[200px] text-xs"><SelectValue /></SelectTrigger>
                  <SelectContent>
                    <SelectItem value="python">Python 脚本</SelectItem>
                    <SelectItem value="http_template">HTTP 模板</SelectItem>
                  </SelectContent>
                </Select>
              </label>
              {pocKind === "python" ? (
                <>
                  <div className="flex items-center gap-2">
                    <input ref={fileRef} type="file" accept=".py" className="hidden" onChange={(e) => void uploadPocFile(e.target.files?.[0])} />
                    <Button size="sm" variant="outline" onClick={() => fileRef.current?.click()}><UploadIcon className="size-3.5" /> 上传 .py</Button>
                    <span className="text-muted-foreground text-xs">{pocName || "未上传"}</span>
                  </div>
                  <Textarea value={pocScript} onChange={(e) => setPocScript(e.target.value)} rows={12} className="font-mono text-xs" placeholder={"# 推荐契约：\n# argv[1] = https://host[:port]；stdout 输出一行 JSON\n# {\"hit\": true, \"evidence\": \"...\", \"title\": \"...\"}"} />
                </>
              ) : (
                <Textarea value={pocConfig} onChange={(e) => setPocConfig(e.target.value)} rows={12} className="font-mono text-xs" />
              )}
              {pocKind === "python" && (
                <label className="block space-y-1 text-xs">
                  <span className="text-muted-foreground">适配配置 JSON（input_mode / arg_template / output_mode / json_hit_path …）</span>
                  <Textarea value={pocConfig} onChange={(e) => setPocConfig(e.target.value)} rows={5} className="font-mono text-xs" />
                </label>
              )}
              <div className="flex items-center gap-2">
                <Button size="sm" onClick={() => void savePoc()}>保存 POC</Button>
              </div>
            </CardContent>
          </Card>
          <Card>
            <CardHeader className="py-3"><CardTitle className="text-sm">单条试跑</CardTitle></CardHeader>
            <CardContent className="space-y-2 pt-0">
              <div className="flex items-center gap-2">
                <Input value={testTarget} onChange={(e) => setTestTarget(e.target.value)} placeholder="https://example.com 或 example.com" className="max-w-md" />
                <Button size="sm" onClick={() => void runPocTest()} disabled={!testTarget.trim()}>执行</Button>
              </div>
              {testResult && <pre className="max-h-80 overflow-auto rounded bg-muted/50 p-2 text-[11px]">{testResult}</pre>}
            </CardContent>
          </Card>
        </TabsContent>

        {/* 结果 */}
        <TabsContent value="results" className="space-y-3 pt-3">
          <div className="flex flex-wrap items-center gap-2">
            <Select value={resultStatus} onValueChange={setResultStatus}>
              <SelectTrigger className="h-8 w-[130px] text-xs"><SelectValue /></SelectTrigger>
              <SelectContent>
                {["all", "hit", "clean", "unreachable", "error"].map((s) => <SelectItem key={s} value={s}>{STATUS_LABEL[s] ?? s}</SelectItem>)}
              </SelectContent>
            </Select>
            <Button size="sm" variant="outline" onClick={() => void exportExcel()}><DownloadIcon className="size-3.5" /> 导出 Excel</Button>
            <Button size="sm" variant="outline" onClick={() => void exportEvidence()}><FileArchiveIcon className="size-3.5" /> 下载证据包</Button>
            <span className="ml-auto text-muted-foreground text-xs">共 {resultTotal} 条</span>
          </div>
          <Card><CardContent className="p-0">
            <table className="w-full text-xs">
              <thead><tr className="border-b text-muted-foreground">
                <th className="p-2 text-left">Host</th><th className="p-2 text-left">URL</th><th className="p-2 text-left">状态</th><th className="p-2 text-left">判定</th><th className="p-2 text-left">依据</th><th className="p-2 text-left">时间</th>
              </tr></thead>
              <tbody>
                {results.map((a) => (
                  <tr key={a.id} className="border-b align-top">
                    <td className="p-2 font-mono">{a.host}</td>
                    <td className="max-w-[18rem] truncate p-2 font-mono" title={a.url}>{a.url || "—"}</td>
                    <td className="p-2">{STATUS_LABEL[a.status] ?? a.status}</td>
                    <td className="p-2">{String(a.llm_verdict?.verdict ?? "")}</td>
                    <td className="max-w-[24rem] p-2 text-muted-foreground" title={String(a.llm_verdict?.reason ?? a.tool_probe?.evidence ?? "")}>
                      {String(a.llm_verdict?.reason ?? a.tool_probe?.evidence ?? a.tool_probe?.error ?? "")}
                    </td>
                    <td className="p-2">{fmtTime(a.tested_at)}</td>
                  </tr>
                ))}
                {!results.length && <tr><td colSpan={6} className="p-6 text-center text-muted-foreground">暂无结果</td></tr>}
              </tbody>
            </table>
          </CardContent></Card>
        </TabsContent>
      </Tabs>
    </div>
  );
}
