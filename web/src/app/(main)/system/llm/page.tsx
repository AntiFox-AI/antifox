"use client";

import * as React from "react";

import {
  GaugeIcon,
  Loader2Icon,
  NetworkIcon,
  PlugZapIcon,
  PlusIcon,
  RotateCcwIcon,
  SaveIcon,
  SparklesIcon,
  StarIcon,
  Trash2Icon,
} from "lucide-react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Separator } from "@/components/ui/separator";
import { Switch } from "@/components/ui/switch";
import { api } from "@/lib/api";
import type { LLMPoolStatus, LLMProfile } from "@/lib/types";
import { cn } from "@/lib/utils";

// 思考强度档位（仅在开关打开时生效）。
const EFFORT_LEVELS: { value: string; labelKey: string }[] = [
  { value: "low", labelKey: "llm.effort.low" },
  { value: "medium", labelKey: "llm.effort.medium" },
  { value: "high", labelKey: "llm.effort.high" },
  { value: "max", labelKey: "llm.effort.max" },
];
// 思考模式三态 ↔ 存库字符串 reasoning_effort：
//   none→""（thinking / reasoning_effort 两个字段都【不发送】，兼容不支持该字段的模型，如 MiniMax）
//   off →"off"（发送 thinking:{type:disabled}，用于默认开启思考、需要显式关闭的模型）
//   on  →强度值（发送 thinking:{enabled} + reasoning_effort）
type ThinkMode = "none" | "off" | "on";
const THINK_MODES: { value: ThinkMode; labelKey: string }[] = [
  { value: "none", labelKey: "llm.thinkMode.none" },
  { value: "off", labelKey: "llm.thinkMode.off" },
  { value: "on", labelKey: "llm.thinkMode.on" },
];
const toStore = (mode: ThinkMode, effort: string) => (mode === "on" ? effort : mode === "off" ? "off" : "");
const modeFromStore = (v?: string): ThinkMode => (!v ? "none" : v === "off" ? "off" : "on");
const effortFromStore = (v?: string) => (v && v !== "off" ? v : "high");

// ---- 自定义请求头 ----
type HeaderRow = { k: string; v: string };

