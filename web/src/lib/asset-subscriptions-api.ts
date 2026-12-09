import { apiHttp } from "@/lib/api";
import type {
  AssetSubscription,
  AssetSubscriptionAssetsResponse,
  AssetSubscriptionExecution,
  AssetSubscriptionInput,
  AssetSubscriptionList,
  AssetSubscriptionPlugin,
  AssetSubscriptionPreview,
  AssetSubscriptionRunsResponse,
} from "@/lib/asset-subscriptions-types";

const ROOT = "/asset-subscriptions";
const get = <T>(path: string) => apiHttp<T>(path);
const post = <T>(path: string, body: unknown) => apiHttp<T>(path, { method: "POST", body: JSON.stringify(body) });
const put = <T>(path: string, body: unknown) => apiHttp<T>(path, { method: "PUT", body: JSON.stringify(body) });
const patch = <T>(path: string, body: unknown) => apiHttp<T>(path, { method: "PATCH", body: JSON.stringify(body) });
const del = <T>(path: string) => apiHttp<T>(path, { method: "DELETE" });

function query(values: Record<string, string | number | undefined>) {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(values)) {
    if (value !== undefined && value !== "") params.set(key, String(value));
  }
  const value = params.toString();
  return value ? `?${value}` : "";
}

/**
 * Keep masked secret fields in the request: the server recognizes ******** as
 * "preserve the stored value". Empty strings remain intact so a secret can be
 * explicitly cleared. Never replace the mask with a submitted literal secret.
 */
export function assetSubscriptionPayload(input: AssetSubscriptionInput): AssetSubscriptionInput {
  return { ...input, config: { ...input.config } };
}

export const assetSubscriptionsApi = {
  plugins: () => get<AssetSubscriptionPlugin[]>(`${ROOT}/plugins`),
  list: (params: { q?: string; limit: number; offset: number }) =>
    get<AssetSubscriptionList>(`${ROOT}${query(params)}`),
  get: (id: number | string) => get<AssetSubscription>(`${ROOT}/${encodeURIComponent(String(id))}`),
  create: (input: AssetSubscriptionInput) => post<AssetSubscription>(ROOT, assetSubscriptionPayload(input)),
  update: (id: number | string, input: AssetSubscriptionInput) =>
    put<AssetSubscription>(`${ROOT}/${encodeURIComponent(String(id))}`, assetSubscriptionPayload(input)),
  delete: (id: number | string) => del<void>(`${ROOT}/${encodeURIComponent(String(id))}`),
  run: (id: number | string) => post<AssetSubscriptionExecution>(`${ROOT}/${encodeURIComponent(String(id))}/run`, {}),
  preview: (body: { plugin: string; config: Record<string, unknown>; subscription_id?: number | string }) =>
    post<AssetSubscriptionPreview>(`${ROOT}/preview`, body),
  assets: (id: number | string, params: { q?: string; status?: string; limit: number; offset: number }) =>
    get<AssetSubscriptionAssetsResponse>(`${ROOT}/${encodeURIComponent(String(id))}/assets${query(params)}`),
  allAssets: (params: { q?: string; status?: string; limit: number; offset: number }) =>
    get<AssetSubscriptionAssetsResponse>(`${ROOT}/assets${query(params)}`),
  runs: (id: number | string, params: { limit: number; offset: number }) =>
    get<AssetSubscriptionRunsResponse>(`${ROOT}/${encodeURIComponent(String(id))}/runs${query(params)}`),
  allRuns: (params: { limit: number; offset: number }) =>
    get<AssetSubscriptionRunsResponse>(`${ROOT}/runs${query(params)}`),
  setIntervals: (ids: Array<number | string>, interval_seconds: number) =>
    patch<{ updated: number }>(`${ROOT}/interval`, { ids, interval_seconds }),
  setTaskGoals: (ids: Array<number | string>, goal: string) =>
    patch<{ updated: number }>(`${ROOT}/task-goal`, { ids, goal }),
  setTaskTimeouts: (ids: Array<number | string>, timeout_seconds: number) =>
    patch<{ updated: number }>(`${ROOT}/task-timeout`, { ids, timeout_seconds }),
  createTasks: (id: number | string, ids: number[], task_params?: Record<string, unknown>, includeIgnored = false) =>
    post<{ tasks_created: number; task_ids: string[]; errors: string[] }>(
      `${ROOT}/${encodeURIComponent(String(id))}/tasks`,
      { ids, ...(task_params ? { task_params } : {}), ...(includeIgnored ? { include_ignored: true } : {}) },
    ),
};
