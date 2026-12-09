"use client";
import { useCallback, useEffect, useState } from "react";

import { useRouter } from "next/navigation";

import { CpuIcon, LayersIcon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { SpaceRunningStamps } from "@/components/space-running-stamp";
import { useSpace } from "@/hooks/use-space";
import { type Space, type SpaceStat, spacesApi } from "@/lib/spaces-api";
import { cn } from "@/lib/utils";

const blank = { name: "", goal: "", description: "" };

// 与总览一致的 token 展示口径（万/亿），避免两处一个显示 1651.2M 一个显示 16.5 亿。
function formatTokens(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "0";
  if (n >= 1e8) return `${(n / 1e8).toFixed(2)} 亿`;
  if (n >= 1e4) return `${(n / 1e4).toFixed(1)} 万`;
  return n.toLocaleString();
}
export default function SpacesPage() {
  const router = useRouter();
  const { spaceId, setSpaceId } = useSpace();
  const [spaces, setSpaces] = useState<Space[]>([]);
  // 卡片统计（资产/漏洞/token/运行态）。拿不到就只显示空间名，不挡住进入。
  const [stats, setStats] = useState<Record<string, SpaceStat>>({});
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [editing, setEditing] = useState<Space | null | undefined>(undefined);
  const [form, setForm] = useState(blank);
  const [deleting, setDeleting] = useState<Space | null>(null);
  const [confirmName, setConfirmName] = useState("");
  const [busy, setBusy] = useState(false);
  const load = useCallback(async () => {
    setLoading(true);
    try {
      const [list, st] = await Promise.all([
        spacesApi.list(),
        spacesApi.stats().catch(() => [] as SpaceStat[]),
      ]);
      setSpaces(list);
      setStats(Object.fromEntries(st.map((x) => [String(x.space_id), x])));
      setError("");
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setLoading(false);
    }
  }, []);
  useEffect(() => {
    void load();
  }, [load]);
  // 只轮询统计，不重拉空间列表：卡片上的"任务进行中"水印要能自己亮起来/灭下去。
  useEffect(() => {
    const timer = setInterval(() => {
      void spacesApi
        .stats()
        .then((st) => setStats(Object.fromEntries(st.map((x) => [String(x.space_id), x]))))
        .catch(() => undefined);
    }, 15000);
    return () => clearInterval(timer);
  }, []);
  async function save() {
    if (!form.name.trim()) {
      toast.error("请填写空间名称");
      return;
    }
    setBusy(true);
    try {
      if (editing) await spacesApi.update(editing.id, form);
      else await spacesApi.create(form);
      setEditing(undefined);
      await load();
      window.dispatchEvent(new CustomEvent("antifox:space-change", { detail: { spaceId } }));
      toast.success("空间已保存");
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function remove() {
    if (!deleting) return;
    setBusy(true);
    try {
      await spacesApi.remove(deleting.id);
      setSpaceId(spaceId === deleting.id ? "" : spaceId);
      setDeleting(null);
      await load();
      toast.success("空间及所属数据已删除");
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const statOf = (id: string) => stats[String(id)];

  return (
    <div className="space-y-6">
      <div className="flex items-start justify-between gap-4">
        <div>
          <h1 className="font-semibold text-2xl">研究空间</h1>
          <p className="mt-1 text-muted-foreground text-sm">
            先创建空间，再进入空间创建任务；研究记录与关系在空间内独立管理。
          </p>
        </div>
        <Button
          onClick={() => {
            setEditing(null);
            setForm(blank);
          }}
        >
          新建空间
        </Button>
      </div>
      {error && (
        <div role="alert" className="rounded-md border border-destructive p-4 text-destructive">
          {error}
          <Button variant="link" onClick={load}>
            重试
          </Button>
        </div>
      )}
      {loading && <p className="text-muted-foreground">加载中…</p>}
      {!loading && !spaces.length && !error && (
        <Card>
          <CardContent className="py-12 text-center text-muted-foreground">
            还没有研究空间。点击“新建空间”开始。
          </CardContent>
        </Card>
      )}
      {!loading && spaces.length > 0 && (
        <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
          {spaces.map((s) => {
            // 卡片统计在这里取一次，供水印与三个指标共用。
            const st = statOf(s.id);
            return (
            <Card
              key={s.id}
              className="relative overflow-hidden transition-colors hover:border-primary/40"
            >
              {/* AI 测试与 XSS 扫描是两个独立状态，各自一枚章（与总览共用组件）。 */}
              <SpaceRunningStamps xssRunning={!!st?.xss_running} aiRunning={!!st?.task_running} />

              <CardHeader className="relative z-10 pb-2">
                <div className="flex items-start justify-between gap-2">
                  <div className="min-w-0">
                    <CardTitle className="flex items-center gap-2 truncate text-base">
                      <LayersIcon className="size-4 shrink-0 text-muted-foreground" />
                      {s.name}
                      {spaceId === s.id ? (
                        <span className="font-normal text-primary text-xs">当前</span>
                      ) : null}
                    </CardTitle>
                    {s.goal ? (
                      <p className="mt-1 line-clamp-1 text-muted-foreground text-xs">{s.goal}</p>
                    ) : null}
                  </div>
                </div>
              </CardHeader>

              <CardContent className="relative z-10 space-y-3 pt-0">
                {/* 覆盖进度条：与总览同口径（reviewed_at 非空 = 已测），
                    否则会出现"总览 40%、这里 30%"让人不敢信。 */}
                {st ? (
                  <div className="space-y-1">
                    <div className="flex items-baseline justify-between text-xs">
                      <span className="text-muted-foreground">测试覆盖</span>
                      <span className="font-mono tabular-nums">
                        {st.tested.toLocaleString()} / {st.assets.toLocaleString()}
                        <span className="ml-1 text-muted-foreground">
                          ({st.assets > 0 ? ((st.tested / st.assets) * 100).toFixed(1) : "0.0"}%)
                        </span>
                      </span>
                    </div>
                    <div className="h-1.5 overflow-hidden rounded-full bg-muted">
                      <div
                        className="h-full rounded-full bg-emerald-500 transition-all"
                        style={{ width: `${st.assets > 0 ? Math.min(100, (st.tested / st.assets) * 100) : 0}%` }}
                      />
                    </div>
                  </div>
                ) : null}

                {/* 指标栅格：与总览空间卡片同样的"小标签 + 粗数字"排版。 */}
                {st ? (
                  <div className="grid grid-cols-2 gap-x-4 gap-y-1.5 text-xs sm:grid-cols-4">
                    <div>
                      <span className="text-muted-foreground">资产</span>
                      <div className="font-semibold tabular-nums">{st.assets.toLocaleString()}</div>
                    </div>
                    <div>
                      <span className="text-muted-foreground">漏洞</span>
                      <div
                        className={cn(
                          "font-semibold tabular-nums",
                          st.findings > 0 && "text-red-600 dark:text-red-400",
                        )}
                      >
                        {st.findings.toLocaleString()}
                      </div>
                    </div>
                    <div>
                      <span className="text-muted-foreground">任务</span>
                      <div className="font-semibold tabular-nums">
                        {/* 只统计 AI 任务：XSS 扫描有自己的盖章和徽标，
                            混进来会让"任务 1 运行中"在没有 AI 任务时也出现。 */}
                        {st.task_running ? (
                          <span className="text-emerald-600 dark:text-emerald-400">
                            {st.running_tasks} 运行中
                          </span>
                        ) : (
                          st.tasks
                        )}
                      </div>
                    </div>
                    <div>
                      <span className="text-muted-foreground">已测</span>
                      <div className="font-semibold tabular-nums">{st.tested.toLocaleString()}</div>
                    </div>
                  </div>
                ) : null}

                {st && st.tokens > 0 ? (
                  <div className="flex items-center gap-1.5 text-muted-foreground text-xs">
                    <CpuIcon className="size-3" />
                    <span className="font-mono tabular-nums">{formatTokens(st.tokens)} tokens</span>
                  </div>
                ) : null}

                {st?.xss_running || st?.task_running ? (
                  <div className="flex flex-wrap items-center gap-1.5">
                    {st?.task_running ? (
                      <Badge
                        variant="outline"
                        className="border-violet-500/40 bg-violet-500/10 text-[10px] text-violet-600 dark:text-violet-400"
                      >
                        AI 测试中
                      </Badge>
                    ) : null}
                    {st?.xss_running ? (
                      <Badge
                        variant="outline"
                        className="border-emerald-500/40 bg-emerald-500/10 text-[10px] text-emerald-600 dark:text-emerald-400"
                      >
                        XSS 扫描中
                      </Badge>
                    ) : null}
                  </div>
                ) : null}

                {s.description ? (
                  <p className="line-clamp-2 whitespace-pre-wrap text-muted-foreground text-xs">
                    {s.description}
                  </p>
                ) : null}
                <div className="flex flex-wrap gap-2">
                  <Button
                    size="sm"
                    onClick={() => {
                      setSpaceId(s.id);
                      // 进空间默认落在仪表盘：那里是任务/资产/漏洞的进度总览，
                      // 比直接跳「空间维度」（结论层）更符合"进来先看进展"的预期。
                      router.push(`/dashboard?space=${encodeURIComponent(s.id)}`);
                    }}
                  >
                    进入
                  </Button>
                  <Button
                    size="sm"
                    variant="outline"
                    onClick={() => {
                      setEditing(s);
                      setForm({ name: s.name, goal: s.goal || "", description: s.description || "" });
                    }}
                  >
                    编辑
                  </Button>
                  <Button
                    size="sm"
                    variant="ghost"
                    onClick={() => {
                      setDeleting(s);
                      setConfirmName("");
                    }}
                  >
                    删除
                  </Button>
                </div>
              </CardContent>
            </Card>
            );
          })}
        </div>
      )}
      <Dialog
        open={editing !== undefined}
        onOpenChange={(o) => {
          if (!o) setEditing(undefined);
        }}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>{editing ? "编辑空间" : "新建空间"}</DialogTitle>
            <DialogDescription>名称用于识别空间，目标与描述用于保留研究上下文。</DialogDescription>
          </DialogHeader>
          <form
            className="space-y-4"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
          >
            <label htmlFor="space-name" className="block space-y-2">
              <span>名称 *</span>
              <Input
                id="space-name"
                required
                maxLength={200}
                value={form.name}
                onChange={(e) => setForm({ ...form, name: e.target.value })}
              />
            </label>
            <label htmlFor="space-goal" className="block space-y-2">
              <span>研究目标</span>
              <Textarea
                id="space-goal"
                value={form.goal}
                onChange={(e) => setForm({ ...form, goal: e.target.value })}
              />
            </label>
            <label htmlFor="space-description" className="block space-y-2">
              <span>描述</span>
              <Textarea
                id="space-description"
                value={form.description}
                onChange={(e) => setForm({ ...form, description: e.target.value })}
              />
            </label>
            <Button type="submit" disabled={busy}>
              {busy ? "保存中…" : "保存空间"}
            </Button>
          </form>
        </DialogContent>
      </Dialog>
      <Dialog
        open={!!deleting}
        onOpenChange={(o) => {
          if (!o) setDeleting(null);
        }}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>删除空间「{deleting?.name}」</DialogTitle>
            <DialogDescription>
              将删除此空间及所属任务、研究记录、记录关系、资产、证据和报告。其他空间的数据保留。此操作完成后不会恢复。
            </DialogDescription>
          </DialogHeader>
          <label htmlFor="space-delete-confirm" className="space-y-2">
            <span className="text-sm">输入完整空间名称确认</span>
            <Input id="space-delete-confirm" value={confirmName} onChange={(e) => setConfirmName(e.target.value)} />
          </label>
          <Button variant="destructive" disabled={busy || confirmName !== deleting?.name} onClick={remove}>
            {busy ? "删除中…" : "确认删除空间及所属数据"}
          </Button>
        </DialogContent>
      </Dialog>
    </div>
  );
}
