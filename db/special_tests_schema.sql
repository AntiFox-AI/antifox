-- 专项测试（任务空间）数据层迁移。
-- 与现有空间/资产表解耦：专项自带资产表、候选暂存与运行批次，不写研究空间数据。
-- 幂等、仅新增，由 db.InitSpecialTestsSchema 在启动时执行。

CREATE TABLE IF NOT EXISTS special_tests (
    id                     BIGSERIAL PRIMARY KEY,
    name                   TEXT NOT NULL,
    vuln_name              TEXT NOT NULL DEFAULT '',
    severity               TEXT NOT NULL DEFAULT '',
    description            TEXT NOT NULL DEFAULT '',
    -- 资产获取：根域/通配符/排除项原文
    scope_syntax           TEXT NOT NULL DEFAULT '',
    -- 订阅式收集器：复用资产订阅插件 schema；query 模板含 {{root_domain}}
    collector_plugin       TEXT NOT NULL DEFAULT '',
    collector_config       JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(collector_config) = 'object'),
    collector_query_template TEXT NOT NULL DEFAULT '',
    -- 多数据源：数组 [{plugin,config,query_template,enabled}]；为空时回退到上面单数据源字段。
    collectors             JSONB NOT NULL DEFAULT '[]'::jsonb,
    -- POC
    poc_kind               TEXT NOT NULL DEFAULT 'python',
    poc_script_name        TEXT NOT NULL DEFAULT '',
    poc_script_path        TEXT NOT NULL DEFAULT '',
    poc_script_sha256      TEXT NOT NULL DEFAULT '',
    poc_config             JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(poc_config) = 'object'),
    -- 执行配置
    model_profile_id       BIGINT NOT NULL DEFAULT 0,
    llm_judge              BOOLEAN NOT NULL DEFAULT true,
    concurrency            INTEGER NOT NULL DEFAULT 8 CHECK (concurrency BETWEEN 1 AND 64),
    rate_limit             INTEGER NOT NULL DEFAULT 20 CHECK (rate_limit BETWEEN 0 AND 500),
    timeout_ms             INTEGER NOT NULL DEFAULT 30000 CHECK (timeout_ms BETWEEN 1000 AND 900000),
    max_retries            INTEGER NOT NULL DEFAULT 1 CHECK (max_retries BETWEEN 0 AND 5),
    status                 TEXT NOT NULL DEFAULT 'draft',
    created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_special_tests_updated ON special_tests(updated_at DESC, id DESC);
-- 兼容升级：老库补列（新库由 CREATE TABLE 建好，这里 no-op）。
ALTER TABLE special_tests ADD COLUMN IF NOT EXISTS collectors JSONB NOT NULL DEFAULT '[]'::jsonb;
DROP TRIGGER IF EXISTS trg_special_tests_updated ON special_tests;
CREATE TRIGGER trg_special_tests_updated BEFORE UPDATE ON special_tests
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- 整理后的专项资产表（host 级去重）
CREATE TABLE IF NOT EXISTS special_test_assets (
    id           BIGSERIAL PRIMARY KEY,
    test_id      BIGINT NOT NULL REFERENCES special_tests(id) ON DELETE CASCADE,
    asset_key    TEXT NOT NULL,
    host         TEXT NOT NULL DEFAULT '',
    port         INTEGER NOT NULL DEFAULT 0 CHECK (port BETWEEN 0 AND 65535),
    root_domain  TEXT NOT NULL DEFAULT '',
    source       TEXT NOT NULL DEFAULT '',
    url          TEXT NOT NULL DEFAULT '',
    status       TEXT NOT NULL DEFAULT 'pending',
    tool_probe   JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(tool_probe) = 'object'),
    llm_verdict  JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(llm_verdict) = 'object'),
    evidence_dir TEXT NOT NULL DEFAULT '',
    finding_id   BIGINT NOT NULL DEFAULT 0,
    attempts     INTEGER NOT NULL DEFAULT 0,
    tested_at    TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (test_id, asset_key)
);
CREATE INDEX IF NOT EXISTS idx_special_test_assets_state ON special_test_assets(test_id, status, id);
CREATE INDEX IF NOT EXISTS idx_special_test_assets_root ON special_test_assets(test_id, root_domain);

-- 收集候选暂存：收集 → 预览 → 确认入库
CREATE TABLE IF NOT EXISTS special_test_collect_candidates (
    id          BIGSERIAL PRIMARY KEY,
    test_id     BIGINT NOT NULL REFERENCES special_tests(id) ON DELETE CASCADE,
    run_id      BIGINT NOT NULL DEFAULT 0,
    asset_key   TEXT NOT NULL,
    host        TEXT NOT NULL DEFAULT '',
    port        INTEGER NOT NULL DEFAULT 0,
    root_domain TEXT NOT NULL DEFAULT '',
    source      TEXT NOT NULL DEFAULT '',
    state       TEXT NOT NULL DEFAULT 'new',    -- new|duplicate|excluded|invalid
    payload     JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(payload) = 'object'),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (test_id, asset_key)
);
CREATE INDEX IF NOT EXISTS idx_special_test_candidates_state ON special_test_collect_candidates(test_id, state, id);

-- 运行批次（收集 kind=collect / 检测 kind=scan）
CREATE TABLE IF NOT EXISTS special_test_runs (
    id          BIGSERIAL PRIMARY KEY,
    test_id     BIGINT NOT NULL REFERENCES special_tests(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL DEFAULT 'scan',
    trigger     TEXT NOT NULL DEFAULT 'manual',
    status      TEXT NOT NULL DEFAULT 'running',
    total       INTEGER NOT NULL DEFAULT 0,
    done        INTEGER NOT NULL DEFAULT 0,
    hit         INTEGER NOT NULL DEFAULT 0,
    clean       INTEGER NOT NULL DEFAULT 0,
    unreachable INTEGER NOT NULL DEFAULT 0,
    errors      INTEGER NOT NULL DEFAULT 0,
    log         TEXT NOT NULL DEFAULT '',
    started_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_special_test_runs_test ON special_test_runs(test_id, id DESC);
