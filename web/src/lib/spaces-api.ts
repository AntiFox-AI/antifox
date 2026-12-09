import { TOKEN_KEY } from "@/lib/auth";

export type Space = { id: string; name: string; goal: string; description: string };

/** 空间卡片上的统计（与各页面同口径：漏洞数不含 AI 判否的）。 */
export type SpaceStat = {
  space_id: number;
  assets: number;
  /** 已被 LLM 测过的资产数（与总览"测试覆盖"同口径）。 */
  tested: number;
  tasks: number;
  findings: number;
  input_tokens: number;
  output_tokens: number;
  tokens: number;
  xss_running: boolean;
  task_running: boolean;
  /** 真正在跑的 AI 任务数（不含 XSS 扫描）。 */
  running_tasks: number;
  /** xss 或引擎任一在跑 → 卡片打「任务进行中」水印。 */
  running: boolean;
};
// 空间只存跨任务可复用的结论：线索、半条链、发现，以及它们指向的资产锚点。
// 任务过程里的 fact/note/task/evidence 不再进入空间（历史数据由后端标记为 legacy）。
export const RECORD_KINDS = ["clue", "chain", "finding", "asset", "endpoint", "parameter"] as const;
export type RecordKind = (typeof RECORD_KINDS)[number];
export type ResearchRecord = {
  id: string;
  space_id: string;
  kind: RecordKind;
  title: string;
  content: string;
  status: string;
  epistemic: string;
  source_task_id?: string;
  source_node_id?: string;
  source_asset_id?: string | number;
  context?: Record<string, unknown>;
  conditions?: unknown;
  attempts?: unknown;
  next_steps?: unknown;
  revision?: number;
  [key: string]: unknown;
};
export type SpaceRelation = {
  id: string;
  source_id: string;
  target_id: string;
  relation: string;
  status: string;
  description: string;
  [key: string]: unknown;
};
export type SpaceTask = {
  id: string;
  name?: string;
  description?: string;
  status?: string;
  created_at?: string;
};
export type SpaceFinding = {
  id: number;
  task_id: string;
  vulnclass: string;
  severity: string;
  summary: string;
  created_at: string;
};
export type SpaceAsset = {
  id: number;
  type: string;
  title: string;
  url: string;
  domain: string;
  ip: string;
  task_ids: number[];
  created_at: string;
};
export type SpaceOverview = {
  counts?: Record<string, number>;
  records_by_kind?: Record<string, number>;
  records_by_status?: Record<string, number>;
  tasks_by_status?: Record<string, number>;
  findings_by_severity?: Record<string, number>;
  assets_by_type?: Record<string, number>;
  open_chains?: ResearchRecord[];
  candidates?: SpaceRelation[];
  recent_records?: ResearchRecord[];
  tasks?: SpaceTask[];
  findings?: SpaceFinding[];
  assets?: SpaceAsset[];
  [key: string]: unknown;
};
/** token 用量（任务 run + 对话 run 求和）。 */
export type TokenUsage = {
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
};
/** 跨空间总览看板数据（/api/overview/global）。 */
export type GlobalOverview = {
  totals: {
    spaces: number; assets: number; tested: number; untested_p0: number;
    findings: number; tasks: number; running_tasks: number; chains: number; clues: number;
    tokens?: TokenUsage;
  };
  spaces: GlobalSpaceMetrics[];
  recent_findings: GlobalFinding[];
};
export type GlobalSpaceMetrics = {
  id: string; name: string; goal: string;
  assets: number; tested: number; findings: number;
  tasks: number; running: number; p0_left: number;
  chains: number; clues: number;
  by_priority?: Record<string, number>;
  tasks_by_status?: Record<string, number>;
  tokens?: TokenUsage;
};
export type GlobalFinding = {
  id: string; space_id: string; space: string;
  severity: string; vulnclass: string; summary: string; created_at: string;
};

