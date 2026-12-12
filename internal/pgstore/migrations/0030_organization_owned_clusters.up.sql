-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Clusters are owned either by an Organization (team_id NULL) or by one Team.
-- The explicit org_id keeps ownership independently verifiable and lets revision-fence
-- triggers resolve Organization-owned clusters without manufacturing a Team.
ALTER TABLE clusters ADD COLUMN org_id text;

CREATE FUNCTION kubron_clusters_set_owner() RETURNS trigger LANGUAGE plpgsql AS $cluster_owner$
DECLARE team_org text;
BEGIN
    IF NEW.org_id IS NULL OR NEW.org_id = '' THEN
        IF NEW.team_id IS NOT NULL THEN
            SELECT org_id::text INTO NEW.org_id FROM teams WHERE id = NEW.team_id;
        END IF;
    END IF;
    IF NEW.org_id IS NULL OR NEW.org_id = '' THEN
        RAISE EXCEPTION 'cluster organization owner is required' USING ERRCODE='23514';
    END IF;
    IF NEW.team_id IS NOT NULL THEN
        SELECT org_id::text INTO team_org FROM teams WHERE id = NEW.team_id;
        IF team_org IS NULL OR team_org <> NEW.org_id THEN
            RAISE EXCEPTION 'cluster Team must belong to its Organization' USING ERRCODE='23514';
        END IF;
    END IF;
    IF TG_OP = 'UPDATE' AND OLD.org_id IS NOT NULL THEN
        IF OLD.org_id IS DISTINCT FROM NEW.org_id OR OLD.team_id IS DISTINCT FROM NEW.team_id THEN
            RAISE EXCEPTION 'cluster ownership is immutable' USING ERRCODE='23514';
        END IF;
    END IF;
    RETURN NEW;
END;
$cluster_owner$;

-- Backfill Organization ownership from the existing Team owner before making org_id mandatory.
UPDATE clusters c SET org_id = t.org_id
FROM teams t WHERE t.id = c.team_id;

CREATE TRIGGER clusters_set_owner
    BEFORE INSERT OR UPDATE OF org_id, team_id ON clusters
    FOR EACH ROW EXECUTE FUNCTION kubron_clusters_set_owner();

DO $check$
BEGIN
    IF EXISTS (SELECT 1 FROM clusters WHERE org_id IS NULL OR org_id = '') THEN
        RAISE EXCEPTION 'cannot resolve Organization owner for every existing cluster';
    END IF;
END;
$check$;

ALTER TABLE clusters ALTER COLUMN org_id SET NOT NULL;
ALTER TABLE clusters ADD CONSTRAINT clusters_org_id_fkey
    FOREIGN KEY (org_id) REFERENCES organizations(id) ON DELETE RESTRICT;
ALTER TABLE clusters ALTER COLUMN team_id DROP NOT NULL;

-- The composite FK prevents a Team from another Organization being attached to this cluster.
ALTER TABLE teams ADD CONSTRAINT teams_id_org_unique UNIQUE (id, org_id);
ALTER TABLE clusters ADD CONSTRAINT clusters_team_org_fkey
    FOREIGN KEY (team_id, org_id) REFERENCES teams(id, org_id) ON DELETE RESTRICT;

CREATE UNIQUE INDEX clusters_org_name_key
    ON clusters (org_id, lower(display_name)) WHERE team_id IS NULL;

-- The clusters_revision_fence trigger was installed by migration 0020. Its function is
-- replaced below so the existing trigger continues to advance the Organization fence.

-- Cluster-owned credentials resolve their Organization directly from the trusted cluster row.
CREATE OR REPLACE FUNCTION kubron_fence_cluster_owned_row_change() RETURNS trigger LANGUAGE plpgsql AS $fence_fn$
DECLARE v jsonb; old_v jsonb; cid text; old_cid text; org text; old_org text;
BEGIN
    IF TG_OP = 'DELETE' THEN v := to_jsonb(OLD); ELSE v := to_jsonb(NEW); END IF;
    cid := v->>'cluster_id';
    SELECT c.org_id::text INTO org FROM clusters c WHERE c.id::text = cid;
    IF TG_OP = 'UPDATE' THEN
        old_v := to_jsonb(OLD);
        old_cid := old_v->>'cluster_id';
        SELECT c.org_id::text INTO old_org FROM clusters c WHERE c.id::text = old_cid;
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
   SELECT c.org_id::text INTO org FROM clusters c WHERE c.id::text=cid;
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
     SELECT c.org_id::text INTO old_org FROM clusters c WHERE c.id::text=cid;
   END IF;
 END IF;

 IF (org IS NULL OR org='') AND TG_TABLE_NAME='cluster_credentials' AND TG_OP='DELETE' THEN
   RETURN OLD;
 END IF;
 IF (org IS NULL OR org='') AND TG_TABLE_NAME='cluster_credentials' AND TG_OP='INSERT' THEN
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
