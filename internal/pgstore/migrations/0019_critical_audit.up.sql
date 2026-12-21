-- Critical audit journal (ADR-0038): an intent is written durably before a protected mutation, an outcome after it.
-- Event ids are globally unique; there is one intent and at most one outcome per event. Records are immutable:
-- the triggers reject UPDATE and DELETE (an operator who must purge the journal does so deliberately, with TRUNCATE).
-- No payloads and no secrets are stored: only opaque ids, a request digest and safe reason codes.

CREATE TABLE critical_intents (
    seq               bigserial NOT NULL,
    event_id          text      NOT NULL CHECK (event_id <> ''),
    mutation_id       text      NOT NULL,
    request_digest    text      NOT NULL,
    actor_kind        text      NOT NULL,
    actor_id          text      NOT NULL,
    principal_kind    text      NOT NULL DEFAULT '',
    principal_id      text      NOT NULL DEFAULT '',
    org_id            text      NOT NULL CHECK (org_id <> ''),
    team_id           text      NOT NULL DEFAULT '',
    cluster_id        text      NOT NULL DEFAULT '',
    action            text      NOT NULL,
    resource_type     text      NOT NULL,
    resource_id       text      NOT NULL,
    expected_revision numeric(20, 0) NOT NULL CHECK (expected_revision >= 0),
    -- RFC 3339 with nanoseconds, UTC: timestamptz would round to microseconds and break idempotent replays.
    occurred_at       text      NOT NULL,
    PRIMARY KEY (event_id)
);
CREATE UNIQUE INDEX critical_intents_seq_idx ON critical_intents (seq);
CREATE INDEX critical_intents_org_idx ON critical_intents (org_id, seq);

CREATE TABLE critical_outcomes (
    event_id          text      NOT NULL REFERENCES critical_intents (event_id) ON DELETE RESTRICT,
    result            text      NOT NULL CHECK (result IN ('succeeded', 'failed', 'unknown')),
    resource_revision numeric(20, 0) NOT NULL CHECK (resource_revision >= 0),
    reason_code       text      NOT NULL DEFAULT '',
    completed_at      text      NOT NULL,
    PRIMARY KEY (event_id)
);

CREATE FUNCTION critical_audit_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'critical audit records are immutable';
END;
$$;
CREATE TRIGGER critical_intents_immutable BEFORE UPDATE OR DELETE ON critical_intents
    FOR EACH ROW EXECUTE FUNCTION critical_audit_immutable();
CREATE TRIGGER critical_outcomes_immutable BEFORE UPDATE OR DELETE ON critical_outcomes
    FOR EACH ROW EXECUTE FUNCTION critical_audit_immutable();
