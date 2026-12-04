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
