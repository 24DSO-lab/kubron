-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Backfill and maintain a fence for every organization, including organizations created
-- after this migration. An organization delete advances its fence before cascading children.
INSERT INTO organization_revision_fences (organization_id, revision)
    SELECT id, 1 FROM organizations
    ON CONFLICT (organization_id) DO NOTHING;
CREATE FUNCTION kubron_organization_revision_fence() RETURNS trigger LANGUAGE plpgsql AS $org_fence$
BEGIN
    IF TG_OP = 'DELETE' THEN
        PERFORM kubron_advance_org_fence(OLD.id);
        RETURN OLD;
    END IF;
    INSERT INTO organization_revision_fences (organization_id, revision)
        VALUES (NEW.id, 1) ON CONFLICT (organization_id) DO NOTHING;
    RETURN NEW;
END;
$org_fence$;
CREATE TRIGGER organizations_revision_fence_insert
    AFTER INSERT ON organizations FOR EACH ROW EXECUTE FUNCTION kubron_organization_revision_fence();
CREATE TRIGGER organizations_revision_fence_delete
    BEFORE DELETE ON organizations FOR EACH ROW EXECUTE FUNCTION kubron_organization_revision_fence();

-- Durable technical identities and cluster bindings. The JSON document is the domain
-- record; indexed columns are authoritative for tenant-scoped lookup and revision CAS.
CREATE TABLE technical_identities (
    principal_kind text NOT NULL CHECK (principal_kind IN ('team','service')),
    principal_id text NOT NULL CHECK (principal_id <> ''),
    org_id text NOT NULL REFERENCES organizations(id) ON DELETE RESTRICT,
    team_id text NOT NULL DEFAULT '',
    owner_kind text NOT NULL CHECK (owner_kind IN ('organization','team')),
    owner_team_id text NOT NULL DEFAULT '',
    state text NOT NULL CHECK (state IN ('active','suspended','revoked')),
    revision bigint NOT NULL CHECK (revision > 0),
    document jsonb NOT NULL,
    PRIMARY KEY (principal_kind, principal_id),
    CHECK ((principal_kind='team') = (team_id <> '')),
    CHECK ((owner_kind='team') = (owner_team_id <> '')),
    CHECK ((principal_kind='team') = (owner_kind='team')),
    CHECK (team_id = owner_team_id)
);
CREATE INDEX technical_identities_owner_idx
    ON technical_identities(owner_kind, org_id, owner_team_id, principal_kind, principal_id);

CREATE TABLE identity_credential_bindings (
    binding_id text PRIMARY KEY CHECK (binding_id <> ''),
    principal_kind text NOT NULL,
    principal_id text NOT NULL,
    org_id text NOT NULL REFERENCES organizations(id) ON DELETE RESTRICT,
    team_id text NOT NULL DEFAULT '',
    cluster_id text NOT NULL,
    state text NOT NULL CHECK (state IN ('pending','active','revoked')),
    revision bigint NOT NULL CHECK (revision > 0),
    created_at timestamptz NOT NULL,
    document jsonb NOT NULL,
    FOREIGN KEY (principal_kind, principal_id)
        REFERENCES technical_identities(principal_kind, principal_id) ON DELETE RESTRICT,
    CHECK ((principal_kind='team') = (team_id <> ''))
);
CREATE INDEX identity_bindings_principal_idx
    ON identity_credential_bindings(principal_kind, principal_id, cluster_id, created_at, binding_id);
CREATE UNIQUE INDEX identity_bindings_one_live_idx
    ON identity_credential_bindings(principal_kind, principal_id, cluster_id)
    WHERE state IN ('pending','active');

-- Every mutation participates in the same fence as Plans and existing PostgreSQL writers.
CREATE TRIGGER technical_identities_revision_fence
    AFTER INSERT OR UPDATE OR DELETE ON technical_identities
    FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();
CREATE TRIGGER identity_credential_bindings_revision_fence
    AFTER INSERT OR UPDATE OR DELETE ON identity_credential_bindings
    FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();

-- Keep indexed CAS/tenant columns and the canonical domain document inseparable.
-- Direct SQL writers must update both representations in one statement or fail closed.
ALTER TABLE technical_identities ADD CONSTRAINT technical_identities_document_consistency CHECK (
    document->>'Revision' IS NOT DISTINCT FROM revision::text AND document->>'State' IS NOT DISTINCT FROM state AND
    document #>> '{Ref,Kind}' IS NOT DISTINCT FROM principal_kind AND document #>> '{Ref,ID}' IS NOT DISTINCT FROM principal_id AND
    document #>> '{Ref,OrgID}' IS NOT DISTINCT FROM org_id AND document #>> '{Ref,TeamID}' IS NOT DISTINCT FROM team_id AND
    document #>> '{Owner,Kind}' IS NOT DISTINCT FROM owner_kind AND document #>> '{Owner,OrgID}' IS NOT DISTINCT FROM org_id AND
    document #>> '{Owner,TeamID}' IS NOT DISTINCT FROM owner_team_id
);
ALTER TABLE identity_credential_bindings ADD CONSTRAINT identity_bindings_document_consistency CHECK (
    document->>'Revision' IS NOT DISTINCT FROM revision::text AND document->>'State' IS NOT DISTINCT FROM state AND
    document->>'ID' IS NOT DISTINCT FROM binding_id AND document #>> '{Principal,Kind}' IS NOT DISTINCT FROM principal_kind AND
    document #>> '{Principal,ID}' IS NOT DISTINCT FROM principal_id AND document #>> '{Principal,OrgID}' IS NOT DISTINCT FROM org_id AND
    document #>> '{Principal,TeamID}' IS NOT DISTINCT FROM team_id AND document->>'ClusterID' IS NOT DISTINCT FROM cluster_id
);
