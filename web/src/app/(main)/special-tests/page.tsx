"use client";

import type * as React from "react";
import { useCallback, useEffect, useMemo, useState } from "react";

import { useRouter } from "next/navigation";

import {
  Bug,
  Loader2,
  Pencil,
  Plus,
  RefreshCw,
  ScanSearch,
  Trash2,
} from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import {
  type Plugin,
  type SpecialTest,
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
};

const STATUS_TONE: Record<string, string> = {
  draft: "bg-muted text-muted-foreground border-border",
  ready: "bg-sky-500/15 text-sky-600 border-sky-500/40",
  collecting: "bg-amber-500/15 text-amber-600 border-amber-500/40",
  running: "bg-emerald-500/15 text-emerald-600 border-emerald-500/40",
  finished: "bg-emerald-500/15 text-emerald-600 border-emerald-500/40",
  stopped: "bg-amber-500/15 text-amber-600 border-amber-500/40",
  error: "bg-red-500/15 text-red-600 border-red-500/40",
};

type CollectorForm = {
  plugin: string;
  config: Record<string, unknown>;
  query_template: string;
  enabled: boolean;
};

type FormState = {
  name: string;
  vuln_name: string;
  severity: string;
  description: string;
  scope_syntax: string;
  collectors: CollectorForm[];
  poc_kind: string;
  llm_judge: boolean;
  concurrency: number;
  rate_limit: number;
  timeout_ms: number;
  max_retries: number;
};

// 各数据源默认查询模板：按根域渲染。用户可改。
const DEFAULT_TEMPLATES: Record<string, string> = {
  fofa: 'domain="{{root_domain}}"',
  hunter: 'domain="{{root_domain}}"',
  quake: 'domain: "{{root_domain}}"',
  zoomeye: 'hostname:"{{root_domain}}"',
  shodan: "hostname:{{root_domain}}",
  censys: "{{root_domain}}",
  netlas: "domain:{{root_domain}}",
  zerozone: "{{root_domain}}",
  cmdb: "{{root_domain}}",
  custom: "{{root_domain}}",
};

function defaultTemplate(plugin: string) {
  return DEFAULT_TEMPLATES[plugin] ?? "{{root_domain}}";
}

function blankCollector(plugin?: Plugin): CollectorForm {
  return {
    plugin: plugin?.key ?? "",
    config: { ...(plugin?.default_config ?? {}) },
    query_template: plugin ? defaultTemplate(plugin.key) : 'domain="{{root_domain}}"',
    enabled: true,
  };
}

const EMPTY_FORM: FormState = {
  name: "",
  vuln_name: "",
  severity: "high",
  description: "",
  scope_syntax: "",
  collectors: [],
  poc_kind: "python",
  llm_judge: true,
  concurrency: 8,
  rate_limit: 20,
  timeout_ms: 30000,
  max_retries: 1,
};

function formFromTest(t: SpecialTest): FormState {
  const legacy = t.collector_plugin
    ? [{ plugin: t.collector_plugin, config: { ...(t.collector_config ?? {}) }, query_template: t.collector_query_template ?? defaultTemplate(t.collector_plugin), enabled: true }]
    : [];
  const collectors = (t.collectors?.length ? t.collectors : legacy).map((c) => ({
    plugin: c.plugin,
    config: { ...(c.config ?? {}) },
    query_template: c.query_template || defaultTemplate(c.plugin),
    enabled: c.enabled !== false,
  }));
  return {
    name: t.name,
    vuln_name: t.vuln_name ?? "",
    severity: t.severity || "high",
    description: t.description ?? "",
    scope_syntax: t.scope_syntax ?? "",
    collectors,
    poc_kind: t.poc_kind || "python",
    llm_judge: t.llm_judge !== false,
    concurrency: t.concurrency || 8,
    rate_limit: t.rate_limit ?? 20,
    timeout_ms: t.timeout_ms || 30000,
    max_retries: t.max_retries ?? 1,
  };
}

