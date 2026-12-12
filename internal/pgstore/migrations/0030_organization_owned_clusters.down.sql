-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

DO $rollback$
BEGIN
    IF EXISTS (SELECT 1 FROM clusters WHERE team_id IS NULL) THEN
        RAISE EXCEPTION 'cannot rollback Organization-owned clusters without an explicit ownership migration';
    END IF;
END;
$rollback$;

DROP TRIGGER IF EXISTS clusters_revision_fence ON clusters;
DROP TRIGGER IF EXISTS clusters_set_owner ON clusters;
DROP FUNCTION IF EXISTS kubron_clusters_set_owner();
DROP INDEX IF EXISTS clusters_org_name_key;
ALTER TABLE clusters DROP CONSTRAINT IF EXISTS clusters_team_org_fkey;
ALTER TABLE clusters DROP CONSTRAINT IF EXISTS clusters_org_id_fkey;
ALTER TABLE teams DROP CONSTRAINT IF EXISTS teams_id_org_unique;
ALTER TABLE clusters ALTER COLUMN team_id SET NOT NULL;
ALTER TABLE clusters DROP COLUMN org_id;

-- Restore the pre-D0 cluster-owned revision lookup from migration 0026.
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
 v jsonb; old_v jsonb; org text; old_org text; tid text; cid text;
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
 IF (org IS NULL OR org='') AND TG_TABLE_NAME='cluster_credentials' AND TG_OP='DELETE' THEN RETURN OLD; END IF;
 IF (org IS NULL OR org='') AND TG_TABLE_NAME='cluster_credentials' AND TG_OP='INSERT' THEN RETURN NEW; END IF;
 IF org IS NULL OR org='' THEN RAISE EXCEPTION 'unsupported organization fence writer' USING ERRCODE='23514'; END IF;
 IF TG_OP='UPDATE' AND (old_org IS NULL OR old_org='') THEN RAISE EXCEPTION 'unsupported previous organization fence owner' USING ERRCODE='23514'; END IF;
 IF TG_OP='UPDATE' AND old_org <> org THEN
   IF old_org < org THEN PERFORM kubron_advance_org_fence(old_org); PERFORM kubron_advance_org_fence(org);
   ELSE PERFORM kubron_advance_org_fence(org); PERFORM kubron_advance_org_fence(old_org); END IF;
 ELSE PERFORM kubron_advance_org_fence(org); END IF;
 IF TG_OP='DELETE' THEN RETURN OLD; ELSE RETURN NEW; END IF;
END;
$fence_fn$;
