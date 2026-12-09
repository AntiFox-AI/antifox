"use client";

import { Suspense, useCallback, useEffect, useMemo, useState } from "react";

import Link from "next/link";
import { useSearchParams } from "next/navigation";

import { ArrowUpRight, GitBranch, Lightbulb, Plus, ShieldAlert } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { useSpace } from "@/hooks/use-space";
import { api } from "@/lib/api";
import {
  type RecordKind,
  type ResearchRecord,
  type Space,
  type SpaceFinding,
  type SpaceOverview,
  type SpaceRelation,
  type SpaceTask,
  spacesApi,
} from "@/lib/spaces-api";

// ─────────────────────────────────────────────────────────────────────────────
// 空间维度 = 一个集团的研究结论层 + 推进度。
//
// 刻意【不展示资产/接口/参数明细】：那三类的真值库是资产页（服务端分页 + DSL 筛选），
// 空间里它们只是任务自动镜像出来的副本（一个集团动辄两三万条），列表放这里既重复又拖慢。
// 这里只保留「下一轮该打哪里」的东西：半条链、线索、发现、关系、任务进度。
// ─────────────────────────────────────────────────────────────────────────────

const KIND_LABELS: Record<string, string> = {
  chain: "半条链",
  clue: "线索",
  finding: "发现",
  asset: "资产",
  endpoint: "接口",
  parameter: "参数",
};
const EPISTEMIC_LABELS: Record<string, string> = {
  hypothesis: "假设",
  observed: "观察",
  verified: "已验证",
};
const RELATION_STATUS_LABELS: Record<string, string> = {
  candidate: "候选",
  confirmed: "已确认",
  rejected: "已拒绝",
};
const STATUS_LABELS: Record<string, string> = {
  open: "未完成",
  in_progress: "进行中",
  met: "已满足",
  done: "已完成",
  confirmed: "已确认",
  blocked: "受阻",
  review: "复核",
  closed: "已关闭",
  rejected: "已拒绝",
  created: "待启动",
  running: "运行中",
  paused: "已暂停",
  failed: "失败",
  timeout: "超时",
};
const SEVERITY_ORDER: Record<string, number> = { critical: 0, high: 1, medium: 2, low: 3, info: 4, unknown: 5 };
const SEVERITY_LABELS: Record<string, string> = {
  critical: "严重",
  high: "高危",
  medium: "中危",
  low: "低危",
  info: "信息",
  unknown: "未知",
};
const CLOSED_STATUS = new Set(["done", "closed", "rejected", "verified"]);

const inputClass = "h-9 rounded-md border bg-background px-3 text-sm";

type Attempt = { action: string; result: string };

type Draft = {
  id: string;
  revision: number;
  title: string;
  kind: RecordKind;
  status: string;
  epistemic: string;
  content: string;
  verified: string[];
  missing: string[];
  attempts: Attempt[];
  next: string[];
  sourceTaskId: string;
  sourceAssetId: string;
};

type RelationDraft = {
  id: string;
  revision: number;
  source_id: string;
  target_id: string;
  relation: string;
  status: string;
  description: string;
};

const blankDraft = (): Draft => ({
  id: "",
  revision: 0,
  title: "",
  kind: "chain",
  status: "open",
  epistemic: "hypothesis",
  content: "",
  verified: [""],
  missing: [""],
  attempts: [{ action: "", result: "" }],
  next: [""],
  sourceTaskId: "",
  sourceAssetId: "",
});

function saveButtonLabel(editing: string): string {
  return editing ? "保存修改" : "创建记录";
}

const blankRelationDraft = (): RelationDraft => ({
  id: "",
  revision: 0,
  source_id: "",
  target_id: "",
  relation: "supports",
  status: "candidate",
  description: "",
});

function stringList(value: unknown): string[] {
  if (Array.isArray(value)) {
    const rows = value.map((item) => (typeof item === "string" ? item : item == null ? "" : JSON.stringify(item)));
    const filled = rows.filter(Boolean);
    return filled.length ? filled : [""];
  }
  if (typeof value === "string" && value.trim()) return [value];
  return [""];
}

function attemptList(value: unknown): Attempt[] {
  if (!Array.isArray(value)) return [{ action: "", result: "" }];
  const rows = value.map((item) => {
    if (typeof item === "string") return { action: item, result: "" };
    const rec = (item || {}) as Record<string, unknown>;
    return {
      action: String(rec.action ?? rec.what ?? rec.step ?? ""),
      result: String(rec.result ?? rec.outcome ?? ""),
    };
  });
  return rows.length ? rows : [{ action: "", result: "" }];
}

function conditionsOf(record: ResearchRecord): { verified: unknown; missing: unknown } {
  const raw = record.conditions;
  if (raw && typeof raw === "object" && !Array.isArray(raw)) {
    const rec = raw as Record<string, unknown>;
    return { verified: rec.verified, missing: rec.missing };
  }
  return { verified: undefined, missing: undefined };
}

function draftFrom(record: ResearchRecord): Draft {
  const { verified, missing } = conditionsOf(record);
  return {
    id: record.id,
    revision: record.revision ?? 0,
    title: record.title,
    kind: record.kind,
    status: record.status || "open",
    epistemic: record.epistemic || "hypothesis",
    content: record.content || "",
    verified: stringList(verified),
    missing: stringList(missing),
    attempts: attemptList(record.attempts),
    next: stringList(record.next_steps),
    sourceTaskId: record.source_task_id ? String(record.source_task_id) : "",
    sourceAssetId: record.source_asset_id ? String(record.source_asset_id) : "",
  };
}

function relationDraftFrom(relation: SpaceRelation | null): RelationDraft {
  if (!relation) return blankRelationDraft();
  return {
    id: relation.id,
    revision: Number(relation.revision ?? 0),
    source_id: relation.source_id,
    target_id: relation.target_id,
    relation: relation.relation,
    status: relation.status || "candidate",
    description: relation.description || "",
  };
}

function chainStats(record: ResearchRecord) {
  const { verified, missing } = conditionsOf(record);
  const done = stringList(verified).filter((v) => v.trim()).length;
  const todo = stringList(missing).filter((v) => v.trim()).length;
  const total = done + todo;
  return { done, todo, total, percent: total ? Math.round((done / total) * 100) : 0 };
}

function firstNext(record: ResearchRecord) {
  return stringList(record.next_steps).filter((v) => v.trim())[0] || "";
}

