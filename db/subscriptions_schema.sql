-- Asset subscription data layer migration. Run after spaces_schema.sql and asset_spaces_schema.sql.
-- It intentionally references spaces (research_spaces is a compatibility view over spaces).
CREATE TABLE IF NOT EXISTS asset_subscriptions (
 id BIGSERIAL PRIMARY KEY,
 space_id BIGINT NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
 name TEXT NOT NULL,
 description TEXT NOT NULL DEFAULT '',
 plugin TEXT NOT NULL,
 config JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(config) = 'object'),
 enabled BOOLEAN NOT NULL DEFAULT false,
 interval_seconds INTEGER NOT NULL DEFAULT 86400 CHECK (interval_seconds BETWEEN 60 AND 2592000),
 auto_create_task BOOLEAN NOT NULL DEFAULT false,
 -- skip_reviewed：资产已被"大模型测试"（assets.reviewed_at）测过就不再自动建任务。
 -- dedup_scope：space=同一空间内任一订阅收录过就算重复（默认）；subscription=各订阅独立。
 skip_reviewed BOOLEAN NOT NULL DEFAULT true,
 dedup_scope TEXT NOT NULL DEFAULT 'space' CHECK (dedup_scope IN ('space','subscription')),
 task_params JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(task_params) = 'object'),
 max_tasks_per_run INTEGER NOT NULL DEFAULT 10 CHECK (max_tasks_per_run BETWEEN 0 AND 100),
 max_retries INTEGER NOT NULL DEFAULT 0 CHECK (max_retries BETWEEN 0 AND 10),
 retry_interval_seconds INTEGER NOT NULL DEFAULT 300 CHECK (retry_interval_seconds BETWEEN 60 AND 86400),
 retry_attempt INTEGER NOT NULL DEFAULT 0 CHECK (retry_attempt >= 0),
 last_run_at TIMESTAMPTZ,
 last_run_status TEXT NOT NULL DEFAULT '' CHECK (last_run_status IN ('','running','success','error')),
 last_run_error TEXT,
 last_new_assets INTEGER,
 next_run_at TIMESTAMPTZ,
 claim_token TEXT,
 claimed_at TIMESTAMPTZ,
 lease_until TIMESTAMPTZ,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 UNIQUE(space_id,id)
);
CREATE INDEX IF NOT EXISTS idx_asset_subscriptions_due
 ON asset_subscriptions(next_run_at) WHERE enabled;
