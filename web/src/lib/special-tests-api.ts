import { apiHttp } from "@/lib/api";

export type SpecialTestStatus =
  | "draft"
  | "ready"
  | "collecting"
  | "running"
  | "finished"
  | "stopped"
  | "error"
  | string;

export type SpecialTestCollector = {
  plugin: string;
  config: Record<string, unknown>;
  query_template: string;
  enabled: boolean;
};

export type SpecialTest = {
  id: number;
  name: string;
  vuln_name: string;
  severity: string;
  description: string;
  scope_syntax: string;
  collector_plugin: string;
  collector_config: Record<string, unknown>;
  collector_query_template: string;
  collectors: SpecialTestCollector[];
  poc_kind: string;
  poc_script_name: string;
  poc_script_path: string;
  poc_script_sha256: string;
  poc_config: Record<string, unknown>;
  model_profile_id: number;
  llm_judge: boolean;
  concurrency: number;
  rate_limit: number;
  timeout_ms: number;
  max_retries: number;
  status: SpecialTestStatus;
  created_at: string;
  updated_at: string;
  asset_total: number;
  asset_tested: number;
  asset_hit: number;
  last_run_status: string;
  last_run_at?: string | null;
};

export type SpecialTestAsset = {
  id: number;
  test_id: number;
  asset_key: string;
  host: string;
  port: number;
  root_domain: string;
  source: string;
  url: string;
  status: string;
  tool_probe: Record<string, unknown>;
  llm_verdict: Record<string, unknown>;
  evidence_dir: string;
  finding_id: number;
  attempts: number;
  tested_at?: string | null;
  created_at: string;
};

export type SpecialTestCandidate = {
  id: number;
  test_id: number;
  run_id: number;
  asset_key: string;
  host: string;
  port: number;
  root_domain: string;
  source: string;
  state: string;
  payload: Record<string, unknown>;
  created_at: string;
};

export type SpecialTestRun = {
  id: number;
  test_id: number;
  kind: string;
  trigger: string;
  status: string;
  total: number;
  done: number;
  hit: number;
  clean: number;
  unreachable: number;
  errors: number;
  log: string;
  started_at: string;
  finished_at?: string | null;
};

export type CollectJob = {
  test_id: number;
  run_id?: number;
  state: string;
  started_at?: number;
  finished_at?: number;
  roots_total: number;
  roots_done: number;
  found: number;
  new: number;
  duplicate: number;
  excluded: number;
  invalid: number;
  failed: number;
  last_line: string;
  err?: string;
  logs: string[];
};

export type ScanJob = {
  test_id: number;
  run_id?: number;
  state: string;
  started_at?: number;
  finished_at?: number;
  total: number;
  done: number;
  hit: number;
  clean: number;
  unreachable: number;
  errors: number;
  current: string;
  last_line: string;
  err?: string;
  logs: string[];
};

const ROOT = "/special-tests";
const get = <T>(p: string) => apiHttp<T>(p);
const post = <T>(p: string, body?: unknown) => apiHttp<T>(p, { method: "POST", body: body ? JSON.stringify(body) : undefined });
const put = <T>(p: string, body?: unknown) => apiHttp<T>(p, { method: "PUT", body: body ? JSON.stringify(body) : undefined });
const del = <T>(p: string, body?: unknown) => apiHttp<T>(p, { method: "DELETE", body: body ? JSON.stringify(body) : undefined });

function query(v: Record<string, string | number | undefined>) {
  const p = new URLSearchParams();
  for (const [k, val] of Object.entries(v)) {
    if (val !== undefined && val !== "" && val !== 0) p.set(k, String(val));
  }
  return p.size ? `?${p.toString()}` : "";
}

export type PluginField = {
  key: string;
  label: string;
  type: string;
  placeholder?: string;
  help?: string;
  required?: boolean;
  default?: unknown;
};
export type Plugin = {
  key: string;
  name: string;
  description?: string;
  builtin?: boolean;
  config_fields?: PluginField[];
  default_config?: Record<string, unknown>;
};

