-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Missing owner resolution is tolerated only for cascading DELETEs: the parent
-- organization's own trigger advances the fence. INSERT/UPDATE must never silently
-- skip the fence when the owner cannot be resolved.
CREATE OR REPLACE FUNCTION kubron_fence_team_owned_row_change() RETURNS trigger LANGUAGE plpgsql AS $fence_fn$
DECLARE v jsonb; old_v jsonb; org text; old_org text;
BEGIN
    IF TG_OP = 'DELETE' THEN v := to_jsonb(OLD); ELSE v := to_jsonb(NEW); END IF;
    SELECT org_id::text INTO org FROM teams WHERE id::text = v->>'team_id';
    IF TG_OP = 'UPDATE' THEN
        old_v := to_jsonb(OLD);
        SELECT org_id::text INTO old_org FROM teams WHERE id::text = old_v->>'team_id';
    END IF;
    IF org IS NULL OR org = '' THEN
        IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
        RAISE EXCEPTION 'unsupported team-owned organization fence' USING ERRCODE='23514';
    END IF;
    IF TG_OP = 'UPDATE' AND (old_org IS NULL OR old_org = '') THEN
        RAISE EXCEPTION 'unsupported previous team owner fence' USING ERRCODE='23514';
    END IF;
    IF TG_OP = 'UPDATE' AND old_org <> org THEN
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
    IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END;
$fence_fn$;

CREATE OR REPLACE FUNCTION kubron_fence_cluster_owned_row_change() RETURNS trigger LANGUAGE plpgsql AS $fence_fn$
DECLARE v jsonb; old_v jsonb; cid text; old_cid text; org text; old_org text;
BEGIN
    IF TG_OP = 'DELETE' THEN v := to_jsonb(OLD); ELSE v := to_jsonb(NEW); END IF;
    cid := v->>'cluster_id';
    SELECT t.org_id::text INTO org FROM clusters c JOIN teams t ON t.id = c.team_id WHERE c.id::text = cid;
    IF TG_OP = 'UPDATE' THEN
        old_v := to_jsonb(OLD);
        old_cid := old_v->>'cluster_id';
        SELECT t.org_id::text INTO old_org FROM clusters c JOIN teams t ON t.id = c.team_id WHERE c.id::text = old_cid;
    END IF;
    IF org IS NULL OR org = '' THEN
        IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
        -- These concrete credential tables have real FKs to clusters. For their
        -- INSERT paths, let PostgreSQL report a missing parent as 23503 so the
        -- repository can preserve its not-found contract. Temporary or future
        -- cluster-owned writers without those FKs must still fail closed.
        IF TG_TABLE_NAME IN ('cluster_credentials', 'argo_tokens') AND TG_OP = 'INSERT' THEN
            RETURN NEW;
        END IF;
        RAISE EXCEPTION 'unsupported cluster-owned organization fence' USING ERRCODE='23514';
    END IF;
    IF TG_OP = 'UPDATE' AND (old_org IS NULL OR old_org = '') THEN
        RAISE EXCEPTION 'unsupported previous cluster owner fence' USING ERRCODE='23514';
    END IF;
    IF TG_OP = 'UPDATE' AND old_org <> org THEN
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
    IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END;
$fence_fn$;

CREATE OR REPLACE FUNCTION kubron_fence_row_change() RETURNS trigger LANGUAGE plpgsql AS $fence_fn$
DECLARE
 v jsonb;
 old_v jsonb;
 org text;
 old_org text;
 tid text;
 cid text;
BEGIN
 IF TG_OP='DELETE' THEN
   v:=to_jsonb(OLD);
 ELSE
   v:=to_jsonb(NEW);
 END IF;

 org:=COALESCE(v->>'owner_org_id',v->>'org_id',v->>'organization_id');
 IF org IS NULL AND v ? 'team_id' THEN
   tid:=v->>'team_id';
   SELECT org_id::text INTO org FROM teams WHERE id::text=tid;
 END IF;
 IF org IS NULL AND v ? 'cluster_id' THEN
   cid:=v->>'cluster_id';
   SELECT t.org_id::text INTO org
   FROM clusters c JOIN teams t ON t.id=c.team_id
   WHERE c.id::text=cid;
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
     SELECT t.org_id::text INTO old_org
     FROM clusters c JOIN teams t ON t.id=c.team_id
     WHERE c.id::text=cid;
   END IF;
 END IF;

 -- A cascading credential DELETE may run after its parent cluster is no longer visible.
 -- Every other unresolved path is unsupported and must fail closed.
 IF (org IS NULL OR org='') AND TG_TABLE_NAME='cluster_credentials' AND TG_OP='DELETE' THEN
   RETURN OLD;
 END IF;
 IF (org IS NULL OR org='') AND TG_TABLE_NAME='cluster_credentials' AND TG_OP='INSERT' THEN
   -- The cluster_credentials.cluster_id FK reports a missing parent as 23503.
   -- Keep this exception scoped to the concrete FK-backed table and INSERT only.
   RETURN NEW;
 END IF;
 IF org IS NULL OR org='' THEN
   RAISE EXCEPTION 'unsupported organization fence writer' USING ERRCODE='23514';
 END IF;
 IF TG_OP='UPDATE' AND (old_org IS NULL OR old_org='') THEN
   RAISE EXCEPTION 'unsupported previous organization fence owner' USING ERRCODE='23514';
 END IF;

 IF TG_OP='UPDATE' AND old_org <> org THEN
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
END;
$fence_fn$;
