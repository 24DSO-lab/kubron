-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Technical credentials are physically separate from legacy ScopeUser/ScopeTeam records.
-- The exact typed principal and binding tuple is part of both the key and Sealer AAD.
CREATE TABLE principal_credentials (
    cluster_id text NOT NULL REFERENCES clusters(id) ON DELETE CASCADE,
    principal_kind text NOT NULL CHECK (principal_kind IN ('team', 'service')),
    principal_id text NOT NULL CHECK (principal_id <> ''),
    org_id text NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    team_id text NOT NULL DEFAULT '',
    binding_id text NOT NULL CHECK (binding_id <> ''),
    kind text NOT NULL CHECK (kind <> ''),
    secret_enc bytea NOT NULL,
    secret_key_id text NOT NULL CHECK (secret_key_id <> ''),
    enc_format text NOT NULL DEFAULT 'envelope-v1' CHECK (enc_format = 'envelope-v1'),
    principal text NOT NULL DEFAULT '',
    expires_at timestamptz,
    version bigint NOT NULL DEFAULT 1 CHECK (version >= 1),
    updated_at timestamptz NOT NULL DEFAULT now(),
    last_audit_event_id text NOT NULL CHECK (last_audit_event_id <> ''),
    PRIMARY KEY (cluster_id, principal_kind, principal_id, org_id, team_id, binding_id),
    CHECK ((principal_kind = 'team' AND team_id <> '') OR
           (principal_kind = 'service' AND team_id = ''))
);
ALTER TABLE identity_credential_bindings
    ADD CONSTRAINT identity_credential_bindings_exact_key
    UNIQUE (binding_id, cluster_id, principal_kind, principal_id, org_id, team_id);
ALTER TABLE principal_credentials
    ADD CONSTRAINT principal_credentials_binding_fk
    FOREIGN KEY (binding_id, cluster_id, principal_kind, principal_id, org_id, team_id)
    REFERENCES identity_credential_bindings (binding_id, cluster_id, principal_kind, principal_id, org_id, team_id)
    ON DELETE CASCADE;

CREATE INDEX principal_credentials_owner_idx
    ON principal_credentials (org_id, principal_kind, principal_id, team_id);
CREATE INDEX principal_credentials_key_idx ON principal_credentials (secret_key_id);

CREATE TRIGGER principal_credentials_revision_fence
BEFORE INSERT OR UPDATE OR DELETE ON principal_credentials
FOR EACH ROW EXECUTE FUNCTION kubron_fence_cluster_owned_row_change();