async function request<T>(path: string, method = "GET", body?: unknown): Promise<T> {
  const token = typeof window === "undefined" ? "" : localStorage.getItem(TOKEN_KEY);
  const response = await fetch(`/api/spaces${path}`, {
    method,
    headers: {
      "Content-Type": "application/json",
      ...(token ? { Authorization: `Bearer ${token}` } : {}),
      ...(path.split("/")[1] ? { "X-Space-ID": decodeURIComponent(path.split("/")[1].split("?")[0]) } : {}),
    },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
  });
  const refreshed = response.headers.get("X-Refresh-Token");
  if (refreshed) {
    localStorage.setItem(TOKEN_KEY, refreshed);
    // biome-ignore lint/suspicious/noDocumentCookie: Match the existing API client's sliding token renewal and same-origin SSE cookie.
    document.cookie = `${TOKEN_KEY}=${encodeURIComponent(refreshed)}; path=/; max-age=604800; SameSite=Lax`;
  }
  if (response.status === 204) return undefined as T;
  const data = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(data.error || `请求失败 (${response.status})`);
  const normalize = (value: unknown): unknown => {
    if (Array.isArray(value)) return value.map(normalize);
    if (!value || typeof value !== "object") return value;
    return Object.fromEntries(
      Object.entries(value).map(([key, item]) => {
        if (["context", "conditions", "attempts", "next_steps"].includes(key)) return [key, item];
        const isId = [
          "id",
          "space_id",
          "source_id",
          "target_id",
          "source_task_id",
          "source_node_id",
          "source_asset_id",
        ].includes(key);
        if (isId && typeof item === "number") return [key, String(item)];
        return [key, normalize(item)];
      }),
    );
  };
  return normalize(data) as T;
}
function list<T>(data: T[] | Record<string, unknown>, key: string): T[] {
  return Array.isArray(data) ? data : ((data.items || data[key]) as T[]) || [];
}
async function allPages<T>(url: string, key: string, extraQuery = ""): Promise<T[]> {
  const result: T[] = [];
  let offset = 0;
  for (;;) {
    const data = await request<T[] | { items?: T[]; total?: number; limit?: number; [key: string]: unknown }>(
      `${url}?limit=200&offset=${offset}${extraQuery ? `&${extraQuery}` : ""}`,
    );
    const rows = list<T>(data, key);
    result.push(...rows);
    if (
      Array.isArray(data) ||
      !rows.length ||
      (typeof data.total === "number" ? result.length >= data.total : rows.length < (data.limit || 200))
    )
      break;
    offset += rows.length;
  }
  return result;
}
const path = (id: string) => `/${encodeURIComponent(id)}`;
// 总览接口挂在 /api/overview 下，不在 /api/spaces 前缀内，所以单独发请求。
// 只读一次小聚合结果（几 KB），不需要分页。
async function requestGlobal<T>(path = "/api/overview/global", method = "GET", body?: unknown): Promise<T> {
  const token = typeof window === "undefined" ? "" : localStorage.getItem(TOKEN_KEY);
  const response = await fetch(path, {
    method,
    headers: {
      ...(token ? { Authorization: `Bearer ${token}` } : {}),
      ...(body === undefined ? {} : { "Content-Type": "application/json" }),
    },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
  });
  const data = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(data.error || `请求失败 (${response.status})`);
  return data as T;
}

/** 全空间任务批量暂停/继续（总览页一键操作）。 */
export type GlobalTaskControlResult = {
  action: "pause" | "resume";
  changed: number;
  skipped: number;
  ids: string[];
};

export const spacesApi = {
  globalOverview: () => requestGlobal<GlobalOverview>(),
  controlAllTasks: (action: "pause" | "resume") =>
    requestGlobal<GlobalTaskControlResult>("/api/overview/tasks/control", "POST", { action }),
  list: () => request<Space[] | { spaces: Space[] }>("").then((r) => list<Space>(r, "spaces")),
  // 空间卡片统计（资产/漏洞/token/运行态），一次拿全部空间。
  stats: () =>
    request<{ stats: SpaceStat[] }>("/stats").then((r) => r.stats ?? []),
  create: (body: Partial<Space>) => request<Space>("", "POST", body),
  get: (id: string) => request<Space>(path(id)),
  update: (id: string, body: Partial<Space>) => request<Space>(path(id), "PUT", body),
  remove: (id: string) => request(path(id), "DELETE"),
  overview: (id: string) => request<SpaceOverview>(`${path(id)}/overview`),
  // kind 过滤走服务端：空间里资产镜像动辄上万条，不带 kind 拉全量会让页面卡死。
  // 只按结论类型（chain/clue）拉，才是一屏几十条的量级。
  records: (id: string, kind?: string) =>
    allPages<ResearchRecord>(`${path(id)}/records`, "records", kind ? `kind=${encodeURIComponent(kind)}` : ""),
  record: (id: string, record: string) => request<ResearchRecord>(`${path(id)}/records${path(record)}`),
  saveRecord: (id: string, record: string | undefined, body: Partial<ResearchRecord>) =>
    request<ResearchRecord>(`${path(id)}/records${record ? path(record) : ""}`, record ? "PUT" : "POST", {
      ...body,
      source_task_id: body.source_task_id ? Number(body.source_task_id) || null : null,
      source_node_id: body.source_node_id ? Number(body.source_node_id) || null : null,
      source_asset_id: body.source_asset_id ? Number(body.source_asset_id) || null : null,
    }),
  deleteRecord: (id: string, record: string) => request(`${path(id)}/records${path(record)}`, "DELETE"),
  relations: (id: string) => allPages<SpaceRelation>(`${path(id)}/relations`, "relations"),
  saveRelation: (id: string, relation: string | undefined, body: Partial<SpaceRelation>) =>
    request<SpaceRelation>(`${path(id)}/relations${relation ? path(relation) : ""}`, relation ? "PUT" : "POST", {
      ...body,
      source_id: Number(body.source_id),
      target_id: Number(body.target_id),
    }),
  deleteRelation: (id: string, relation: string) => request(`${path(id)}/relations${path(relation)}`, "DELETE"),
};
