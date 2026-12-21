-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Principal and membership changes participate in the same organization fence as
-- Target and Autonomy mutations. Login timestamps are deliberately excluded.
CREATE TRIGGER users_revision_fence_insert_delete
    AFTER INSERT OR DELETE ON users
    FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();
CREATE TRIGGER users_revision_fence_security_update
    AFTER UPDATE OF org_id, org_role, role, username, disabled, must_change_password,
                    password_hash, external_issuer, external_subject ON users
    FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();

-- Team ownership changes and deletion invalidate all Plans in the owning organization.
CREATE TRIGGER teams_revision_fence_insert_delete
    AFTER INSERT OR DELETE ON teams
    FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();
CREATE TRIGGER teams_revision_fence_owner_update
    AFTER UPDATE OF org_id ON teams
    FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();

-- Team-owned rows resolve their organization through teams. During a cascading DELETE
-- the parent can already be invisible; the parent writer has its own fence trigger.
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
        RETURN NEW;
    END IF;
    IF TG_OP = 'UPDATE' AND (old_org IS NULL OR old_org = '') THEN
        RAISE EXCEPTION 'unsupported previous team owner fence' USING ERRCODE='23514';
    END IF;
    IF TG_OP = 'UPDATE' AND old_org <> org THEN
        -- Consistent lock ordering prevents opposite-direction ownership-transfer deadlocks.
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

CREATE TRIGGER memberships_revision_fence
    BEFORE INSERT OR UPDATE OR DELETE ON memberships
    FOR EACH ROW EXECUTE FUNCTION kubron_fence_team_owned_row_change();
CREATE TRIGGER group_mappings_revision_fence
    BEFORE INSERT OR UPDATE OR DELETE ON group_mappings
    FOR EACH ROW EXECUTE FUNCTION kubron_fence_team_owned_row_change();
CREATE TRIGGER helm_repositories_revision_fence
    BEFORE INSERT OR UPDATE OR DELETE ON helm_repositories
    FOR EACH ROW EXECUTE FUNCTION kubron_fence_team_owned_row_change();

-- Argo CD tokens are cluster-owned credentials; cluster deletion already advances the
-- fence, so a cascade may safely skip when the parent cluster is no longer visible.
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
        RETURN NEW;
    END IF;
    IF TG_OP = 'UPDATE' AND (old_org IS NULL OR old_org = '') THEN
        RAISE EXCEPTION 'unsupported previous cluster owner fence' USING ERRCODE='23514';
    END IF;
    IF TG_OP = 'UPDATE' AND old_org <> org THEN
        -- Consistent lock ordering prevents opposite-direction ownership-transfer deadlocks.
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

CREATE TRIGGER argo_tokens_revision_fence
    BEFORE INSERT OR UPDATE OR DELETE ON argo_tokens
    FOR EACH ROW EXECUTE FUNCTION kubron_fence_cluster_owned_row_change();
