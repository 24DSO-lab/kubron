-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

CREATE TABLE local_permission_grants (
    grant_id text PRIMARY KEY CHECK (grant_id <> ''),
    principal_kind text NOT NULL DEFAULT 'service' CHECK (principal_kind = 'service'),
    principal_id text NOT NULL,
    org_id text NOT NULL REFERENCES organizations(id) ON DELETE RESTRICT,
    principal_team_id text NOT NULL DEFAULT '' CHECK (principal_team_id = ''),
    principal_revision bigint NOT NULL CHECK (principal_revision > 0),
    permission text NOT NULL CHECK (permission = 'operate'),
    cluster_id text NOT NULL REFERENCES clusters(id) ON DELETE RESTRICT,
    team_id text NOT NULL DEFAULT '',
    state text NOT NULL CHECK (state IN ('active', 'revoked')),
    revision bigint NOT NULL CHECK (revision > 0),
    document jsonb NOT NULL,
    FOREIGN KEY (principal_kind, principal_id)
        REFERENCES technical_identities(principal_kind, principal_id) ON DELETE RESTRICT,
    CHECK (document->>'ID' IS NOT DISTINCT FROM grant_id),
    CHECK (document->>'Revision' IS NOT DISTINCT FROM revision::text),
    CHECK (document->>'State' IS NOT DISTINCT FROM state),
    CHECK (document->>'PrincipalRevision' IS NOT DISTINCT FROM principal_revision::text),
    CHECK (document->>'Permission' IS NOT DISTINCT FROM permission),
    CHECK (document->>'ClusterID' IS NOT DISTINCT FROM cluster_id),
    CHECK (document->>'TeamID' IS NOT DISTINCT FROM team_id),
    CHECK (document #>> '{Principal,Kind}' IS NOT DISTINCT FROM principal_kind),
    CHECK (document #>> '{Principal,ID}' IS NOT DISTINCT FROM principal_id),
    CHECK (document #>> '{Principal,OrgID}' IS NOT DISTINCT FROM org_id),
    CHECK (document #>> '{Principal,TeamID}' IS NOT DISTINCT FROM principal_team_id)
);

CREATE UNIQUE INDEX local_permission_grants_active_scope_key
    ON local_permission_grants(principal_kind, principal_id, permission, cluster_id)
    WHERE state = 'active';
CREATE INDEX local_permission_grants_principal_idx
    ON local_permission_grants(org_id, principal_id, grant_id);

CREATE FUNCTION kubron_local_permission_grant_no_delete() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'local permission grants are revoked, not deleted' USING ERRCODE = '23514';
END $$;
CREATE TRIGGER local_permission_grants_no_delete
    BEFORE DELETE ON local_permission_grants FOR EACH ROW
    EXECUTE FUNCTION kubron_local_permission_grant_no_delete();
CREATE FUNCTION kubron_local_permission_grant_revoke_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.state <> 'active' OR NEW.state <> 'revoked' OR NEW.revision <> OLD.revision + 1 OR
       (NEW.document - ARRAY['Revision','State','LastMutationID','LastAuditEventID']) IS DISTINCT FROM
       (OLD.document - ARRAY['Revision','State','LastMutationID','LastAuditEventID']) THEN
        RAISE EXCEPTION 'local permission grants are immutable except for terminal revoke' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER local_permission_grants_revoke_only
    BEFORE UPDATE ON local_permission_grants FOR EACH ROW
    EXECUTE FUNCTION kubron_local_permission_grant_revoke_only();
CREATE TRIGGER local_permission_grants_revision_fence
    AFTER INSERT OR UPDATE OR DELETE ON local_permission_grants FOR EACH ROW
    EXECUTE FUNCTION kubron_fence_row_change();
CREATE TRIGGER local_permission_grants_revision_fence_truncate
    BEFORE TRUNCATE ON local_permission_grants FOR EACH STATEMENT
    EXECUTE FUNCTION kubron_fence_truncate();

CREATE FUNCTION kubron_local_permission_grant_owner_check() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE principal_org text; principal_team text; cluster_org text; cluster_team text;
BEGIN
    SELECT org_id, team_id INTO principal_org, principal_team FROM technical_identities
        WHERE principal_kind = NEW.principal_kind AND principal_id = NEW.principal_id;
    SELECT org_id, COALESCE(team_id, '') INTO cluster_org, cluster_team FROM clusters WHERE id = NEW.cluster_id;
    IF principal_org IS NULL OR principal_org <> NEW.org_id OR principal_team <> '' OR
       cluster_org IS NULL OR cluster_org <> NEW.org_id OR cluster_team <> NEW.team_id THEN
        RAISE EXCEPTION 'local permission grant ownership mismatch' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER local_permission_grants_owner_check
    BEFORE INSERT OR UPDATE OF principal_kind, principal_id, org_id, principal_team_id, principal_revision, permission, cluster_id, team_id
    ON local_permission_grants FOR EACH ROW
    EXECUTE FUNCTION kubron_local_permission_grant_owner_check();
