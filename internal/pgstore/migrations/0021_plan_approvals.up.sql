-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Approval events are immutable and append-only. sequence_no defines the durable order.
CREATE TABLE plan_approval_events (
    sequence_no bigint GENERATED ALWAYS AS IDENTITY,
    organization_id text NOT NULL,
    owner_kind text NOT NULL CHECK (owner_kind IN ('organization','team')),
    team_id text NOT NULL DEFAULT '',
    plan_id text NOT NULL,
    event_id text NOT NULL UNIQUE,
    decision text NOT NULL CHECK (decision IN ('approve','reject','revoke','expire')),
    revokes_event_id text NOT NULL DEFAULT '',
    audit_event_id text NOT NULL REFERENCES critical_intents(event_id) ON DELETE RESTRICT,
    document jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (organization_id, owner_kind, team_id, plan_id, event_id),
    UNIQUE (organization_id, owner_kind, team_id, plan_id, sequence_no),
    FOREIGN KEY (organization_id, owner_kind, team_id, plan_id)
      REFERENCES committed_plans(organization_id, owner_kind, team_id, plan_id) ON DELETE RESTRICT,
    CHECK ((owner_kind='team') = (team_id <> '')),
    CHECK ((decision IN ('revoke','expire')) = (revokes_event_id <> ''))
);

CREATE TABLE plan_approval_idempotency (
    organization_id text NOT NULL,
    owner_kind text NOT NULL CHECK (owner_kind IN ('organization','team')),
    team_id text NOT NULL DEFAULT '',
    idempotency_key text NOT NULL CHECK (idempotency_key <> ''),
    request_digest text NOT NULL CHECK (request_digest ~ '^sha256:[0-9a-f]{64}$'),
    plan_id text NOT NULL,
    event_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (organization_id, owner_kind, team_id, idempotency_key),
    UNIQUE (organization_id, owner_kind, team_id, plan_id, event_id),
    FOREIGN KEY (organization_id, owner_kind, team_id, plan_id, event_id)
      REFERENCES plan_approval_events(organization_id, owner_kind, team_id, plan_id, event_id) ON DELETE RESTRICT,
    CHECK ((owner_kind='team') = (team_id <> ''))
);

CREATE FUNCTION kubron_immutable_plan_approval_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'Plan approval events are append-only';
END;
$$;
CREATE TRIGGER plan_approval_events_immutable
    BEFORE UPDATE OR DELETE ON plan_approval_events
    FOR EACH ROW EXECUTE FUNCTION kubron_immutable_plan_approval_event();
