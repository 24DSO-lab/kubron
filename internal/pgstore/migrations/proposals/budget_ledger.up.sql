-- Lane B schema proposal. Migration version is intentionally assigned by the Lane E integrator.
-- Budget usage is a runtime ledger and must not advance the Organization Plan revision fence.

CREATE TABLE autonomy_budget_reservations (
    reservation_id text PRIMARY KEY,
    reservation_key text NOT NULL UNIQUE CHECK (reservation_key ~ '^sha256:[0-9a-f]{64}
    organization_id text NOT NULL REFERENCES organizations(id) ON DELETE RESTRICT,
    owner_kind text NOT NULL CHECK (owner_kind IN ('organization', 'team')),
    owner_org_id text NOT NULL,
    owner_team_id text NOT NULL DEFAULT '',
    owner_scope_key text NOT NULL,
    run_owner_kind text NOT NULL CHECK (run_owner_kind IN ('organization', 'team')),
    run_owner_org_id text NOT NULL,
    run_owner_team_id text NOT NULL DEFAULT '',
    run_owner_scope_key text NOT NULL,
    plan_id text NOT NULL,
    plan_digest text NOT NULL CHECK (plan_digest ~ '^sha256:[0-9a-f]{64}$'),
    run_id text NOT NULL,
    step_id text NOT NULL DEFAULT '',
    attempt_id text NOT NULL DEFAULT '',
    budget_id text NOT NULL,
    budget_revision bigint NOT NULL CHECK (budget_revision > 0),
    dimension text NOT NULL CHECK (dimension IN ('runs_per_window','action_attempts_per_window','concurrent_runs','unique_targets_per_window','blast_radius','minimum_interval')),
    action_id text NOT NULL,
    action_version bigint NOT NULL CHECK (action_version > 0),
    target_digest text NOT NULL CHECK (target_digest ~ '^sha256:[0-9a-f]{64}$'),
    policy_revision bigint NOT NULL CHECK (policy_revision > 0),
    amount bigint NOT NULL CHECK (amount > 0),
    window_start timestamptz NOT NULL,
    window_end timestamptz NOT NULL,
    window_timezone text NOT NULL DEFAULT '',
    window_tzdata_id text NOT NULL DEFAULT '',
    state text NOT NULL CHECK (state IN ('reserved','consumed','released','held_unknown')),
    charged boolean NOT NULL DEFAULT false,
    rule_snapshot jsonb NOT NULL CHECK (jsonb_typeof(rule_snapshot) = 'object'),
    audit_ref text NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    CHECK (window_end >= window_start),
    CHECK ((owner_kind = 'organization' AND owner_team_id = '' AND owner_scope_key = 'organization|' || owner_org_id) OR
           (owner_kind = 'team' AND owner_team_id <> '' AND owner_scope_key = 'team|' || owner_org_id || '|' || owner_team_id)),
    CHECK ((run_owner_kind = 'organization' AND run_owner_team_id = '' AND run_owner_scope_key = 'organization|' || run_owner_org_id) OR
           (run_owner_kind = 'team' AND run_owner_team_id <> '' AND run_owner_scope_key = 'team|' || run_owner_org_id || '|' || run_owner_team_id)),
    CHECK (organization_id = owner_org_id AND organization_id = run_owner_org_id),
    CHECK (dimension <> 'action_attempts_per_window' OR (step_id <> '' AND attempt_id <> '')),
    FOREIGN KEY (run_owner_scope_key, run_id) REFERENCES durable_runs(owner_scope_key, run_id) ON DELETE RESTRICT
);
CREATE INDEX autonomy_budget_reservations_run_idx ON autonomy_budget_reservations(run_owner_scope_key, run_id, dimension);
CREATE INDEX autonomy_budget_reservations_budget_window_idx ON autonomy_budget_reservations(owner_scope_key, budget_id, budget_revision, dimension, window_start, window_end);
CREATE INDEX autonomy_budget_reservations_unknown_idx ON autonomy_budget_reservations(updated_at) WHERE state = 'held_unknown';

CREATE TABLE autonomy_budget_usage (
    owner_scope_key text NOT NULL,
    budget_id text NOT NULL,
    budget_revision bigint NOT NULL CHECK (budget_revision > 0),
    dimension text NOT NULL,
    window_start timestamptz NOT NULL,
    window_end timestamptz NOT NULL,
    limit_value bigint NOT NULL CHECK (limit_value > 0),
    used_amount bigint NOT NULL DEFAULT 0 CHECK (used_amount >= 0),
    reserved_amount bigint NOT NULL DEFAULT 0 CHECK (reserved_amount >= 0),
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (owner_scope_key, budget_id, budget_revision, dimension, window_start, window_end),
    CHECK (window_end >= window_start)
);

CREATE TABLE autonomy_budget_targets (
    owner_scope_key text NOT NULL,
    budget_id text NOT NULL,
    budget_revision bigint NOT NULL CHECK (budget_revision > 0),
    window_start timestamptz NOT NULL,
    target_digest text NOT NULL CHECK (target_digest ~ '^sha256:[0-9a-f]{64}$'),
    first_reservation_id text NOT NULL REFERENCES autonomy_budget_reservations(reservation_id) ON DELETE RESTRICT,
    admitted_at timestamptz NOT NULL,
    PRIMARY KEY (owner_scope_key, budget_id, budget_revision, window_start, target_digest)
);

CREATE TABLE autonomy_budget_frequency (
    owner_scope_key text NOT NULL,
    budget_id text NOT NULL,
    budget_revision bigint NOT NULL CHECK (budget_revision > 0),
    frequency_key text NOT NULL,
    last_admitted_at timestamptz NOT NULL,
    PRIMARY KEY (owner_scope_key, budget_id, budget_revision, frequency_key)
);

CREATE TABLE autonomy_budget_transitions (
    transition_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    reservation_id text NOT NULL REFERENCES autonomy_budget_reservations(reservation_id) ON DELETE RESTRICT,
    from_state text NOT NULL,
    to_state text NOT NULL CHECK (to_state IN ('reserved','consumed','released','held_unknown')),
    occurred_at timestamptz NOT NULL,
    evidence_ref text NOT NULL DEFAULT '',
    reason_code text NOT NULL
);
CREATE INDEX autonomy_budget_transitions_reservation_idx ON autonomy_budget_transitions(reservation_id, transition_id);
),
    idempotency_key text NOT NULL UNIQUE CHECK (idempotency_key ~ '^sha256:[0-9a-f]{64}
    organization_id text NOT NULL REFERENCES organizations(id) ON DELETE RESTRICT,
    owner_kind text NOT NULL CHECK (owner_kind IN ('organization', 'team')),
    owner_org_id text NOT NULL,
    owner_team_id text NOT NULL DEFAULT '',
    owner_scope_key text NOT NULL,
    run_owner_kind text NOT NULL CHECK (run_owner_kind IN ('organization', 'team')),
    run_owner_org_id text NOT NULL,
    run_owner_team_id text NOT NULL DEFAULT '',
    run_owner_scope_key text NOT NULL,
    plan_id text NOT NULL,
    plan_digest text NOT NULL CHECK (plan_digest ~ '^sha256:[0-9a-f]{64}$'),
    run_id text NOT NULL,
    step_id text NOT NULL DEFAULT '',
    attempt_id text NOT NULL DEFAULT '',
    budget_id text NOT NULL,
    budget_revision bigint NOT NULL CHECK (budget_revision > 0),
    dimension text NOT NULL CHECK (dimension IN ('runs_per_window','action_attempts_per_window','concurrent_runs','unique_targets_per_window','blast_radius','minimum_interval')),
    action_id text NOT NULL,
    action_version bigint NOT NULL CHECK (action_version > 0),
    target_digest text NOT NULL CHECK (target_digest ~ '^sha256:[0-9a-f]{64}$'),
    policy_revision bigint NOT NULL CHECK (policy_revision > 0),
    amount bigint NOT NULL CHECK (amount > 0),
    window_start timestamptz NOT NULL,
    window_end timestamptz NOT NULL,
    window_timezone text NOT NULL DEFAULT '',
    window_tzdata_id text NOT NULL DEFAULT '',
    state text NOT NULL CHECK (state IN ('reserved','consumed','released','held_unknown')),
    charged boolean NOT NULL DEFAULT false,
    rule_snapshot jsonb NOT NULL CHECK (jsonb_typeof(rule_snapshot) = 'object'),
    audit_ref text NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    CHECK (window_end >= window_start),
    CHECK ((owner_kind = 'organization' AND owner_team_id = '' AND owner_scope_key = 'organization|' || owner_org_id) OR
           (owner_kind = 'team' AND owner_team_id <> '' AND owner_scope_key = 'team|' || owner_org_id || '|' || owner_team_id)),
    CHECK ((run_owner_kind = 'organization' AND run_owner_team_id = '' AND run_owner_scope_key = 'organization|' || run_owner_org_id) OR
           (run_owner_kind = 'team' AND run_owner_team_id <> '' AND run_owner_scope_key = 'team|' || run_owner_org_id || '|' || run_owner_team_id)),
    CHECK (organization_id = owner_org_id AND organization_id = run_owner_org_id),
    CHECK (dimension <> 'action_attempts_per_window' OR (step_id <> '' AND attempt_id <> '')),
    FOREIGN KEY (run_owner_scope_key, run_id) REFERENCES durable_runs(owner_scope_key, run_id) ON DELETE RESTRICT
);
CREATE INDEX autonomy_budget_reservations_run_idx ON autonomy_budget_reservations(run_owner_scope_key, run_id, dimension);
CREATE INDEX autonomy_budget_reservations_budget_window_idx ON autonomy_budget_reservations(owner_scope_key, budget_id, budget_revision, dimension, window_start, window_end);
CREATE INDEX autonomy_budget_reservations_unknown_idx ON autonomy_budget_reservations(updated_at) WHERE state = 'held_unknown';

