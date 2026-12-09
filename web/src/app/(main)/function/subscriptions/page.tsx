"use client";

import type * as React from "react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import {
  Activity,
  AlertCircle,
  ChevronDown,
  ChevronRight,
  Copy,
  Loader2,
  Pencil,
  Play,
  Plus,
  RefreshCw,
  Search,
  Trash2,
  WandSparkles,
} from "lucide-react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";

import { TablePagination } from "@/components/table-pagination";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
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
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { usePermissions } from "@/hooks/use-permissions";
import { getSpaceId, useSpace } from "@/hooks/use-space";
import { assetSubscriptionsApi } from "@/lib/asset-subscriptions-api";
import type {
  AssetSubscription,
  AssetSubscriptionAssetsResponse,
  AssetSubscriptionInput,
  AssetSubscriptionPlugin,
  AssetSubscriptionPluginField,
  AssetSubscriptionRun,
  AssetSubscriptionTaskParams,
  SubscriptionPreviewAsset,
} from "@/lib/asset-subscriptions-types";

const DEFAULT_PAGE_SIZE = 20;
const SECRET_MASK = "********";
type Draft = {
  id?: string;
  cloneOf?: string;
  name: string;
  description: string;
  plugin: string;
  config: Record<string, unknown>;
  enabled: boolean;
  interval_seconds: number;
  auto_create_task: boolean;
  skip_reviewed: boolean;
  dedup_scope: "space" | "subscription";
  max_tasks_per_run: number;
  max_retries: number;
  retry_interval_seconds: number;
  task_params: AssetSubscriptionTaskParams;
};
type BatchMode = "interval" | "goal" | "timeout";

function blankDraft(plugin?: AssetSubscriptionPlugin): Draft {
  return {
    name: "",
    description: "",
    plugin: plugin?.key ?? "",
    config: { ...(plugin?.default_config ?? {}) },
    enabled: false,
    interval_seconds: 86400,
    auto_create_task: false,
    skip_reviewed: true,
    dedup_scope: "space",
    max_tasks_per_run: 10,
    max_retries: 0,
    retry_interval_seconds: 300,
    task_params: {
      description: "订阅扫描 · {{asset}}",
      goal: "对 {{asset}} 执行安全测试：覆盖全部接口，尽最大可能发现漏洞；仅测 RCE、SSRF、任意文件读取/包含、SQLi、未授权访问、认证绕过、XXE、SSTI、信息泄露、弱口令、权限提升、注册逻辑漏洞、账户接管；禁止 DDOS 及 DELETE/PUT/PATCH 等高危写入操作。",
      seed_first_intent: true,
      share_global_assets: false,
    },
  };
}

function draftFromSubscription(subscription: AssetSubscription, clone = false): Draft {
  return {
    ...(clone ? {} : { id: String(subscription.id) }),
    ...(clone ? { cloneOf: String(subscription.id) } : {}),
    name: clone ? `${subscription.name} (copy)` : subscription.name,
    description: subscription.description ?? "",
    plugin: subscription.plugin,
    config: { ...(subscription.config ?? {}) },
    enabled: clone ? false : !!subscription.enabled,
    interval_seconds: subscription.interval_seconds ?? 86400,
    auto_create_task: !!subscription.auto_create_task,
    skip_reviewed: subscription.skip_reviewed !== false,
    dedup_scope: subscription.dedup_scope === "subscription" ? "subscription" : "space",
    max_tasks_per_run: subscription.max_tasks_per_run ?? 10,
    max_retries: subscription.max_retries ?? 0,
    retry_interval_seconds: subscription.retry_interval_seconds ?? 300,
    task_params: supportedTaskParams(subscription.task_params),
  };
}

function errorMessage(error: unknown) {
  return error instanceof Error ? error.message : String(error);
}

function supportedTaskParams(raw: AssetSubscriptionTaskParams = {}): AssetSubscriptionTaskParams {
  return {
    ...(typeof raw.name === "string" ? { name: raw.name } : {}),
    ...(typeof raw.description === "string" ? { description: raw.description } : {}),
    ...(typeof raw.goal === "string" ? { goal: raw.goal } : {}),
    ...(typeof raw.llm_profile_id === "number" ? { llm_profile_id: raw.llm_profile_id } : {}),
    ...(typeof raw.timeout_seconds === "number" ? { timeout_seconds: raw.timeout_seconds } : {}),
    ...(typeof raw.egress === "string" ? { egress: raw.egress } : {}),
    seed_first_intent: raw.seed_first_intent !== false,
    share_global_assets: false,
  };
}

function displayDate(value?: string | null) {
  if (!value) return "—";
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString();
}

function fieldValue(value: unknown): string {
  if (value == null) return "";
  return typeof value === "string" ? value : JSON.stringify(value, null, 2);
}

function fieldControl(field: AssetSubscriptionPluginField, value: unknown, onChange: (value: unknown) => void) {
  const common = {
    id: `subscription-config-${field.key}`,
    value: fieldValue(value),
    placeholder: field.placeholder ?? "",
    onChange: (event: React.ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) => onChange(event.target.value),
    required: field.required,
  };
  if (field.type === "textarea" || field.type === "json") {
    return (
      <Textarea
        {...common}
        rows={field.type === "json" ? 5 : 3}
        className="font-mono text-xs"
        aria-label={field.label}
      />
    );
  }
  if (field.type === "number") return <Input {...common} type="number" step="any" aria-label={field.label} />;
  if (field.type === "password")
    return <Input {...common} type="password" autoComplete="new-password" aria-label={field.label} />;
  if (field.type === "url") return <Input {...common} type="url" aria-label={field.label} />;
  return <Input {...common} type="text" aria-label={field.label} />;
}

