-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Durable Authorization grant and delegation revisions. Documents retain the complete
-- domain contracts; indexed columns enforce tenant/principal ownership and CAS revisions.
CREATE TABLE authorization_grants (
    grant_id text PRIMARY KEY CHECK (grant_id <> ''),
    principal_kind text NOT NULL CHECK (principal_kind IN ('team','service')),
    principal_id text NOT NULL,
    org_id text NOT NULL REFERENCES organizations(id) ON DELETE RESTRICT,
    team_id text NOT NULL DEFAULT '',
    state text NOT NULL CHECK (state IN ('active','revoked')),
    revision bigint NOT NULL CHECK (revision > 0),
    document jsonb NOT NULL,
    FOREIGN KEY (principal_kind,principal_id)
        REFERENCES technical_identities(principal_kind,principal_id) ON DELETE RESTRICT,
    CHECK ((principal_kind='team') = (team_id <> ''))
);
CREATE INDEX authorization_grants_principal_idx
    ON authorization_grants(principal_kind,principal_id,grant_id);

CREATE TABLE authorization_delegations (
    delegation_id text PRIMARY KEY CHECK (delegation_id <> ''),
    org_id text NOT NULL REFERENCES organizations(id) ON DELETE RESTRICT,
    owner_team_id text NOT NULL REFERENCES teams(id) ON DELETE RESTRICT,
    service_principal_kind text NOT NULL DEFAULT 'service' CHECK (service_principal_kind='service'),
    service_principal_id text NOT NULL,
    state text NOT NULL CHECK (state IN ('active','suspended','revoked')),
    revision bigint NOT NULL CHECK (revision > 0),
    document jsonb NOT NULL,
    FOREIGN KEY (service_principal_kind,service_principal_id)
        REFERENCES technical_identities(principal_kind,principal_id) ON DELETE RESTRICT
);
CREATE INDEX authorization_delegations_owner_idx
    ON authorization_delegations(org_id,owner_team_id,service_principal_id,delegation_id);

CREATE TRIGGER authorization_grants_revision_fence
    AFTER INSERT OR UPDATE OR DELETE ON authorization_grants
    FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();
CREATE TRIGGER authorization_delegations_revision_fence
    AFTER INSERT OR UPDATE OR DELETE ON authorization_delegations
    FOR EACH ROW EXECUTE FUNCTION kubron_fence_row_change();

-- The JSON document is the domain record; keep its revision, lifecycle and principal
-- binding equal to the indexed columns used by CAS, tenant filtering and Plan validation.
ALTER TABLE authorization_grants ADD CONSTRAINT authorization_grants_document_consistency CHECK (
    document->>'Revision' IS NOT DISTINCT FROM revision::text AND document->>'State' IS NOT DISTINCT FROM state AND
    document->>'ID' IS NOT DISTINCT FROM grant_id AND document #>> '{Principal,Kind}' IS NOT DISTINCT FROM principal_kind AND
    document #>> '{Principal,ID}' IS NOT DISTINCT FROM principal_id AND document #>> '{Principal,OrgID}' IS NOT DISTINCT FROM org_id AND
    document #>> '{Principal,TeamID}' IS NOT DISTINCT FROM team_id
);
ALTER TABLE authorization_delegations ADD CONSTRAINT authorization_delegations_document_consistency CHECK (
    document->>'Revision' IS NOT DISTINCT FROM revision::text AND document->>'State' IS NOT DISTINCT FROM state AND
    document->>'ID' IS NOT DISTINCT FROM delegation_id AND document->>'OrgID' IS NOT DISTINCT FROM org_id AND
    document->>'OwnerTeamID' IS NOT DISTINCT FROM owner_team_id AND
    document #>> '{ServicePrincipal,Kind}' IS NOT DISTINCT FROM service_principal_kind AND
    document #>> '{ServicePrincipal,ID}' IS NOT DISTINCT FROM service_principal_id AND
    document #>> '{ServicePrincipal,OrgID}' IS NOT DISTINCT FROM org_id AND
    document #>> '{ServicePrincipal,TeamID}' IS NOT DISTINCT FROM ''
);