// RFC 7230 token 字符集：与服务端 engine/llm.validateHeaderName 保持一致，
// 前端先挡一道，用户不用等一次往返才知道头名非法。
const HEADER_NAME_RE = /^[!#$%&'*+\-.^_`|~0-9A-Za-z]+$/;

// rowsToHeaders 把编辑行折成 {头名: 头值}。
// 约定：头名和头值都空的行直接忽略（添加按钮留下的空行不算错误）；
// 填了头值却没头名 = 错误（否则用户以为配上了）。
function rowsToHeaders(
  rows: HeaderRow[],
  t: (k: string, o?: Record<string, unknown>) => string,
): { headers: Record<string, string> } | { error: string } {
  const out: Record<string, string> = {};
  const seen = new Set<string>();
  for (const r of rows) {
    const k = r.k.trim();
    if (!k) {
      if (r.v.trim()) return { error: t("llm.headers.errNameRequired") };
      continue;
    }
    if (!HEADER_NAME_RE.test(k)) return { error: t("llm.headers.errNameInvalid", { name: k }) };
    if (/[\r\n\u0000]/.test(r.v)) return { error: t("llm.headers.errValueInvalid", { name: k }) };
    const lower = k.toLowerCase();
    // 头名不区分大小写：X-Foo 和 x-foo 同时存在时绝不悄悄覆盖，直接报错。
    if (seen.has(lower)) return { error: t("llm.headers.errDuplicate", { name: k }) };
    seen.add(lower);
    out[k] = r.v;
  }
  return { headers: out };
}

function headersToRows(h?: Record<string, string>): HeaderRow[] {
  return Object.entries(h ?? {}).map(([k, v]) => ({ k, v }));
}

// headerRowsRecord 是「尽力而为」版本，只供拉取模型清单用：那一趟请求不该因为
// 用户还在编辑中的半行而失败，真正的校验在保存和测试连接时做。
function headerRowsRecord(rows: HeaderRow[]): Record<string, string> {
  const out: Record<string, string> = {};
  for (const r of rows) {
    const k = r.k.trim();
    if (k) out[k] = r.v;
  }
  return out;
}

// HeaderRowsEditor —— 头名/头值成对编辑；校验在保存/测试/取模型时统一做。
function HeaderRowsEditor({ rows, onChange }: { rows: HeaderRow[]; onChange: (rows: HeaderRow[]) => void }) {
  const { t } = useTranslation();
  const update = (i: number, patch: Partial<HeaderRow>) =>
    onChange(rows.map((r, idx) => (idx === i ? { ...r, ...patch } : r)));
  return (
    <div className="grid gap-2 rounded-lg border p-3">
      <div className="flex items-center justify-between gap-2">
        <Label className="text-sm">{t("llm.headers.title")}</Label>
        <Button type="button" size="sm" variant="outline" onClick={() => onChange([...rows, { k: "", v: "" }])}>
          <PlusIcon className="size-3.5" /> {t("llm.headers.add")}
        </Button>
      </div>
      <p className="text-muted-foreground text-xs">{t("llm.headers.desc")}</p>
      {rows.length === 0 ? (
        <p className="text-muted-foreground text-xs">{t("llm.headers.empty")}</p>
      ) : (
        <div className="grid gap-2">
          {rows.map((r, i) => (
            <div key={i} className="flex items-center gap-2">
              <Input
                aria-label={t("llm.headers.name")}
                className="flex-1 font-mono"
                placeholder="X-Tenant-ID"
                value={r.k}
                onChange={(e) => update(i, { k: e.target.value })}
              />
              <Input
                aria-label={t("llm.headers.value")}
                className="flex-1 font-mono"
                placeholder="..."
                value={r.v}
                onChange={(e) => update(i, { v: e.target.value })}
              />
              <Button
                type="button"
                size="sm"
                variant="ghost"
                title={t("llm.headers.remove")}
                onClick={() => onChange(rows.filter((_, idx) => idx !== i))}
              >
                <Trash2Icon className="size-3.5" />
              </Button>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

type LLMFormat = "anthropic" | "openai" | "openai-responses";

// 供应商预设：只决定「用哪种线协议 + 默认 base_url」，其余字段仍可手改。
// 绝大多数国产/聚合网关都提供 OpenAI 兼容端点，所以只有 Anthropic 走 anthropic 协议。
const PROVIDER_PRESETS: {
  id: string;
  label: string;
  format: LLMFormat;
  baseUrl: string;
}[] = [
  { id: "anthropic", label: "Anthropic", format: "anthropic", baseUrl: "https://api.anthropic.com" },
  { id: "openai", label: "OpenAI", format: "openai", baseUrl: "https://api.openai.com/v1" },
  {
    id: "openai-responses",
    label: "OpenAI Responses（o 系列 / gpt-5）",
    format: "openai-responses",
    baseUrl: "https://api.openai.com/v1",
  },
  { id: "deepseek", label: "DeepSeek", format: "openai", baseUrl: "https://api.deepseek.com/v1" },
  { id: "moonshot", label: "Moonshot / Kimi", format: "openai", baseUrl: "https://api.moonshot.cn/v1" },
  {
    id: "qwen",
    label: "通义千问 DashScope",
    format: "openai",
    baseUrl: "https://dashscope.aliyuncs.com/compatible-mode/v1",
  },
  { id: "zhipu", label: "智谱 GLM", format: "openai", baseUrl: "https://open.bigmodel.cn/api/paas/v4" },
  { id: "minimax", label: "MiniMax", format: "openai", baseUrl: "https://api.minimax.chat/v1" },
  { id: "siliconflow", label: "硅基流动", format: "openai", baseUrl: "https://api.siliconflow.cn/v1" },
  { id: "openrouter", label: "OpenRouter", format: "openai", baseUrl: "https://openrouter.ai/api/v1" },
  { id: "groq", label: "Groq", format: "openai", baseUrl: "https://api.groq.com/openai/v1" },
  { id: "xai", label: "xAI Grok", format: "openai", baseUrl: "https://api.x.ai/v1" },
  { id: "mistral", label: "Mistral", format: "openai", baseUrl: "https://api.mistral.ai/v1" },
  {
    id: "gemini",
    label: "Gemini（OpenAI 兼容）",
    format: "openai",
    baseUrl: "https://generativelanguage.googleapis.com/v1beta/openai",
  },
  { id: "ark", label: "火山方舟（豆包）", format: "openai", baseUrl: "https://ark.cn-beijing.volces.com/api/v3" },
  { id: "ollama", label: "Ollama（本地）", format: "openai", baseUrl: "http://127.0.0.1:11434/v1" },
  { id: "lmstudio", label: "LM Studio（本地）", format: "openai", baseUrl: "http://127.0.0.1:1234/v1" },
  { id: "custom", label: "自定义（手填）", format: "openai", baseUrl: "" },
];

type ModelRow = { id: string; name?: string };

// 供应商预设下拉：选中即回填协议与 base_url，模型留空由"获取模型"拉。
function PresetPicker({ onPick }: { onPick: (p: (typeof PROVIDER_PRESETS)[number]) => void }) {
  return (
    <Select
      onValueChange={(id) => {
        const preset = PROVIDER_PRESETS.find((p) => p.id === id);
        if (preset) onPick(preset);
      }}
    >
      <SelectTrigger>
        <SelectValue placeholder="选择供应商预设（可选，也可直接手填）" />
      </SelectTrigger>
      <SelectContent>
        {PROVIDER_PRESETS.map((p) => (
          <SelectItem key={p.id} value={p.id}>
            {p.label}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}

// 模型输入 + "获取模型"：调后端 GET {base}/models 或 /v1/models，列出来点选。
// key 交给后端解析（表单没填时用已存 profile 的 key），浏览器不接触明文 key。
function ModelPicker({
  format,
  baseUrl,
  apiKey,
  proxy,
  profileId,
  customHeaders,
  value,
  onChange,
}: {
  format: LLMFormat;
  baseUrl: string;
  apiKey: string;
  proxy: string;
  profileId?: number;
  // 表单里当前的头（含未保存的改动）：拉模型清单也是一次真实请求，
  // 不带同样的头会「能跑但拉不到模型」。
  customHeaders?: Record<string, string>;
  value: string;
  onChange: (v: string) => void;
}) {
  const [rows, setRows] = React.useState<ModelRow[]>([]);
  const [busy, setBusy] = React.useState(false);
  const [error, setError] = React.useState("");

  async function fetchModels() {
    setBusy(true);
    setError("");
    try {
      const r = await api.llmModels(format, baseUrl.trim(), apiKey, proxy, profileId, customHeaders);
      if (!r.ok) {
        setRows([]);
        setError(r.error || "获取失败");
        return;
      }
      setRows(r.models ?? []);
      if (!r.models?.length) setError("该端点没有返回模型");
    } catch (e) {
      setRows([]);
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="grid gap-2">
      <div className="flex gap-2">
        <Input
          aria-label="模型"
          className="font-mono"
          placeholder="claude-opus-4-8 / deepseek-chat / gpt-4o"
          value={value}
          onChange={(e) => onChange(e.target.value.trim() === "" ? "" : e.target.value)}
        />
        <Button type="button" size="sm" variant="outline" className="shrink-0" onClick={fetchModels} disabled={busy}>
          {busy ? <Loader2Icon className="size-4 animate-spin" /> : "获取模型"}
        </Button>
      </div>
      {error && <p className="text-destructive text-xs">{error}</p>}
      {rows.length > 0 && (
        <div className="max-h-40 overflow-y-auto rounded-md border">
          {rows.map((m) => (
            <button
              key={m.id}
              type="button"
              onClick={() => onChange(m.id)}
              className={cn(
                "flex w-full items-center justify-between gap-2 px-2 py-1.5 text-left text-xs hover:bg-accent",
                m.id === value && "bg-accent",
              )}
            >
              <span className="truncate font-mono">{m.id}</span>
              {m.name && <span className="shrink-0 text-muted-foreground">{m.name}</span>}
            </button>
          ))}
        </div>
      )}
      {rows.length > 0 && <p className="text-muted-foreground text-xs">共 {rows.length} 个模型，点一行填入</p>}
    </div>
  );
}

// FieldCard 是「XSS 参数设置」同款的单字段卡片：标题 + 说明 + 控件 + 默认/风险提示。
// 用卡片而不是裸 Label+Input，是为了让每个参数自解释（新建模型有 15 个字段）。
function FieldCard({
  label,
  hint,
  danger,
  className,
  wide,
  children,
}: {
  label: string;
  hint?: string;
  danger?: string;
  className?: string;
  /** wide：控件另起一行占满宽度（文本框/URL/密钥这类长输入）；否则右侧内联（开关/下拉/数字）。 */
  wide?: boolean;
  children: React.ReactNode;
}) {
  return (
    <div className={cn("flex flex-col gap-1.5 rounded-lg border p-2.5", className)}>
      <div className={cn("flex items-start justify-between gap-2", wide && "flex-col")}>
        <div className="flex min-w-0 flex-1 flex-col gap-0.5">
          <span className="font-medium text-xs">{label}</span>
          {hint ? (
            <span className="break-words text-muted-foreground text-[11px] leading-relaxed">{hint}</span>
          ) : null}
        </div>
        <div className={wide ? "w-full" : "shrink-0"}>{children}</div>
      </div>
      {danger ? (
        <div className="rounded bg-amber-500/10 px-1.5 py-1 text-[10px] text-amber-700 dark:text-amber-300">
          {danger}
        </div>
      ) : null}
    </div>
  );
}

function NewProfileDialog({ onCreated }: { onCreated: (id: string) => void }) {
  const { t } = useTranslation();
  const [open, setOpen] = React.useState(false);
  const [name, setName] = React.useState("");
  const [format, setFormat] = React.useState<LLMFormat>("anthropic");
  const [model, setModel] = React.useState("");
  const [baseUrl, setBaseUrl] = React.useState("");
  const [proxy, setProxy] = React.useState("");
  const [sessionHeaderKey, setSessionHeaderKey] = React.useState("");
  const [headerRows, setHeaderRows] = React.useState<HeaderRow[]>([]);
  const [apiKey, setApiKey] = React.useState("");
  const [rps, setRps] = React.useState("0");
  const [rpm, setRpm] = React.useState("0");
  const [cw, setCw] = React.useState("0");
  const [thinkMode, setThinkMode] = React.useState<ThinkMode>("none");
  const [effort, setEffort] = React.useState("high");
  // 沿用 ARTEX 的生成参数：流式开关 / 输出上限 / 上限字段名
  const [streaming, setStreaming] = React.useState(true);
  const [maxTokens, setMaxTokens] = React.useState("0");
  const [maxTokensField, setMaxTokensField] = React.useState("");

  function reset() {
    setName("");
    setFormat("anthropic");
    setModel("");
    setBaseUrl("");
    setProxy("");
    setSessionHeaderKey("");
    setHeaderRows([]);
    setApiKey("");
    setRps("0");
    setRpm("0");
    setCw("0");
    setThinkMode("none");
    setEffort("high");
    setStreaming(true);
    setMaxTokens("0");
    setMaxTokensField("");
  }

  async function create() {
    if (!name.trim() || !model.trim()) {
      toast.error(t("llm.toast.fillNameModel"));
      return;
    }
    const hdr = rowsToHeaders(headerRows, t);
    if ("error" in hdr) {
      toast.error(hdr.error);
      return;
    }
    try {
      const { id } = await api.saveLLMProfile({
        name: name.trim(),
        format,
        model: model.trim(),
        base_url: baseUrl.trim(),
        proxy: proxy.trim(),
        session_header_key: sessionHeaderKey.trim(),
        api_key: apiKey,
        rate_per_second: Number(rps) || 0,
        rate_per_minute: Number(rpm) || 0,
        context_window_k: Number(cw) || 0,
        reasoning_effort: toStore(thinkMode, effort),
        thinking_type: thinkMode === "on" ? "enabled" : thinkMode === "off" ? "disabled" : "",
        streaming,
        max_tokens: Number(maxTokens) || 0,
        max_tokens_field: maxTokensField,
        custom_headers: hdr.headers,
      });
      toast.success(t("llm.toast.created", { name: name.trim() }));
      reset();
      setOpen(false);
      onCreated(String(id));
    } catch (e) {
      toast.error(t("llm.toast.createFailed", { msg: (e as Error).message }));
    }
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(o) => {
        setOpen(o);
        if (!o) reset();
      }}
    >
      <DialogTrigger asChild>
        <Button size="sm" variant="outline">
          <PlusIcon /> {t("llm.new")}
        </Button>
      </DialogTrigger>
      {/* 二级页（新建模型）：与「XSS 参数设置」同一套版式 ——
          分区标题 + 每项一张说明卡（标题/说明/控件/默认值），正文可滚动、页脚固定。
          原来的单列长表单在小弹窗里既滚不动也看不出"这项是干什么的"。 */}
      <DialogContent className="overflow-hidden p-0 sm:max-w-3xl">
        <div className="flex max-h-[85vh] flex-col">
          <DialogHeader className="border-b py-4 pr-12 pl-5">
            <DialogTitle>{t("llm.newProfile")}</DialogTitle>
            <DialogDescription>{t("llm.newProfileDesc")}</DialogDescription>
          </DialogHeader>

          <div className="min-h-0 flex-1 overflow-y-auto px-5 py-4">
            <div className="flex flex-col gap-4">
              <div className="flex flex-wrap items-center gap-x-5 gap-y-1 rounded-md border border-dashed px-3 py-2 text-[11px] text-muted-foreground">
                <span>
                  <span className="font-medium text-foreground">{t("llm.newScopeLabel")}</span>
                  ：{t("llm.newScopeValue")}
                </span>
                <span>
                  <span className="font-medium text-foreground">{t("llm.newTakeEffectLabel")}</span>
                  ：{t("llm.newTakeEffectValue")}
                </span>
                <span className="text-primary">{t("llm.newKeyHint")}</span>
              </div>

              <section className="flex flex-col gap-2">
                <h3 className="flex items-center gap-1.5 font-medium text-muted-foreground text-xs">
                  <PlugZapIcon className="size-3.5" />
                  {t("llm.sectionAccess")}
                </h3>
                <div className="grid gap-2.5 sm:grid-cols-2">
                  <FieldCard label={t("common.name")} hint={t("llm.nameHint")} wide>
                    <Input
                      id="np-name"
                      className="h-7 w-full text-xs"
                      placeholder={t("llm.namePlaceholder")}
                      value={name}
                      onChange={(e) => setName(e.target.value)}
                    />
                  </FieldCard>
                  <FieldCard label={t("llm.presetLabel")} hint={t("llm.presetHint")}>
                    <PresetPicker
                      onPick={(p) => {
                        setFormat(p.format);
                        setBaseUrl(p.baseUrl);
                      }}
                    />
                  </FieldCard>
                  <FieldCard label={t("llm.format")} hint={t("llm.formatHint")}>
                    <Select value={format} onValueChange={(v) => setFormat(v as LLMFormat)}>
                      <SelectTrigger className="h-7 w-full text-xs">
                        <SelectValue placeholder={t("llm.selectFormat")} />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="anthropic">Anthropic</SelectItem>
                        <SelectItem value="openai">OpenAI 兼容（Chat Completions）</SelectItem>
                        <SelectItem value="openai-responses">OpenAI Responses（o 系列 / gpt-5）</SelectItem>
                      </SelectContent>
                    </Select>
                  </FieldCard>
                  <FieldCard label={t("llm.model")} hint={t("llm.modelHint")} wide>
                    <ModelPicker
                      format={format}
                      baseUrl={baseUrl}
                      apiKey={apiKey}
                      proxy={proxy}
                      customHeaders={headerRowsRecord(headerRows)}
                      value={model}
                      onChange={setModel}
                    />
                  </FieldCard>
                  <FieldCard label={t("llm.baseUrlLabel")} hint={t("llm.baseUrlHint")} className="sm:col-span-2" wide>
                    <Input
                      id="np-base-url"
                      className="h-7 w-full font-mono text-xs"
                      placeholder="https://api.openai.com/v1"
                      value={baseUrl}
                      onChange={(e) => setBaseUrl(e.target.value)}
                    />
                  </FieldCard>
                  <FieldCard label="API Key" hint={t("llm.apiKeyHint")} className="sm:col-span-2" wide danger={t("llm.apiKeyDanger")}>
                    <Input
                      id="np-api-key"
                      type="password"
                      className="h-7 w-full font-mono text-xs"
                      placeholder="sk-…"
                      value={apiKey}
                      onChange={(e) => setApiKey(e.target.value)}
                    />
                  </FieldCard>
                </div>
              </section>

              <section className="flex flex-col gap-2">
                <h3 className="flex items-center gap-1.5 font-medium text-muted-foreground text-xs">
                  <NetworkIcon className="size-3.5" />
                  {t("llm.sectionNetwork")}
                </h3>
                <div className="grid gap-2.5 sm:grid-cols-2">
                  <FieldCard label={t("llm.proxyLabel")} hint={t("llm.proxyHint")} wide>
                    <Input
                      id="np-proxy"
                      className="h-7 w-full font-mono text-xs"
                      placeholder="http://127.0.0.1:8080"
                      value={proxy}
                      onChange={(e) => setProxy(e.target.value)}
                    />
                  </FieldCard>
                  <FieldCard label={t("llm.sessionHeaderLabel")} hint={t("llm.sessionHeaderDesc")} wide>
                    <Input
                      id="np-session-header"
                      className="h-7 w-full font-mono text-xs"
                      placeholder="x-opencode-session"
                      value={sessionHeaderKey}
                      onChange={(e) => setSessionHeaderKey(e.target.value)}
                    />
                  </FieldCard>
                  <div className="sm:col-span-2">
                    <HeaderRowsEditor rows={headerRows} onChange={setHeaderRows} />
                  </div>
                </div>
              </section>

              <section className="flex flex-col gap-2">
                <h3 className="flex items-center gap-1.5 font-medium text-muted-foreground text-xs">
                  <GaugeIcon className="size-3.5" />
                  {t("llm.sectionLimits")}
                </h3>
                <div className="grid gap-2.5 sm:grid-cols-3">
                  <FieldCard label={t("llm.ratePerSecond")} hint={t("llm.rateHint")}>
                    <Input
                      id="np-rps"
                      type="number"
                      min={0}
                      className="h-7 w-24 text-right font-mono text-xs tabular-nums"
                      value={rps}
                      onChange={(e) => setRps(e.target.value)}
                    />
                  </FieldCard>
                  <FieldCard label={t("llm.ratePerMinute")} hint={t("llm.rateHint")}>
                    <Input
                      id="np-rpm"
                      type="number"
                      min={0}
                      className="h-7 w-24 text-right font-mono text-xs tabular-nums"
                      value={rpm}
                      onChange={(e) => setRpm(e.target.value)}
                    />
                  </FieldCard>
                  <FieldCard label={t("llm.contextWindowShort")} hint={t("llm.contextWindowHint")}>
                    <Input
                      id="np-cw"
                      type="number"
                      min={0}
                      max={1000}
                      className="h-7 w-24 text-right font-mono text-xs tabular-nums"
                      placeholder="200"
                      value={cw}
                      onChange={(e) => setCw(e.target.value)}
                    />
                  </FieldCard>
                </div>
              </section>

              <section className="flex flex-col gap-2">
                <h3 className="flex items-center gap-1.5 font-medium text-muted-foreground text-xs">
                  <SparklesIcon className="size-3.5" />
                  {t("llm.sectionGeneration")}
                </h3>
                <div className="grid gap-2.5 sm:grid-cols-2">
                  <FieldCard label={t("llm.thinkingTitle")} hint={t("llm.thinkingDesc")}>
                    <Select value={thinkMode} onValueChange={(v) => setThinkMode(v as ThinkMode)}>
                      <SelectTrigger className="h-7 w-32 text-xs">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {THINK_MODES.map((o) => (
                          <SelectItem key={o.value} value={o.value}>
                            {t(o.labelKey)}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </FieldCard>
                  {thinkMode === "on" && (
                    <FieldCard label={t("llm.effortTitle")} hint={t("llm.effortDesc")}>
                      <Select value={effort} onValueChange={setEffort}>
                        <SelectTrigger className="h-7 w-28 text-xs">
                          <SelectValue placeholder={t("llm.effortPlaceholder")} />
                        </SelectTrigger>
                        <SelectContent>
                          {EFFORT_LEVELS.map((o) => (
                            <SelectItem key={o.value} value={o.value}>
                              {t(o.labelKey)}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </FieldCard>
                  )}
                  <FieldCard label={t("llm.streamingLabel")} hint={t("llm.streamingHint")}>
                    <Switch checked={streaming} onCheckedChange={setStreaming} />
                  </FieldCard>
                  <FieldCard label={t("llm.maxTokensLabel")} hint={t("llm.maxTokensHint")}>
                    <Input
                      type="number"
                      min={0}
                      className="h-7 w-24 text-right font-mono text-xs tabular-nums"
                      value={maxTokens}
                      onChange={(e) => setMaxTokens(e.target.value)}
                    />
                  </FieldCard>
                  {format === "openai" && (
                    <FieldCard
                      label={t("llm.maxTokensFieldLabel")}
                      hint={t("llm.maxTokensFieldHint")}
                      className="sm:col-span-2"
                    >
                      <Select
                        value={maxTokensField || "max_tokens"}
                        onValueChange={(v) => setMaxTokensField(v === "max_tokens" ? "" : v)}
                      >
                        <SelectTrigger className="h-7 w-56 text-xs">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value="max_tokens">max_tokens（默认）</SelectItem>
                          <SelectItem value="max_completion_tokens">max_completion_tokens</SelectItem>
                        </SelectContent>
                      </Select>
                    </FieldCard>
                  )}
                </div>
              </section>
            </div>
          </div>

          <DialogFooter className="border-t px-5 py-3">
            <DialogClose asChild>
              <Button variant="outline">{t("common.cancel")}</Button>
            </DialogClose>
            <Button onClick={create}>
              <PlusIcon className="mr-1 size-4" />
              {t("llm.new")}
            </Button>
          </DialogFooter>
        </div>
      </DialogContent>
    </Dialog>
  );
}

export default function LLMPage() {
  const { t } = useTranslation();
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [selectedId, setSelectedId] = React.useState<string | null>(null);
  const [format, setFormat] = React.useState<LLMFormat>("anthropic");
  const [name, setName] = React.useState("");
  const [model, setModel] = React.useState("");
  const [baseUrl, setBaseUrl] = React.useState("");
  const [proxy, setProxy] = React.useState("");
  const [sessionHeaderKey, setSessionHeaderKey] = React.useState("");
  const [headerRows, setHeaderRows] = React.useState<HeaderRow[]>([]);
  const [apiKey, setApiKey] = React.useState("");
  const [keyHint, setKeyHint] = React.useState("");
  const [rps, setRps] = React.useState("0");
  const [rpm, setRpm] = React.useState("0");
  const [cw, setCw] = React.useState("0"); // 上下文窗口(K tokens);0=默认200K
  const [thinkMode, setThinkMode] = React.useState<ThinkMode>("none");
  const [effort, setEffort] = React.useState("high");
  const [testing, setTesting] = React.useState(false);
  // 沿用 ARTEX 的生成参数：流式开关 / 输出上限 / 上限字段名
  const [streaming, setStreaming] = React.useState(true);
  const [maxTokens, setMaxTokens] = React.useState("0");
  const [maxTokensField, setMaxTokensField] = React.useState("");

  const [pool, setPool] = React.useState<LLMPoolStatus | null>(null);
  const [poolBusy, setPoolBusy] = React.useState(false);
  const [roles, setRoles] = React.useState<{ role: string; profile_id: string }[]>([]);
  const loadPool = React.useCallback(async () => {
    try {
      setPool(await api.llmPool());
    } catch {
      /* ignore */
    }
  }, []);
  const loadRoles = React.useCallback(async () => {
    try {
      setRoles(await api.llmRoles());
    } catch {
      /* ignore */
    }
  }, []);
  const load = React.useCallback(async () => {
    try {
      const ps = await api.llmProfiles();
      setProfiles(ps);
      setSelectedId((prev) => {
        if (prev && ps.some((p) => p.id === prev)) return prev;
        return ps.find((p) => p.is_default)?.id ?? ps[0]?.id ?? null;
      });
    } catch {
      /* ignore */
    }
    void loadPool();
    void loadRoles();
  }, [loadPool, loadRoles]);
  async function setRole(role: string, profileId: string) {
    try {
      await api.setLLMRole(role, profileId);
      await loadRoles();
      toast.success(t("llm.roles.saved"));
    } catch (e) {
      toast.error((e as Error).message);
    }
  }
  React.useEffect(() => {
    void load();
  }, [load]);

  async function togglePool(on: boolean) {
    setPoolBusy(true);
    try {
      await api.setLLMPool(on);
      await loadPool();
      toast.success(on ? t("llm.pool.enabled") : t("llm.pool.disabled"));
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setPoolBusy(false);
    }
  }
  async function resetBreaker(profileId?: string) {
    try {
      await api.resetLLMPool(profileId);
      await loadPool();
      toast.success(t("llm.pool.resetDone"));
    } catch (e) {
      toast.error((e as Error).message);
    }
  }
  async function setProfilePool(id: string, priority: number, exclude: boolean) {
    try {
      await api.setProfilePool(id, priority, exclude);
      await Promise.all([load(), loadPool()]);
    } catch (e) {
      toast.error((e as Error).message);
    }
  }

  // Fill the editor from the selected profile. Runs only on explicit reloads /
  // selection changes (this page does not poll), so it never clobbers edits.
  const selected = React.useMemo(() => profiles.find((p) => p.id === selectedId) ?? null, [profiles, selectedId]);
  React.useEffect(() => {
    if (!selected) return;
    setName(selected.name);
    setFormat(
      selected.format === "anthropic"
        ? "anthropic"
        : selected.format === "openai-responses"
          ? "openai-responses"
          : "openai",
    );
    setModel(selected.model);
    setBaseUrl(selected.base_url ?? "");
    setProxy(selected.proxy ?? "");
    setSessionHeaderKey(selected.session_header_key ?? "");
    setHeaderRows(headersToRows(selected.custom_headers));
    setRps(String(selected.rate_per_second ?? 0));
    setRpm(String(selected.rate_per_minute ?? 0));
    setCw(String(selected.context_window_k ?? 0));
    setThinkMode(modeFromStore(selected.reasoning_effort));
    setEffort(effortFromStore(selected.reasoning_effort));
    setStreaming(selected.streaming ?? true);
    setMaxTokens(String(selected.max_tokens ?? 0));
    setMaxTokensField(selected.max_tokens_field ?? "");
    setApiKey("");
    setKeyHint(selected.api_key_hint ?? "");
  }, [selected]);

  async function testConnection() {
    if (testing) return;
    const hdr = rowsToHeaders(headerRows, t);
    if ("error" in hdr) {
      toast.error(hdr.error);
      return;
    }
    setTesting(true);
    try {
      // test with the SAME thinking params the profile will run with, so an
      // unsupported reasoning field fails here instead of only at run time.
      // 传当前选中 profile 的 id：输入框留空时，后端用该 profile 已存的 key 测试。
      // 会话头同理随表单传：opencode 等网关缺会话头直接 400，测试须与运行一致。
      const r = await api.testLLM(
        format,
        model,
        baseUrl,
        apiKey,
        proxy,
        toStore(thinkMode, effort),
        selectedId ? Number(selectedId) : undefined,
        sessionHeaderKey.trim(),
        {
          thinking_type: thinkMode === "on" ? "enabled" : thinkMode === "off" ? "disabled" : "",
          streaming,
          max_tokens: Number(maxTokens) || 0,
          max_tokens_field: maxTokensField,
          // 测试必须与真实运行带同一批自定义头，否则会出现"测试通过、实跑 401/400"。
          custom_headers: hdr.headers,
        },
      );
      if (r.ok) toast.success(t("llm.toast.connectOk", { latency: r.latency_ms ?? "?", model: r.model ?? model }));
      else toast.error(t("llm.toast.connectFailed", { error: r.error ?? t("llm.unknown") }));
    } catch (e) {
      toast.error(t("llm.toast.testError", { msg: (e as Error).message }));
    } finally {
      setTesting(false);
    }
  }

  async function save() {
    if (!selectedId) {
      toast.error(t("llm.toast.selectOrCreate"));
      return;
    }
    if (!name.trim() || !model.trim()) {
      toast.error(t("llm.toast.fillNameModel"));
      return;
    }
    const hdr = rowsToHeaders(headerRows, t);
    if ("error" in hdr) {
      toast.error(hdr.error);
      return;
    }
    try {
      await api.saveLLMProfile({
        id: Number(selectedId),
        name: name.trim(),
        format,
        model: model.trim(),
        base_url: baseUrl.trim(),
        proxy: proxy.trim(),
        session_header_key: sessionHeaderKey.trim(),
        api_key: apiKey,
        rate_per_second: Number(rps) || 0,
        rate_per_minute: Number(rpm) || 0,
        context_window_k: Number(cw) || 0,
        reasoning_effort: toStore(thinkMode, effort),
        thinking_type: thinkMode === "on" ? "enabled" : thinkMode === "off" ? "disabled" : "",
        streaming,
        max_tokens: Number(maxTokens) || 0,
        max_tokens_field: maxTokensField,
        custom_headers: hdr.headers,
      });
      toast.success(selected?.is_default ? t("llm.toast.savedActive") : t("llm.toast.saved"));
      setApiKey("");
      await load();
    } catch (e) {
      toast.error(t("llm.toast.saveFailed", { msg: (e as Error).message }));
    }
  }

  async function activate(id: string) {
    try {
      await api.activateLLMProfile(id);
      const p = profiles.find((x) => x.id === id);
      toast.success(t("llm.toast.activated", { name: p?.name ?? id }));
      await load();
    } catch (e) {
      toast.error(t("llm.toast.activateFailed", { msg: (e as Error).message }));
    }
  }

  async function remove(p: LLMProfile) {
    if (p.is_default) {
      toast.error(t("llm.toast.cannotDeleteActive"));
      return;
    }
    try {
      await api.deleteLLMProfile(p.id);
      toast.success(t("llm.toast.deleted", { name: p.name }));
      await load();
    } catch (e) {
      toast.error(t("llm.toast.deleteFailed", { msg: (e as Error).message }));
    }
  }

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div>
        <h1 className="font-semibold text-xl tracking-tight">LLM</h1>
        <p className="text-muted-foreground text-sm">{t("llm.subtitle")}</p>
      </div>
      <div className="flex flex-1 flex-col gap-4 md:gap-6">
        {/* LLM 故障转移(轮询)：无规则命中的额度耗尽/坏网络时自动切下一个配置 */}
        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2">
              {t("llm.pool.title")}
              {pool?.enabled && (
                <Badge variant="outline" className="border-emerald-400/50 text-emerald-600">
                  {t("llm.pool.on")}
                </Badge>
              )}
            </CardTitle>
            <CardDescription>{t("llm.pool.desc")}</CardDescription>
            <CardAction>
              <Switch checked={!!pool?.enabled} disabled={poolBusy} onCheckedChange={togglePool} />
            </CardAction>
          </CardHeader>
          <CardContent>
            {(pool?.chain?.length ?? 0) < 2 ? (
              <p className="text-muted-foreground text-sm">{t("llm.pool.needTwo")}</p>
            ) : (
              <div className="flex flex-col gap-1.5">
                {pool?.chain.map((m, i) => (
                  <div
                    key={m.profile_id}
                    className="flex flex-wrap items-center gap-2 rounded-md border px-3 py-2 text-sm"
                  >
                    <span className="w-5 text-center font-mono text-muted-foreground text-xs">{i + 1}</span>
                    <span className="font-medium">{m.name}</span>
                    <span className="text-muted-foreground text-xs">{m.model}</span>
                    {m.active && (
                      <Badge variant="outline" className="border-amber-400/50 text-amber-500">
                        {t("llm.pool.active")}
                      </Badge>
                    )}
                    {m.excluded && (
                      <Badge variant="secondary" className="text-[10px]">
                        {t("llm.pool.excluded")}
                      </Badge>
                    )}
                    <Badge
                      variant="outline"
                      className={cn(
                        m.state === "tripped"
                          ? "border-red-400/50 text-red-500"
                          : m.state === "degraded"
                            ? "border-amber-400/50 text-amber-500"
                            : "border-emerald-400/50 text-emerald-600",
                      )}
                    >
                      {t(`llm.pool.state_${m.state}`)}
                    </Badge>
                    {m.state === "tripped" && (
                      <span className="text-red-500 text-xs">{t("llm.pool.cooldown", { s: m.cooldown_secs })}</span>
                    )}
                    <div className="ml-auto flex items-center gap-3">
                      {!m.active && (
                        <div className="flex items-center gap-1 text-muted-foreground text-xs">
                          <span>{t("llm.pool.priority")}</span>
                          <Input
                            type="number"
                            aria-label={t("llm.pool.priority")}
                            defaultValue={m.priority}
                            className="h-7 w-16"
                            onBlur={(e) => setProfilePool(m.profile_id, Number(e.target.value) || 0, m.excluded)}
                          />
                        </div>
                      )}
                      <div className="flex items-center gap-1.5 text-muted-foreground text-xs">
                        <span>{t("llm.pool.exclude")}</span>
                        <Switch
                          aria-label={t("llm.pool.exclude")}
                          checked={m.excluded}
                          onCheckedChange={(v) => setProfilePool(m.profile_id, m.priority, v)}
                        />
                      </div>
                      {m.state !== "ok" && (
                        <Button
                          size="sm"
                          variant="ghost"
                          onClick={() => resetBreaker(m.profile_id)}
                          title={t("llm.pool.reset")}
                        >
                          <RotateCcwIcon className="size-3.5" />
                        </Button>
                      )}
                    </div>
                    {m.last_error && m.state !== "ok" && (
                      <span className="w-full truncate text-[11px] text-muted-foreground" title={m.last_error}>
                        {m.last_error}
                      </span>
                    )}
                  </div>
                ))}
              </div>
            )}
          </CardContent>
        </Card>
        {/* LLM 角色分工：各角色映射到某配置，各家 LLM 合理分工 */}
        <Card>
          <CardHeader>
            <CardTitle>{t("llm.roles.title")}</CardTitle>
            <CardDescription>{t("llm.roles.desc")}</CardDescription>
          </CardHeader>
          <CardContent>
            <div className="grid gap-2 sm:grid-cols-2">
              {roles.map((r) => (
                <div key={r.role} className="flex items-center gap-3">
                  <span className="w-24 shrink-0 font-medium text-sm">{t(`llm.roles.role_${r.role}`)}</span>
                  <Select value={r.profile_id} onValueChange={(v) => setRole(r.role, v)}>
                    <SelectTrigger className="h-8 flex-1">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="0">{t("llm.roles.followActive")}</SelectItem>
                      {profiles.map((p) => (
                        <SelectItem key={p.id} value={p.id}>
                          {p.name}
                          {p.is_default ? " ★" : ""}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
              ))}
            </div>
          </CardContent>
        </Card>
        <div className="grid grid-cols-1 gap-4 md:gap-6 lg:grid-cols-3">
          <Card className="lg:order-2 lg:col-span-2">
            <CardHeader>
              <CardTitle>
                {selected ? (
                  <span className="flex items-center gap-2">
                    {t("llm.editProfile", { name: selected.name })}
                    {selected.is_default && (
                      <Badge variant="outline" className="border-amber-400/50 text-amber-500">
                        {t("llm.active")}
                      </Badge>
                    )}
                  </span>
                ) : (
                  t("llm.formatConfig")
                )}
              </CardTitle>
              <CardDescription>{selected ? t("llm.editDescSelected") : t("llm.editDescEmpty")}</CardDescription>
            </CardHeader>
            {selected ? (
              <CardContent className="grid gap-4">
                <div className="grid gap-4 sm:grid-cols-2">
                  <div className="grid gap-2">
                    <Label htmlFor="name">{t("common.name")}</Label>
                    <Input
                      id="name"
                      placeholder={t("llm.profileNamePlaceholder")}
                      value={name}
                      onChange={(e) => setName(e.target.value)}
                    />
                  </div>
                  <div className="grid gap-2">
                    <Label>{t("llm.format")}</Label>
                    <Select value={format} onValueChange={(v) => setFormat(v as LLMFormat)}>
                      <SelectTrigger>
                        <SelectValue placeholder={t("llm.selectFormat")} />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="anthropic">Anthropic</SelectItem>
                        <SelectItem value="openai">OpenAI 兼容（Chat Completions）</SelectItem>
                        <SelectItem value="openai-responses">OpenAI Responses（o 系列 / gpt-5）</SelectItem>
                      </SelectContent>
                    </Select>
                  </div>
                </div>

                <div className="grid gap-2">
                  <Label>供应商预设</Label>
                  <PresetPicker
                    onPick={(p) => {
                      setFormat(p.format);
                      setBaseUrl(p.baseUrl);
                    }}
                  />
                  <p className="text-muted-foreground text-xs">
                    预设只回填协议与 base_url；国产网关大多走 OpenAI 兼容端点，Anthropic 走 anthropic 协议。
                  </p>
                </div>

                <div className="grid gap-2">
                  <Label htmlFor="model">{t("llm.model")}</Label>
                  <ModelPicker
                    format={format}
                    baseUrl={baseUrl}
                    apiKey={apiKey}
                    proxy={proxy}
                    profileId={selectedId ? Number(selectedId) : undefined}
                    customHeaders={headerRowsRecord(headerRows)}
                    value={model}
                    onChange={setModel}
                  />
                </div>

                <div className="grid gap-2">
                  <Label htmlFor="base-url">{t("llm.baseUrlLabel")}</Label>
                  <Input
                    id="base-url"
                    className="font-mono"
                    placeholder="https://api.openai.com/v1"
                    value={baseUrl}
                    onChange={(e) => setBaseUrl(e.target.value)}
                  />
                </div>

                <div className="grid gap-2">
                  <Label htmlFor="proxy">{t("llm.proxyLabel")}</Label>
                  <Input
                    id="proxy"
                    className="font-mono"
                    placeholder="http://127.0.0.1:8080 · socks5://127.0.0.1:1080"
                    value={proxy}
                    onChange={(e) => setProxy(e.target.value)}
                  />
                  <p className="text-muted-foreground text-xs">{t("llm.proxyDesc")}</p>
                </div>

                <div className="grid gap-2">
                  <Label htmlFor="session-header">{t("llm.sessionHeaderLabel")}</Label>
                  <Input
                    id="session-header"
                    className="font-mono"
                    placeholder="x-opencode-session"
                    value={sessionHeaderKey}
                    onChange={(e) => setSessionHeaderKey(e.target.value)}
                  />
                  <p className="text-muted-foreground text-xs">{t("llm.sessionHeaderDesc")}</p>
                </div>

                <HeaderRowsEditor rows={headerRows} onChange={setHeaderRows} />

                <div className="grid gap-2">
                  <Label htmlFor="api-key">API Key</Label>
                  <Input
                    id="api-key"
                    type="password"
                    placeholder={keyHint ? t("llm.keySetHint", { hint: keyHint }) : "sk-…"}
                    value={apiKey}
                    onChange={(e) => setApiKey(e.target.value)}
                  />
                </div>

                <div className="grid gap-4 sm:grid-cols-2">
                  <div className="grid gap-2">
                    <Label htmlFor="rps">{t("llm.ratePerSecond")}</Label>
                    <Input id="rps" type="number" min={0} value={rps} onChange={(e) => setRps(e.target.value)} />
                  </div>
                  <div className="grid gap-2">
                    <Label htmlFor="rpm">{t("llm.ratePerMinute")}</Label>
                    <Input id="rpm" type="number" min={0} value={rpm} onChange={(e) => setRpm(e.target.value)} />
                    <p className="text-muted-foreground text-xs">{t("llm.noLimit")}</p>
                  </div>
                </div>

                <div className="grid gap-2">
                  <Label htmlFor="cw">{t("llm.contextWindow")}</Label>
                  <Input
                    id="cw"
                    type="number"
                    min={0}
                    max={1000}
                    value={cw}
                    onChange={(e) => setCw(e.target.value)}
                    placeholder="200"
                  />
                  <p className="text-muted-foreground text-xs">{t("llm.contextWindowDesc")}</p>
                </div>

                <div className="grid gap-3 rounded-lg border p-3">
                  <div className="flex items-center justify-between gap-4">
                    <div className="grid gap-0.5">
                      <Label className="text-sm">{t("llm.thinkingTitle")}</Label>
                      <p className="text-muted-foreground text-xs">{t("llm.thinkingDesc")}</p>
                    </div>
                    <Select value={thinkMode} onValueChange={(v) => setThinkMode(v as ThinkMode)}>
                      <SelectTrigger className="w-32 shrink-0">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {THINK_MODES.map((o) => (
                          <SelectItem key={o.value} value={o.value}>
                            {t(o.labelKey)}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>
                  {thinkMode === "on" && (
                    <div className="flex items-center justify-between gap-4 border-t pt-3">
                      <div className="grid gap-0.5">
                        <Label className="text-sm">{t("llm.effortTitle")}</Label>
                        <p className="text-muted-foreground text-xs">{t("llm.effortDescFull")}</p>
                      </div>
                      <Select value={effort} onValueChange={setEffort}>
                        <SelectTrigger className="w-28 shrink-0">
                          <SelectValue placeholder={t("llm.effortPlaceholder")} />
                        </SelectTrigger>
                        <SelectContent>
                          {EFFORT_LEVELS.map((o) => (
                            <SelectItem key={o.value} value={o.value}>
                              {t(o.labelKey)}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </div>
                  )}
                </div>

                <div className="grid gap-3 rounded-lg border p-3">
                  <div className="flex items-center justify-between gap-4">
                    <div className="grid gap-0.5">
                      <Label className="text-sm">流式输出</Label>
                      <p className="text-muted-foreground text-xs">
                        关闭后每次请求发 stream:false 单包返回，适合 SSE 不稳定的网关（代价：看不到实时进度）
                      </p>
                    </div>
                    <Switch checked={streaming} onCheckedChange={setStreaming} />
                  </div>
                  <div className="flex items-center justify-between gap-4 border-t pt-3">
                    <div className="grid gap-0.5">
                      <Label className="text-sm">单次输出上限</Label>
                      <p className="text-muted-foreground text-xs">max tokens；0 = 不发送，交给网关默认值</p>
                    </div>
                    <Input
                      className="w-28 shrink-0"
                      type="number"
                      min={0}
                      value={maxTokens}
                      onChange={(e) => setMaxTokens(e.target.value)}
                    />
                  </div>
                  {format === "openai" && (
                    <div className="flex items-center justify-between gap-4 border-t pt-3">
                      <div className="grid gap-0.5">
                        <Label className="text-sm">上限字段名</Label>
                        <p className="text-muted-foreground text-xs">
                          o 系列 / gpt-5 只认 max_completion_tokens（预算含思考 token）
                        </p>
                      </div>
                      <Select
                        value={maxTokensField || "max_tokens"}
                        onValueChange={(v) => setMaxTokensField(v === "max_tokens" ? "" : v)}
                      >
                        <SelectTrigger className="w-56 shrink-0">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value="max_tokens">max_tokens（默认）</SelectItem>
                          <SelectItem value="max_completion_tokens">max_completion_tokens</SelectItem>
                        </SelectContent>
                      </Select>
                    </div>
                  )}
                </div>

                <Separator />
                <div className="flex flex-wrap gap-2">
                  <Button variant="outline" onClick={testConnection} disabled={testing}>
                    {testing ? <Loader2Icon className="animate-spin" /> : <PlugZapIcon />}
                    {testing ? t("llm.testing") : t("llm.testConnection")}
                  </Button>
                  <Button onClick={save}>
                    <SaveIcon /> {t("common.save")}
                  </Button>
                </div>
              </CardContent>
            ) : (
              <CardContent>
                <div className="flex items-center justify-center rounded-lg border border-dashed py-16 text-muted-foreground text-sm">
                  {t("llm.noProfileEditor")}
                </div>
              </CardContent>
            )}
          </Card>

          <Card className="lg:order-1">
            <CardHeader className="has-data-[slot=card-action]:grid-cols-[1fr_auto]">
              <CardTitle>Profiles</CardTitle>
              <CardDescription>{t("llm.profilesDesc")}</CardDescription>
              <CardAction className="self-center">
                <NewProfileDialog
                  onCreated={(id) => {
                    setSelectedId(id);
                    void load();
                  }}
                />
              </CardAction>
            </CardHeader>
            <CardContent className="grid gap-3">
              {profiles.map((p) => (
                // biome-ignore lint/a11y/useSemanticElements: row wraps its own action buttons, so a native <button> would nest buttons (invalid HTML)
                <div
                  key={p.id}
                  role="button"
                  tabIndex={0}
                  onClick={() => setSelectedId(p.id)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter" || e.key === " ") {
                      e.preventDefault();
                      setSelectedId(p.id);
                    }
                  }}
                  aria-pressed={p.id === selectedId}
                  className={cn(
                    "cursor-pointer rounded-lg border p-3 text-left outline-none transition-colors",
                    p.is_default && "border-amber-400/50 bg-amber-400/5",
                    p.id === selectedId ? "ring-2 ring-primary" : "hover:border-foreground/30",
                  )}
                >
                  <div className="flex items-start gap-2">
                    <StarIcon
                      className={cn(
                        "mt-0.5 size-4 shrink-0",
                        p.is_default ? "fill-amber-400 text-amber-400" : "text-muted-foreground",
                      )}
                    />
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-2">
                        <span className="truncate font-medium text-sm">{p.name}</span>
                        <Badge variant="outline" className="uppercase">
                          {p.format}
                        </Badge>
                      </div>
                      <code className="mt-1 block truncate font-mono text-muted-foreground text-xs">{p.model}</code>
                      <div className="mt-1 flex flex-wrap gap-x-3 gap-y-0.5 text-muted-foreground text-xs">
                        <span>{p.api_key_hint}</span>
                        <span>
                          {p.rate_per_second}/s · {p.rate_per_minute}/min
                        </span>
                        {p.proxy && <span className="truncate">{t("llm.proxyShort", { proxy: p.proxy })}</span>}
                        {p.reasoning_effort && (
                          <span>
                            {t("llm.thinkingShort")} {p.reasoning_effort === "off" ? t("llm.off") : p.reasoning_effort}
                          </span>
                        )}
                      </div>
                    </div>
                  </div>
                  <div className="mt-2 flex gap-2">
                    <Button
                      size="sm"
                      variant="outline"
                      className="flex-1"
                      disabled={p.is_default}
                      onClick={(e) => {
                        e.stopPropagation();
                        void activate(p.id);
                      }}
                    >
                      {p.is_default ? t("llm.activated") : t("llm.setActive")}
                    </Button>
                    <Button
                      size="icon"
                      variant="outline"
                      aria-label={t("llm.deleteProfile")}
                      onClick={(e) => {
                        e.stopPropagation();
                        void remove(p);
                      }}
                    >
                      <Trash2Icon className="text-destructive" />
                    </Button>
                  </div>
                </div>
              ))}
              {profiles.length === 0 && (
                <div className="rounded-lg border border-dashed p-6 text-center text-muted-foreground text-sm">
                  {t("llm.noProfile")}
                </div>
              )}
            </CardContent>
          </Card>
        </div>
      </div>
    </div>
  );
}
