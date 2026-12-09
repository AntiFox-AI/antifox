export type SubscriptionPluginFieldType = "text" | "password" | "number" | "url" | "textarea" | "json" | string;

export type AssetSubscriptionPluginField = {
  key: string;
  label: string;
  type: SubscriptionPluginFieldType;
  placeholder?: string;
  help?: string;
  required?: boolean;
  default?: unknown;
};

export type AssetSubscriptionPlugin = {
  key: string;
  name: string;
  description?: string;
  builtin?: boolean;
  config_fields?: AssetSubscriptionPluginField[];
  default_config?: Record<string, unknown>;
};

/** Parameters supported by the current task creation API. */
export type AssetSubscriptionTaskParams = {
  name?: string;
  description?: string;
  goal?: string;
  llm_profile_id?: number;
  timeout_seconds?: number;
  egress?: string;
  seed_first_intent?: boolean;
  share_global_assets?: false;
  [key: string]: unknown;
};

export type AssetSubscription = {
  id: number | string;
  space_id: number | string;
  name: string;
  description: string;
  plugin: string;
  config: Record<string, unknown>;
  enabled: boolean;
  interval_seconds: number;
  auto_create_task: boolean;
  /** 已测过（assets.reviewed_at 非空）的资产不再自动建任务 */
  skip_reviewed?: boolean;
  /** space=同空间内任一订阅收录过就算重复（默认）；subscription=各订阅独立 */
  dedup_scope?: "space" | "subscription" | string;
  task_params: AssetSubscriptionTaskParams;
  max_tasks_per_run: number;
  max_retries: number;
  retry_interval_seconds: number;
  retry_attempt?: number;
  last_run_at?: string | null;
  last_run_status?: "" | "running" | "success" | "error" | string;
  last_run_error?: string | null;
  last_new_assets?: number | null;
  next_run_at?: string | null;
  created_at?: string;
  updated_at?: string;
};

export type AssetSubscriptionStats = {
  total: number;
  enabled: number;
  auto_create_task: number;
  recent_new_assets: number;
};

export type AssetSubscriptionList = {
  items: AssetSubscription[];
  total: number;
  stats: AssetSubscriptionStats;
};

export type SubscriptionPreviewAsset = {
  type?: string;
  name?: string;
  asset_key?: string;
  [key: string]: unknown;
};

export type AssetSubscriptionPreview = {
  assets: SubscriptionPreviewAsset[];
  total: number;
  logs: string[];
};

export type AssetSubscriptionAsset = {
  id: number | string;
  subscription_id?: number | string;
  asset_id?: number | string;
  asset_key: string;
  asset_type: string;
  asset_name: string;
  status: "new" | "task_created" | "ignored" | string;
  /** ignored 的原因：reviewed（已测过）/ other_subscription（已被其它订阅收录） */
  skip_reason?: "" | "reviewed" | "other_subscription" | string;
  /** 收录当时该资产"大模型测试"的快照 */
  asset_reviewed_at?: string | null;
  asset_review_result?: string;
  duplicate_subscription_id?: number | string | null;
  task_id: number | null;
  first_seen: string;
  last_seen: string;
};

export type AssetSubscriptionRun = {
  id: number | string;
  run_id?: number | string;
  subscription_id?: number | string;
  trigger: "schedule" | "manual" | "retry" | string;
  status: "running" | "success" | "error" | string;
  assets_found: number;
  assets_new: number;
  tasks_created: number;
  error?: string;
  log?: string;
  logs?: string[];
  started_at: string;
  finished_at?: string | null;
};

export type AssetSubscriptionExecution = {
  run_id: number | string;
  trigger: string;
  assets_found: number;
  assets_new: number;
  tasks_created: number;
  logs: string[];
  error?: string;
};

export type AssetSubscriptionInput = {
  name: string;
  description?: string;
  plugin: string;
  config: Record<string, unknown>;
  enabled?: boolean;
  interval_seconds?: number;
  auto_create_task?: boolean;
  skip_reviewed?: boolean;
  dedup_scope?: "space" | "subscription" | string;
  task_params?: AssetSubscriptionTaskParams;
  max_tasks_per_run?: number;
  max_retries?: number;
  retry_interval_seconds?: number;
  clone_of?: number | string;
};

export type AssetSubscriptionAssetsResponse = {
  items: AssetSubscriptionAsset[];
  total: number;
  counts: {
    total?: number;
    new: number;
    task_created: number;
    ignored: number;
    skipped_reviewed?: number;
    skipped_duplicate?: number;
  };
};

export type AssetSubscriptionRunsResponse = {
  items: AssetSubscriptionRun[];
  total: number;
};
