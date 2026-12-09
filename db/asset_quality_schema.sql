-- 入库质量闸门的拒收台账：垃圾资产不进 assets（因而也不会被镜像进研究空间），
-- 但"挡掉了什么、挡了多少、为什么"必须可查，否则过滤本身就是黑盒。
CREATE TABLE IF NOT EXISTS asset_filter_log (
    space_id   BIGINT NOT NULL CHECK (space_id > 0),
    reason     TEXT   NOT NULL,
    value      TEXT   NOT NULL,
    hits       BIGINT NOT NULL DEFAULT 0,
    first_seen TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (space_id, reason, value)
);
CREATE INDEX IF NOT EXISTS idx_asset_filter_log_space ON asset_filter_log(space_id, reason, last_seen DESC);