CREATE TABLE autonomy_budget_usage (
    owner_scope_key text NOT NULL,
    budget_id text NOT NULL,
    budget_revision bigint NOT NULL CHECK (budget_revision > 0),
    dimension text NOT NULL,
    window_start timestamptz NOT NULL,
    window_end timestamptz NOT NULL,
    limit_value bigint NOT NULL CHECK (limit_value > 0),
    used_amount bigint NOT NULL DEFAULT 0 CHECK (used_amount >= 0),
    reserved_amount bigint NOT NULL DEFAULT 0 CHECK (reserved_amount >= 0),
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (owner_scope_key, budget_id, budget_revision, dimension, window_start, window_end),
    CHECK (window_end >= window_start)
);

CREATE TABLE autonomy_budget_targets (
    owner_scope_key text NOT NULL,
    budget_id text NOT NULL,
    budget_revision bigint NOT NULL CHECK (budget_revision > 0),
    window_start timestamptz NOT NULL,
    target_digest text NOT NULL CHECK (target_digest ~ '^sha256:[0-9a-f]{64}$'),
    first_reservation_id text NOT NULL REFERENCES autonomy_budget_reservations(reservation_id) ON DELETE RESTRICT,
    admitted_at timestamptz NOT NULL,
    PRIMARY KEY (owner_scope_key, budget_id, budget_revision, window_start, target_digest)
);