export const specialTestsApi = {
  list: (params: { q?: string; limit: number; offset: number }) =>
    get<{ items: SpecialTest[]; total: number }>(`${ROOT}${query(params)}`),
  create: (input: Partial<SpecialTest>) => post<SpecialTest>(ROOT, input),
  get: (id: number) =>
    get<{
      test: SpecialTest;
      asset_counts: Record<string, number>;
      candidate_counts: Record<string, number>;
      runs: SpecialTestRun[];
    }>(`${ROOT}/${id}`),
  update: (id: number, input: Partial<SpecialTest>) => put<SpecialTest>(`${ROOT}/${id}`, input),
  remove: (id: number) => del<void>(`${ROOT}/${id}`),
  plugins: () => get<Plugin[]>(`${ROOT}/plugins`),

  importAssets: (id: number, text: string) =>
    post<{ inserted: number; duplicates: number; invalid: number; invalid_samples: string[] }>(`${ROOT}/${id}/assets/import`, { text }),
  assets: (id: number, params: { status?: string; q?: string; limit: number; offset: number }) =>
    get<{ items: SpecialTestAsset[]; total: number; counts: Record<string, number> }>(`${ROOT}/${id}/assets${query(params)}`),
  deleteAssets: (id: number, ids: number[]) => del<{ deleted: number }>(`${ROOT}/${id}/assets`, { ids }),

  collect: (id: number) => post<{ collect: CollectJob }>(`${ROOT}/${id}/collect`, {}),
  collectStatus: (id: number) => get<{ collect: CollectJob }>(`${ROOT}/${id}/collect/status`),
  collectStop: (id: number) => post<{ collect: CollectJob }>(`${ROOT}/${id}/collect/stop`, {}),
  candidates: (id: number, params: { state?: string; limit: number; offset: number }) =>
    get<{ items: SpecialTestCandidate[]; total: number; counts: Record<string, number> }>(`${ROOT}/${id}/collect/candidates${query(params)}`),
  confirmCandidates: (id: number) =>
    post<{ inserted: number; asset_counts: Record<string, number> }>(`${ROOT}/${id}/collect/confirm`, {}),

  getPoc: (id: number) =>
    get<{ poc_kind: string; poc_config: Record<string, unknown>; poc_script_name: string; poc_script_text: string; poc_script_sha256: string }>(`${ROOT}/${id}/poc`),
  savePoc: (id: number, body: { poc_kind: string; poc_config?: Record<string, unknown>; poc_script_name?: string; poc_script_text?: string }) =>
    put<SpecialTest>(`${ROOT}/${id}/poc`, body),
  uploadPoc: async (id: number, file: File) => {
    // 文本上传：读成文本交给 savePoc，避免 multipart 与统一 JSON 请求头冲突。
    const text = await file.text();
    const saved = await put<SpecialTest>(`${ROOT}/${id}/poc`, {
      poc_kind: "python",
      poc_script_name: file.name,
      poc_script_text: text,
    });
    return { test: saved, sha256: saved.poc_script_sha256, size: text.length };
  },
  testPoc: (id: number, target: string) =>
    post<{
      status: string;
      hit?: boolean;
      inconclusive?: boolean;
      err?: string;
      title?: string;
      evidence?: string;
      detail?: Record<string, unknown>;
      exit_code?: number;
      stdout?: string;
      stderr?: string;
      duration_ms?: number;
    }>(`${ROOT}/${id}/poc/test`, { target }),

  run: (id: number, opts?: { mode?: string; ids?: number[] }) =>
    post<{ scan: ScanJob }>(`${ROOT}/${id}/run`, opts ?? {}),
  stop: (id: number) => post<{ scan: ScanJob }>(`${ROOT}/${id}/stop`, {}),
  status: (id: number) => get<{ collect: CollectJob; scan: ScanJob }>(`${ROOT}/${id}/status`),
  results: (id: number, params: { status?: string; q?: string; limit: number; offset: number }) =>
    get<{ items: SpecialTestAsset[]; total: number; counts: Record<string, number> }>(`${ROOT}/${id}/results${query(params)}`),
  runs: (id: number, params: { limit: number; offset: number }) =>
    get<{ items: SpecialTestRun[]; total: number }>(`${ROOT}/${id}/runs${query(params)}`),
  models: (id: number) => get<{ models: { id: number; name: string; model: string }[]; selected_profile_id: number }>(`${ROOT}/${id}/models`),
  setModel: (id: number, profile_id: number) => post<{ ok: boolean }>(`${ROOT}/${id}/models`, { profile_id }),
};

export const specialEvidencePath = (id: number) => `${ROOT}/${id}/evidence`;
export const specialExportPath = (id: number) => `${ROOT}/${id}/export`;
