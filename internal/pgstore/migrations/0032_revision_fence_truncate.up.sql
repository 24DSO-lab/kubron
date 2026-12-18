-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- The Organization Revision Fence is driven by row-level triggers, which TRUNCATE does not
-- fire. A TRUNCATE of a fenced table therefore removed Plan-vector facts without moving any
-- fence (gap G-1, ADR-0074). A statement-level BEFORE TRUNCATE trigger closes it: the
-- statement advances the fence of every Organization in the same transaction, so every
-- Plan built before it conflicts, and a missing fence row fails closed (23514) exactly as
-- for row-level writers. TRUNCATE of the fence table itself is rejected, because destroying
-- fence rows would let revisions restart from 1.

CREATE OR REPLACE FUNCTION kubron_fence_truncate() RETURNS trigger LANGUAGE plpgsql AS $fence_fn$
BEGIN
    IF EXISTS (
        SELECT 1 FROM organizations o
        WHERE NOT EXISTS (SELECT 1 FROM organization_revision_fences f WHERE f.organization_id = o.id)
    ) THEN
        RAISE EXCEPTION 'missing organization revision fence' USING ERRCODE = '23514';
    END IF;
    UPDATE organization_revision_fences SET revision = revision + 1, updated_at = clock_timestamp();
    RETURN NULL;
END;
$fence_fn$;

CREATE OR REPLACE FUNCTION kubron_fence_forbid_truncate() RETURNS trigger LANGUAGE plpgsql AS $fence_fn$
BEGIN
    RAISE EXCEPTION 'TRUNCATE of % would reset Organization revision fences', TG_TABLE_NAME USING ERRCODE = '23514';
END;
$fence_fn$;

CREATE TRIGGER organization_revision_fences_no_truncate
    BEFORE TRUNCATE ON organization_revision_fences
    FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_forbid_truncate();

CREATE TRIGGER target_groups_revision_fence_truncate BEFORE TRUNCATE ON target_groups FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();
CREATE TRIGGER autonomy_heads_revision_fence_truncate BEFORE TRUNCATE ON autonomy_heads FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();
CREATE TRIGGER clusters_revision_fence_truncate BEFORE TRUNCATE ON clusters FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();
CREATE TRIGGER users_revision_fence_truncate BEFORE TRUNCATE ON users FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();
CREATE TRIGGER teams_revision_fence_truncate BEFORE TRUNCATE ON teams FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();
CREATE TRIGGER memberships_revision_fence_truncate BEFORE TRUNCATE ON memberships FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();
CREATE TRIGGER group_mappings_revision_fence_truncate BEFORE TRUNCATE ON group_mappings FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();
CREATE TRIGGER helm_repositories_revision_fence_truncate BEFORE TRUNCATE ON helm_repositories FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();
CREATE TRIGGER cluster_credentials_revision_fence_truncate BEFORE TRUNCATE ON cluster_credentials FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();
CREATE TRIGGER argo_tokens_revision_fence_truncate BEFORE TRUNCATE ON argo_tokens FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();
CREATE TRIGGER principal_credentials_revision_fence_truncate BEFORE TRUNCATE ON principal_credentials FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();
CREATE TRIGGER technical_identities_revision_fence_truncate BEFORE TRUNCATE ON technical_identities FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();
CREATE TRIGGER identity_credential_bindings_revision_fence_truncate BEFORE TRUNCATE ON identity_credential_bindings FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();
CREATE TRIGGER authorization_grants_revision_fence_truncate BEFORE TRUNCATE ON authorization_grants FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();
CREATE TRIGGER authorization_delegations_revision_fence_truncate BEFORE TRUNCATE ON authorization_delegations FOR EACH STATEMENT EXECUTE FUNCTION kubron_fence_truncate();
