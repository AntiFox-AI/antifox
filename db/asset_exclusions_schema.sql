-- Space-scoped exclusions survive asset deletion and are intentionally independent
-- of a particular task or subscription. Removing a rule never restores old data.
CREATE TABLE IF NOT EXISTS asset_exclusions (
    -- No FK: this migration must also work where assets exist without the
    -- spaces registry (isolated test schemas/partial restores). DeleteSpace
    -- removes a space's rules explicitly.
    space_id BIGINT NOT NULL CHECK (space_id > 0),
    kind TEXT NOT NULL CHECK (kind IN ('domain','ip')),
    value TEXT NOT NULL CHECK (value <> ''),
    reason TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (space_id, kind, value)
);

-- Parse an asset's primary host, not an arbitrary URL substring. In particular,
-- sixjoy.com.evil.test and a query containing sixjoy.com are not sixjoy.com.
CREATE OR REPLACE FUNCTION asset_scope_host(raw TEXT) RETURNS TEXT AS $$
DECLARE h TEXT;
BEGIN
    h := lower(btrim(COALESCE(raw,'')));
    IF position('://' in h) > 0 THEN h := split_part(h,'://',2); END IF;
    h := split_part(split_part(split_part(h,'/',1),'?',1),'#',1);
    h := regexp_replace(h, '^.*@', '');
    IF left(h,1)='[' THEN
        h := split_part(substr(h,2),']',1);
    ELSIF length(h)-length(replace(h,':',''))=1 THEN
        h := split_part(h,':',1);
    END IF;
    RETURN rtrim(h,'.');
END;
$$ LANGUAGE plpgsql IMMUTABLE;

CREATE OR REPLACE FUNCTION asset_scope_excluded(sid BIGINT, raw TEXT) RETURNS BOOLEAN AS $$
    SELECT EXISTS (
        SELECT 1 FROM asset_exclusions e
        WHERE e.space_id=sid AND (
            (e.kind='domain' AND (asset_scope_host(raw)=e.value
             OR right(asset_scope_host(raw),length(e.value)+1)='.'||e.value))
            OR (e.kind='ip' AND asset_scope_host(raw)=e.value)
        )
    );
$$ LANGUAGE sql VOLATILE;

CREATE OR REPLACE FUNCTION enforce_asset_scope_exclusion() RETURNS trigger AS $$
DECLARE h TEXT; original_domains INT;
BEGIN
    -- Only primary identity changes need checking. Review/priority updates and
    -- existing named services on a shared, excluded IP remain usable.
    h := asset_scope_host(COALESCE(NULLIF(NEW.url,''),NULLIF(NEW.domain,''),NEW.ip));
    IF asset_scope_excluded(NEW.space_id,h)
       OR (NEW.type IN ('root_domain','subdomain','service','endpoint')
           AND asset_scope_excluded(NEW.space_id,NEW.root_domain)) THEN
        RAISE EXCEPTION 'asset is excluded from this research space: %',h
          USING ERRCODE='23514', CONSTRAINT='asset_scope_excluded';
    END IF;
    IF NEW.type='ip' THEN
        original_domains := cardinality(NEW.bound_domains);
        NEW.bound_domains := ARRAY(SELECT d FROM unnest(NEW.bound_domains) d
            WHERE NOT asset_scope_excluded(NEW.space_id,d));
        IF original_domains>0 AND cardinality(NEW.bound_domains)=0 THEN
            RAISE EXCEPTION 'all bound domains are excluded from this research space'
              USING ERRCODE='23514', CONSTRAINT='asset_scope_excluded';
        END IF;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS trg_asset_scope_exclusion ON assets;
CREATE TRIGGER trg_asset_scope_exclusion BEFORE INSERT OR UPDATE OF domain,root_domain,url,ip,bound_domains,space_id
    ON assets FOR EACH ROW EXECUTE FUNCTION enforce_asset_scope_exclusion();
