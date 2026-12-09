-- Requires spaces_schema.sql to have added space_id NOT NULL DEFAULT 1 to
-- assets, companies and company_scope. Keep historical index names so the base
-- schema's CREATE INDEX IF NOT EXISTS never reintroduces global uniqueness.
-- InitAssetSpacesSchema executes this migration in one transaction.
SELECT pg_advisory_xact_lock(7337741011);

ALTER TABLE companies DROP CONSTRAINT IF EXISTS companies_nkey_key;
CREATE UNIQUE INDEX IF NOT EXISTS uq_companies_space_nkey ON companies(space_id, nkey);
CREATE UNIQUE INDEX IF NOT EXISTS uq_companies_space_id ON companies(space_id, id);

DO $$
DECLARE item record;
BEGIN
    FOR item IN SELECT * FROM (VALUES
      ('uq_av2_root_domain', '(space_id, domain) WHERE type = ''root_domain'''),
      ('uq_av2_ip', '(space_id, ip) WHERE type = ''ip'''),
      ('uq_av2_subdomain', '(space_id, domain, COALESCE(record_type,'''')) WHERE type = ''subdomain'''),
      ('uq_av2_app_bundle', '(space_id, bundle_id) WHERE type = ''app'' AND bundle_id IS NOT NULL'),
      ('uq_av2_app_name', '(space_id, app_name) WHERE type = ''app'' AND bundle_id IS NULL'),
      ('uq_av2_service_http', '(space_id, url) WHERE type = ''service'' AND service_type = ''http'''),
      ('uq_av2_service_other', '(space_id, COALESCE(domain,''''), COALESCE(ip,''''), port, service_name) WHERE type = ''service'' AND service_type = ''other'''),
      ('uq_av2_endpoint', '(space_id, url, method) WHERE type = ''endpoint''')
    ) AS v(index_name, index_tail)
    LOOP
        IF EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
                   WHERE c.relname = item.index_name AND n.nspname = current_schema()
                     AND position('space_id' in pg_get_indexdef(c.oid)) = 0) THEN
            EXECUTE format('DROP INDEX %I', item.index_name);
        END IF;
        EXECUTE format('CREATE UNIQUE INDEX IF NOT EXISTS %I ON assets %s', item.index_name, item.index_tail);
    END LOOP;

    IF EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'company_scope'::regclass
               AND conname = 'uq_sv2_domain' AND position('space_id' in pg_get_constraintdef(oid)) = 0) THEN
        ALTER TABLE company_scope DROP CONSTRAINT uq_sv2_domain;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'company_scope'::regclass AND conname = 'uq_sv2_domain') THEN
        ALTER TABLE company_scope ADD CONSTRAINT uq_sv2_domain UNIQUE (space_id, company_id, domain);
    END IF;
    IF EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'company_scope'::regclass
               AND conname = 'uq_sv2_net' AND position('space_id' in pg_get_constraintdef(oid)) = 0) THEN
        ALTER TABLE company_scope DROP CONSTRAINT uq_sv2_net;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'company_scope'::regclass AND conname = 'uq_sv2_net') THEN
        ALTER TABLE company_scope ADD CONSTRAINT uq_sv2_net UNIQUE (space_id, company_id, net);
    END IF;

    -- Deferred NO ACTION cooperates with the historical single-column FK's
    -- ON DELETE SET NULL, while also preventing cross-space company references.
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'assets'::regclass AND conname = 'fk_assets_space_company') THEN
        ALTER TABLE assets ADD CONSTRAINT fk_assets_space_company
          FOREIGN KEY (space_id, company_id) REFERENCES companies(space_id, id)
          DEFERRABLE INITIALLY DEFERRED;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'company_scope'::regclass AND conname = 'fk_scope_space_company') THEN
        ALTER TABLE company_scope ADD CONSTRAINT fk_scope_space_company
          FOREIGN KEY (space_id, company_id) REFERENCES companies(space_id, id) ON DELETE CASCADE;
    END IF;
END $$;
CREATE INDEX IF NOT EXISTS idx_assets_space_type_seen ON assets(space_id, type, last_seen DESC);
CREATE INDEX IF NOT EXISTS idx_assets_space_company ON assets(space_id, company_id);
CREATE INDEX IF NOT EXISTS idx_scope_space_domain ON company_scope(space_id, domain) WHERE kind = 'domain';