CREATE TABLE autonomy_budget_frequency (
    owner_scope_key text NOT NULL,
    budget_id text NOT NULL,
    budget_revision bigint NOT NULL CHECK (budget_revision > 0),
    frequency_key text NOT NULL,
    last_admitted_at timestamptz NOT NULL,
    PRIMARY KEY (owner_scope_key, budget_id, budget_revision, frequency_key)
);

CREATE TABLE autonomy_budget_transitions (
    transition_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    reservation_id text NOT NULL REFERENCES autonomy_budget_reservations(reservation_id) ON DELETE RESTRICT,
    from_state text NOT NULL,
    to_state text NOT NULL CHECK (to_state IN ('reserved','consumed','released','held_unknown')),
    occurred_at timestamptz NOT NULL,
    evidence_ref text NOT NULL DEFAULT '',
    reason_code text NOT NULL
);
CREATE INDEX autonomy_budget_transitions_reservation_idx ON autonomy_budget_transitions(reservation_id, transition_id);
),
    organization_id text NOT NULL REFERENCES organizations(id) ON DELETE RESTRICT,
    owner_kind text NOT NULL CHECK (owner_kind IN ('organization', 'team')),
    owner_org_id text NOT NULL,
    owner_team_id text NOT NULL DEFAULT '',
    owner_scope_key text NOT NULL,
    run_owner_kind text NOT NULL CHECK (run_owner_kind IN ('organization', 'team')),
    run_owner_org_id text NOT NULL,
    run_owner_team_id text NOT NULL DEFAULT '',
    run_owner_scope_key text NOT NULL,
    plan_id text NOT NULL,
    plan_digest text NOT NULL CHECK (plan_digest ~ '^sha256:[0-9a-f]{64}$'),
    run_id text NOT NULL,
    step_id text NOT NULL DEFAULT '',
    attempt_id text NOT NULL DEFAULT '',
    budget_id text NOT NULL,
    budget_revision bigint NOT NULL CHECK (budget_revision > 0),
    dimension text NOT NULL CHECK (dimension IN ('runs_per_window','action_attempts_per_window','concurrent_runs','unique_targets_per_window','blast_radius','minimum_interval')),
    action_id text NOT NULL,
    action_version bigint NOT NULL CHECK (action_version > 0),
    target_digest text NOT NULL CHECK (target_digest ~ '^sha256:[0-9a-f]{64}$'),
    policy_revision bigint NOT NULL CHECK (policy_revision > 0),
    amount bigint NOT NULL CHECK (amount > 0),
    window_start timestamptz NOT NULL,
    window_end timestamptz NOT NULL,
    window_timezone text NOT NULL DEFAULT '',
    window_tzdata_id text NOT NULL DEFAULT '',
    state text NOT NULL CHECK (state IN ('reserved','consumed','released','held_unknown')),
    charged boolean NOT NULL DEFAULT false,
    rule_snapshot jsonb NOT NULL CHECK (jsonb_typeof(rule_snapshot) = 'object'),
    audit_ref text NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    CHECK (window_end >= window_start),
    CHECK ((owner_kind = 'organization' AND owner_team_id = '' AND owner_scope_key = 'organization|' || owner_org_id) OR
           (owner_kind = 'team' AND owner_team_id <> '' AND owner_scope_key = 'team|' || owner_org_id || '|' || owner_team_id)),
    CHECK ((run_owner_kind = 'organization' AND run_owner_team_id = '' AND run_owner_scope_key = 'organization|' || run_owner_org_id) OR
           (run_owner_kind = 'team' AND run_owner_team_id <> '' AND run_owner_scope_key = 'team|' || run_owner_org_id || '|' || run_owner_team_id)),
    CHECK (organization_id = owner_org_id AND organization_id = run_owner_org_id),
    CHECK (dimension <> 'action_attempts_per_window' OR (step_id <> '' AND attempt_id <> '')),
    FOREIGN KEY (run_owner_scope_key, run_id) REFERENCES durable_runs(owner_scope_key, run_id) ON DELETE RESTRICT
);
CREATE INDEX autonomy_budget_reservations_run_idx ON autonomy_budget_reservations(run_owner_scope_key, run_id, dimension);
CREATE INDEX autonomy_budget_reservations_budget_window_idx ON autonomy_budget_reservations(owner_scope_key, budget_id, budget_revision, dimension, window_start, window_end);
CREATE INDEX autonomy_budget_reservations_unknown_idx ON autonomy_budget_reservations(updated_at) WHERE state = 'held_unknown';

