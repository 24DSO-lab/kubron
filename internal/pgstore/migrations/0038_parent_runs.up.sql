-- Parent orchestration is a separate aggregate. It has no plan_id and cannot be dispatched as a Run.
CREATE TABLE durable_parent_runs (
    parent_id text PRIMARY KEY,
    owner_kind text NOT NULL CHECK (owner_kind IN ('organization', 'team')),
    owner_org_id text NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    owner_team_id text,
    owner_scope_key text NOT NULL,
    idempotency_key text NOT NULL,
    request_digest text NOT NULL CHECK (request_digest ~ '^[0-9a-f]{64}$'),
    manifest_digest text NOT NULL CHECK (manifest_digest ~ '^[0-9a-f]{64}$'),
    version bigint NOT NULL CHECK (version > 0),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    CHECK ((owner_kind = 'organization' AND owner_team_id IS NULL AND owner_scope_key = 'organization|' || owner_org_id) OR
           (owner_kind = 'team' AND owner_team_id IS NOT NULL AND owner_scope_key = 'team|' || owner_org_id || '|' || owner_team_id)),
    FOREIGN KEY (owner_org_id, owner_team_id) REFERENCES teams(org_id, id),
    UNIQUE (owner_scope_key, parent_id),
    UNIQUE (owner_scope_key, idempotency_key)
);
CREATE INDEX durable_parent_runs_owner_updated_idx
    ON durable_parent_runs (owner_scope_key, updated_at DESC, parent_id DESC);

CREATE TABLE durable_parent_child_links (
    owner_scope_key text NOT NULL,
    parent_id text NOT NULL,
    slot_id text NOT NULL,
    child_owner_scope_key text NOT NULL,
    child_run_id text NOT NULL,
    child_state text NOT NULL,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (owner_scope_key, parent_id, slot_id),
    UNIQUE (child_run_id),
    FOREIGN KEY (child_owner_scope_key, child_run_id) REFERENCES durable_runs(owner_scope_key, run_id),
    FOREIGN KEY (owner_scope_key, parent_id) REFERENCES durable_parent_runs(owner_scope_key, parent_id) ON DELETE CASCADE
);

CREATE FUNCTION kubron_parent_run_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF pg_trigger_depth() <= 1 THEN
            RAISE EXCEPTION 'parent run evidence cannot be deleted' USING ERRCODE = '23514';
        END IF;
        RETURN OLD;
    END IF;
    IF (NEW.parent_id, NEW.owner_kind, NEW.owner_org_id, NEW.owner_team_id, NEW.owner_scope_key,
        NEW.idempotency_key, NEW.request_digest, NEW.manifest_digest, NEW.created_at,
        NEW.snapshot->'manifest', NEW.snapshot->'manifest_digest', NEW.snapshot->'owner',
        NEW.snapshot->'id', NEW.snapshot->'idempotency_key', NEW.snapshot->'request_digest')
       IS DISTINCT FROM
       (OLD.parent_id, OLD.owner_kind, OLD.owner_org_id, OLD.owner_team_id, OLD.owner_scope_key,
        OLD.idempotency_key, OLD.request_digest, OLD.manifest_digest, OLD.created_at,
        OLD.snapshot->'manifest', OLD.snapshot->'manifest_digest', OLD.snapshot->'owner',
        OLD.snapshot->'id', OLD.snapshot->'idempotency_key', OLD.snapshot->'request_digest')
       OR NEW.version <> OLD.version + 1 THEN
        RAISE EXCEPTION 'parent run identity and manifest are immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END $$;

CREATE FUNCTION kubron_parent_link_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF pg_trigger_depth() <= 1 THEN
            RAISE EXCEPTION 'parent child link cannot be deleted' USING ERRCODE = '23514';
        END IF;
        RETURN OLD;
    END IF;
    IF (NEW.owner_scope_key, NEW.parent_id, NEW.slot_id, NEW.child_owner_scope_key, NEW.child_run_id)
       IS DISTINCT FROM (OLD.owner_scope_key, OLD.parent_id, OLD.slot_id, OLD.child_owner_scope_key, OLD.child_run_id) THEN
        RAISE EXCEPTION 'parent child link identity is immutable' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER durable_parent_run_guard BEFORE UPDATE OR DELETE ON durable_parent_runs
    FOR EACH ROW EXECUTE FUNCTION kubron_parent_run_guard();
CREATE TRIGGER durable_parent_link_guard BEFORE UPDATE OR DELETE ON durable_parent_child_links
    FOR EACH ROW EXECUTE FUNCTION kubron_parent_link_guard();
-- Empty tables may be reached by TRUNCATE ... CASCADE on a referenced tenant table.
-- PostgreSQL holds an exclusive table lock while this trigger checks for evidence.
CREATE FUNCTION kubron_parent_no_truncate() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE has_rows boolean;
BEGIN
    EXECUTE format('SELECT EXISTS (SELECT 1 FROM %I.%I)', TG_TABLE_SCHEMA, TG_TABLE_NAME) INTO has_rows;
    IF has_rows THEN
        RAISE EXCEPTION 'TRUNCATE of parent evidence table % is forbidden', TG_TABLE_NAME USING ERRCODE = '23514';
    END IF;
    RETURN NULL;
END $$;
CREATE TRIGGER durable_parent_run_no_truncate BEFORE TRUNCATE ON durable_parent_runs
    FOR EACH STATEMENT EXECUTE FUNCTION kubron_parent_no_truncate();
CREATE TRIGGER durable_parent_link_no_truncate BEFORE TRUNCATE ON durable_parent_child_links
    FOR EACH STATEMENT EXECUTE FUNCTION kubron_parent_no_truncate();