/** 半条链缺什么，是这个页面最有价值的一行字。 */
function missingPreview(record: ResearchRecord) {
  const { missing } = conditionsOf(record);
  return stringList(missing)
    .filter((v) => v.trim())
    .join("；");
}

function parsedContent(content: string): Record<string, unknown> | null {
  const text = (content || "").trim();
  if (!text.startsWith("{")) return null;
  try {
    const value = JSON.parse(text);
    return value && typeof value === "object" && !Array.isArray(value) ? (value as Record<string, unknown>) : null;
  } catch {
    return null;
  }
}

function textOf(value: unknown): string {
  if (typeof value === "string") return value.trim();
  if (typeof value === "number" || typeof value === "boolean") return String(value);
  return "";
}

function displayTitle(record: ResearchRecord): string {
  const title = (record.title || "").trim();
  const generic = !title || /^(finding|goal|task|node|asset|endpoint|clue|fact|note|chain)\s*#?\s*\d*$/i.test(title);
  if (!generic) return title;
  const parsed = parsedContent(record.content);
  if (parsed) {
    for (const key of ["summary", "title", "goal", "text", "description", "name"]) {
      const v = textOf(parsed[key]);
      if (v) return v.length > 80 ? `${v.slice(0, 80)}…` : v;
    }
  }
  return title || `记录 #${record.id}`;
}

function displaySummary(record: ResearchRecord): string {
  const parsed = parsedContent(record.content);
  if (parsed) {
    for (const key of ["description", "summary", "text", "goal"]) {
      const v = textOf(parsed[key]);
      if (v) return v;
    }
    return Object.entries(parsed)
      .map(([k, v]) => {
        const t = textOf(v);
        return t ? `${k}: ${t}` : "";
      })
      .filter(Boolean)
      .join(" · ");
  }
  return record.content || "";
}

function RowList({
  title,
  hint,
  rows,
  onChange,
  onAdd,
  onRemove,
  placeholder,
}: {
  title: string;
  hint: string;
  rows: string[];
  onChange: (index: number, value: string) => void;
  onAdd: () => void;
  onRemove: (index: number) => void;
  placeholder: string;
}) {
  return (
    <div className="space-y-2">
      <div className="flex items-baseline justify-between gap-2">
        <p className="font-medium text-sm">{title}</p>
        <span className="text-muted-foreground text-xs">{hint}</span>
      </div>
      {rows.map((row, index) => (
        // biome-ignore lint/suspicious/noArrayIndexKey: 条件行按位置编辑，无稳定主键
        <div key={index} className="flex gap-2">
          <Input
            aria-label={`${title} ${index + 1}`}
            value={row}
            placeholder={placeholder}
            onChange={(e) => onChange(index, e.target.value)}
          />
          <Button type="button" variant="ghost" size="sm" onClick={() => onRemove(index)} disabled={rows.length <= 1}>
            删除
          </Button>
        </div>
      ))}
      <Button type="button" variant="outline" size="sm" onClick={onAdd}>
        增加一行
      </Button>
    </div>
  );
}

function StatCard({
  icon: Icon,
  label,
  value,
  hint,
  onClick,
  active,
}: {
  icon: typeof GitBranch;
  label: string;
  value: number | string;
  hint?: string;
  onClick?: () => void;
  active?: boolean;
}) {
  const body = (
    <>
      <div className="flex items-center justify-between">
        <p className="text-muted-foreground text-sm">{label}</p>
        <Icon className="size-4 text-muted-foreground" strokeWidth={1.8} />
      </div>
      <p className="mt-2 font-semibold text-2xl">{value}</p>
      {hint && <p className="mt-1 text-muted-foreground text-xs">{hint}</p>}
    </>
  );
  if (!onClick) {
    return (
      <Card>
        <CardContent className="p-4">{body}</CardContent>
      </Card>
    );
  }
  return (
    <button type="button" onClick={onClick} className="text-left">
      <Card className={active ? "ring-1 ring-primary" : "transition-colors hover:border-primary/60"}>
        <CardContent className="p-4">{body}</CardContent>
      </Card>
    </button>
  );
}

type TabKey = "chains" | "clues" | "findings" | "relations";