function pct(done: number, total: number) {
  if (total <= 0) return 0;
  return Math.min(100, Math.max(0, Math.round((done / total) * 100)));
}

function ConfigField({
  field,
  value,
  onChange,
}: {
  field: NonNullable<Plugin["config_fields"]>[number];
  value: unknown;
  onChange: (v: unknown) => void;
}) {
  const common = {
    value: value == null ? "" : typeof value === "string" ? value : JSON.stringify(value),
    placeholder: field.placeholder ?? "",
    onChange: (e: React.ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) => onChange(e.target.value),
    "aria-label": field.label,
  };
  if (field.type === "textarea" || field.type === "json") {
    return <Textarea {...common} rows={field.type === "json" ? 4 : 3} className="font-mono text-xs" />;
  }
  if (field.type === "password") return <Input {...common} type="password" autoComplete="new-password" />;
  if (field.type === "number") return <Input {...common} type="number" />;
  return <Input {...common} />;
}

export default function SpecialTestsPage() {
  const router = useRouter();
  const [items, setItems] = useState<SpecialTest[]>([]);
  const [total, setTotal] = useState(0);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [plugins, setPlugins] = useState<Plugin[]>([]);

  const [open, setOpen] = useState(false);
  const [editing, setEditing] = useState<SpecialTest | null>(null);
  const [form, setForm] = useState<FormState>(EMPTY_FORM);
  const [saving, setSaving] = useState(false);

  const load = useCallback(async () => {
    try {
      const r = await specialTestsApi.list({ limit: 200, offset: 0 });
      setItems(r.items);
      setTotal(r.total);
      setError("");
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
    const t = setInterval(() => void load(), 8000);
    return () => clearInterval(t);
  }, [load]);

  useEffect(() => {
    specialTestsApi.plugins().then(setPlugins).catch(() => setPlugins([]));
  }, []);

  const pluginOf = useMemo(
    () => (key: string) => plugins.find((p) => p.key === key),
    [plugins],
  );

  function openCreate() {
    setEditing(null);
    setForm({ ...EMPTY_FORM, collectors: plugins.length ? [blankCollector(plugins[0])] : [] });
    setOpen(true);
  }

  function openEdit(t: SpecialTest) {
    setEditing(t);
    setForm(formFromTest(t));
    setOpen(true);
  }

  function updateCollector(index: number, patch: Partial<CollectorForm>) {
    setForm((f) => ({
      ...f,
      collectors: f.collectors.map((c, i) => (i === index ? { ...c, ...patch } : c)),
    }));
  }

  function choosePlugin(index: number, key: string) {
    const p = pluginOf(key);
    updateCollector(index, {
      plugin: key,
      config: { ...(p?.default_config ?? {}) },
      query_template: defaultTemplate(key),
    });
  }

  function addCollector() {
    setForm((f) => ({
      ...f,
      collectors: [...f.collectors, blankCollector(plugins.find((p) => !f.collectors.some((c) => c.plugin === p.key)) ?? plugins[0])],
    }));
  }

  function removeCollector(index: number) {
    setForm((f) => ({ ...f, collectors: f.collectors.filter((_, i) => i !== index) }));
  }

  async function save() {
    if (!form.name.trim()) {
      toast.error("请填写专项名称");
      return;
    }
    setSaving(true);
    try {
      const payload: Partial<SpecialTest> = { ...form };
      if (editing) await specialTestsApi.update(editing.id, payload);
      else await specialTestsApi.create(payload);
      toast.success("已保存");
      setOpen(false);
      await load();
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setSaving(false);
    }
  }

  async function remove(t: SpecialTest) {
    if (!window.confirm(`确认删除专项「${t.name}」？其资产表、结果与证据文件都会清理。`)) return;
    try {
      await specialTestsApi.remove(t.id);
      toast.success("已删除");
      await load();
    } catch (e) {
      toast.error((e as Error).message);
    }
  }

  return (
    <div className="mx-auto w-full max-w-7xl space-y-5 px-4 py-5 lg:px-6">
      <div className="flex items-start justify-between gap-3">
        <div>
          <h1 className="flex items-center gap-2 font-semibold text-xl">
            <ScanSearch className="size-5 text-muted-foreground" />
            专项测试
          </h1>
          <p className="mt-1 text-muted-foreground text-xs">
            以单个漏洞（POC）为维度的任务空间：根域收集 / 清单导入 → 资产表 → 批量 POC 复测。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button size="sm" variant="outline" onClick={() => void load()} disabled={loading}>
            <RefreshCw className={`size-3.5 ${loading ? "animate-spin" : ""}`} />
            刷新
          </Button>
          <Button size="sm" onClick={openCreate}>
            <Plus className="size-4" />
            新建专项
          </Button>
        </div>
      </div>

      {error && (
        <Card className="border-destructive/40">
          <CardContent className="py-3 text-destructive text-sm">加载失败：{error}</CardContent>
        </Card>
      )}

      {loading && !items.length ? (
        <Card>
          <CardContent className="py-10 text-center text-muted-foreground text-sm">加载中…</CardContent>
        </Card>
      ) : !items.length ? (
        <Card>
          <CardContent className="py-12 text-center text-muted-foreground text-sm">
            还没有专项测试。点击「新建专项」开始，例如 NemesIIS 排查。
          </CardContent>
        </Card>
      ) : (
        <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
          {items.map((t) => (
            <Card key={t.id} className="relative overflow-hidden transition-colors hover:border-primary/40">
              <CardHeader className="pb-2">
                <div className="flex items-start justify-between gap-2">
                  <div className="min-w-0">
                    <CardTitle className="flex items-center gap-2 truncate text-base">
                      <Bug className="size-4 shrink-0 text-muted-foreground" />
                      {t.name}
                    </CardTitle>
                    <div className="mt-1 flex flex-wrap items-center gap-1.5">
                      {t.vuln_name && <Badge variant="secondary" className="text-[10px]">{t.vuln_name}</Badge>}
                      <Badge variant="outline" className={`text-[10px] ${STATUS_TONE[t.status] ?? ""}`}>
                        {STATUS_LABEL[t.status] ?? t.status}
                      </Badge>
                      <Badge variant="outline" className="text-[10px]">{t.severity || "—"}</Badge>
                      {(t.collectors?.length ? t.collectors.filter((c) => c.enabled !== false) : t.collector_plugin ? [{ plugin: t.collector_plugin }] : []).slice(0, 3).map((c) => (
                        <Badge key={c.plugin} variant="outline" className="text-[10px]">{c.plugin}</Badge>
                      ))}
                      {(t.collectors?.length ?? 0) > 3 && <Badge variant="outline" className="text-[10px]">+{(t.collectors?.length ?? 0) - 3}</Badge>}
                    </div>
                  </div>
                  <Button size="sm" variant="outline" onClick={() => router.push(`/special-tests/detail?id=${t.id}`)}>
                    进入
                  </Button>
                </div>
              </CardHeader>
              <CardContent className="space-y-3 pt-0">
                <div className="space-y-1">
                  <div className="flex items-baseline justify-between text-xs">
                    <span className="text-muted-foreground">已测 / 资产</span>
                    <span className="font-mono tabular-nums">
                      {t.asset_tested}/{t.asset_total}
                      <span className="ml-1 text-muted-foreground">({pct(t.asset_tested, t.asset_total)}%)</span>
                    </span>
                  </div>
                  <div className="h-1.5 overflow-hidden rounded-full bg-muted">
                    <div className="h-full rounded-full bg-emerald-500" style={{ width: `${pct(t.asset_tested, t.asset_total)}%` }} />
                  </div>
                </div>
                <div className="grid grid-cols-3 gap-2 text-xs">
                  <div>
                    <span className="text-muted-foreground">资产</span>
                    <div className="font-semibold tabular-nums">{t.asset_total}</div>
                  </div>
                  <div>
                    <span className="text-muted-foreground">命中</span>
                    <div className="font-semibold text-red-600 tabular-nums dark:text-red-400">{t.asset_hit}</div>
                  </div>
                  <div>
                    <span className="text-muted-foreground">POC</span>
                    <div className="font-semibold">{t.poc_kind}</div>
                  </div>
                </div>
                <div className="flex items-center justify-between">
                  <span className="truncate text-[11px] text-muted-foreground" title={t.scope_syntax}>
                    {t.scope_syntax?.split("\n")[0] || "未配置根域"}
                  </span>
                  <div className="flex shrink-0 items-center gap-1">
                    <Button size="icon" variant="ghost" className="size-7" onClick={() => openEdit(t)} aria-label="编辑">
                      <Pencil className="size-3.5" />
                    </Button>
                    <Button size="icon" variant="ghost" className="size-7 text-destructive" onClick={() => void remove(t)} aria-label="删除">
                      <Trash2 className="size-3.5" />
                    </Button>
                  </div>
                </div>
              </CardContent>
            </Card>
          ))}
        </div>
      )}
      <div className="text-right text-muted-foreground text-xs">共 {total} 个专项</div>

      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-3xl">
          <DialogHeader>
            <DialogTitle>{editing ? "编辑专项" : "新建专项"}</DialogTitle>
            <DialogDescription>专项是独立任务空间，资产与结果不会写入研究空间。</DialogDescription>
          </DialogHeader>
          <div className="space-y-4">
            <div className="grid gap-3 sm:grid-cols-2">
              <label className="space-y-1 text-xs">
                <span className="text-muted-foreground">专项名称 *</span>
                <Input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} placeholder="NemesIIS 排查" />
              </label>
              <label className="space-y-1 text-xs">
                <span className="text-muted-foreground">漏洞名</span>
                <Input value={form.vuln_name} onChange={(e) => setForm({ ...form, vuln_name: e.target.value })} placeholder="NemesIIS" />
              </label>
              <label className="space-y-1 text-xs">
                <span className="text-muted-foreground">危害等级</span>
                <Select value={form.severity} onValueChange={(v) => setForm({ ...form, severity: v })}>
                  <SelectTrigger><SelectValue /></SelectTrigger>
                  <SelectContent>
                    {["critical", "high", "medium", "low", "info"].map((s) => (
                      <SelectItem key={s} value={s}>{s}</SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </label>
              <label className="space-y-1 text-xs">
                <span className="text-muted-foreground">POC 类型</span>
                <Select value={form.poc_kind} onValueChange={(v) => setForm({ ...form, poc_kind: v })}>
                  <SelectTrigger><SelectValue /></SelectTrigger>
                  <SelectContent>
                    <SelectItem value="python">Python 脚本</SelectItem>
                    <SelectItem value="http_template">HTTP 模板</SelectItem>
                  </SelectContent>
                </Select>
              </label>
            </div>
            <label className="block space-y-1 text-xs">
              <span className="text-muted-foreground">说明</span>
              <Textarea value={form.description} onChange={(e) => setForm({ ...form, description: e.target.value })} rows={2} placeholder="漏洞描述 / 验证思路 / POC 来源" />
            </label>
            <label className="block space-y-1 text-xs">
              <span className="text-muted-foreground">根域语法（逗号或换行；`!` 排除；支持 `*.example.com`）</span>
              <Textarea value={form.scope_syntax} onChange={(e) => setForm({ ...form, scope_syntax: e.target.value })} rows={3} className="font-mono" placeholder={"example.com\n*.corp.example.com\n!test.example.com"} />
            </label>

            <div className="rounded-md border p-3">
              <div className="mb-2 flex items-center justify-between gap-2">
                <div className="font-medium text-xs">资产收集数据源（可多选，每个源各自配置查询模板）</div>
                <Button type="button" size="sm" variant="outline" onClick={addCollector}>
                  <Plus className="size-3.5" /> 添加数据源
                </Button>
              </div>
              {!form.collectors.length && (
                <div className="py-2 text-muted-foreground text-xs">
                  还没有数据源。添加 FOFA/Hunter/Quake 等后，收集时会对每个根域逐个源执行并合并去重。
                </div>
              )}
              <div className="space-y-3">
                {form.collectors.map((c, idx) => {
                  const p = pluginOf(c.plugin);
                  return (
                    <div key={idx} className="space-y-2 rounded border p-2">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-[11px] text-muted-foreground">#{idx + 1}</span>
                        <Select value={c.plugin} onValueChange={(v) => choosePlugin(idx, v)}>
                          <SelectTrigger className="h-8 w-[170px] text-xs"><SelectValue placeholder="选择插件" /></SelectTrigger>
                          <SelectContent>
                            {plugins.map((pl) => (
                              <SelectItem key={pl.key} value={pl.key}>{pl.name}</SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                        <Input
                          value={c.query_template}
                          onChange={(e) => updateCollector(idx, { query_template: e.target.value })}
                          placeholder={'domain="{{root_domain}}"'}
                          className="h-8 min-w-[220px] flex-1 font-mono text-xs"
                        />
                        <span className="flex items-center gap-1 text-[11px] text-muted-foreground">
                          <Switch checked={c.enabled} onCheckedChange={(v) => updateCollector(idx, { enabled: v })} /> 启用
                        </span>
                        <Button type="button" size="icon" variant="ghost" className="size-7 text-destructive" onClick={() => removeCollector(idx)} aria-label="移除数据源">
                          <Trash2 className="size-3.5" />
                        </Button>
                      </div>
                      <div className="text-[10px] text-muted-foreground">查询模板按根域逐个渲染并替代插件自带 Query；下方只填凭据/分页等字段。</div>
                      {p?.config_fields?.length ? (
                        <div className="grid gap-2 sm:grid-cols-2">
                          {p.config_fields.filter((f) => f.key.toLowerCase() !== "query").map((f) => (
                            <label key={f.key} className="space-y-1 text-xs">
                              <span className="text-muted-foreground">{f.label}{f.required ? " *" : ""}</span>
                              <ConfigField
                                field={f}
                                value={c.config[f.key]}
                                onChange={(v) => updateCollector(idx, { config: { ...c.config, [f.key]: v } })}
                              />
                              {f.help && <span className="block text-[10px] text-muted-foreground">{f.help}</span>}
                            </label>
                          ))}
                        </div>
                      ) : null}
                    </div>
                  );
                })}
              </div>
            </div>

            <div className="grid gap-3 sm:grid-cols-4">
              <label className="space-y-1 text-xs">
                <span className="text-muted-foreground">并发</span>
                <Input type="number" value={form.concurrency} onChange={(e) => setForm({ ...form, concurrency: Number(e.target.value) || 1 })} />
              </label>
              <label className="space-y-1 text-xs">
                <span className="text-muted-foreground">每秒请求上限</span>
                <Input type="number" value={form.rate_limit} onChange={(e) => setForm({ ...form, rate_limit: Number(e.target.value) || 0 })} />
              </label>
              <label className="space-y-1 text-xs">
                <span className="text-muted-foreground">单条超时(ms)</span>
                <Input type="number" value={form.timeout_ms} onChange={(e) => setForm({ ...form, timeout_ms: Number(e.target.value) || 30000 })} />
              </label>
              <label className="space-y-1 text-xs">
                <span className="text-muted-foreground">失败重试</span>
                <Input type="number" value={form.max_retries} onChange={(e) => setForm({ ...form, max_retries: Number(e.target.value) || 0 })} />
              </label>
            </div>
            <div className="flex items-center justify-between rounded-md border p-3">
              <div className="text-xs">
                <div className="font-medium">大模型兜底裁决</div>
                <div className="text-muted-foreground">工具判据不确定时才调用模型，省 token。</div>
              </div>
              <Switch checked={form.llm_judge} onCheckedChange={(v) => setForm({ ...form, llm_judge: v })} />
            </div>
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setOpen(false)} disabled={saving}>取消</Button>
            <Button onClick={() => void save()} disabled={saving}>
              {saving && <Loader2 className="size-4 animate-spin" />}
              保存
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}