CREATE TABLE autonomy_budget_usage (
    owner_scope_key text NOT NULL,
    budget_id text NOT NULL,
    budget_revision bigint NOT NULL CHECK (budget_revision > 0),
    dimension text NOT NULL,
    window_start timestamptz NOT NULL,
    window_end timestamptz NOT NULL,
    limit_value bigint NOT NULL CHECK (limit_value > 0),
    used_amount bigint NOT NULL DEFAULT 0 CHECK (used_amount >= 0),
    reserved_amount bigint NOT NULL DEFAULT 0 CHECK (reserved_amount >= 0),
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (owner_scope_key, budget_id, budget_revision, dimension, window_start, window_end),
    CHECK (window_end >= window_start)
);

CREATE TABLE autonomy_budget_targets (
    owner_scope_key text NOT NULL,
    budget_id text NOT NULL,
    budget_revision bigint NOT NULL CHECK (budget_revision > 0),
    window_start timestamptz NOT NULL,
    target_digest text NOT NULL CHECK (target_digest ~ '^sha256:[0-9a-f]{64}$'),
    first_reservation_id text NOT NULL REFERENCES autonomy_budget_reservations(reservation_id) ON DELETE RESTRICT,
    admitted_at timestamptz NOT NULL,
    PRIMARY KEY (owner_scope_key, budget_id, budget_revision, window_start, target_digest)
);

CREATE TABLE autonomy_budget_frequency (
    owner_scope_key text NOT NULL,
    budget_id text NOT NULL,
    budget_revision bigint NOT NULL CHECK (budget_revision > 0),
    frequency_key text NOT NULL,
    last_admitted_at timestamptz NOT NULL,
    PRIMARY KEY (owner_scope_key, budget_id, budget_revision, frequency_key)
);

CREATE TABLE autonomy_budget_transitions (
    transition_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    reservation_id text NOT NULL REFERENCES autonomy_budget_reservations(reservation_id) ON DELETE RESTRICT,
    from_state text NOT NULL,
    to_state text NOT NULL CHECK (to_state IN ('reserved','consumed','released','held_unknown')),
    occurred_at timestamptz NOT NULL,
    evidence_ref text NOT NULL DEFAULT '',
    reason_code text NOT NULL
);
CREATE INDEX autonomy_budget_transitions_reservation_idx ON autonomy_budget_transitions(reservation_id, transition_id);