function Dimensions() {
  const params = useSearchParams();
  const { spaceId: storedSpaceId, setSpaceId } = useSpace();
  // URL 上的 ?space= 优先（空间列表 / 旧链接都带它），其次用本地记住的空间。
  const spaceId = params.get("space") || storedSpaceId;

  const [space, setSpace] = useState<Space | null>(null);
  const [overview, setOverview] = useState<SpaceOverview>({});
  const [chains, setChains] = useState<ResearchRecord[]>([]);
  const [clues, setClues] = useState<ResearchRecord[]>([]);
  const [relations, setRelations] = useState<SpaceRelation[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  const [tab, setTab] = useState<TabKey>("chains");
  const [query, setQuery] = useState("");
  const [taskFilter, setTaskFilter] = useState("");
  const [onlyOpen, setOnlyOpen] = useState(false);

  const [draft, setDraft] = useState<Draft>(blankDraft);
  const [dialogOpen, setDialogOpen] = useState(false);
  const [saving, setSaving] = useState(false);
  const [relationDraft, setRelationDraft] = useState<RelationDraft>(blankRelationDraft);
  const [relationOpen, setRelationOpen] = useState(false);
  const [relationTarget, setRelationTarget] = useState("");
  const [relationName, setRelationName] = useState("支撑");
  const [relationStatus, setRelationStatus] = useState("candidate");
  const [relationNote, setRelationNote] = useState("");

  const load = useCallback(async () => {
    if (!spaceId) {
      setLoading(false);
      setSpace(null);
      setOverview({});
      setChains([]);
      setClues([]);
      setRelations([]);
      return;
    }
    setLoading(true);
    setError("");
    try {
      // 只拉结论层（chain/clue），不拉资产镜像——那是资产页的事。
      const [spaceInfo, ov, chainRows, clueRows, relRows] = await Promise.all([
        spacesApi.get(spaceId),
        spacesApi.overview(spaceId),
        spacesApi.records(spaceId, "chain"),
        spacesApi.records(spaceId, "clue"),
        spacesApi.relations(spaceId),
      ]);
      setSpace(spaceInfo);
      if (spaceInfo?.id && String(spaceInfo.id) !== storedSpaceId) setSpaceId(String(spaceInfo.id));
      setOverview(ov);
      setChains(chainRows);
      setClues(clueRows);
      setRelations(relRows);
      // overview 里的任务状态是持久化值（created/running/done…），而「运行中」是引擎
      // 侧的派生状态；用 /api/tasks 的派生结果覆盖，避免任务明明在跑却显示「待启动」。
      api
        .tasks()
        .then((taskResult) => {
          const live = new Map<string, string>(
            (taskResult?.tasks || []).map((t) => [String(t.id), String(t.status || "")]),
          );
          setOverview((prev) => {
            const rows = ((prev.tasks as SpaceTask[] | undefined) || []).map((t) => ({
              ...t,
              status: live.get(String(t.id)) || t.status,
            }));
            return { ...prev, tasks: rows };
          });
        })
        .catch(() => {
          // 任务列表拿不到不影响结论层：保留 overview 里的持久化状态即可。
        });
    } catch (e) {
      setError(e instanceof Error ? e.message : "加载失败");
    } finally {
      setLoading(false);
    }
  }, [spaceId, storedSpaceId, setSpaceId]);

  useEffect(() => {
    void load();
  }, [load]);

  const findings = useMemo<SpaceFinding[]>(
    () =>
      [...((overview.findings as SpaceFinding[] | undefined) || [])].sort(
        (a, b) =>
          (SEVERITY_ORDER[a.severity] ?? 9) - (SEVERITY_ORDER[b.severity] ?? 9) ||
          String(b.created_at).localeCompare(String(a.created_at)),
      ),
    [overview.findings],
  );
  const tasks = useMemo<SpaceTask[]>(() => (overview.tasks as SpaceTask[] | undefined) || [], [overview.tasks]);

  // 任务筛选项：任务表 + 记录里出现过的来源任务（任务被删后记录仍在）。
  const taskOptions = useMemo(() => {
    const map = new Map<string, string>();
    for (const t of tasks) map.set(String(t.id), t.name || `任务 #${t.id}`);
    for (const r of [...chains, ...clues]) {
      if (r.source_task_id && !map.has(String(r.source_task_id)))
        map.set(String(r.source_task_id), `任务 #${r.source_task_id}`);
    }
    return [...map.entries()].sort((a, b) => Number(a[0]) - Number(b[0]));
  }, [tasks, chains, clues]);

  const matchTask = useCallback((taskId: unknown) => !taskFilter || String(taskId ?? "") === taskFilter, [taskFilter]);
  const matchQuery = useCallback(
    (record: ResearchRecord) => {
      const kw = query.trim().toLowerCase();
      if (!kw) return true;
      return `${displayTitle(record)}\n${displaySummary(record)}`.toLowerCase().includes(kw);
    },
    [query],
  );

  const openChains = useMemo(() => chains.filter((c) => !CLOSED_STATUS.has(c.status)), [chains]);
  const visibleChains = useMemo(
    () =>
      chains.filter((c) => matchTask(c.source_task_id) && matchQuery(c) && (!onlyOpen || !CLOSED_STATUS.has(c.status))),
    [chains, matchTask, matchQuery, onlyOpen],
  );
  const visibleClues = useMemo(
    () =>
      clues.filter((c) => matchTask(c.source_task_id) && matchQuery(c) && (!onlyOpen || !CLOSED_STATUS.has(c.status))),
    [clues, matchTask, matchQuery, onlyOpen],
  );
  const visibleFindings = useMemo(() => {
    const kw = query.trim().toLowerCase();
    return findings.filter((f) => {
      if (!matchTask(f.task_id)) return false;
      if (!kw) return true;
      return `${f.summary} ${f.vulnclass} ${f.severity}`.toLowerCase().includes(kw);
    });
  }, [findings, matchTask, query]);

  const allRecords = useMemo(() => [...chains, ...clues], [chains, clues]);
  const recordName = useCallback(
    (id: string) => allRecords.find((r) => r.id === id)?.title || `记录 #${id}`,
    [allRecords],
  );
  const visibleRelations = useMemo(() => {
    if (!taskFilter && !query.trim()) return relations;
    const kw = query.trim().toLowerCase();
    const liveIds = new Set([...visibleChains, ...visibleClues].map((r) => r.id));
    if (!taskFilter) {
      return relations.filter((r) => {
        if (!kw) return true;
        return `${recordName(r.source_id)} ${r.target_id} ${r.relation}`.toLowerCase().includes(kw);
      });
    }
    return relations.filter((r) => liveIds.has(r.source_id) || liveIds.has(r.target_id));
  }, [relations, taskFilter, query, visibleChains, visibleClues, recordName]);

  const relatedRelations = useMemo(
    () => (draft.id ? relations.filter((r) => r.source_id === draft.id || r.target_id === draft.id) : []),
    [relations, draft.id],
  );

  function patch(next: Partial<Draft>) {
    setDraft((prev) => ({ ...prev, ...next }));
  }
  function editRow(key: "verified" | "missing" | "next", index: number, value: string) {
    setDraft((prev) => {
      const rows = [...prev[key]];
      rows[index] = value;
      return { ...prev, [key]: rows };
    });
  }
  function addRow(key: "verified" | "missing" | "next") {
    setDraft((prev) => ({ ...prev, [key]: [...prev[key], ""] }));
  }
  function removeRow(key: "verified" | "missing" | "next", index: number) {
    setDraft((prev) => {
      const rows = prev[key].filter((_, i) => i !== index);
      return { ...prev, [key]: rows.length ? rows : [""] };
    });
  }
  function editAttempt(index: number, value: Partial<Attempt>) {
    setDraft((prev) => ({
      ...prev,
      attempts: prev.attempts.map((row, i) => (i === index ? { ...row, ...value } : row)),
    }));
  }
  function addAttempt() {
    setDraft((prev) => ({ ...prev, attempts: [...prev.attempts, { action: "", result: "" }] }));
  }
  function removeAttempt(index: number) {
    setDraft((prev) => {
      const rows = prev.attempts.filter((_, i) => i !== index);
      return { ...prev, attempts: rows.length ? rows : [{ action: "", result: "" }] };
    });
  }

  function openNew(kind: RecordKind = tab === "clues" ? "clue" : "chain") {
    setDraft({ ...blankDraft(), kind, sourceTaskId: taskFilter });
    setRelationTarget("");
    setRelationNote("");
    setDialogOpen(true);
  }
  function openRecord(record: ResearchRecord) {
    setDraft(draftFrom(record));
    setRelationTarget("");
    setRelationNote("");
    setDialogOpen(true);
  }

  async function save() {
    if (!spaceId) return;
    if (!draft.title.trim()) {
      toast.error("标题必填");
      return;
    }
    setSaving(true);
    try {
      const saved = await spacesApi.saveRecord(spaceId, draft.id || undefined, {
        kind: draft.kind,
        title: draft.title.trim(),
        status: draft.status,
        epistemic: draft.epistemic,
        content: draft.content,
        conditions: {
          verified: draft.verified.map((v) => v.trim()).filter(Boolean),
          missing: draft.missing.map((v) => v.trim()).filter(Boolean),
        },
        attempts: draft.attempts
          .filter((a) => a.action.trim() || a.result.trim())
          .map((a) => ({ action: a.action.trim(), result: a.result.trim() })),
        next_steps: draft.next.map((v) => v.trim()).filter(Boolean),
        source_task_id: draft.sourceTaskId || undefined,
        ...(draft.id ? { revision: draft.revision } : {}),
      });
      setDraft(draftFrom(saved));
      await load();
      setDialogOpen(false);
      toast.success(draft.id ? "已保存" : "已创建");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "保存失败");
    } finally {
      setSaving(false);
    }
  }

  async function removeRecord() {
    if (!spaceId || !draft.id) return;
    setSaving(true);
    try {
      await spacesApi.deleteRecord(spaceId, draft.id);
      setDraft(blankDraft());
      setDialogOpen(false);
      await load();
      toast.success("已删除");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "删除失败");
    } finally {
      setSaving(false);
    }
  }

  async function removeRelation(id: string) {
    if (!spaceId) return;
    try {
      await spacesApi.deleteRelation(spaceId, id);
      await load();
      toast.success("关系已删除");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "关系删除失败");
    }
  }

  async function addRelationQuick() {
    if (!spaceId || !draft.id || !relationTarget) {
      toast.error("先选择目标记录");
      return;
    }
    try {
      await spacesApi.saveRelation(spaceId, undefined, {
        source_id: draft.id,
        target_id: relationTarget,
        relation: relationName.trim() || "关联",
        status: relationStatus,
        description: relationNote,
      });
      setRelationTarget("");
      setRelationNote("");
      await load();
      toast.success("关系已保存");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "关系保存失败");
    }
  }

  function openRelationDialog(relation: SpaceRelation | null) {
    setRelationDraft(relationDraftFrom(relation));
    setRelationOpen(true);
  }

  async function saveRelationDialog() {
    if (!spaceId) return;
    if (!relationDraft.source_id || !relationDraft.target_id || !relationDraft.relation.trim()) {
      toast.error("请选择起点、终点并填写关系类型");
      return;
    }
    if (relationDraft.source_id === relationDraft.target_id) {
      toast.error("起点和终点不能是同一条记录");
      return;
    }
    setSaving(true);
    try {
      await spacesApi.saveRelation(spaceId, relationDraft.id || undefined, {
        source_id: relationDraft.source_id,
        target_id: relationDraft.target_id,
        relation: relationDraft.relation.trim(),
        status: relationDraft.status,
        description: relationDraft.description,
        ...(relationDraft.id ? { revision: relationDraft.revision } : {}),
      });
      setRelationOpen(false);
      await load();
      toast.success("关系已保存");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "关系保存失败");
    } finally {
      setSaving(false);
    }
  }

  if (!spaceId)
    return (
      <Card>
        <CardContent className="space-y-4 py-12 text-center">
          <h1 className="font-semibold text-xl">空间维度需要先进入一个研究空间</h1>
          <p className="text-muted-foreground">一个集团对应一个空间；线索、半条链、发现与关系都归属该空间。</p>
          <Button asChild>
            <Link href="/spaces">管理研究空间</Link>
          </Button>
        </CardContent>
      </Card>
    );

  const counts = overview.counts || {};
  const byKind = overview.records_by_kind || {};
  const assetTotal = counts.assets ?? 0;
  const endpointTotal = byKind.endpoint ?? 0;
  const parameterTotal = byKind.parameter ?? 0;
  const findingTotal = findings.length || counts.findings || 0;
  const highCount = findings.filter((f) => f.severity === "high" || f.severity === "critical").length;
  const relationTotal = counts.relations ?? relations.length;

  const tabs: { key: TabKey; label: string; count: number; icon: typeof GitBranch }[] = [
    { key: "chains", label: "半条链", count: chains.length, icon: GitBranch },
    { key: "clues", label: "线索", count: clues.length, icon: Lightbulb },
    { key: "findings", label: "发现", count: findingTotal, icon: ShieldAlert },
  ];

  return (
    <div className="space-y-4">
      {/* ── 头部 ── */}
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="font-semibold text-2xl">空间维度</h1>
          <p className="mt-1 text-muted-foreground text-sm">
            {space?.name || `空间 ${spaceId}`}
            {space?.goal ? ` · ${space.goal}` : ""} · 这个集团的线索、半条链、发现与关系，跨任务共享。
          </p>
        </div>
        <div className="flex flex-wrap gap-2">
          <Button variant="outline" onClick={() => void load()} disabled={loading}>
            刷新
          </Button>
          <Button variant="outline" asChild>
            <Link href="/function/tasks?create=1">创建任务</Link>
          </Button>
          <Button onClick={() => openNew()}>
            <Plus className="size-4" />
            新建记录
          </Button>
        </div>
      </div>

      {error && (
        <div role="alert" className="rounded-md border border-destructive p-3 text-destructive text-sm">
          {error}
        </div>
      )}
      {loading && <p className="text-muted-foreground text-sm">正在加载空间结论…</p>}

      {!loading && (
        <>
          {/* ── 结论层计数（资产不在其中） ── */}
          <section className="grid grid-cols-2 gap-3 md:grid-cols-4">
            <StatCard
              icon={GitBranch}
              label="半条链"
              value={chains.length}
              hint={`进行中 ${openChains.length}`}
              onClick={() => setTab("chains")}
              active={tab === "chains"}
            />
            <StatCard
              icon={Lightbulb}
              label="线索"
              value={clues.length}
              hint="影子资产 / 悬空 CNAME / 同款系统"
              onClick={() => setTab("clues")}
              active={tab === "clues"}
            />
            <StatCard
              icon={ShieldAlert}
              label="发现"
              value={findingTotal}
              hint={`高危及以上 ${highCount}`}
              onClick={() => setTab("findings")}
              active={tab === "findings"}
            />
            <StatCard
              icon={GitBranch}
              label="关系"
              value={relationTotal}
              hint={`任务 ${tasks.length}`}
              onClick={() => setTab("relations")}
              active={tab === "relations"}
            />
          </section>

          {/* ── 产出汇总：只给数字与入口，不列明细（明细在资产页） ── */}
          {(assetTotal > 0 || endpointTotal > 0 || parameterTotal > 0) && (
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1 rounded-md border bg-muted/40 px-3 py-2 text-sm">
              <span className="text-muted-foreground">
                本空间已归集：资产 <strong className="text-foreground">{assetTotal.toLocaleString()}</strong> · 接口{" "}
                <strong className="text-foreground">{endpointTotal.toLocaleString()}</strong> · 参数{" "}
                <strong className="text-foreground">{parameterTotal.toLocaleString()}</strong>
              </span>
              <Link href="/function/assets" className="inline-flex items-center gap-0.5 underline underline-offset-2">
                去资产页筛选 <ArrowUpRight className="size-3.5" />
              </Link>
            </div>
          )}

          {/* ── 筛选：任务 + 关键字（结论层共用） ── */}
          <div className="flex flex-wrap items-center gap-2">
            <select
              aria-label="按来源任务筛选"
              className={inputClass}
              value={taskFilter}
              onChange={(e) => setTaskFilter(e.target.value)}
            >
              <option value="">全部任务</option>
              {taskOptions.map(([id, name]) => (
                <option key={id} value={id}>
                  {name}
                </option>
              ))}
            </select>
            <Input
              aria-label="搜索结论"
              className="w-full md:w-72"
              placeholder="搜索标题、正文、漏洞类型"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
            />
            <label className="flex items-center gap-2 text-sm">
              <input type="checkbox" checked={onlyOpen} onChange={(e) => setOnlyOpen(e.target.checked)} />
              只看未完成
            </label>
            {(taskFilter || query || onlyOpen) && (
              <Button
                variant="ghost"
                size="sm"
                onClick={() => {
                  setTaskFilter("");
                  setQuery("");
                  setOnlyOpen(false);
                }}
              >
                清除筛选
              </Button>
            )}
          </div>

          {/* ── 分栏 ── */}
          <div role="tablist" aria-label="空间结论分栏" className="flex flex-wrap items-center gap-1 border-b pb-2">
            {tabs.map(({ key, label, count, icon: Icon }) => (
              <Button
                key={key}
                type="button"
                role="tab"
                aria-selected={tab === key}
                variant={tab === key ? "default" : "outline"}
                size="sm"
                onClick={() => setTab(key)}
              >
                <Icon className="size-3.5" strokeWidth={1.8} />
                <span className="ml-1">{label}</span>
                <span className="ml-1 text-xs opacity-70">{count}</span>
              </Button>
            ))}
            <Button
              type="button"
              role="tab"
              aria-selected={tab === "relations"}
              variant={tab === "relations" ? "default" : "outline"}
              size="sm"
              onClick={() => setTab("relations")}
            >
              <span>关系</span>
              <span className="ml-1 text-xs opacity-70">{relations.length}</span>
            </Button>
          </div>

          {/* 半条链 */}
          {tab === "chains" && (
            <section className="space-y-2">
              <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
                <button
                  type="button"
                  onClick={() => openNew("chain")}
                  className="flex min-h-28 flex-col items-center justify-center gap-2 rounded-lg border border-dashed p-3 text-muted-foreground transition-colors hover:border-primary/60 hover:text-foreground"
                >
                  <Plus className="size-5" />
                  <span className="text-sm">新建半条链</span>
                </button>
                {visibleChains.map((record) => {
                  const stats = chainStats(record);
                  const missing = missingPreview(record);
                  const next = firstNext(record);
                  return (
                    <button
                      key={record.id}
                      type="button"
                      onClick={() => openRecord(record)}
                      className="flex h-full w-full flex-col gap-2 rounded-lg border bg-card p-3 text-left transition-colors hover:border-primary/60 hover:bg-accent/40"
                    >
                      <div className="flex items-start justify-between gap-2">
                        <Badge variant={CLOSED_STATUS.has(record.status) ? "secondary" : "default"}>
                          {STATUS_LABELS[record.status] || record.status}
                        </Badge>
                        <Badge variant="outline">{EPISTEMIC_LABELS[record.epistemic] || record.epistemic}</Badge>
                      </div>
                      <p className="line-clamp-2 font-medium text-sm leading-snug">{displayTitle(record)}</p>
                      {stats.total > 0 && (
                        <div className="space-y-1">
                          <div className="flex items-center justify-between text-muted-foreground text-xs">
                            <span>
                              已有 {stats.done} · 缺失 {stats.todo}
                            </span>
                            <span>{stats.percent}%</span>
                          </div>
                          <div className="h-1 w-full overflow-hidden rounded-full bg-muted">
                            <div className="h-full bg-primary" style={{ width: `${stats.percent}%` }} />
                          </div>
                        </div>
                      )}
                      {missing && <p className="line-clamp-1 text-muted-foreground text-xs">缺：{missing}</p>}
                      {next && <p className="line-clamp-1 text-muted-foreground text-xs">下一步：{next}</p>}
                      <div className="mt-auto flex items-center justify-between pt-1 text-muted-foreground text-xs">
                        <span>{record.source_task_id ? `任务 #${record.source_task_id}` : "手工记录"}</span>
                        <span>{String(record.updated_at || "").slice(0, 10)}</span>
                      </div>
                    </button>
                  );
                })}
              </div>
              {!visibleChains.length && (
                <p className="text-muted-foreground text-sm">
                  还没有半条链。半条链记录「已打通哪几步、还缺什么、下一步接哪」——任务跑出的线索最容易变成半条链。
                </p>
              )}
            </section>
          )}

          {/* 线索 */}
          {tab === "clues" && (
            <section className="space-y-2">
              <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
                <button
                  type="button"
                  onClick={() => openNew("clue")}
                  className="flex min-h-28 flex-col items-center justify-center gap-2 rounded-lg border border-dashed p-3 text-muted-foreground transition-colors hover:border-primary/60 hover:text-foreground"
                >
                  <Plus className="size-5" />
                  <span className="text-sm">新建线索</span>
                </button>
                {visibleClues.map((record) => (
                  <button
                    key={record.id}
                    type="button"
                    onClick={() => openRecord(record)}
                    className="flex h-full w-full flex-col gap-2 rounded-lg border bg-card p-3 text-left transition-colors hover:border-primary/60 hover:bg-accent/40"
                  >
                    <div className="flex items-start justify-between gap-2">
                      <Badge variant="outline">{STATUS_LABELS[record.status] || record.status}</Badge>
                      <Badge variant="secondary">{EPISTEMIC_LABELS[record.epistemic] || record.epistemic}</Badge>
                    </div>
                    <p className="line-clamp-2 font-medium text-sm leading-snug">{displayTitle(record)}</p>
                    <p className="line-clamp-3 text-muted-foreground text-xs leading-relaxed">
                      {displaySummary(record)}
                    </p>
                    <div className="mt-auto flex items-center justify-between pt-1 text-muted-foreground text-xs">
                      <span>{record.source_task_id ? `任务 #${record.source_task_id}` : "手工记录"}</span>
                      <span>{String(record.updated_at || "").slice(0, 10)}</span>
                    </div>
                  </button>
                ))}
              </div>
              {!visibleClues.length && (
                <p className="text-muted-foreground text-sm">
                  还没有线索。影子资产、悬空 CNAME、同款系统扩散、可疑但未验证的入口都属于线索。
                </p>
              )}
            </section>
          )}

          {/* 发现（以 findings 表为准：有严重度、证据与流量包） */}
          {tab === "findings" && (
            <section className="space-y-2">
              <div className="divide-y rounded-md border">
                {visibleFindings.map((f) => (
                  <Link
                    key={f.id}
                    href={`/function/findings?id=${f.id}`}
                    className="flex flex-wrap items-start justify-between gap-3 p-3 hover:bg-muted/60"
                  >
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <Badge
                          variant={
                            f.severity === "high" || f.severity === "critical"
                              ? "destructive"
                              : f.severity === "medium"
                                ? "default"
                                : "secondary"
                          }
                        >
                          {SEVERITY_LABELS[f.severity] || f.severity || "unknown"}
                        </Badge>
                        <span className="font-medium text-sm">{f.summary || f.vulnclass || `发现 #${f.id}`}</span>
                      </div>
                      <p className="mt-1 text-muted-foreground text-xs">
                        {f.vulnclass || "未分类"} · 任务 {f.task_id || "—"} · {String(f.created_at || "").slice(0, 10)}
                      </p>
                    </div>
                    <span className="inline-flex items-center gap-0.5 text-muted-foreground text-xs">
                      证据 / 流量包 <ArrowUpRight className="size-3.5" />
                    </span>
                  </Link>
                ))}
                {!visibleFindings.length && (
                  <p className="p-6 text-center text-muted-foreground text-sm">
                    还没有发现。任务确认的漏洞会跨任务汇总到这里（含严重度、证据与关联流量包）。
                  </p>
                )}
              </div>
            </section>
          )}

          {/* 关系 */}
          {tab === "relations" && (
            <section className="space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <p className="text-muted-foreground text-sm">
                  关系两端只能是当前空间的结论记录；候选不等于确认，只有真验证过才标「已确认」。
                </p>
                <Button size="sm" onClick={() => openRelationDialog(null)} disabled={allRecords.length < 2}>
                  创建关系
                </Button>
              </div>
              {(["confirmed", "other"] as const).map((group) => {
                const rows = visibleRelations.filter((r) =>
                  group === "confirmed" ? r.status === "confirmed" : r.status !== "confirmed",
                );
                return (
                  <div key={group} className="space-y-2">
                    <h3 className="font-medium text-sm">
                      {group === "confirmed" ? "Confirmed · 已确认" : "候选及其他关系"}{" "}
                      <span className="text-muted-foreground">({rows.length})</span>
                    </h3>
                    {rows.map((relation) => (
                      <div
                        key={relation.id}
                        className="flex flex-wrap items-center gap-2 rounded-md border p-2.5 text-sm"
                      >
                        <span className="min-w-0 flex-1 break-words">
                          {recordName(relation.source_id)} → <strong>{relation.relation}</strong> →{" "}
                          {recordName(relation.target_id)}
                          {relation.description && (
                            <span className="block text-muted-foreground text-xs">{relation.description}</span>
                          )}
                        </span>
                        <Badge variant={relation.status === "confirmed" ? "default" : "outline"}>
                          {RELATION_STATUS_LABELS[relation.status] || relation.status}
                        </Badge>
                        <Button size="sm" variant="ghost" onClick={() => openRelationDialog(relation)}>
                          编辑
                        </Button>
                        <Button size="sm" variant="ghost" onClick={() => void removeRelation(relation.id)}>
                          删除
                        </Button>
                      </div>
                    ))}
                    {!rows.length && (
                      <p className="text-muted-foreground text-sm">
                        暂无{group === "confirmed" ? "已确认" : "候选"}关系。
                      </p>
                    )}
                  </div>
                );
              })}
            </section>
          )}

          {/* ── 任务进度（只给状态与产出，不列资产明细） ── */}
          <Card>
            <CardHeader className="flex flex-row items-center justify-between pb-2">
              <CardTitle className="text-sm">空间任务</CardTitle>
              <Button variant="link" size="sm" asChild>
                <Link href="/function/tasks">任务列表</Link>
              </Button>
            </CardHeader>
            <CardContent className="space-y-2">
              {tasks.length ? (
                tasks.map((t) => {
                  const taskId = String(t.id);
                  const taskChains = chains.filter((c) => String(c.source_task_id ?? "") === taskId).length;
                  const taskClues = clues.filter((c) => String(c.source_task_id ?? "") === taskId).length;
                  const taskFindings = findings.filter((f) => String(f.task_id ?? "") === taskId).length;
                  return (
                    <div
                      key={taskId}
                      className="flex flex-wrap items-center justify-between gap-2 rounded-md border p-2.5 text-sm"
                    >
                      <Link
                        href={`/function/tasks/detail?id=${encodeURIComponent(taskId)}`}
                        className="min-w-0 flex-1 truncate hover:underline"
                      >
                        #{taskId} {t.name || t.description || "未命名任务"}
                      </Link>
                      <span className="flex flex-wrap items-center gap-2 text-muted-foreground text-xs">
                        <span>半条链 {taskChains}</span>
                        <span>线索 {taskClues}</span>
                        <span>发现 {taskFindings}</span>
                      </span>
                      <Badge variant="secondary">{STATUS_LABELS[t.status || ""] || t.status || "—"}</Badge>
                    </div>
                  );
                })
              ) : (
                <p className="text-muted-foreground text-sm">当前空间暂无任务。</p>
              )}
            </CardContent>
          </Card>
        </>
      )}

      {/* ── 记录编辑（半条链 / 线索共用） ── */}
      <Dialog open={dialogOpen} onOpenChange={setDialogOpen}>
        <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-3xl">
          <DialogHeader>
            <DialogTitle>
              {draft.id ? `记录 #${draft.id}` : draft.kind === "chain" ? "新建半条链" : "新建线索"}
            </DialogTitle>
            <DialogDescription>
              半条链写「已有条件 / 缺失条件 / 失败尝试 /
              下一步」，是下一轮最该接着打的东西；线索写「发现了什么、为什么可疑」。 保存后跨任务长期保留。
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-5">
            <div className="grid gap-3 md:grid-cols-2">
              <div className="space-y-1">
                <span className="text-sm">标题</span>
                <Input aria-label="记录标题" value={draft.title} onChange={(e) => patch({ title: e.target.value })} />
              </div>
              <div className="space-y-1">
                <span className="text-sm">类型</span>
                <select
                  aria-label="记录类型"
                  className={`${inputClass} w-full`}
                  value={draft.kind}
                  onChange={(e) => patch({ kind: e.target.value as RecordKind })}
                >
                  {(["chain", "clue"] as RecordKind[]).map((k) => (
                    <option key={k} value={k}>
                      {KIND_LABELS[k]}
                    </option>
                  ))}
                </select>
              </div>
              <div className="space-y-1">
                <span className="text-sm">验证状态</span>
                <select
                  aria-label="验证状态"
                  className={`${inputClass} w-full`}
                  value={draft.status}
                  onChange={(e) => patch({ status: e.target.value })}
                >
                  {["open", "in_progress", "done", "closed", "rejected"].map((s) => (
                    <option key={s} value={s}>
                      {STATUS_LABELS[s] || s}
                    </option>
                  ))}
                </select>
              </div>
              <div className="space-y-1">
                <span className="text-sm">认知状态</span>
                <select
                  aria-label="认知状态"
                  className={`${inputClass} w-full`}
                  value={draft.epistemic}
                  onChange={(e) => patch({ epistemic: e.target.value })}
                >
                  {Object.entries(EPISTEMIC_LABELS).map(([value, label]) => (
                    <option key={value} value={value}>
                      {label}
                    </option>
                  ))}
                </select>
              </div>
              <div className="space-y-1 md:col-span-2">
                <span className="text-sm">来源任务（可选）</span>
                <select
                  aria-label="来源任务"
                  className={`${inputClass} w-full`}
                  value={draft.sourceTaskId}
                  onChange={(e) => patch({ sourceTaskId: e.target.value })}
                >
                  <option value="">手工记录（不关联任务）</option>
                  {taskOptions.map(([id, name]) => (
                    <option key={id} value={id}>
                      {name}
                    </option>
                  ))}
                </select>
              </div>
            </div>

            {draft.kind === "chain" && (
              <div className="space-y-4 rounded-md border p-3">
                <div className="flex items-center justify-between">
                  <p className="font-medium text-sm">半条链</p>
                  <span className="text-muted-foreground text-xs">
                    已有 {draft.verified.filter((v) => v.trim()).length} 项 · 缺失{" "}
                    {draft.missing.filter((v) => v.trim()).length} 项
                  </span>
                </div>
                <RowList
                  title="已有条件"
                  hint="已经验证成立的前提"
                  rows={draft.verified}
                  placeholder="例如：后台登录页存在且可访问"
                  onChange={(i, v) => editRow("verified", i, v)}
                  onAdd={() => addRow("verified")}
                  onRemove={(i) => removeRow("verified", i)}
                />
                <RowList
                  title="缺失条件"
                  hint="打通还缺哪一步"
                  rows={draft.missing}
                  placeholder="例如：缺少可用的高权限账号"
                  onChange={(i, v) => editRow("missing", i, v)}
                  onAdd={() => addRow("missing")}
                  onRemove={(i) => removeRow("missing", i)}
                />
                <div className="space-y-2">
                  <div className="flex items-baseline justify-between gap-2">
                    <p className="font-medium text-sm">失败尝试</p>
                    <span className="text-muted-foreground text-xs">试过什么、结果如何</span>
                  </div>
                  {draft.attempts.map((attempt, index) => (
                    // biome-ignore lint/suspicious/noArrayIndexKey: 尝试行按位置编辑
                    <div key={index} className="grid gap-2 md:grid-cols-[1fr_1fr_auto]">
                      <Input
                        aria-label={`尝试 ${index + 1} 动作`}
                        placeholder="尝试的动作"
                        value={attempt.action}
                        onChange={(e) => editAttempt(index, { action: e.target.value })}
                      />
                      <Input
                        aria-label={`尝试 ${index + 1} 结果`}
                        placeholder="结果 / 报错"
                        value={attempt.result}
                        onChange={(e) => editAttempt(index, { result: e.target.value })}
                      />
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        onClick={() => removeAttempt(index)}
                        disabled={draft.attempts.length <= 1}
                      >
                        删除
                      </Button>
                    </div>
                  ))}
                  <Button type="button" variant="outline" size="sm" onClick={addAttempt}>
                    增加一次尝试
                  </Button>
                </div>
                <RowList
                  title="下一步"
                  hint="接着该做什么"
                  rows={draft.next}
                  placeholder="例如：从演示号入口补一个账号，再试登录"
                  onChange={(i, v) => editRow("next", i, v)}
                  onAdd={() => addRow("next")}
                  onRemove={(i) => removeRow("next", i)}
                />
              </div>
            )}

            <div className="space-y-1">
              <span className="text-sm">正文</span>
              <Textarea
                aria-label="记录正文"
                className="min-h-28"
                placeholder="完整描述、请求响应、原文证据都可以放这里"
                value={draft.content}
                onChange={(e) => patch({ content: e.target.value })}
              />
            </div>

            {draft.id && (
              <div className="space-y-3 rounded-md border p-3">
                <p className="font-medium text-sm">关系（{relatedRelations.length}）</p>
                {relatedRelations.map((relation) => {
                  const outgoing = relation.source_id === draft.id;
                  const otherId = outgoing ? relation.target_id : relation.source_id;
                  return (
                    <div
                      key={relation.id}
                      className="flex flex-wrap items-center justify-between gap-2 rounded-md border p-2 text-sm"
                    >
                      <span>
                        {outgoing ? "→" : "←"} {recordName(otherId)} · {relation.relation}
                      </span>
                      <span className="flex items-center gap-2">
                        <Badge variant="outline">{RELATION_STATUS_LABELS[relation.status] || relation.status}</Badge>
                        <Button variant="ghost" size="sm" onClick={() => void removeRelation(relation.id)}>
                          删除
                        </Button>
                      </span>
                    </div>
                  );
                })}
                <div className="grid gap-2 md:grid-cols-[1fr_auto_auto]">
                  <select
                    aria-label="目标记录"
                    className={`${inputClass} w-full`}
                    value={relationTarget}
                    onChange={(e) => setRelationTarget(e.target.value)}
                  >
                    <option value="">选择目标记录…</option>
                    {allRecords
                      .filter((record) => record.id !== draft.id)
                      .map((record) => (
                        <option key={record.id} value={record.id}>
                          {KIND_LABELS[record.kind] || record.kind} · {displayTitle(record)}
                        </option>
                      ))}
                  </select>
                  <Input
                    aria-label="关系名称"
                    className="md:w-32"
                    value={relationName}
                    onChange={(e) => setRelationName(e.target.value)}
                  />
                  <select
                    aria-label="关系状态"
                    className={inputClass}
                    value={relationStatus}
                    onChange={(e) => setRelationStatus(e.target.value)}
                  >
                    {Object.entries(RELATION_STATUS_LABELS).map(([value, label]) => (
                      <option key={value} value={value}>
                        {label}
                      </option>
                    ))}
                  </select>
                </div>
                <Input
                  aria-label="关系说明"
                  placeholder="关系说明（可选）"
                  value={relationNote}
                  onChange={(e) => setRelationNote(e.target.value)}
                />
                <Button type="button" variant="outline" size="sm" onClick={() => void addRelationQuick()}>
                  添加关系
                </Button>
              </div>
            )}

            <div className="flex justify-end gap-2 border-t pt-3">
              {draft.id && (
                <Button variant="outline" onClick={() => void removeRecord()} disabled={saving}>
                  删除
                </Button>
              )}
              <Button onClick={() => void save()} disabled={saving}>
                {saving ? "保存中…" : saveButtonLabel(draft.id)}
              </Button>
            </div>
          </div>
        </DialogContent>
      </Dialog>

      {/* ── 关系编辑 ── */}
      <Dialog open={relationOpen} onOpenChange={setRelationOpen}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>{relationDraft.id ? "编辑关系" : "创建关系"}</DialogTitle>
            <DialogDescription>两端都必须是当前空间的结论记录；candidate 只表示候选。</DialogDescription>
          </DialogHeader>
          <div className="space-y-3">
            <div className="space-y-1">
              <span className="text-sm">起点</span>
              <select
                aria-label="关系起点"
                className={`${inputClass} w-full`}
                value={relationDraft.source_id}
                onChange={(e) => setRelationDraft({ ...relationDraft, source_id: e.target.value })}
              >
                <option value="">选择起点记录…</option>
                {allRecords.map((record) => (
                  <option key={record.id} value={record.id}>
                    {KIND_LABELS[record.kind] || record.kind} · {displayTitle(record)}
                  </option>
                ))}
              </select>
            </div>
            <div className="space-y-1">
              <span className="text-sm">终点</span>
              <select
                aria-label="关系终点"
                className={`${inputClass} w-full`}
                value={relationDraft.target_id}
                onChange={(e) => setRelationDraft({ ...relationDraft, target_id: e.target.value })}
              >
                <option value="">选择终点记录…</option>
                {allRecords.map((record) => (
                  <option key={record.id} value={record.id}>
                    {KIND_LABELS[record.kind] || record.kind} · {displayTitle(record)}
                  </option>
                ))}
              </select>
            </div>
            <div className="grid gap-3 md:grid-cols-2">
              <div className="space-y-1">
                <span className="text-sm">关系类型</span>
                <Input
                  aria-label="关系类型"
                  value={relationDraft.relation}
                  onChange={(e) => setRelationDraft({ ...relationDraft, relation: e.target.value })}
                />
              </div>
              <div className="space-y-1">
                <span className="text-sm">状态</span>
                <select
                  aria-label="关系状态"
                  className={`${inputClass} w-full`}
                  value={relationDraft.status}
                  onChange={(e) => setRelationDraft({ ...relationDraft, status: e.target.value })}
                >
                  {Object.entries(RELATION_STATUS_LABELS).map(([value, label]) => (
                    <option key={value} value={value}>
                      {label}
                    </option>
                  ))}
                </select>
              </div>
            </div>
            <div className="space-y-1">
              <span className="text-sm">说明</span>
              <Textarea
                aria-label="关系说明"
                className="min-h-20"
                placeholder="关系依据、证据记录 ID 或尚缺条件"
                value={relationDraft.description}
                onChange={(e) => setRelationDraft({ ...relationDraft, description: e.target.value })}
              />
            </div>
            <div className="flex justify-end gap-2 border-t pt-3">
              <Button variant="outline" onClick={() => setRelationOpen(false)} disabled={saving}>
                取消
              </Button>
              <Button onClick={() => void saveRelationDialog()} disabled={saving}>
                {saving ? "保存中…" : "保存关系"}
              </Button>
            </div>
          </div>
        </DialogContent>
      </Dialog>

      {space && (
        <p className="text-muted-foreground text-xs">
          记录与关系只属于空间 {space.name}（#{spaceId}）。资产 / 接口 / 参数的明细请到资产页查看。
        </p>
      )}
    </div>
  );
}

export default function Page() {
  return (
    <Suspense fallback={null}>
      <Dimensions />
    </Suspense>
  );
}
