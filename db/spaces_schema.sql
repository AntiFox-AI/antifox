-- Idempotent, additive migration, applied inside one transaction after schema.sql.
CREATE TABLE IF NOT EXISTS spaces (
 id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL, goal TEXT NOT NULL DEFAULT '', description TEXT NOT NULL DEFAULT '',
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(), updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- Reserve the stable migration ID. Do not recreate a deleted legacy space on restart.
DO $$ BEGIN
 IF NOT EXISTS(SELECT 1 FROM settings WHERE key='research.spaces.migrated') THEN
  INSERT INTO spaces(id,name,description) VALUES(1,'历史研究空间','升级前已有内容的归集空间') ON CONFLICT(id) DO NOTHING;
  PERFORM setval(pg_get_serial_sequence('spaces','id'),GREATEST((SELECT COALESCE(MAX(id),1) FROM spaces),1),true);
  INSERT INTO settings(key,value) VALUES('research.spaces.migrated','true') ON CONFLICT(key) DO NOTHING;
 END IF;
END $$;
CREATE OR REPLACE VIEW research_spaces AS SELECT * FROM spaces;
DROP TRIGGER IF EXISTS trg_spaces_updated ON spaces;
CREATE TRIGGER trg_spaces_updated BEFORE UPDATE ON spaces FOR EACH ROW EXECUTE FUNCTION set_updated_at();
DO $$ DECLARE t TEXT; BEGIN
 FOR t IN SELECT unnest(ARRAY['tasks','explorations','assets','company_scope','companies','findings','conversations','knowledge_docs','reports','knowledge_retrieval_logs']) LOOP
  EXECUTE format('ALTER TABLE %I ADD COLUMN IF NOT EXISTS space_id BIGINT',t);
  EXECUTE format('UPDATE %I SET space_id=1 WHERE space_id IS NULL',t);
  EXECUTE format('ALTER TABLE %I ALTER COLUMN space_id SET DEFAULT 1, ALTER COLUMN space_id SET NOT NULL',t);
  IF NOT EXISTS(SELECT 1 FROM pg_constraint WHERE conname=t||'_space_owner_fk' AND conrelid=t::regclass) THEN
   EXECUTE format('ALTER TABLE %I ADD CONSTRAINT %I FOREIGN KEY(space_id) REFERENCES spaces(id)',t,t||'_space_owner_fk');
  END IF;
  EXECUTE format('CREATE INDEX IF NOT EXISTS %I ON %I(space_id)', 'idx_'||t||'_space_owner',t);
 END LOOP;
END $$;
CREATE TABLE IF NOT EXISTS research_records(
 id BIGSERIAL PRIMARY KEY, space_id BIGINT NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
 kind TEXT NOT NULL CHECK(kind IN ('asset','endpoint','parameter','finding','chain','fact','clue','evidence','note','task')),
 title TEXT NOT NULL, content TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'open',
 epistemic TEXT NOT NULL DEFAULT 'hypothesis' CHECK(epistemic IN ('hypothesis','observed','verified')),
 context JSONB NOT NULL DEFAULT '{}',conditions JSONB NOT NULL DEFAULT '{}',attempts JSONB NOT NULL DEFAULT '[]',next_steps JSONB NOT NULL DEFAULT '[]',
 source_task_id BIGINT,source_node_id BIGINT,source_asset_id BIGINT,source_exploration_id BIGINT,mirror_key TEXT,
 manually_edited BOOLEAN NOT NULL DEFAULT false,revision BIGINT NOT NULL DEFAULT 1,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 UNIQUE(space_id,id), UNIQUE(space_id,mirror_key)
);
ALTER TABLE research_records ADD COLUMN IF NOT EXISTS source_exploration_id BIGINT;
CREATE OR REPLACE FUNCTION research_record_provenance() RETURNS trigger AS $$
DECLARE exp BIGINT;sid BIGINT;BEGIN
 IF NEW.source_node_id IS NOT NULL THEN
  SELECT n.exploration_id,e.space_id INTO exp,sid FROM exploration_nodes n JOIN explorations e ON e.id=n.exploration_id WHERE n.id=NEW.source_node_id;
  IF sid IS DISTINCT FROM NEW.space_id THEN RAISE EXCEPTION 'research source node belongs to another space' USING ERRCODE='23514';END IF;
  NEW.source_exploration_id:=exp;
 END IF;
 RETURN NEW;END $$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_research_record_provenance ON research_records;
CREATE TRIGGER trg_research_record_provenance BEFORE INSERT ON research_records FOR EACH ROW EXECUTE FUNCTION research_record_provenance();
UPDATE research_records r SET source_exploration_id=n.exploration_id FROM exploration_nodes n WHERE r.source_node_id=n.id AND r.source_exploration_id IS NULL;
ALTER TABLE research_records ADD COLUMN IF NOT EXISTS manually_edited BOOLEAN NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS idx_research_records_space ON research_records(space_id,updated_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS idx_research_records_kind ON research_records(space_id,kind,status);
CREATE INDEX IF NOT EXISTS idx_research_records_source ON research_records(space_id,source_task_id);
CREATE TABLE IF NOT EXISTS research_record_revisions(
 record_id BIGINT NOT NULL REFERENCES research_records(id) ON DELETE CASCADE, revision BIGINT NOT NULL,
 snapshot JSONB NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now(), PRIMARY KEY(record_id,revision)
);
CREATE OR REPLACE FUNCTION research_record_history() RETURNS trigger AS $$ BEGIN
 IF TG_OP='UPDATE' THEN
  INSERT INTO research_record_revisions(record_id,revision,snapshot) VALUES(OLD.id,OLD.revision,to_jsonb(OLD)) ON CONFLICT DO NOTHING;
  NEW.revision:=OLD.revision+1; NEW.updated_at:=now();
 END IF;
 RETURN NEW;
END $$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_research_record_history ON research_records;
CREATE TRIGGER trg_research_record_history BEFORE UPDATE ON research_records FOR EACH ROW EXECUTE FUNCTION research_record_history();
CREATE TABLE IF NOT EXISTS research_relations(
 id BIGSERIAL PRIMARY KEY,space_id BIGINT NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
 source_id BIGINT NOT NULL,target_id BIGINT NOT NULL,relation TEXT NOT NULL,
 status TEXT NOT NULL DEFAULT 'candidate' CHECK(status IN ('candidate','confirmed','rejected')),description TEXT NOT NULL DEFAULT '',
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 FOREIGN KEY(space_id,source_id) REFERENCES research_records(space_id,id) ON DELETE CASCADE,
 FOREIGN KEY(space_id,target_id) REFERENCES research_records(space_id,id) ON DELETE CASCADE,
 CHECK(source_id<>target_id),UNIQUE(space_id,source_id,target_id,relation)
);
CREATE INDEX IF NOT EXISTS idx_research_rel_space ON research_relations(space_id,status,updated_at DESC);
DROP TRIGGER IF EXISTS trg_research_rel_updated ON research_relations;
CREATE TRIGGER trg_research_rel_updated BEFORE UPDATE ON research_relations FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- A space stores cross-task conclusions, not a copy of the task graph. Only hints
-- become clues and findings become findings; goal/fact/intent stay in the task as
-- process material (facts feed a chain's attempts/conditions, they are not records).
CREATE OR REPLACE FUNCTION mirror_exploration_node_record() RETURNS trigger AS $$
DECLARE sid BIGINT;tid BIGINT;k TEXT;
BEGIN
 IF NEW.kind NOT IN ('finding','hint') THEN RETURN NEW; END IF;
 SELECT space_id INTO sid FROM explorations WHERE id=NEW.exploration_id;
 SELECT id INTO tid FROM tasks WHERE exploration_id=NEW.exploration_id;
 k:=CASE NEW.kind WHEN 'hint' THEN 'clue' ELSE 'finding' END;
 INSERT INTO research_records(space_id,kind,title,content,status,epistemic,context,source_task_id,source_node_id,mirror_key)
 VALUES(sid,k,COALESCE(NULLIF(NEW.payload->>'title',''),NULLIF(NEW.payload->>'summary',''),NEW.kind||' #'||NEW.id),NEW.payload::text,NEW.state,'hypothesis',
  jsonb_build_object('origin',NEW.origin,'owner',NEW.owner,'payload',NEW.payload,'exploration_id',NEW.exploration_id),tid,NEW.id,'node:'||NEW.id)
 ON CONFLICT(space_id,mirror_key) DO UPDATE SET
  content=CASE WHEN NOT research_records.manually_edited THEN EXCLUDED.content ELSE research_records.content END,
  status=CASE WHEN NOT research_records.manually_edited THEN EXCLUDED.status ELSE research_records.status END,
  context=research_records.context||jsonb_build_object('latest_source',EXCLUDED.context),source_task_id=COALESCE(EXCLUDED.source_task_id,research_records.source_task_id);
 RETURN NEW;
END $$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_mirror_exploration_record ON exploration_nodes;
CREATE TRIGGER trg_mirror_exploration_record AFTER INSERT OR UPDATE OF payload,state ON exploration_nodes FOR EACH ROW EXECUTE FUNCTION mirror_exploration_node_record();
CREATE OR REPLACE FUNCTION mirror_asset_record() RETURNS trigger AS $$
DECLARE tid BIGINT;k TEXT;p JSONB;paramkey TEXT;
BEGIN
 SELECT id INTO tid FROM tasks WHERE id=ANY(NEW.task_ids) AND space_id=NEW.space_id ORDER BY id LIMIT 1;
 k:=CASE WHEN NEW.type='endpoint' THEN 'endpoint' ELSE 'asset' END;
 INSERT INTO research_records(space_id,kind,title,content,status,epistemic,context,source_task_id,source_asset_id,mirror_key)
 VALUES(NEW.space_id,k,COALESCE(NULLIF(NEW.url,''),NULLIF(NEW.domain,''),NULLIF(NEW.ip,''),NULLIF(NEW.app_name,''),'asset #'||NEW.id),to_jsonb(NEW)::text,'open','observed',to_jsonb(NEW),tid,NEW.id,'asset:'||NEW.id)
 ON CONFLICT(space_id,mirror_key) DO UPDATE SET content=CASE WHEN NOT research_records.manually_edited THEN EXCLUDED.content ELSE research_records.content END,title=CASE WHEN NOT research_records.manually_edited THEN EXCLUDED.title ELSE research_records.title END,context=research_records.context||jsonb_build_object('latest_source',EXCLUDED.context),source_task_id=COALESCE(EXCLUDED.source_task_id,research_records.source_task_id);
 IF NEW.type='endpoint' THEN
  FOREACH p IN ARRAY NEW.params LOOP
   paramkey:='param:'||NEW.id||':'||COALESCE(p->>'location','')||':'||COALESCE(p->>'name',md5(p::text));
   INSERT INTO research_records(space_id,kind,title,content,status,epistemic,context,source_task_id,source_asset_id,mirror_key)
   VALUES(NEW.space_id,'parameter',COALESCE(p->>'name','参数')||' · '||COALESCE(NEW.url,''),p::text,'open','observed',jsonb_build_object('url',NEW.url,'method',NEW.method,'parameter',p),tid,NEW.id,paramkey)
   ON CONFLICT(space_id,mirror_key) DO UPDATE SET context=EXCLUDED.context,content=CASE WHEN NOT research_records.manually_edited THEN EXCLUDED.content ELSE research_records.content END;
  END LOOP;
 END IF;
 RETURN NEW;
END $$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_mirror_asset_record ON assets;
CREATE TRIGGER trg_mirror_asset_record AFTER INSERT OR UPDATE ON assets FOR EACH ROW EXECUTE FUNCTION mirror_asset_record();
-- Failures/results used to become standalone 'note' records. They are task activity,
-- not conclusions: a chain owns its attempts explicitly instead.
DROP TRIGGER IF EXISTS trg_mirror_research_attempt ON activity;
DROP FUNCTION IF EXISTS mirror_research_attempt();
-- One-time backfill runs the same output-capture logic for the legacy container.
DO $$ BEGIN
 IF NOT EXISTS(SELECT 1 FROM settings WHERE key='research.records.backfilled') THEN
  UPDATE exploration_nodes SET payload=payload;
  UPDATE assets SET extra=extra;
  UPDATE research_records r SET source_task_id=t.id FROM tasks t JOIN exploration_nodes n ON n.exploration_id=t.exploration_id WHERE r.source_node_id=n.id AND r.source_task_id IS NULL;
  INSERT INTO settings(key,value) VALUES('research.records.backfilled','true') ON CONFLICT DO NOTHING;
 END IF;
END $$;
-- Old process mirrors stay for provenance but are marked and hidden from the default
-- space views; the space reads as clues / half-chains / findings (plus asset anchors).
UPDATE research_records SET context=COALESCE(context,'{}'::jsonb)||'{"legacy":true}'::jsonb
 WHERE kind IN ('fact','note','task') AND NOT (COALESCE(context,'{}'::jsonb) ? 'legacy');

-- Origin nodes precede their task registry row in CreateTask's transaction.
CREATE OR REPLACE FUNCTION attach_research_task_source() RETURNS trigger AS $$ BEGIN
 UPDATE research_records SET source_task_id=NEW.id WHERE space_id=NEW.space_id AND source_node_id IN (SELECT id FROM exploration_nodes WHERE exploration_id=NEW.exploration_id) AND source_task_id IS NULL;
 RETURN NEW;
END $$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_attach_research_task_source ON tasks;
CREATE TRIGGER trg_attach_research_task_source AFTER INSERT ON tasks FOR EACH ROW EXECUTE FUNCTION attach_research_task_source();

CREATE OR REPLACE FUNCTION mirror_evidence_record() RETURNS trigger AS $$
DECLARE sid BIGINT;tid BIGINT;BEGIN
 SELECT e.space_id INTO sid FROM exploration_nodes n JOIN explorations e ON e.id=n.exploration_id WHERE n.id=NEW.node_id;
 IF sid IS NULL THEN RETURN NEW; END IF;
 SELECT t.id INTO tid FROM tasks t JOIN exploration_nodes n ON n.exploration_id=t.exploration_id WHERE n.id=NEW.node_id;
 INSERT INTO research_records(space_id,kind,title,content,status,epistemic,context,source_task_id,source_node_id,mirror_key)
 VALUES(sid,'evidence',COALESCE(NULLIF(NEW.caption,''),NEW.filename),to_jsonb(NEW)::text,'open','observed',to_jsonb(NEW),tid,NEW.node_id,'evidence:'||NEW.id)
 ON CONFLICT(space_id,mirror_key) DO UPDATE SET context=EXCLUDED.context,content=CASE WHEN NOT research_records.manually_edited THEN EXCLUDED.content ELSE research_records.content END;
 RETURN NEW;END $$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_mirror_evidence_record ON finding_evidence;
CREATE TRIGGER trg_mirror_evidence_record AFTER INSERT OR UPDATE ON finding_evidence FOR EACH ROW EXECUTE FUNCTION mirror_evidence_record();

CREATE OR REPLACE FUNCTION mirror_research_edge() RETURNS trigger AS $$
DECLARE sid BIGINT;src BIGINT;dst BIGINT;BEGIN
 SELECT space_id INTO sid FROM explorations WHERE id=NEW.exploration_id;
 SELECT id INTO src FROM research_records WHERE space_id=sid AND mirror_key='node:'||NEW.src_id;
 SELECT id INTO dst FROM research_records WHERE space_id=sid AND mirror_key='node:'||NEW.dst_id;
 IF src IS NOT NULL AND dst IS NOT NULL THEN
  INSERT INTO research_relations(space_id,source_id,target_id,relation,status,description)
  VALUES(sid,src,dst,NEW.rel,'candidate','来源：任务探索图，待在研究空间确认') ON CONFLICT DO NOTHING;
 END IF;RETURN NEW;END $$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_mirror_research_edge ON exploration_edges;
CREATE TRIGGER trg_mirror_research_edge AFTER INSERT ON exploration_edges FOR EACH ROW EXECUTE FUNCTION mirror_research_edge();
DO $$ BEGIN
 IF NOT EXISTS(SELECT 1 FROM settings WHERE key='research.evidence_edges.backfilled') THEN
  UPDATE assets SET params=params WHERE type='endpoint';
  UPDATE finding_evidence SET caption=caption;
  INSERT INTO research_relations(space_id,source_id,target_id,relation,status,description)
  SELECT e.space_id,s.id,d.id,g.rel,'candidate','来源：任务探索图，待在研究空间确认'
  FROM exploration_edges g JOIN explorations e ON e.id=g.exploration_id
   JOIN research_records s ON s.space_id=e.space_id AND s.mirror_key='node:'||g.src_id
   JOIN research_records d ON d.space_id=e.space_id AND d.mirror_key='node:'||g.dst_id
  ON CONFLICT DO NOTHING;
  INSERT INTO settings(key,value) VALUES('research.evidence_edges.backfilled','true') ON CONFLICT DO NOTHING;
 END IF;
END $$;

-- =====================================================================
-- 覆盖度账本（A 方案 Step 1）
--
-- 为什么需要它：实测一次集团信息收集，1548 个已确权根域里只有 6 个真正跑过
-- 被动采集（0.4%），却烧掉 126 亿 token。根因是"覆盖进度"只存在于模型上下文里，
-- 跑到后期早被压缩丢失，模型不知道还有哪些没跑，于是反复做局部重复劳动。
--
-- 这张表把覆盖进度**持久化**：每个 (空间, 根域, 层) 一行，由 recon_* 工具跑完
-- 自动 upsert（不依赖模型记得写）。模型每个决策单元只读摘要（~300 token）就能
-- 知道全局进度，从而把"下一轮做什么"从"靠记性猜"变成"看数据选"。
--
-- 幂等：CREATE IF NOT EXISTS + 索引 IF NOT EXISTS，可反复执行。
-- =====================================================================
CREATE TABLE IF NOT EXISTS coverage(
 space_id     BIGINT NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
 root_domain  TEXT   NOT NULL,
 layer        TEXT   NOT NULL CHECK(layer IN (
                'passive','dns','brute','probe','js','dir','wayback','fofa','assets'
              )),
 status       TEXT   NOT NULL DEFAULT 'pending'
                CHECK(status IN ('pending','partial','done','failed')),
 sources_ok   INTEGER NOT NULL DEFAULT 0,
 sources_fail INTEGER NOT NULL DEFAULT 0,
 host_count   INTEGER NOT NULL DEFAULT 0,
 asset_count  INTEGER NOT NULL DEFAULT 0,
 last_run_at  TIMESTAMPTZ,
 next_retry_at TIMESTAMPTZ,
 detail       JSONB    NOT NULL DEFAULT '{}'::jsonb,
 created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
 updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
 PRIMARY KEY (space_id, root_domain, layer)
);
CREATE INDEX IF NOT EXISTS idx_coverage_space_status ON coverage(space_id, status);
CREATE INDEX IF NOT EXISTS idx_coverage_retry        ON coverage(space_id, next_retry_at) WHERE next_retry_at IS NOT NULL;
DROP TRIGGER IF EXISTS trg_coverage_upd ON coverage;
CREATE TRIGGER trg_coverage_upd BEFORE UPDATE ON coverage
 FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- =====================================================================
-- 资产优先级与测试状态（方案 A）
--
-- 为什么加：实测"src渗透测试"任务 44 分钟就收工、只覆盖 14 个意图就判 goal met，
-- 而资产图里有 25000+ 条。根因是"哪些资产最该先打、还剩多少没测"只存在于
-- 模型读的散文里，没有可查询的数据结构——planner 无法用 SQL 判断覆盖度，
-- 也就无法做到"P0 没清零不算完成"。
--
-- 打分口径移植自备份工具 tools/aiscan_tools/src_triage_cli.py（站点丰富度评分）：
--   score>=80 hot  → P0（登录+权限/管理后台/未授权可读，最可能出洞）
--   score>=60 warm → P1（业务系统：订单/支付/供应商/导出，逻辑洞温床）
--   score>=35 watch→ P2（普通业务面，摸清全貌后再做深度逻辑）
--   其余      cold → P3（静态页/资讯/帮助，投入产出比低）
-- priority_score 保留原始分，便于同级别内排序；reviewed_at 记录"是否已测过"。
-- =====================================================================
ALTER TABLE assets ADD COLUMN IF NOT EXISTS priority      TEXT;
ALTER TABLE assets ADD COLUMN IF NOT EXISTS priority_score INTEGER;
-- XSS 基线扫描状态（与 reviewed_at 正交，语义见 db/asset_xss.go 顶部注释）。
-- 单独一列的原因：xscan 只覆盖反射型+爬虫可达面，把"扫过"当"测过"会虚报覆盖度。
ALTER TABLE assets ADD COLUMN IF NOT EXISTS xss_scanned_at TIMESTAMPTZ;
ALTER TABLE assets ADD COLUMN IF NOT EXISTS xss_scan_result TEXT;
-- 扫描队列按 (空间, 未扫) 取，建部分索引避免全表扫。
CREATE INDEX IF NOT EXISTS idx_assets_xss_unscanned ON assets (space_id, priority_score DESC) WHERE xss_scanned_at IS NULL;

-- XSS 待验证候选（XScan 扫出来的反射点）。
-- 存在的意义：扫出来的结果**必须被验证**才算漏洞。候选落库才有状态
-- （pending/verified/rejected），否则工具输出被上下文压缩后就再也追不回来。
CREATE TABLE IF NOT EXISTS xss_candidates (
    id              BIGSERIAL PRIMARY KEY,
    space_id        BIGINT NOT NULL,
    url             TEXT NOT NULL,
    param           TEXT NOT NULL DEFAULT '',
    position        TEXT NOT NULL DEFAULT '',
    xss_type        TEXT NOT NULL DEFAULT '',
    payload         TEXT NOT NULL DEFAULT '',
    suggest_payload TEXT NOT NULL DEFAULT '',
    description     TEXT NOT NULL DEFAULT '',
    hidden          BOOLEAN NOT NULL DEFAULT false,
    status          TEXT NOT NULL DEFAULT 'pending',
    reason          TEXT NOT NULL DEFAULT '',
    evidence        TEXT NOT NULL DEFAULT '',
    finding_id      BIGINT NOT NULL DEFAULT 0,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    verified_at     TIMESTAMPTZ,
    -- 同一反射点只留一条：payload 差异是"命中次数"，不是多个漏洞。
    UNIQUE (space_id, url, param, position, xss_type)
);
CREATE INDEX IF NOT EXISTS idx_xss_candidates_pending ON xss_candidates (space_id, status, id);
ALTER TABLE assets ADD COLUMN IF NOT EXISTS reviewed_at   TIMESTAMPTZ;
-- P4 = 无法正常访问（403 拒绝 / 404 不存在 / 5xx / 首页空白无内容）。
-- 单列一档而不是混在 P3：P3 是"能访问但不值得花精力"（静态页/资讯），
-- P4 是"根本打不动"——两者在排查策略上完全不同（P3 可以略过，P4 直接跳过）。
DO $$ BEGIN
  ALTER TABLE assets DROP CONSTRAINT IF EXISTS assets_priority_ck;
  ALTER TABLE assets ADD CONSTRAINT assets_priority_ck
    CHECK (priority IS NULL OR priority IN ('P0','P1','P2','P3','P4'));
EXCEPTION WHEN duplicate_object THEN NULL; END $$;
CREATE INDEX IF NOT EXISTS idx_assets_priority   ON assets(space_id, priority)    WHERE priority IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_assets_reviewed   ON assets(space_id, reviewed_at) WHERE reviewed_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_assets_prio_score ON assets(space_id, priority_score DESC) WHERE priority_score IS NOT NULL;

-- review_result：资产被测试后的**结果**（reviewed_at 只记"什么时候测过"）。
-- 为什么需要它：只用 reviewed_at 的话，"测过且有洞"和"测过但没洞"混为一谈，
-- 历史上无法回答"这条 P0 打了没有、结果如何"。取值：
--   vuln      发现漏洞（对应 finding 已落库）
--   clean     测过，无洞
--   unreachable 测了但不可达/阻断（超时/连接失败/WAF 拦截）
--   skipped   主动跳过（例如确认不属于目标范围）
ALTER TABLE assets ADD COLUMN IF NOT EXISTS review_result TEXT;
DO $$ BEGIN
  ALTER TABLE assets ADD CONSTRAINT assets_review_result_ck
    CHECK (review_result IS NULL OR review_result IN ('vuln','clean','unreachable','skipped'));
EXCEPTION WHEN duplicate_object THEN NULL; END $$;
CREATE INDEX IF NOT EXISTS idx_assets_review_result
  ON assets(space_id, priority, review_result) WHERE review_result IS NOT NULL;

-- =====================================================================
-- 阶段2：把 conditions.missing 拆成"阻塞"与"进度"两类
--
-- 实测问题：14 条 chain 里 6 条把"剩余 181 个 /24 未测"（进度型）和
-- "需 IPv6 出口才能做 TLS 指纹"（阻塞型）混在同一个 missing 数组里。
-- 两者处理方式完全相反：
--   进度型 → 当前任务接着干，立刻可派
--   阻塞型 → 挂着不动，等外部条件（凭据/出口/IPv6/key）成熟才激活
-- 不分开的后果：planner 看到"需 IPv6 出口"也会派意图，worker 必然空转失败。
--
-- 设计取舍：**保留 conditions.missing 不动**（老 worker 仍写它，向后兼容），
-- 新增两列并行写入；读取侧优先用新列，为空时回落到 missing。
-- 这样不会出现"改了提示词、旧数据读不出来"的半截状态。
-- =====================================================================
ALTER TABLE research_records ADD COLUMN IF NOT EXISTS blocked_by JSONB NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE research_records ADD COLUMN IF NOT EXISTS remaining  JSONB NOT NULL DEFAULT '[]'::jsonb;

COMMENT ON COLUMN research_records.blocked_by IS '阻塞条件：缺什么外部条件才能继续（凭据/出口/API key/环境能力）。这些不该反复派意图重试。';
COMMENT ON COLUMN research_records.remaining  IS '进度欠账：已做部分还差多少（剩余 N 个未测）。这些当前任务就该接着干。';

-- 回填：把现有 missing 按语义粗分，人工可再修正
UPDATE research_records SET
  remaining = COALESCE((SELECT jsonb_agg(v) FROM jsonb_array_elements_text(conditions->'missing') v
                        WHERE v ~ '剩余|未跑|未测|未做|未验证|待|欠账'), '[]'::jsonb),
  blocked_by = COALESCE((SELECT jsonb_agg(v) FROM jsonb_array_elements_text(conditions->'missing') v
                        WHERE v !~ '剩余|未跑|未测|未做|未验证|待|欠账'), '[]'::jsonb)
WHERE conditions->'missing' IS NOT NULL
  AND blocked_by = '[]'::jsonb AND remaining = '[]'::jsonb;

CREATE INDEX IF NOT EXISTS idx_research_activatable
  ON research_records(space_id, status, kind) WHERE kind IN ('clue','chain');

-- 状态约束：先确认历史值合法再加（实际值为 open/active/blocked/done/confirmed）
DO $$ BEGIN
  ALTER TABLE research_records ADD CONSTRAINT research_status_ck
    CHECK (status IN ('open','active','blocked','done','confirmed','abandoned'));
EXCEPTION WHEN duplicate_object THEN NULL; END $$;

-- ─────────────────────────────────────────────────────────────────────────────
-- R1 失败账本（attempts）：把「试过、失败了/被拦了/否证了」结构化记下来。
--
-- 为什么单独建表而不是塞进 facts：实测同类方向被反复重派（"重跑被中断的 #1667"、
-- "收口 1783 遗留欠账"），说明失败信息虽然写进了 facts，但 planner 无法低成本消费。
-- 单独成表后可以按 host × technique 聚合，每轮只注入一行摘要。
CREATE TABLE IF NOT EXISTS attempts (
  id             BIGSERIAL PRIMARY KEY,
  space_id       BIGINT NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  exploration_id BIGINT,
  intent_id      BIGINT,
  host           TEXT NOT NULL DEFAULT '',
  technique      TEXT NOT NULL DEFAULT '',
  target         TEXT NOT NULL DEFAULT '',
  outcome        TEXT NOT NULL DEFAULT 'failed' CHECK (outcome IN ('failed','blocked','negative','partial')),
  note           TEXT NOT NULL DEFAULT '',
  evidence       TEXT NOT NULL DEFAULT '',
  evidence_node_id BIGINT,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_attempts_space_host ON attempts (space_id, host);
CREATE INDEX IF NOT EXISTS idx_attempts_space_time ON attempts (space_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_attempts_space_tech ON attempts (space_id, technique);

-- R2 利用原语：事实节点上挂 primitive（凭据/token/可写路径/SSRF 入口…），
-- 让「认 A 打 B」有可检索的地基（本次腾讯 .git 泄露的部署账号就是典型原语）。
-- 注意：payload ? 'primitive'（key-exists）只能走 jsonb_ops；jsonb_path_ops 不支持该操作符。
CREATE INDEX IF NOT EXISTS idx_nodes_primitive_ops ON exploration_nodes USING gin (payload) WHERE kind = 'fact';

-- R4 验证铁律：findings 记录证据等级，报告默认只收机器可验证的。
ALTER TABLE findings ADD COLUMN IF NOT EXISTS evidence_level TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_findings_evidence_level ON findings (space_id, evidence_level);

-- 漏洞的 AI 验证状态：把"扫出来"和"AI 确认过"彻底分开。
--   ''               —— 与 AI 验证无关（智能体自己上报的漏洞，走原有 enrichment 流程）
--   ai_unverified    —— 工具扫到、AI 还没判（默认值，看板显示「AI 未验证」）
--   ai_confirmed     —— AI 判定确实是漏洞（看板显示「AI 确认漏洞」）
--   ai_rejected      —— AI 判定不是漏洞（看板显示「不是漏洞」，报告不收录）
-- 与 evidence_level 的区别：evidence_level 说的是"证据能不能机器复核"，
-- verify_state 说的是"AI 有没有对它下过结论"。两个维度独立，不能互相代替。
ALTER TABLE findings ADD COLUMN IF NOT EXISTS verify_state TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_findings_verify_state ON findings (space_id, verify_state);
