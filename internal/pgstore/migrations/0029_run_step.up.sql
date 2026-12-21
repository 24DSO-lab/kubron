-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

CREATE UNIQUE INDEX durable_run_owner_team_fk_idx ON teams (org_id, id);

CREATE TABLE durable_runs (
    run_id text PRIMARY KEY,
    owner_kind text NOT NULL CHECK (owner_kind IN ('organization', 'team')),
    owner_org_id text NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    owner_team_id text REFERENCES teams(id) ON DELETE CASCADE,
    owner_scope_key text NOT NULL,
    plan_id text NOT NULL,
    idempotency_key text NOT NULL,
    request_digest text NOT NULL CHECK (request_digest ~ '^sha256:[0-9a-f]{64}$'),
    state text NOT NULL,
    version bigint NOT NULL CHECK (version > 0),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    CHECK ((owner_kind = 'organization' AND owner_team_id IS NULL AND owner_scope_key = 'organization|' || owner_org_id) OR
           (owner_kind = 'team' AND owner_team_id IS NOT NULL AND owner_scope_key = 'team|' || owner_org_id || '|' || owner_team_id)),
    FOREIGN KEY (owner_org_id, owner_team_id) REFERENCES teams(org_id, id),
    UNIQUE (owner_scope_key, run_id),
    UNIQUE (owner_scope_key, idempotency_key)
);
CREATE INDEX durable_runs_owner_created_idx
    ON durable_runs (owner_kind, owner_org_id, owner_team_id, created_at DESC, run_id DESC);
CREATE INDEX durable_runs_owner_state_idx
    ON durable_runs (owner_kind, owner_org_id, owner_team_id, state, created_at DESC);

CREATE TABLE durable_steps (
    step_id text PRIMARY KEY,
    run_id text NOT NULL,
    owner_kind text NOT NULL CHECK (owner_kind IN ('organization', 'team')),
    owner_org_id text NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    owner_team_id text REFERENCES teams(id) ON DELETE CASCADE,
    owner_scope_key text NOT NULL,
    ordinal integer NOT NULL CHECK (ordinal >= 0),
    state text NOT NULL,
    version bigint NOT NULL CHECK (version > 0),
    attempt integer NOT NULL DEFAULT 0 CHECK (attempt >= 0),
    lease_owner text,
    lease_expires_at timestamptz,
    fencing_token bigint NOT NULL DEFAULT 0 CHECK (fencing_token >= 0),
    lease_revision bigint NOT NULL DEFAULT 0 CHECK (lease_revision >= 0),
    next_attempt_at timestamptz,
    updated_at timestamptz NOT NULL,
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    CHECK ((owner_kind = 'organization' AND owner_team_id IS NULL AND owner_scope_key = 'organization|' || owner_org_id) OR
           (owner_kind = 'team' AND owner_team_id IS NOT NULL AND owner_scope_key = 'team|' || owner_org_id || '|' || owner_team_id)),
    CHECK ((lease_owner IS NULL AND lease_expires_at IS NULL) OR (lease_owner IS NOT NULL AND lease_expires_at IS NOT NULL AND fencing_token > 0 AND lease_revision > 0)),
    FOREIGN KEY (owner_org_id, owner_team_id) REFERENCES teams(org_id, id),
    UNIQUE (owner_scope_key, step_id),
    UNIQUE (owner_scope_key, run_id, ordinal),
    FOREIGN KEY (owner_scope_key, run_id)
      REFERENCES durable_runs(owner_scope_key, run_id) ON DELETE CASCADE
);
CREATE INDEX durable_steps_run_order_idx
    ON durable_steps (owner_scope_key, run_id, ordinal);
CREATE INDEX durable_steps_expired_lease_idx
    ON durable_steps (lease_expires_at) WHERE lease_expires_at IS NOT NULL;

CREATE TABLE durable_attempts (
    attempt_id text PRIMARY KEY,
    step_id text NOT NULL REFERENCES durable_steps(step_id) ON DELETE CASCADE,
    attempt_number integer NOT NULL CHECK (attempt_number > 0),
    fencing_token bigint NOT NULL CHECK (fencing_token > 0),
    intent_at timestamptz NOT NULL,
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    UNIQUE (step_id, attempt_number),
    UNIQUE (step_id, fencing_token)
);

CREATE TABLE durable_attempt_reservations (
    step_id text NOT NULL REFERENCES durable_steps(step_id) ON DELETE CASCADE,
    attempt_number integer NOT NULL CHECK (attempt_number > 0),
    worker_id text NOT NULL,
    fencing_token bigint NOT NULL CHECK (fencing_token > 0),
    lease_revision bigint NOT NULL CHECK (lease_revision > 0),
    reserved_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    attempt_id text UNIQUE,
    status text NOT NULL DEFAULT 'reserved' CHECK (status IN ('reserved', 'recorded')),
    PRIMARY KEY (step_id, attempt_number),
    UNIQUE (step_id, fencing_token),
    FOREIGN KEY (attempt_id) REFERENCES durable_attempts(attempt_id) ON DELETE CASCADE,
    CHECK ((status = 'reserved' AND attempt_id IS NULL) OR (status = 'recorded' AND attempt_id IS NOT NULL))
);

CREATE TABLE durable_run_commands (
    owner_kind text NOT NULL CHECK (owner_kind IN ('organization', 'team')),
    owner_org_id text NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    owner_team_id text REFERENCES teams(id) ON DELETE CASCADE,
    owner_scope_key text NOT NULL,
    command_id text NOT NULL,
    command_kind text NOT NULL,
    command_digest text NOT NULL CHECK (command_digest ~ '^sha256:[0-9a-f]{64}$'),
    receipt jsonb NOT NULL CHECK (jsonb_typeof(receipt) = 'object'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (owner_scope_key, command_id),
    CHECK ((owner_kind = 'organization' AND owner_team_id IS NULL AND owner_scope_key = 'organization|' || owner_org_id) OR
           (owner_kind = 'team' AND owner_team_id IS NOT NULL AND owner_scope_key = 'team|' || owner_org_id || '|' || owner_team_id)),
    FOREIGN KEY (owner_org_id, owner_team_id) REFERENCES teams(org_id, id)
);