export default function AssetSubscriptionsPage() {
  const { t } = useTranslation();
  const { spaceId } = useSpace();
  const { ready: permissionsReady, has } = usePermissions();
  const canRead = permissionsReady && has("asset:read");
  const canWriteAssets = permissionsReady && has("asset:write");
  const canWriteTasks = permissionsReady && has("task:write");

  const [items, setItems] = useState<AssetSubscription[]>([]);
  const [itemsSpace, setItemsSpace] = useState("");
  const [total, setTotal] = useState(0);
  const [stats, setStats] = useState({ total: 0, enabled: 0, auto_create_task: 0, recent_new_assets: 0 });
  const [plugins, setPlugins] = useState<AssetSubscriptionPlugin[]>([]);
  const [search, setSearch] = useState("");
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(DEFAULT_PAGE_SIZE);
  const [loading, setLoading] = useState(false);
  const [refresh, setRefresh] = useState(0);
  const [selectedIds, setSelectedIds] = useState<Array<number | string>>([]);
  const listRequestId = useRef(0);
  const pluginsRequestId = useRef(0);

  const [sheetOpen, setSheetOpen] = useState(false);
  const [draft, setDraft] = useState<Draft>(() => blankDraft());
  const draftRef = useRef(draft);
  draftRef.current = draft;
  const [saving, setSaving] = useState(false);
  const [editorLoading, setEditorLoading] = useState(false);
  const editorRequestId = useRef(0);
  const [previewBusy, setPreviewBusy] = useState(false);
  const previewRequestId = useRef(0);
  const [preview, setPreview] = useState<{ assets: SubscriptionPreviewAsset[]; total: number; logs: string[] } | null>(
    null,
  );

  const [detail, setDetail] = useState<AssetSubscription | null>(null);
  const [detailSpace, setDetailSpace] = useState("");
  const [detailOpen, setDetailOpen] = useState(false);
  const [detailTab, setDetailTab] = useState("assets");
  const [assetRows, setAssetRows] = useState<AssetSubscriptionAssetsResponse>({
    items: [],
    total: 0,
    counts: { new: 0, task_created: 0, ignored: 0 },
  });
  const [assetQuery, setAssetQuery] = useState("");
  const [assetStatus, setAssetStatus] = useState("all");
  const [assetPage, setAssetPage] = useState(1);
  const [assetPageSize, setAssetPageSize] = useState(DEFAULT_PAGE_SIZE);
  const [assetLoading, setAssetLoading] = useState(false);
  const [assetSelection, setAssetSelection] = useState<number[]>([]);
  // 手工重测：勾上后连"已跳过"（已测过 / 已被其它订阅收录）的资产也允许建任务。
  const [includeIgnored, setIncludeIgnored] = useState(false);
  const [runs, setRuns] = useState<AssetSubscriptionRun[]>([]);
  const [runsTotal, setRunsTotal] = useState(0);
  const [runsPage, setRunsPage] = useState(1);
  const [runsPageSize, setRunsPageSize] = useState(DEFAULT_PAGE_SIZE);
  const [runsLoading, setRunsLoading] = useState(false);
  const [expandedRuns, setExpandedRuns] = useState<Set<string>>(new Set());
  const detailRequestId = useRef(0);

  const [batchMode, setBatchMode] = useState<BatchMode | null>(null);
  const [batchValue, setBatchValue] = useState("");
  const [batchBusy, setBatchBusy] = useState(false);
  const [deleteTarget, setDeleteTarget] = useState<AssetSubscription | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);

  const selectedPlugin = useMemo(() => plugins.find((plugin) => plugin.key === draft.plugin), [plugins, draft.plugin]);
  const currentItems = itemsSpace === spaceId ? items : [];
  const currentTotal = itemsSpace === spaceId ? total : 0;
  const currentStats =
    itemsSpace === spaceId ? stats : { total: 0, enabled: 0, auto_create_task: 0, recent_new_assets: 0 };

  useEffect(() => {
    const requestId = ++pluginsRequestId.current;
    if (!spaceId || !canRead) {
      setPlugins([]);
      return;
    }
    void assetSubscriptionsApi
      .plugins()
      .then((rows) => {
        if (requestId === pluginsRequestId.current && getSpaceId() === spaceId)
          setPlugins(Array.isArray(rows) ? rows : []);
      })
      .catch((error) => {
        if (requestId === pluginsRequestId.current && getSpaceId() === spaceId) toast.error(errorMessage(error));
      });
    return () => {
      pluginsRequestId.current += 1;
    };
  }, [spaceId, canRead]);

  useEffect(() => {
    const requestId = ++listRequestId.current;
    if (!spaceId || !canRead) {
      setItems([]);
      setItemsSpace("");
      setTotal(0);
      setStats({ total: 0, enabled: 0, auto_create_task: 0, recent_new_assets: 0 });
      setLoading(false);
      setSelectedIds([]);
      return;
    }
    setLoading(true);
    void assetSubscriptionsApi
      .list({ q: search.trim(), limit: pageSize, offset: (page - 1) * pageSize })
      .then((result) => {
        if (requestId !== listRequestId.current || getSpaceId() !== spaceId) return;
        setItems(result.items ?? []);
        setItemsSpace(spaceId);
        setTotal(result.total ?? 0);
        setStats(result.stats ?? { total: result.total ?? 0, enabled: 0, auto_create_task: 0, recent_new_assets: 0 });
        setSelectedIds([]);
      })
      .catch((error) => {
        if (requestId === listRequestId.current && getSpaceId() === spaceId) toast.error(errorMessage(error));
      })
      .finally(() => {
        if (requestId === listRequestId.current) setLoading(false);
      });
    return () => {
      listRequestId.current += 1;
    };
  }, [spaceId, canRead, search, page, pageSize, refresh]);

  useEffect(() => {
    editorRequestId.current += 1;
    previewRequestId.current += 1;
    setSheetOpen(false);
    setPreview(null);
    setDetailOpen(false);
    setDetail(null);
    setDetailSpace("");
  }, [spaceId]);

  useEffect(() => {
    if (detailSpace && detailSpace !== spaceId) {
      setDetailOpen(false);
      setDetail(null);
      setDetailSpace("");
    }
  }, [spaceId, detailSpace]);

  useEffect(() => {
    const requestId = ++detailRequestId.current;
    if (!detailOpen || !detail || detailSpace !== spaceId || !spaceId || !canRead) {
      setAssetRows({ items: [], total: 0, counts: { new: 0, task_created: 0, ignored: 0 } });
      setRuns([]);
      setRunsTotal(0);
      setAssetSelection([]);
      setAssetLoading(false);
      setRunsLoading(false);
      return;
    }
    if (detailTab === "assets") {
      setAssetLoading(true);
      void assetSubscriptionsApi
        .assets(detail.id, {
          q: assetQuery.trim(),
          status: assetStatus === "all" ? "" : assetStatus,
          limit: assetPageSize,
          offset: (assetPage - 1) * assetPageSize,
        })
        .then((result) => {
          if (requestId !== detailRequestId.current || getSpaceId() !== spaceId) return;
          setAssetRows({
            items: result.items ?? [],
            total: result.total ?? 0,
            counts: result.counts ?? { new: 0, task_created: 0, ignored: 0 },
          });
          setAssetSelection([]);
        })
        .catch((error) => {
          if (requestId === detailRequestId.current && getSpaceId() === spaceId) toast.error(errorMessage(error));
        })
        .finally(() => {
          if (requestId === detailRequestId.current) setAssetLoading(false);
        });
    } else {
      setRunsLoading(true);
      void assetSubscriptionsApi
        .runs(detail.id, { limit: runsPageSize, offset: (runsPage - 1) * runsPageSize })
        .then((result) => {
          if (requestId !== detailRequestId.current || getSpaceId() !== spaceId) return;
          setRuns(result.items ?? []);
          setRunsTotal(result.total ?? 0);
        })
        .catch((error) => {
          if (requestId === detailRequestId.current && getSpaceId() === spaceId) toast.error(errorMessage(error));
        })
        .finally(() => {
          if (requestId === detailRequestId.current) setRunsLoading(false);
        });
    }
    return () => {
      detailRequestId.current += 1;
    };
  }, [
    detailOpen,
    detail,
    detailTab,
    spaceId,
    canRead,
    assetQuery,
    assetStatus,
    assetPage,
    assetPageSize,
    runsPage,
    runsPageSize,
    refresh,
  ]);

  const refreshList = useCallback(() => setRefresh((value) => value + 1), []);
  const openCreate = useCallback(() => {
    setDraft(blankDraft(plugins[0]));
    setPreview(null);
    setSheetOpen(true);
  }, [plugins]);

  const openEditor = useCallback(
    async (row: AssetSubscription, clone = false) => {
      const requestId = ++editorRequestId.current;
      setEditorLoading(true);
      setPreview(null);
      setSheetOpen(true);
      try {
        const current = await assetSubscriptionsApi.get(row.id);
        if (requestId !== editorRequestId.current || getSpaceId() !== spaceId) return;
        setDraft(draftFromSubscription(current, clone));
      } catch (error) {
        if (requestId === editorRequestId.current) {
          setSheetOpen(false);
          toast.error(errorMessage(error));
        }
      } finally {
        if (requestId === editorRequestId.current) setEditorLoading(false);
      }
    },
    [spaceId],
  );

  const setConfigValue = (key: string, value: unknown) =>
    setDraft((current) => ({ ...current, config: { ...current.config, [key]: value } }));
  const switchPlugin = (key: string) => {
    const plugin = plugins.find((entry) => entry.key === key);
    setDraft((current) => ({
      ...current,
      plugin: key,
      cloneOf: key === current.plugin ? current.cloneOf : undefined,
      config: { ...(plugin?.default_config ?? {}) },
    }));
    setPreview(null);
  };

  const normalizedConfig = (): Record<string, unknown> => {
    const config = { ...draft.config };
    for (const field of selectedPlugin?.config_fields ?? []) {
      const raw = config[field.key];
      if (field.type === "json" && typeof raw === "string" && raw.trim()) {
        config[field.key] = JSON.parse(raw);
      } else if (field.type === "number" && raw !== "" && raw != null) {
        const number = Number(raw);
        if (!Number.isFinite(number)) throw new Error(t("assetSubscriptions.invalidNumber", { field: field.label }));
        config[field.key] = number;
      }
    }
    return config;
  };

  const makeInput = (): AssetSubscriptionInput => ({
    name: draft.name.trim(),
    description: draft.description.trim(),
    plugin: draft.plugin,
    config: normalizedConfig(),
    enabled: draft.enabled,
    interval_seconds: draft.interval_seconds,
    auto_create_task: draft.auto_create_task,
    skip_reviewed: draft.skip_reviewed,
    dedup_scope: draft.dedup_scope,
    task_params: supportedTaskParams(draft.task_params),
    max_tasks_per_run: draft.max_tasks_per_run,
    max_retries: draft.max_retries,
    retry_interval_seconds: draft.retry_interval_seconds,
    // clone_of 必须是数字：服务端按 *int64 解码，传 "12" 会被判为参数无效。
    ...(draft.cloneOf ? { clone_of: Number(draft.cloneOf) } : {}),
  });

  const saveDraft = async () => {
    if (!canWriteAssets || (draft.auto_create_task && !canWriteTasks) || !draft.name.trim() || !draft.plugin) return;
    setSaving(true);
    try {
      const payload = makeInput();
      if (draft.id) await assetSubscriptionsApi.update(draft.id, payload);
      else await assetSubscriptionsApi.create(payload);
      toast.success(draft.id ? t("assetSubscriptions.updated") : t("assetSubscriptions.created"));
      setSheetOpen(false);
      refreshList();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  const runPreview = async () => {
    const current = draftRef.current;
    if (!canWriteAssets || !current.plugin) return;
    const requestId = ++previewRequestId.current;
    const requestedSpace = spaceId;
    setPreviewBusy(true);
    setPreview(null);
    try {
      const config = { ...current.config };
      const schema = plugins.find((plugin) => plugin.key === current.plugin)?.config_fields ?? [];
      for (const field of schema) {
        const raw = config[field.key];
        if (field.type === "json" && typeof raw === "string" && raw.trim()) config[field.key] = JSON.parse(raw);
        else if (field.type === "number" && raw !== "" && raw != null) {
          const number = Number(raw);
          if (!Number.isFinite(number)) throw new Error(t("assetSubscriptions.invalidNumber", { field: field.label }));
          config[field.key] = number;
        }
      }
      const result = await assetSubscriptionsApi.preview({
        plugin: current.plugin,
        config,
        ...(current.id ? { subscription_id: current.id } : current.cloneOf ? { subscription_id: current.cloneOf } : {}),
      });
      if (requestId === previewRequestId.current && getSpaceId() === requestedSpace) {
        setPreview({
          assets: result.assets ?? [],
          total: result.total ?? result.assets?.length ?? 0,
          logs: result.logs ?? [],
        });
      }
    } catch (error) {
      if (requestId === previewRequestId.current && getSpaceId() === requestedSpace) toast.error(errorMessage(error));
    } finally {
      if (requestId === previewRequestId.current) setPreviewBusy(false);
    }
  };

  const updateSubscriptionFlag = async (
    row: AssetSubscription,
    key: "enabled" | "auto_create_task",
    value: boolean,
  ) => {
    if (
      !canWriteAssets ||
      (((key === "auto_create_task" && value) || (key === "enabled" && value && row.auto_create_task)) &&
        !canWriteTasks)
    )
      return;
    try {
      const payload: AssetSubscriptionInput = {
        name: row.name,
        description: row.description,
        plugin: row.plugin,
        config: { ...(row.config ?? {}) },
        enabled: key === "enabled" ? value : row.enabled,
        interval_seconds: row.interval_seconds,
        auto_create_task: key === "auto_create_task" ? value : row.auto_create_task,
        skip_reviewed: row.skip_reviewed !== false,
        dedup_scope: row.dedup_scope === "subscription" ? "subscription" : "space",
        task_params: supportedTaskParams(row.task_params),
        max_tasks_per_run: row.max_tasks_per_run,
        max_retries: row.max_retries,
        retry_interval_seconds: row.retry_interval_seconds,
      };
      await assetSubscriptionsApi.update(row.id, payload);
      toast.success(t("assetSubscriptions.updated"));
      refreshList();
    } catch (error) {
      toast.error(errorMessage(error));
    }
  };

  const runNow = async (row: AssetSubscription) => {
    if (!canWriteAssets || (row.auto_create_task && !canWriteTasks)) return;
    try {
      const result = await assetSubscriptionsApi.run(row.id);
      if (result.error) {
        toast.error(result.error);
        refreshList();
        return;
      }
      toast.success(
        t("assetSubscriptions.runDone", {
          found: result.assets_found,
          added: result.assets_new,
          tasks: result.tasks_created,
        }),
      );
      refreshList();
      if (detail?.id === row.id)
        setDetail({
          ...detail,
          last_run_at: new Date().toISOString(),
          last_run_status: "success",
          last_new_assets: result.assets_new,
        });
    } catch (error) {
      toast.error(errorMessage(error));
      refreshList();
    }
  };

  const deleteSubscription = async () => {
    if (!deleteTarget || !canWriteAssets) return;
    setDeleteBusy(true);
    try {
      await assetSubscriptionsApi.delete(deleteTarget.id);
      toast.success(t("assetSubscriptions.deleted"));
      setDeleteTarget(null);
      if (detail?.id === deleteTarget.id) setDetailOpen(false);
      refreshList();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setDeleteBusy(false);
    }
  };

  const applyBatch = async () => {
    if (!batchMode || !selectedIds.length || !canWriteAssets) return;
    setBatchBusy(true);
    try {
      let result: { updated: number };
      if (batchMode === "goal") result = await assetSubscriptionsApi.setTaskGoals(selectedIds, batchValue);
      else {
        const value = Number(batchValue);
        if (!Number.isFinite(value) || value < 0) throw new Error(t("assetSubscriptions.invalidNumber", { field: "" }));
        result =
          batchMode === "interval"
            ? await assetSubscriptionsApi.setIntervals(selectedIds, value)
            : await assetSubscriptionsApi.setTaskTimeouts(selectedIds, value);
      }
      toast.success(t("assetSubscriptions.batchDone", { count: result.updated }));
      setBatchMode(null);
      setBatchValue("");
      refreshList();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBatchBusy(false);
    }
  };

  const openDetail = (row: AssetSubscription) => {
    setDetail(row);
    setDetailSpace(spaceId);
    setAssetRows({ items: [], total: 0, counts: { new: 0, task_created: 0, ignored: 0 } });
    setRuns([]);
    setRunsTotal(0);
    setAssetSelection([]);
    setIncludeIgnored(false);
    setDetailOpen(true);
    setDetailTab("assets");
    setAssetQuery("");
    setAssetStatus("all");
    setAssetPage(1);
    setRunsPage(1);
    setExpandedRuns(new Set());
  };

  const toggleListId = (id: number | string, checked: boolean) =>
    setSelectedIds((current) =>
      checked ? [...new Set([...current, id])] : current.filter((value) => String(value) !== String(id)),
    );
  const selectCurrentPage = (checked: boolean) => setSelectedIds(checked ? currentItems.map((item) => item.id) : []);
  const visibleSelected =
    currentItems.length > 0 && currentItems.every((item) => selectedIds.some((id) => String(id) === String(item.id)));
  // 建任务接口认的是**关联行 id**（asset_subscription_assets.id），不是全局资产 id：
  // 一个资产可以被多个订阅收录，只有关联行才能表达"这个订阅的这一条被认领了"。
  const associationId = (asset: AssetSubscriptionAssetsResponse["items"][number]) => Number(asset.id);
  // 台账里"跳过"要能自解释：是已测过，还是被别的订阅先收录了。
  const skipReasonText = (asset: AssetSubscriptionAssetsResponse["items"][number]) => {
    if (asset.skip_reason === "reviewed") {
      return t("assetSubscriptions.skipReviewedBadge", {
        result: asset.asset_review_result || t("assetSubscriptions.skipReviewedUnknown"),
      });
    }
    if (asset.skip_reason === "other_subscription") {
      return t("assetSubscriptions.skipDuplicateBadge", { id: asset.duplicate_subscription_id ?? "?" });
    }
    return t(`assetSubscriptions.status.${asset.status}`, { defaultValue: asset.status });
  };
  const toggleAsset = (id: number, checked: boolean) => {
    if (!Number.isSafeInteger(id)) return;
    setAssetSelection((current) =>
      checked ? [...new Set([...current, id])].slice(0, 50) : current.filter((value) => value !== id),
    );
  };
  const selectableStatus = (status: string) => status === "new" || (includeIgnored && status === "ignored");
  const selectableAssets = assetRows.items.filter(
    (asset) => selectableStatus(asset.status) && Number.isSafeInteger(associationId(asset)),
  );
  const allNewVisibleSelected =
    selectableAssets.length > 0 &&
    selectableAssets.every((asset) => assetSelection.includes(associationId(asset)));
  const selectNewAssets = (checked: boolean) => {
    setAssetSelection((current) =>
      checked
        ? [...new Set([...current, ...selectableAssets.map(associationId)])].slice(0, 50)
        : current.filter((id) => !selectableAssets.some((asset) => associationId(asset) === id)),
    );
  };

  const createTasks = async () => {
    if (!detail || !canWriteAssets || !canWriteTasks || !assetSelection.length || assetSelection.length > 50) return;
    try {
      const result = await assetSubscriptionsApi.createTasks(detail.id, assetSelection, undefined, includeIgnored);
      const errors = result.errors ?? [];
      toast.success(t("assetSubscriptions.tasksCreated", { count: result.tasks_created }));
      if (errors.length) toast.error(errors.join("\n"));
      setAssetSelection([]);
      setRefresh((value) => value + 1);
    } catch (error) {
      toast.error(errorMessage(error));
    }
  };

  const changeTaskParam = (key: keyof AssetSubscriptionTaskParams, value: unknown) =>
    setDraft((current) => ({ ...current, task_params: { ...current.task_params, [key]: value } }));

  const allRunsForDetail = runs.map((run) => ({ ...run, id: String(run.id ?? run.run_id ?? "") }));
  const batchTitle =
    batchMode === "interval"
      ? t("assetSubscriptions.batchInterval")
      : batchMode === "timeout"
        ? t("assetSubscriptions.batchTimeout")
        : t("assetSubscriptions.batchGoal");

  if (!spaceId) {
    return (
      <div className="mx-auto flex max-w-4xl flex-col gap-2 p-6">
        <h1 className="text-2xl font-semibold">{t("assetSubscriptions.title")}</h1>
        <p className="text-muted-foreground">{t("assetSubscriptions.chooseSpace")}</p>
      </div>
    );
  }
  if (permissionsReady && !has("asset:read")) {
    return (
      <div className="mx-auto flex max-w-4xl items-center gap-2 p-6 text-muted-foreground">
        <AlertCircle className="size-4" />
        {t("assetSubscriptions.noPermission")}
      </div>
    );
  }

  return (
    <main className="mx-auto flex w-full max-w-[1600px] flex-col gap-5 p-4 md:p-6">
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight">{t("assetSubscriptions.title")}</h1>
          <p className="mt-1 text-sm text-muted-foreground">{t("assetSubscriptions.subtitle")}</p>
        </div>
        <Button onClick={openCreate} disabled={!canWriteAssets || !permissionsReady}>
          <Plus className="mr-2 size-4" />
          {t("assetSubscriptions.new")}
        </Button>
      </header>

      <section className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
        {(
          [
            ["total", t("assetSubscriptions.statTotal"), currentStats.total],
            ["enabled", t("assetSubscriptions.statEnabled"), currentStats.enabled],
            ["auto", t("assetSubscriptions.statAuto"), currentStats.auto_create_task],
            ["new", t("assetSubscriptions.statRecent"), currentStats.recent_new_assets],
          ] as const
        ).map(([key, label, value]) => (
          <Card key={key}>
            <CardContent className="flex items-center justify-between p-4">
              <span className="text-sm text-muted-foreground">{label}</span>
              <strong className="text-2xl tabular-nums">{value}</strong>
            </CardContent>
          </Card>
        ))}
      </section>

      <Card>
        <div className="flex flex-wrap items-center justify-between gap-3 border-b p-4">
          <div className="relative min-w-56 flex-1 sm:max-w-md">
            <Search className="absolute top-2.5 left-3 size-4 text-muted-foreground" />
            <Input
              className="pl-9"
              value={search}
              placeholder={t("assetSubscriptions.search")}
              onChange={(event) => {
                setSearch(event.target.value);
                setPage(1);
              }}
            />
          </div>
          <div className="flex flex-wrap gap-2">
            <Button variant="outline" size="sm" onClick={refreshList} disabled={loading}>
              <RefreshCw className={`mr-2 size-4 ${loading ? "animate-spin" : ""}`} />
              {t("assetSubscriptions.refresh")}
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={!canWriteAssets || selectedIds.length === 0}
              onClick={() => {
                setBatchMode("interval");
                setBatchValue("86400");
              }}
            >
              {t("assetSubscriptions.batchInterval")}
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={!canWriteAssets || selectedIds.length === 0}
              onClick={() => {
                setBatchMode("goal");
                setBatchValue("");
              }}
            >
              {t("assetSubscriptions.batchGoal")}
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={!canWriteAssets || selectedIds.length === 0}
              onClick={() => {
                setBatchMode("timeout");
                setBatchValue("1800");
              }}
            >
              {t("assetSubscriptions.batchTimeout")}
            </Button>
          </div>
        </div>
        <div className="overflow-x-auto">
          <table className="w-full min-w-[1050px] text-sm">
            <thead>
              <tr className="border-b text-left text-xs text-muted-foreground">
                <th className="w-10 px-4 py-3">
                  <Checkbox
                    checked={visibleSelected}
                    onCheckedChange={(checked) => selectCurrentPage(checked === true)}
                    aria-label={t("assetSubscriptions.selectPage")}
                  />
                </th>
                <th className="px-3 py-3">{t("assetSubscriptions.colSubscription")}</th>
                <th className="px-3 py-3">{t("assetSubscriptions.colPlugin")}</th>
                <th className="px-3 py-3">{t("assetSubscriptions.colInterval")}</th>
                <th className="px-3 py-3">{t("assetSubscriptions.colEnabled")}</th>
                <th className="px-3 py-3">{t("assetSubscriptions.colAuto")}</th>
                <th className="px-3 py-3">{t("assetSubscriptions.colLastRun")}</th>
                <th className="px-3 py-3">{t("assetSubscriptions.colNextRun")}</th>
                <th className="px-3 py-3 text-right">{t("assetSubscriptions.colActions")}</th>
              </tr>
            </thead>
            <tbody>
              {(loading || itemsSpace !== spaceId) && (
                <tr>
                  <td colSpan={9} className="p-10 text-center text-muted-foreground">
                    <Loader2 className="mr-2 inline size-4 animate-spin" />
                    {t("assetSubscriptions.loading")}
                  </td>
                </tr>
              )}
              {!loading && itemsSpace === spaceId && currentItems.length === 0 && (
                <tr>
                  <td colSpan={9} className="p-10 text-center text-muted-foreground">
                    {t("assetSubscriptions.empty")}
                  </td>
                </tr>
              )}
              {!loading &&
                itemsSpace === spaceId &&
                currentItems.map((row) => (
                  <tr key={String(row.id)} className="border-b last:border-0 hover:bg-muted/30">
                    <td className="px-4 py-3">
                      <Checkbox
                        checked={selectedIds.some((id) => String(id) === String(row.id))}
                        onCheckedChange={(checked) => toggleListId(row.id, checked === true)}
                        aria-label={t("assetSubscriptions.selectItem", { name: row.name })}
                      />
                    </td>
                    <td className="max-w-72 cursor-pointer px-3 py-3" onClick={() => openDetail(row)}>
                      <div className="font-medium hover:underline">{row.name}</div>
                      <div className="truncate text-xs text-muted-foreground">{row.description || "—"}</div>
                    </td>
                    <td className="px-3 py-3">
                      <Badge variant="secondary">
                        {plugins.find((plugin) => plugin.key === row.plugin)?.name ?? row.plugin}
                      </Badge>
                    </td>
                    <td className="px-3 py-3">
                      {t("assetSubscriptions.intervalValue", { value: row.interval_seconds })}
                    </td>
                    <td className="px-3 py-3">
                      <Switch
                        checked={row.enabled}
                        disabled={!canWriteAssets || (!canWriteTasks && !row.enabled && row.auto_create_task)}
                        onCheckedChange={(checked) => void updateSubscriptionFlag(row, "enabled", checked)}
                        aria-label={t("assetSubscriptions.enabledSwitch", { name: row.name })}
                      />
                    </td>
                    <td className="px-3 py-3">
                      <Switch
                        checked={row.auto_create_task}
                        disabled={!canWriteAssets || (!canWriteTasks && row.auto_create_task)}
                        onCheckedChange={(checked) => void updateSubscriptionFlag(row, "auto_create_task", checked)}
                        aria-label={t("assetSubscriptions.autoSwitch", { name: row.name })}
                      />
                    </td>
                    <td className="px-3 py-3">
                      <div className="flex items-center gap-2">
                        <Badge
                          variant={
                            row.last_run_status === "error"
                              ? "destructive"
                              : row.last_run_status === "success"
                                ? "default"
                                : "outline"
                          }
                        >
                          {row.last_run_status || t("assetSubscriptions.notRun")}
                        </Badge>
                        <span className="text-xs text-muted-foreground" title={row.last_run_error ?? ""}>
                          {displayDate(row.last_run_at)}
                        </span>
                      </div>
                      {row.last_run_error && (
                        <div className="mt-1 max-w-48 truncate text-xs text-destructive" title={row.last_run_error}>
                          {row.last_run_error}
                        </div>
                      )}
                    </td>
                    <td className="px-3 py-3 text-xs text-muted-foreground">{displayDate(row.next_run_at)}</td>
                    <td className="px-3 py-3">
                      <div className="flex justify-end gap-1">
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          disabled={!canWriteAssets || (row.auto_create_task && !canWriteTasks)}
                          title={t("assetSubscriptions.runNow")}
                          onClick={() => void runNow(row)}
                        >
                          <Play className="size-4" />
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          title={t("assetSubscriptions.viewDetails")}
                          onClick={() => openDetail(row)}
                        >
                          <Activity className="size-4" />
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          disabled={!canWriteAssets}
                          title={t("assetSubscriptions.edit")}
                          onClick={() => void openEditor(row)}
                        >
                          <Pencil className="size-4" />
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          disabled={!canWriteAssets}
                          title={t("assetSubscriptions.clone")}
                          onClick={() => void openEditor(row, true)}
                        >
                          <Copy className="size-4" />
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          disabled={!canWriteAssets}
                          title={t("assetSubscriptions.delete")}
                          onClick={() => setDeleteTarget(row)}
                        >
                          <Trash2 className="size-4" />
                        </Button>
                      </div>
                    </td>
                  </tr>
                ))}
            </tbody>
          </table>
        </div>
        <TablePagination
          page={page}
          pageSize={pageSize}
          total={currentTotal}
          onPageChange={setPage}
          onPageSizeChange={(size) => {
            setPageSize(size);
            setPage(1);
          }}
        />
      </Card>

      <Sheet
        open={sheetOpen}
        onOpenChange={(open) => {
          setSheetOpen(open);
          if (!open) editorRequestId.current += 1;
        }}
      >
        <SheetContent side="right" className="w-full overflow-y-auto sm:max-w-3xl">
          <SheetHeader className="border-b pr-12">
            <SheetTitle>
              {draft.id
                ? t("assetSubscriptions.editTitle")
                : draft.cloneOf
                  ? t("assetSubscriptions.cloneTitle")
                  : t("assetSubscriptions.newTitle")}
            </SheetTitle>
            <SheetDescription>{t("assetSubscriptions.editorHint")}</SheetDescription>
          </SheetHeader>
          {editorLoading ? (
            <div className="p-8 text-center text-muted-foreground">
              <Loader2 className="mr-2 inline size-4 animate-spin" />
              {t("assetSubscriptions.loading")}
            </div>
          ) : (
            <div className="flex flex-col gap-5 px-4 pb-4">
              <div className="grid gap-4 sm:grid-cols-2">
                <label className="flex flex-col gap-1.5 text-sm">
                  {t("assetSubscriptions.name")}
                  <Input
                    maxLength={120}
                    value={draft.name}
                    onChange={(event) => setDraft({ ...draft, name: event.target.value })}
                  />
                </label>
                <label className="flex flex-col gap-1.5 text-sm">
                  {t("assetSubscriptions.colPlugin")}
                  <Select value={draft.plugin || undefined} onValueChange={switchPlugin}>
                    <SelectTrigger className="w-full">
                      <SelectValue placeholder={t("assetSubscriptions.choosePlugin")} />
                    </SelectTrigger>
                    <SelectContent>
                      {plugins.map((plugin) => (
                        <SelectItem key={plugin.key} value={plugin.key}>
                          {plugin.name} ({plugin.key})
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </label>
              </div>
              <label className="flex flex-col gap-1.5 text-sm">
                {t("assetSubscriptions.description")}
                <Textarea
                  rows={2}
                  value={draft.description}
                  onChange={(event) => setDraft({ ...draft, description: event.target.value })}
                />
              </label>
              <section className="rounded-lg border p-4">
                <h3 className="mb-3 font-medium">{t("assetSubscriptions.pluginConfig")}</h3>
                {selectedPlugin?.config_fields?.length ? (
                  <div className="grid gap-4 sm:grid-cols-2">
                    {selectedPlugin.config_fields.map((field) => (
                      <label
                        key={field.key}
                        className={`flex flex-col gap-1.5 text-sm ${field.type === "textarea" || field.type === "json" ? "sm:col-span-2" : ""}`}
                        htmlFor={`subscription-config-${field.key}`}
                      >
                        <span>
                          {field.label}
                          {field.required ? " *" : ""}
                        </span>
                        {fieldControl(field, draft.config[field.key] ?? field.default ?? "", (value) =>
                          setConfigValue(field.key, value),
                        )}
                        {field.help && <small className="text-muted-foreground">{field.help}</small>}
                        {field.type === "password" && draft.config[field.key] === SECRET_MASK && (
                          <small className="text-muted-foreground">{t("assetSubscriptions.secretPreserved")}</small>
                        )}
                      </label>
                    ))}
                  </div>
                ) : (
                  <p className="text-sm text-muted-foreground">{t("assetSubscriptions.noPluginFields")}</p>
                )}
              </section>
              <div className="grid gap-4 sm:grid-cols-2">
                <label className="flex flex-col gap-1.5 text-sm">
                  {t("assetSubscriptions.intervalSeconds")}
                  <Input
                    type="number"
                    min={60}
                    max={2592000}
                    value={draft.interval_seconds}
                    onChange={(event) => setDraft({ ...draft, interval_seconds: Number(event.target.value) })}
                  />
                </label>
                <label className="flex flex-col gap-1.5 text-sm">
                  {t("assetSubscriptions.maxTasks")}
                  <Input
                    type="number"
                    min={0}
                    max={100}
                    value={draft.max_tasks_per_run}
                    onChange={(event) => setDraft({ ...draft, max_tasks_per_run: Number(event.target.value) })}
                  />
                </label>
                <label className="flex flex-col gap-1.5 text-sm">
                  {t("assetSubscriptions.maxRetries")}
                  <Input
                    type="number"
                    min={0}
                    max={10}
                    value={draft.max_retries}
                    onChange={(event) => setDraft({ ...draft, max_retries: Number(event.target.value) })}
                  />
                </label>
                <label className="flex flex-col gap-1.5 text-sm">
                  {t("assetSubscriptions.retryInterval")}
                  <Input
                    type="number"
                    min={60}
                    max={86400}
                    value={draft.retry_interval_seconds}
                    onChange={(event) => setDraft({ ...draft, retry_interval_seconds: Number(event.target.value) })}
                  />
                </label>
              </div>
              <div className="flex flex-wrap gap-6 rounded-lg border p-4">
                <label className="flex items-center gap-2 text-sm">
                  <Switch
                    checked={draft.enabled}
                    disabled={!canWriteAssets}
                    onCheckedChange={(checked) => setDraft({ ...draft, enabled: checked })}
                  />
                  {t("assetSubscriptions.enableSubscription")}
                </label>
                <label className="flex items-center gap-2 text-sm">
                  <Switch
                    checked={draft.auto_create_task}
                    disabled={!canWriteAssets || (!canWriteTasks && draft.auto_create_task)}
                    onCheckedChange={(checked) => setDraft({ ...draft, auto_create_task: checked })}
                  />
                  {t("assetSubscriptions.autoCreateTask")}
                </label>
                <label className="flex items-center gap-2 text-sm" title={t("assetSubscriptions.skipReviewedHint")}>
                  <Switch
                    checked={draft.skip_reviewed}
                    disabled={!canWriteAssets}
                    onCheckedChange={(checked) => setDraft({ ...draft, skip_reviewed: checked })}
                  />
                  {t("assetSubscriptions.skipReviewed")}
                </label>
                <label className="flex items-center gap-2 text-sm" title={t("assetSubscriptions.dedupScopeHint")}>
                  <Switch
                    checked={draft.dedup_scope === "space"}
                    disabled={!canWriteAssets}
                    onCheckedChange={(checked) =>
                      setDraft({ ...draft, dedup_scope: checked ? "space" : "subscription" })
                    }
                  />
                  {t("assetSubscriptions.dedupAcrossSubscriptions")}
                </label>
                <span className="self-center text-xs text-muted-foreground">
                  {t("assetSubscriptions.defaultsHint")}
                </span>
              </div>
              <details className="rounded-lg border p-4" open>
                <summary className="cursor-pointer font-medium">{t("assetSubscriptions.taskParams")}</summary>
                <p className="my-2 text-xs text-muted-foreground">{t("assetSubscriptions.taskParamsHint")}</p>
                <div className="grid gap-4 sm:grid-cols-2">
                  <label className="flex flex-col gap-1.5 text-sm">
                    {t("assetSubscriptions.taskNameTemplate")}
                    <Input
                      value={String(draft.task_params.name ?? "")}
                      onChange={(event) => changeTaskParam("name", event.target.value)}
                      placeholder="{{subscription}} · {{asset}}"
                    />
                  </label>
                  <label className="flex flex-col gap-1.5 text-sm">
                    {t("assetSubscriptions.llmProfileId")}
                    <Input
                      type="number"
                      min={1}
                      value={draft.task_params.llm_profile_id ?? ""}
                      onChange={(event) =>
                        changeTaskParam("llm_profile_id", event.target.value ? Number(event.target.value) : undefined)
                      }
                    />
                  </label>
                  <label className="flex flex-col gap-1.5 text-sm">
                    {t("assetSubscriptions.egress")}
                    <Input
                      value={String(draft.task_params.egress ?? "")}
                      onChange={(event) => changeTaskParam("egress", event.target.value)}
                    />
                  </label>
                  <label className="flex flex-col gap-1.5 text-sm">
                    {t("assetSubscriptions.timeoutSeconds")}
                    <Input
                      type="number"
                      min={1}
                      value={draft.task_params.timeout_seconds ?? ""}
                      onChange={(event) =>
                        changeTaskParam("timeout_seconds", event.target.value ? Number(event.target.value) : undefined)
                      }
                    />
                  </label>
                  <label className="flex flex-col gap-1.5 text-sm sm:col-span-2">
                    {t("assetSubscriptions.taskDescription")}
                    <Textarea
                      rows={3}
                      value={String(draft.task_params.description ?? "")}
                      onChange={(event) => changeTaskParam("description", event.target.value)}
                    />
                  </label>
                  <label className="flex flex-col gap-1.5 text-sm sm:col-span-2">
                    {t("assetSubscriptions.taskGoal")}
                    <Textarea
                      rows={5}
                      value={String(draft.task_params.goal ?? "")}
                      onChange={(event) => changeTaskParam("goal", event.target.value)}
                    />
                  </label>
                </div>
                <div className="mt-4 flex flex-wrap gap-5 text-sm">
                  <label className="flex items-center gap-2">
                    <Switch
                      checked={draft.task_params.seed_first_intent !== false}
                      onCheckedChange={(checked) => changeTaskParam("seed_first_intent", checked)}
                    />
                    {t("assetSubscriptions.seedFirstIntent")}
                  </label>
                  <label className="flex items-center gap-2 text-muted-foreground">
                    <Switch checked={false} disabled />
                    {t("assetSubscriptions.shareGlobalAssetsOff")}
                  </label>
                </div>
              </details>
              <section className="rounded-lg border p-4">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div>
                    <h3 className="font-medium">{t("assetSubscriptions.previewTitle")}</h3>
                    <p className="text-xs text-muted-foreground">{t("assetSubscriptions.previewHint")}</p>
                  </div>
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={!canWriteAssets || previewBusy || !draft.plugin}
                    onClick={() => void runPreview()}
                  >
                    {previewBusy ? (
                      <Loader2 className="mr-2 size-4 animate-spin" />
                    ) : (
                      <WandSparkles className="mr-2 size-4" />
                    )}
                    {t("assetSubscriptions.preview")}
                  </Button>
                </div>
                {preview && (
                  <div className="mt-4 space-y-3">
                    <p className="text-sm font-medium">
                      {t("assetSubscriptions.previewTotal", { total: preview.total })}
                    </p>
                    <div className="max-h-52 overflow-auto rounded border">
                      <table className="w-full text-xs">
                        <thead className="sticky top-0 bg-muted">
                          <tr>
                            <th className="p-2 text-left">{t("assetSubscriptions.assetType")}</th>
                            <th className="p-2 text-left">{t("assetSubscriptions.assetName")}</th>
                            <th className="p-2 text-left">{t("assetSubscriptions.assetKey")}</th>
                          </tr>
                        </thead>
                        <tbody>
                          {preview.assets.map((asset, index) => (
                            <tr key={`${asset.asset_key ?? asset.name ?? "asset"}-${index}`} className="border-t">
                              <td className="p-2">{String(asset.type ?? "—")}</td>
                              <td className="p-2">{String(asset.name ?? "—")}</td>
                              <td className="max-w-64 truncate p-2 font-mono">{String(asset.asset_key ?? "—")}</td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                    {preview.logs.length > 0 && (
                      <details>
                        <summary className="cursor-pointer text-sm">{t("assetSubscriptions.previewLogs")}</summary>
                        <pre className="mt-2 max-h-36 overflow-auto whitespace-pre-wrap rounded bg-muted p-3 text-xs">
                          {preview.logs.join("\n")}
                        </pre>
                      </details>
                    )}
                  </div>
                )}
              </section>
            </div>
          )}
          <SheetFooter className="sticky bottom-0 border-t bg-background">
            <Button variant="outline" onClick={() => setSheetOpen(false)}>
              {t("assetSubscriptions.cancel")}
            </Button>
            <Button
              onClick={() => void saveDraft()}
              disabled={
                !canWriteAssets ||
                (draft.auto_create_task && !canWriteTasks) ||
                saving ||
                editorLoading ||
                !draft.name.trim() ||
                !draft.plugin
              }
            >
              {saving && <Loader2 className="mr-2 size-4 animate-spin" />}
              {t("assetSubscriptions.save")}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>

      <Sheet open={detailOpen} onOpenChange={setDetailOpen}>
        <SheetContent side="right" className="w-full overflow-y-auto sm:max-w-5xl">
          <SheetHeader className="border-b pr-12">
            <SheetTitle>{detail?.name ?? t("assetSubscriptions.details")}</SheetTitle>
            <SheetDescription>{detail?.description || detail?.plugin || ""}</SheetDescription>
          </SheetHeader>
          <Tabs value={detailTab} onValueChange={setDetailTab} className="px-4 pb-4">
            <TabsList>
              <TabsTrigger value="assets">
                {t("assetSubscriptions.assetsTab")} ({assetRows.total || detail?.last_new_assets || 0})
              </TabsTrigger>
              <TabsTrigger value="runs">{t("assetSubscriptions.runsTab")}</TabsTrigger>
            </TabsList>
            <TabsContent value="assets" className="mt-4">
              <div className="mb-3 grid grid-cols-3 gap-2">
                {(
                  [
                    ["new", assetRows.counts.new],
                    ["task_created", assetRows.counts.task_created],
                    ["ignored", assetRows.counts.ignored],
                  ] as const
                ).map(([status, value]) => (
                  <Card key={status}>
                    <CardContent className="p-3">
                      <div className="text-xs text-muted-foreground">{t(`assetSubscriptions.status.${status}`)}</div>
                      <div className="text-xl font-semibold tabular-nums">{value}</div>
                      {status === "ignored" ? (
                        <div className="mt-1 text-[11px] text-muted-foreground">
                          {t("assetSubscriptions.skippedBreakdown", {
                            reviewed: assetRows.counts.skipped_reviewed ?? 0,
                            duplicate: assetRows.counts.skipped_duplicate ?? 0,
                          })}
                        </div>
                      ) : null}
                    </CardContent>
                  </Card>
                ))}
              </div>
              <div className="mb-3 flex flex-wrap items-center gap-2">
                <Input
                  className="min-w-48 flex-1"
                  value={assetQuery}
                  placeholder={t("assetSubscriptions.searchAssets")}
                  onChange={(event) => {
                    setAssetQuery(event.target.value);
                    setAssetPage(1);
                  }}
                />
                <Select
                  value={assetStatus}
                  onValueChange={(value) => {
                    setAssetStatus(value);
                    setAssetPage(1);
                  }}
                >
                  <SelectTrigger className="w-44">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">{t("assetSubscriptions.status.all")}</SelectItem>
                    <SelectItem value="new">{t("assetSubscriptions.status.new")}</SelectItem>
                    <SelectItem value="task_created">{t("assetSubscriptions.status.task_created")}</SelectItem>
                    <SelectItem value="ignored">{t("assetSubscriptions.status.ignored")}</SelectItem>
                  </SelectContent>
                </Select>
                <label className="flex items-center gap-2 text-xs text-muted-foreground">
                  <Checkbox
                    checked={includeIgnored}
                    disabled={!canWriteTasks}
                    onCheckedChange={(checked) => {
                      setIncludeIgnored(checked === true);
                      setAssetSelection([]);
                    }}
                    aria-label={t("assetSubscriptions.includeIgnored")}
                  />
                  {t("assetSubscriptions.includeIgnored")}
                </label>
                <Button
                  size="sm"
                  disabled={!canWriteAssets || !canWriteTasks || assetSelection.length === 0}
                  onClick={() => void createTasks()}
                >
                  {t("assetSubscriptions.createTasks", { count: assetSelection.length })}
                </Button>
              </div>
              <div className="overflow-x-auto rounded-md border">
                <table className="w-full min-w-[760px] text-sm">
                  <thead>
                    <tr className="border-b text-left text-xs text-muted-foreground">
                      <th className="w-10 px-3 py-2">
                        <Checkbox
                          checked={allNewVisibleSelected}
                          disabled={!canWriteTasks}
                          onCheckedChange={(checked) => selectNewAssets(checked === true)}
                          aria-label={t("assetSubscriptions.selectNewVisible")}
                        />
                      </th>
                      <th className="px-3 py-2">{t("assetSubscriptions.assetType")}</th>
                      <th className="px-3 py-2">{t("assetSubscriptions.assetName")}</th>
                      <th className="px-3 py-2">{t("assetSubscriptions.assetKey")}</th>
                      <th className="px-3 py-2">{t("assetSubscriptions.assetStatus")}</th>
                      <th className="px-3 py-2">{t("assetSubscriptions.taskId")}</th>
                      <th className="px-3 py-2">{t("assetSubscriptions.lastSeen")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {assetLoading && (
                      <tr>
                        <td colSpan={7} className="p-8 text-center text-muted-foreground">
                          <Loader2 className="mr-2 inline size-4 animate-spin" />
                          {t("assetSubscriptions.loading")}
                        </td>
                      </tr>
                    )}
                    {!assetLoading && assetRows.items.length === 0 && (
                      <tr>
                        <td colSpan={7} className="p-8 text-center text-muted-foreground">
                          {t("assetSubscriptions.noAssets")}
                        </td>
                      </tr>
                    )}
                    {!assetLoading &&
                      assetRows.items.map((asset) => {
                        const assocId = associationId(asset);
                        const selectable = selectableStatus(asset.status) && Number.isSafeInteger(assocId) && canWriteTasks;
                        return (
                          <tr key={String(asset.id)} className="border-b last:border-0">
                            <td className="px-3 py-2">
                              <Checkbox
                                checked={assetSelection.includes(assocId)}
                                disabled={!selectable}
                                onCheckedChange={(checked) => toggleAsset(assocId, checked === true)}
                                aria-label={t("assetSubscriptions.selectAsset", { name: asset.asset_name })}
                              />
                            </td>
                            <td className="px-3 py-2">{asset.asset_type}</td>
                            <td className="max-w-56 truncate px-3 py-2">{asset.asset_name}</td>
                            <td className="max-w-80 truncate px-3 py-2 font-mono text-xs" title={asset.asset_key}>
                              {asset.asset_key}
                            </td>
                            <td className="px-3 py-2">
                              <Badge
                                variant={
                                  asset.status === "new"
                                    ? "secondary"
                                    : asset.status === "ignored"
                                      ? "outline"
                                      : "default"
                                }
                                title={
                                  asset.status === "ignored"
                                    ? `${skipReasonText(asset)}${asset.asset_reviewed_at ? ` · ${displayDate(asset.asset_reviewed_at)}` : ""}`
                                    : undefined
                                }
                              >
                                {asset.status === "ignored" && asset.skip_reason
                                  ? skipReasonText(asset)
                                  : t(`assetSubscriptions.status.${asset.status}`, { defaultValue: asset.status })}
                              </Badge>
                            </td>
                            <td className="px-3 py-2">{asset.task_id ?? "—"}</td>
                            <td className="px-3 py-2 text-xs text-muted-foreground">{displayDate(asset.last_seen)}</td>
                          </tr>
                        );
                      })}
                  </tbody>
                </table>
              </div>
              {assetSelection.length >= 50 && (
                <p className="mt-2 text-xs text-muted-foreground">{t("assetSubscriptions.maxSelectedAssets")}</p>
              )}
              <TablePagination
                page={assetPage}
                pageSize={assetPageSize}
                total={assetRows.total}
                onPageChange={setAssetPage}
                onPageSizeChange={(size) => {
                  setAssetPageSize(size);
                  setAssetPage(1);
                }}
              />
            </TabsContent>
            <TabsContent value="runs" className="mt-4">
              <div className="space-y-2">
                {runsLoading && (
                  <p className="p-8 text-center text-muted-foreground">
                    <Loader2 className="mr-2 inline size-4 animate-spin" />
                    {t("assetSubscriptions.loading")}
                  </p>
                )}
                {!runsLoading && runs.length === 0 && (
                  <p className="p-8 text-center text-muted-foreground">{t("assetSubscriptions.noRuns")}</p>
                )}
                {!runsLoading &&
                  allRunsForDetail.map((run) => {
                    const expanded = expandedRuns.has(run.id);
                    const logs = run.logs?.join("\n") || run.log || "";
                    return (
                      <Card key={run.id}>
                        <CardContent className="p-0">
                          <button
                            type="button"
                            className="flex w-full flex-wrap items-center justify-between gap-3 p-4 text-left"
                            onClick={() =>
                              setExpandedRuns((current) => {
                                const next = new Set(current);
                                expanded ? next.delete(run.id) : next.add(run.id);
                                return next;
                              })
                            }
                          >
                            <span className="flex items-center gap-2">
                              {expanded ? <ChevronDown className="size-4" /> : <ChevronRight className="size-4" />}
                              <strong>{displayDate(run.started_at)}</strong>
                              <Badge
                                variant={
                                  run.status === "error"
                                    ? "destructive"
                                    : run.status === "success"
                                      ? "default"
                                      : "outline"
                                }
                              >
                                {t(`assetSubscriptions.runStatus.${run.status}`, { defaultValue: run.status })}
                              </Badge>
                              <Badge variant="outline">
                                {t(`assetSubscriptions.trigger.${run.trigger}`, { defaultValue: run.trigger })}
                              </Badge>
                            </span>
                            <span className="flex flex-wrap gap-3 text-xs text-muted-foreground">
                              <span>{t("assetSubscriptions.foundCount", { count: run.assets_found })}</span>
                              <span>{t("assetSubscriptions.newCount", { count: run.assets_new })}</span>
                              <span>{t("assetSubscriptions.taskCount", { count: run.tasks_created })}</span>
                            </span>
                          </button>
                          {expanded && (
                            <div className="border-t p-4">
                              {run.error && <p className="mb-2 text-sm text-destructive">{run.error}</p>}
                              <pre className="max-h-72 overflow-auto whitespace-pre-wrap rounded bg-muted p-3 text-xs">
                                {logs || t("assetSubscriptions.noLogs")}
                              </pre>
                            </div>
                          )}
                        </CardContent>
                      </Card>
                    );
                  })}
              </div>
              <TablePagination
                page={runsPage}
                pageSize={runsPageSize}
                total={runsTotal}
                onPageChange={setRunsPage}
                onPageSizeChange={(size) => {
                  setRunsPageSize(size);
                  setRunsPage(1);
                }}
              />
            </TabsContent>
          </Tabs>
        </SheetContent>
      </Sheet>

      <Dialog
        open={batchMode !== null}
        onOpenChange={(open) => {
          if (!open) setBatchMode(null);
        }}
      >
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>{batchTitle}</DialogTitle>
            <DialogDescription>
              {t("assetSubscriptions.batchDescription", { count: selectedIds.length })}
            </DialogDescription>
          </DialogHeader>
          {batchMode === "goal" ? (
            <Textarea
              rows={5}
              value={batchValue}
              onChange={(event) => setBatchValue(event.target.value)}
              placeholder={t("assetSubscriptions.taskGoal")}
            />
          ) : (
            <label className="flex flex-col gap-1.5 text-sm">
              {batchMode === "interval"
                ? t("assetSubscriptions.intervalSeconds")
                : t("assetSubscriptions.timeoutSeconds")}
              <Input
                type="number"
                min={batchMode === "interval" ? 60 : 1}
                value={batchValue}
                onChange={(event) => setBatchValue(event.target.value)}
              />
            </label>
          )}
          <DialogFooter>
            <Button variant="outline" onClick={() => setBatchMode(null)}>
              {t("assetSubscriptions.cancel")}
            </Button>
            <Button
              onClick={() => void applyBatch()}
              disabled={batchBusy || !canWriteAssets || (batchMode === "goal" && !batchValue.trim())}
            >
              {batchBusy && <Loader2 className="mr-2 size-4 animate-spin" />}
              {t("assetSubscriptions.apply")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <Dialog
        open={deleteTarget !== null}
        onOpenChange={(open) => {
          if (!open) setDeleteTarget(null);
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{t("assetSubscriptions.deleteTitle")}</DialogTitle>
            <DialogDescription>
              {t("assetSubscriptions.deleteConfirm", { name: deleteTarget?.name ?? "" })}
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setDeleteTarget(null)}>
              {t("assetSubscriptions.cancel")}
            </Button>
            <Button variant="destructive" onClick={() => void deleteSubscription()} disabled={deleteBusy}>
              {deleteBusy && <Loader2 className="mr-2 size-4 animate-spin" />}
              {t("assetSubscriptions.delete")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </main>
  );
}