CREATE INDEX IF NOT EXISTS idx_asset_subscriptions_space ON asset_subscriptions(space_id, created_at DESC, id DESC);
DROP TRIGGER IF EXISTS trg_asset_subscriptions_updated ON asset_subscriptions;
CREATE TRIGGER trg_asset_subscriptions_updated BEFORE UPDATE ON asset_subscriptions
 FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE IF NOT EXISTS asset_subscription_assets (
 id BIGSERIAL PRIMARY KEY,
 space_id BIGINT NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
 subscription_id BIGINT NOT NULL REFERENCES asset_subscriptions(id) ON DELETE CASCADE,
 asset_id BIGINT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
 asset_key TEXT NOT NULL,
 asset_type TEXT NOT NULL DEFAULT '',
 asset_name TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL DEFAULT 'new' CHECK (status IN ('new','task_created','ignored')),
 -- 跳过的原因（status='ignored' 时才有意义）：
 --   reviewed           资产已被大模型测试过（assets.reviewed_at 非空）
 --   other_subscription 同一空间内已被另一条订阅收录（dedup_scope=space）
 skip_reason TEXT NOT NULL DEFAULT '',
 asset_reviewed_at TIMESTAMPTZ,
 asset_review_result TEXT NOT NULL DEFAULT '',
 duplicate_subscription_id BIGINT,
 task_id BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
 first_seen TIMESTAMPTZ NOT NULL DEFAULT now(),
 last_seen TIMESTAMPTZ NOT NULL DEFAULT now(),
 claim_token TEXT,
 claimed_at TIMESTAMPTZ,
 lease_until TIMESTAMPTZ,
 UNIQUE(subscription_id,asset_id),
 UNIQUE(subscription_id,asset_key),
 UNIQUE(space_id,id)
);
CREATE INDEX IF NOT EXISTS idx_asset_subscription_assets_space ON asset_subscription_assets(space_id, subscription_id, last_seen DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_asset_subscription_assets_status ON asset_subscription_assets(space_id, subscription_id, status, last_seen DESC);
CREATE INDEX IF NOT EXISTS idx_asset_subscription_assets_key ON asset_subscription_assets(subscription_id, asset_key);
-- 跨订阅去重按（空间, key）查，不看 subscription_id。
CREATE INDEX IF NOT EXISTS idx_asset_subscription_assets_space_key ON asset_subscription_assets(space_id, asset_key);

-- 兼容升级：老库补列（新库由上面的 CREATE TABLE 建好，这里全是 no-op）。
ALTER TABLE asset_subscriptions ADD COLUMN IF NOT EXISTS skip_reviewed BOOLEAN NOT NULL DEFAULT true;
ALTER TABLE asset_subscriptions ADD COLUMN IF NOT EXISTS dedup_scope TEXT NOT NULL DEFAULT 'space';
ALTER TABLE asset_subscription_assets ADD COLUMN IF NOT EXISTS skip_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE asset_subscription_assets ADD COLUMN IF NOT EXISTS asset_reviewed_at TIMESTAMPTZ;
ALTER TABLE asset_subscription_assets ADD COLUMN IF NOT EXISTS asset_review_result TEXT NOT NULL DEFAULT '';
ALTER TABLE asset_subscription_assets ADD COLUMN IF NOT EXISTS duplicate_subscription_id BIGINT;

-- IDs are independently generated in the historical tables. This trigger is
-- therefore the authoritative cross-space guard in addition to the space FK.
CREATE OR REPLACE FUNCTION asset_subscription_assets_space_guard() RETURNS trigger AS $$
DECLARE sid BIGINT; aid_space BIGINT; tid_space BIGINT;
BEGIN
 SELECT space_id INTO sid FROM asset_subscriptions WHERE id=NEW.subscription_id;
 IF sid IS NULL OR sid <> NEW.space_id THEN
   RAISE EXCEPTION 'subscription and association belong to different spaces' USING ERRCODE='23514';
 END IF;
 SELECT space_id INTO aid_space FROM assets WHERE id=NEW.asset_id;
 IF aid_space IS NULL OR aid_space <> NEW.space_id THEN
   RAISE EXCEPTION 'asset and association belong to different spaces' USING ERRCODE='23514';
 END IF;
 IF NEW.task_id IS NOT NULL THEN
   SELECT space_id INTO tid_space FROM tasks WHERE id=NEW.task_id;
   IF tid_space IS NULL OR tid_space <> NEW.space_id THEN
     RAISE EXCEPTION 'task and association belong to different spaces' USING ERRCODE='23514';
   END IF;
 END IF;
 RETURN NEW;
END $$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_asset_subscription_assets_space ON asset_subscription_assets;
CREATE TRIGGER trg_asset_subscription_assets_space BEFORE INSERT OR UPDATE ON asset_subscription_assets
 FOR EACH ROW EXECUTE FUNCTION asset_subscription_assets_space_guard();

CREATE TABLE IF NOT EXISTS asset_subscription_runs (
 id BIGSERIAL PRIMARY KEY,
 space_id BIGINT NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
 subscription_id BIGINT NOT NULL REFERENCES asset_subscriptions(id) ON DELETE CASCADE,
 trigger TEXT NOT NULL DEFAULT 'schedule' CHECK (trigger IN ('schedule','manual','retry')),
 status TEXT NOT NULL DEFAULT 'running' CHECK (status IN ('running','success','error')),
 assets_found INTEGER NOT NULL DEFAULT 0 CHECK (assets_found >= 0),
 assets_new INTEGER NOT NULL DEFAULT 0 CHECK (assets_new >= 0),
 tasks_created INTEGER NOT NULL DEFAULT 0 CHECK (tasks_created >= 0),
 error TEXT NOT NULL DEFAULT '',
 log TEXT NOT NULL DEFAULT '',
 started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 finished_at TIMESTAMPTZ,
 UNIQUE(space_id,id)
);
CREATE INDEX IF NOT EXISTS idx_asset_subscription_runs_space ON asset_subscription_runs(space_id, subscription_id, started_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_asset_subscription_runs_status ON asset_subscription_runs(space_id, status);
CREATE OR REPLACE FUNCTION asset_subscription_runs_space_guard() RETURNS trigger AS $$
DECLARE sid BIGINT;
BEGIN
 SELECT space_id INTO sid FROM asset_subscriptions WHERE id=NEW.subscription_id;
 IF sid IS NULL OR sid <> NEW.space_id THEN
   RAISE EXCEPTION 'subscription and run belong to different spaces' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_asset_subscription_runs_space ON asset_subscription_runs;
CREATE TRIGGER trg_asset_subscription_runs_space BEFORE INSERT OR UPDATE ON asset_subscription_runs
 FOR EACH ROW EXECUTE FUNCTION asset_subscription_runs_space_guard();
