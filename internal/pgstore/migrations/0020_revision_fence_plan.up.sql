-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

CREATE TABLE committed_plans (
    plan_id text NOT NULL,
    organization_id text NOT NULL,
    owner_kind text NOT NULL CHECK (owner_kind IN ('organization','team')),
    team_id text NOT NULL DEFAULT '',
    digest text NOT NULL CHECK (digest ~ '^sha256:[0-9a-f]{64}$'),
    audit_event_id text NOT NULL REFERENCES critical_intents(event_id) ON DELETE RESTRICT,
    document bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (organization_id, owner_kind, team_id, plan_id),
    CHECK ((owner_kind='team') = (team_id <> ''))
);
CREATE TABLE plan_idempotency (
    organization_id text NOT NULL,
    owner_kind text NOT NULL CHECK (owner_kind IN ('organization','team')),
    team_id text NOT NULL DEFAULT '',
    idempotency_key text NOT NULL CHECK (idempotency_key <> ''),
    request_digest text NOT NULL CHECK (request_digest ~ '^sha256:[0-9a-f]{64}CREATE FUNCTION kubron_immutable_plan() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'committed plans are immutable'; END;
$$;
CREATE TRIGGER committed_plans_immutable BEFORE UPDATE OR DELETE ON committed_plans
 FOR EACH ROW EXECUTE FUNCTION kubron_immutable_plan();

-- Organization-scoped fence. Domain triggers and CommitPlan share this row lock.
CREATE TABLE organization_revision_fences (
 organization_id text PRIMARY KEY CHECK (organization_id <> ''),
 revision bigint NOT NULL CHECK (revision > 0),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE FUNCTION kubron_advance_org_fence(p_org_id text) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
 IF p_org_id IS NULL OR p_org_id='' THEN RAISE EXCEPTION 'missing organization fence' USING ERRCODE='23514'; END IF;
 INSERT INTO organization_revision_fences(organization_id,revision) VALUES(p_org_id,2)
 ON CONFLICT(organization_id) DO UPDATE SET revision=organization_revision_fences.revision+1,updated_at=clock_timestamp();
END; $$;
CREATE OR REPLACE FUNCTION kubron_fence_row_change() RETURNS trigger LANGUAGE plpgsql AS $fence_fn$
DECLARE v jsonb; old_v jsonb; org text; old_org text; tid text; cid text;
BEGIN
 IF TG_OP='DELETE' THEN v:=to_jsonb(OLD); ELSE v:=to_jsonb(NEW); END IF;
 org:=COALESCE(v->>'owner_org_id',v->>'org_id',v->>'organization_id');
 IF org IS NULL AND v ? 'team_id' THEN
   tid:=v->>'team_id';
   SELECT org_id::text INTO org FROM teams WHERE id::text=tid;
 END IF;
 IF org IS NULL AND v ? 'cluster_id' THEN
   cid:=v->>'cluster_id';
   SELECT t.org_id::text INTO org FROM clusters c JOIN teams t ON t.id=c.team_id WHERE c.id::text=cid;
 END IF;
 IF TG_OP='UPDATE' THEN
   old_v:=to_jsonb(OLD);
   old_org:=COALESCE(old_v->>'owner_org_id',old_v->>'org_id',old_v->>'organization_id');
   IF old_org IS NULL AND old_v ? 'team_id' THEN
     tid:=old_v->>'team_id';
     SELECT org_id::text INTO old_org FROM teams WHERE id::text=tid;
   END IF;
   IF old_org IS NULL AND old_v ? 'cluster_id' THEN
     cid:=old_v->>'cluster_id';
     SELECT t.org_id::text INTO old_org FROM clusters c JOIN teams t ON t.id=c.team_id WHERE c.id::text=cid;
   END IF;
 END IF;
 IF (org IS NULL OR org='') AND TG_TABLE_NAME='cluster_credentials' THEN
   IF TG_OP='DELETE' THEN RETURN OLD; ELSE RETURN NEW; END IF;
 END IF;
 IF org IS NULL OR org='' THEN RAISE EXCEPTION 'unsupported organization fence writer' USING ERRCODE='23514'; END IF;
 IF TG_OP='UPDATE' AND (old_org IS NULL OR old_org='') THEN
   RAISE EXCEPTION 'unsupported previous organization fence owner' USING ERRCODE='23514';
 END IF;
 IF TG_OP='UPDATE' AND old_org <> org THEN
   -- All cross-organization transfers acquire fence rows in the same order.
   IF old_org < org THEN
     PERFORM kubron_advance_org_fence(old_org);
     PERFORM kubron_advance_org_fence(org);
   ELSE
     PERFORM kubron_advance_org_fence(org);
     PERFORM kubron_advance_org_fence(old_org);
   END IF;
 ELSE
   PERFORM kubron_advance_org_fence(org);
 END IF;
 IF TG_OP='DELETE' THEN RETURN OLD; ELSE RETURN NEW; END IF;
END; $fence_fn$;
CREATE TRIGGER target_groups_revision_fence AFTER INSERT OR UPDATE OR DELETE ON target_groups FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();
CREATE TRIGGER autonomy_heads_revision_fence AFTER INSERT OR UPDATE OR DELETE ON autonomy_heads FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();
CREATE TRIGGER clusters_revision_fence AFTER INSERT OR UPDATE OR DELETE ON clusters FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();
-- BEFORE is required for DELETE: after the parent cluster is deleted, its team/org
-- can no longer be resolved from cluster_credentials.cluster_id.
CREATE TRIGGER cluster_credentials_revision_fence BEFORE INSERT OR UPDATE OR DELETE ON cluster_credentials FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();
),
    plan_id text NOT NULL,
    audit_event_id text NOT NULL REFERENCES critical_intents(event_id) ON DELETE RESTRICT,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (organization_id, owner_kind, team_id, idempotency_key),
    UNIQUE (organization_id, owner_kind, team_id, plan_id),
    FOREIGN KEY (organization_id,owner_kind,team_id,plan_id)
      REFERENCES committed_plans(organization_id,owner_kind,team_id,plan_id) ON DELETE RESTRICT,
    CHECK ((owner_kind='team') = (team_id <> ''))
);

-- Immutable Plan bytes must agree with the indexed tenant, digest and audit metadata.
-- The cast also rejects malformed/non-UTF8 documents at the persistence boundary.
ALTER TABLE committed_plans ADD CONSTRAINT committed_plans_document_consistency CHECK (
    convert_from(document, 'UTF8')::jsonb->>'id' IS NOT DISTINCT FROM plan_id AND
    convert_from(document, 'UTF8')::jsonb->>'digest' IS NOT DISTINCT FROM digest AND
    convert_from(document, 'UTF8')::jsonb->>'audit_event_id' IS NOT DISTINCT FROM audit_event_id AND
    convert_from(document, 'UTF8')::jsonb #>> '{owner,kind}' IS NOT DISTINCT FROM owner_kind AND
    convert_from(document, 'UTF8')::jsonb #>> '{owner,organization_id}' IS NOT DISTINCT FROM organization_id AND
    COALESCE(convert_from(document, 'UTF8')::jsonb #>> '{owner,team_id}', '') IS NOT DISTINCT FROM team_id
);

-- The receipt's audit event must be the same intent recorded on its immutable Plan.
ALTER TABLE committed_plans ADD CONSTRAINT committed_plans_audit_identity_unique
    UNIQUE (organization_id, owner_kind, team_id, plan_id, audit_event_id);
ALTER TABLE plan_idempotency ADD CONSTRAINT plan_idempotency_audit_identity_fk
    FOREIGN KEY (organization_id, owner_kind, team_id, plan_id, audit_event_id)
    REFERENCES committed_plans (organization_id, owner_kind, team_id, plan_id, audit_event_id)
    ON DELETE RESTRICT;
CREATE FUNCTION kubron_immutable_plan() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'committed plans are immutable'; END;
$$;
CREATE TRIGGER committed_plans_immutable BEFORE UPDATE OR DELETE ON committed_plans
 FOR EACH ROW EXECUTE FUNCTION kubron_immutable_plan();

-- Organization-scoped fence. Domain triggers and CommitPlan share this row lock.
CREATE TABLE organization_revision_fences (
 organization_id text PRIMARY KEY CHECK (organization_id <> ''),
 revision bigint NOT NULL CHECK (revision > 0),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE FUNCTION kubron_advance_org_fence(p_org_id text) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
 IF p_org_id IS NULL OR p_org_id='' THEN RAISE EXCEPTION 'missing organization fence' USING ERRCODE='23514'; END IF;
 INSERT INTO organization_revision_fences(organization_id,revision) VALUES(p_org_id,2)
 ON CONFLICT(organization_id) DO UPDATE SET revision=organization_revision_fences.revision+1,updated_at=clock_timestamp();
END; $$;
CREATE OR REPLACE FUNCTION kubron_fence_row_change() RETURNS trigger LANGUAGE plpgsql AS $fence_fn$
DECLARE v jsonb; old_v jsonb; org text; old_org text; tid text; cid text;
BEGIN
 IF TG_OP='DELETE' THEN v:=to_jsonb(OLD); ELSE v:=to_jsonb(NEW); END IF;
 org:=COALESCE(v->>'owner_org_id',v->>'org_id',v->>'organization_id');
 IF org IS NULL AND v ? 'team_id' THEN
   tid:=v->>'team_id';
   SELECT org_id::text INTO org FROM teams WHERE id::text=tid;
 END IF;
 IF org IS NULL AND v ? 'cluster_id' THEN
   cid:=v->>'cluster_id';
   SELECT t.org_id::text INTO org FROM clusters c JOIN teams t ON t.id=c.team_id WHERE c.id::text=cid;
 END IF;
 IF TG_OP='UPDATE' THEN
   old_v:=to_jsonb(OLD);
   old_org:=COALESCE(old_v->>'owner_org_id',old_v->>'org_id',old_v->>'organization_id');
   IF old_org IS NULL AND old_v ? 'team_id' THEN
     tid:=old_v->>'team_id';
     SELECT org_id::text INTO old_org FROM teams WHERE id::text=tid;
   END IF;
   IF old_org IS NULL AND old_v ? 'cluster_id' THEN
     cid:=old_v->>'cluster_id';
     SELECT t.org_id::text INTO old_org FROM clusters c JOIN teams t ON t.id=c.team_id WHERE c.id::text=cid;
   END IF;
 END IF;
 IF (org IS NULL OR org='') AND TG_TABLE_NAME='cluster_credentials' THEN
   IF TG_OP='DELETE' THEN RETURN OLD; ELSE RETURN NEW; END IF;
 END IF;
 IF org IS NULL OR org='' THEN RAISE EXCEPTION 'unsupported organization fence writer' USING ERRCODE='23514'; END IF;
 IF TG_OP='UPDATE' AND (old_org IS NULL OR old_org='') THEN
   RAISE EXCEPTION 'unsupported previous organization fence owner' USING ERRCODE='23514';
 END IF;
 IF TG_OP='UPDATE' AND old_org <> org THEN
   -- All cross-organization transfers acquire fence rows in the same order.
   IF old_org < org THEN
     PERFORM kubron_advance_org_fence(old_org);
     PERFORM kubron_advance_org_fence(org);
   ELSE
     PERFORM kubron_advance_org_fence(org);
     PERFORM kubron_advance_org_fence(old_org);
   END IF;
 ELSE
   PERFORM kubron_advance_org_fence(org);
 END IF;
 IF TG_OP='DELETE' THEN RETURN OLD; ELSE RETURN NEW; END IF;
END; $fence_fn$;
CREATE TRIGGER target_groups_revision_fence AFTER INSERT OR UPDATE OR DELETE ON target_groups FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();
CREATE TRIGGER autonomy_heads_revision_fence AFTER INSERT OR UPDATE OR DELETE ON autonomy_heads FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();
CREATE TRIGGER clusters_revision_fence AFTER INSERT OR UPDATE OR DELETE ON clusters FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();
-- BEFORE is required for DELETE: after the parent cluster is deleted, its team/org
-- can no longer be resolved from cluster_credentials.cluster_id.
CREATE TRIGGER cluster_credentials_revision_fence BEFORE INSERT OR UPDATE OR DELETE ON cluster_credentials FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();
