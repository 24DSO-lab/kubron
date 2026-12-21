-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Lane C deployment/tenant controls. This schema is activated only after the
-- PostgreSQL repository contracts and durable audit path are present.
-- PROPOSAL (Phase 6 Lane C): NOT part of the active migration sequence.
--
-- This file is deliberately outside internal/pgstore/migrations: pgstore.Migrations() embeds migrations/*.sql
-- and requires a contiguous, integrator-assigned sequence (contract §10.13). The Lane E migration integrator
-- assigns the number (the next free version after 0031 at the time of writing) after reviewing the complete set
-- of lane proposals, and moves this text unchanged into a NNNN_autonomy_controls.up.sql / .down.sql pair.
-- Until then it is exercised only by the Lane C PostgreSQL tests, which apply it to a disposable database.
--
-- Authoritative, durable, versioned Kill Switch and staged-rollout state (ADR-0073 §4-5).
-- Concurrency control is NOT done by these rows alone: every writer and every dispatch guard first takes the
-- transaction-scoped advisory lock of the exact scope key (including scopes that have no row yet) through
-- internal/pgstore/autonomy_controls.go. The triggers below are defence in depth against direct SQL.

-- Current state: one row per Kill Switch scope that has ever been changed. A missing row means "never changed"
-- (inactive, revision 0) only at a serialized point under the scope advisory lock.
CREATE TABLE autonomy_kill_switches (
    scope_key       text        PRIMARY KEY,
    scope_kind      text        NOT NULL CHECK (scope_kind IN ('global', 'organization', 'cluster', 'action')),
    deployment_id   text        NOT NULL CHECK (deployment_id <> ''),
    organization_id text        NOT NULL DEFAULT '',
    cluster_id      text        NOT NULL DEFAULT '',
    action_id       text        NOT NULL DEFAULT '',
    action_version  bigint      NOT NULL DEFAULT 0 CHECK (action_version >= 0),
    active          boolean     NOT NULL,
    revision        bigint      NOT NULL CHECK (revision > 0),
    actor_kind      text        NOT NULL CHECK (actor_kind <> ''),
    actor_id        text        NOT NULL CHECK (actor_id <> ''),
    reason_code     text        NOT NULL CHECK (reason_code ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    audit_event_id  text        NOT NULL CHECK (audit_event_id <> ''),
    updated_at      timestamptz NOT NULL,
    CONSTRAINT autonomy_kill_switch_scope_shape CHECK (
        (scope_kind = 'global'       AND organization_id = '' AND cluster_id = '' AND action_id = '' AND action_version = 0) OR
        (scope_kind = 'organization' AND organization_id <> '' AND cluster_id = '' AND action_id = '' AND action_version = 0) OR
        (scope_kind = 'cluster'      AND organization_id <> '' AND cluster_id <> '' AND action_id = '' AND action_version = 0) OR
        (scope_kind = 'action'       AND cluster_id = '' AND action_id <> '' AND action_version > 0)
    )
);

-- Append-only history of every transition. Never updated or deleted.
CREATE TABLE autonomy_kill_switch_history (
    scope_key       text        NOT NULL REFERENCES autonomy_kill_switches (scope_key) ON DELETE RESTRICT,
    revision        bigint      NOT NULL CHECK (revision > 0),
    active          boolean     NOT NULL,
    actor_kind      text        NOT NULL CHECK (actor_kind <> ''),
    actor_id        text        NOT NULL CHECK (actor_id <> ''),
    reason_code     text        NOT NULL CHECK (reason_code ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    audit_event_id  text        NOT NULL,
    recorded_at     timestamptz NOT NULL,
    PRIMARY KEY (scope_key, revision),
    UNIQUE (audit_event_id)
);

-- Current rollout configuration per deployment + Organization + Cluster. A missing row means observe_only.
CREATE TABLE autonomy_rollouts (
    scope_key       text        PRIMARY KEY,
    deployment_id   text        NOT NULL CHECK (deployment_id <> ''),
    organization_id text        NOT NULL CHECK (organization_id <> ''),
    cluster_id      text        NOT NULL CHECK (cluster_id <> ''),
    stage           text        NOT NULL CHECK (stage IN ('observe_only', 'canary', 'controlled_expansion')),
    config          jsonb       NOT NULL,
    revision        bigint      NOT NULL CHECK (revision > 0),
    actor_kind      text        NOT NULL CHECK (actor_kind <> ''),
    actor_id        text        NOT NULL CHECK (actor_id <> ''),
    reason_code     text        NOT NULL CHECK (reason_code ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    audit_event_id  text        NOT NULL CHECK (audit_event_id <> ''),
    updated_at      timestamptz NOT NULL
);

CREATE TABLE autonomy_rollout_history (
    scope_key       text        NOT NULL REFERENCES autonomy_rollouts (scope_key) ON DELETE RESTRICT,
    revision        bigint      NOT NULL CHECK (revision > 0),
    stage           text        NOT NULL,
    config          jsonb       NOT NULL,
    actor_kind      text        NOT NULL CHECK (actor_kind <> ''),
    actor_id        text        NOT NULL CHECK (actor_id <> ''),
    reason_code     text        NOT NULL CHECK (reason_code ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    audit_event_id  text        NOT NULL,
    recorded_at     timestamptz NOT NULL,
    PRIMARY KEY (scope_key, revision),
    UNIQUE (audit_event_id)
);

-- Append-only outcome versions per Step and rollout revision. Attempts are not
-- represented here: retries of a Step cannot inflate StopCriteria counters.
CREATE TABLE autonomy_rollout_step_outcomes (
    scope_key       text        NOT NULL,
    rollout_revision bigint    NOT NULL CHECK (rollout_revision > 0),
    run_id          text        NOT NULL CHECK (run_id <> ''),
    step_id         text        NOT NULL CHECK (step_id <> ''),
    outcome_version bigint      NOT NULL CHECK (outcome_version > 0),
    plan_digest     text        NOT NULL CHECK (plan_digest ~ '^sha256:[0-9a-f]{64}$'),
    outcome         text        NOT NULL CHECK (outcome IN ('failed', 'unknown', 'resolved')),
    recorded_at     timestamptz NOT NULL,
    PRIMARY KEY (scope_key, rollout_revision, step_id, outcome_version),
    FOREIGN KEY (scope_key, rollout_revision) REFERENCES autonomy_rollout_history(scope_key, revision) ON DELETE RESTRICT
);
CREATE INDEX autonomy_rollout_step_outcomes_latest
    ON autonomy_rollout_step_outcomes(scope_key, rollout_revision, step_id, outcome_version DESC);
CREATE INDEX autonomy_rollout_step_outcomes_window
    ON autonomy_rollout_step_outcomes(scope_key, rollout_revision, recorded_at);

-- Monotonic stop latch, scoped to one immutable rollout revision.
CREATE TABLE autonomy_rollout_stop_state (
    scope_key        text        NOT NULL,
    rollout_revision bigint      NOT NULL CHECK (rollout_revision > 0),
    stopped          boolean     NOT NULL CHECK (stopped),
    reason_code      text        NOT NULL CHECK (reason_code IN ('max_failed_steps', 'max_unknown_outcomes')),
    failed_steps     bigint      NOT NULL CHECK (failed_steps >= 0),
    unknown_outcomes bigint      NOT NULL CHECK (unknown_outcomes >= 0),
    stopped_at       timestamptz NOT NULL,
    PRIMARY KEY (scope_key, rollout_revision),
    FOREIGN KEY (scope_key, rollout_revision) REFERENCES autonomy_rollout_history(scope_key, revision) ON DELETE RESTRICT
);

CREATE FUNCTION autonomy_rollout_stop_monotonic() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.stopped AND (NOT NEW.stopped OR NEW.reason_code <> OLD.reason_code OR
       NEW.stopped_at <> OLD.stopped_at OR NEW.failed_steps < OLD.failed_steps OR
       NEW.unknown_outcomes < OLD.unknown_outcomes) THEN
        RAISE EXCEPTION 'autonomy rollout stop state is monotonic' USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER autonomy_rollout_stop_state_monotonic BEFORE UPDATE ON autonomy_rollout_stop_state
    FOR EACH ROW EXECUTE FUNCTION autonomy_rollout_stop_monotonic();
-- History is append-only.
CREATE FUNCTION autonomy_controls_forbid() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'autonomy controls: % on % is forbidden (append-only state)', TG_OP, TG_TABLE_NAME
        USING ERRCODE = 'integrity_constraint_violation';
END $$;
CREATE TRIGGER autonomy_rollout_stop_state_no_delete BEFORE DELETE ON autonomy_rollout_stop_state
    FOR EACH ROW EXECUTE FUNCTION autonomy_controls_forbid();
CREATE TRIGGER autonomy_rollout_stop_state_no_truncate BEFORE TRUNCATE ON autonomy_rollout_stop_state
    FOR EACH STATEMENT EXECUTE FUNCTION autonomy_controls_forbid();
CREATE TRIGGER autonomy_rollout_step_outcomes_immutable BEFORE UPDATE OR DELETE ON autonomy_rollout_step_outcomes
    FOR EACH ROW EXECUTE FUNCTION autonomy_controls_forbid();
CREATE TRIGGER autonomy_rollout_step_outcomes_no_truncate BEFORE TRUNCATE ON autonomy_rollout_step_outcomes
    FOR EACH STATEMENT EXECUTE FUNCTION autonomy_controls_forbid();

CREATE TRIGGER autonomy_kill_switch_history_immutable BEFORE UPDATE OR DELETE ON autonomy_kill_switch_history
    FOR EACH ROW EXECUTE FUNCTION autonomy_controls_forbid();
CREATE TRIGGER autonomy_kill_switch_history_no_truncate BEFORE TRUNCATE ON autonomy_kill_switch_history
    FOR EACH STATEMENT EXECUTE FUNCTION autonomy_controls_forbid();
CREATE TRIGGER autonomy_rollout_history_immutable BEFORE UPDATE OR DELETE ON autonomy_rollout_history
    FOR EACH ROW EXECUTE FUNCTION autonomy_controls_forbid();
CREATE TRIGGER autonomy_rollout_history_no_truncate BEFORE TRUNCATE ON autonomy_rollout_history
    FOR EACH STATEMENT EXECUTE FUNCTION autonomy_controls_forbid();
CREATE TRIGGER autonomy_kill_switches_no_delete BEFORE DELETE ON autonomy_kill_switches
    FOR EACH ROW EXECUTE FUNCTION autonomy_controls_forbid();
CREATE TRIGGER autonomy_kill_switches_no_truncate BEFORE TRUNCATE ON autonomy_kill_switches
    FOR EACH STATEMENT EXECUTE FUNCTION autonomy_controls_forbid();
CREATE TRIGGER autonomy_rollouts_no_delete BEFORE DELETE ON autonomy_rollouts
    FOR EACH ROW EXECUTE FUNCTION autonomy_controls_forbid();
CREATE TRIGGER autonomy_rollouts_no_truncate BEFORE TRUNCATE ON autonomy_rollouts
    FOR EACH STATEMENT EXECUTE FUNCTION autonomy_controls_forbid();

-- A head moves forward by exactly one revision and never changes its scope.
CREATE FUNCTION autonomy_controls_head_step() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.revision <> OLD.revision + 1 OR NEW.scope_key <> OLD.scope_key THEN
        RAISE EXCEPTION 'autonomy controls: revision must advance by exactly one and the scope is immutable'
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER autonomy_kill_switches_step BEFORE UPDATE ON autonomy_kill_switches
    FOR EACH ROW EXECUTE FUNCTION autonomy_controls_head_step();
CREATE TRIGGER autonomy_rollouts_step BEFORE UPDATE ON autonomy_rollouts
    FOR EACH ROW EXECUTE FUNCTION autonomy_controls_head_step();

-- A history row must describe exactly the revision the head has reached in the same transaction, and revisions
-- have no gaps.
CREATE FUNCTION autonomy_kill_switch_history_check() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM autonomy_kill_switches h WHERE h.scope_key = NEW.scope_key AND h.revision = NEW.revision
                   AND h.active = NEW.active AND h.audit_event_id = NEW.audit_event_id)
       OR (NEW.revision > 1 AND NOT EXISTS (SELECT 1 FROM autonomy_kill_switch_history p
                                            WHERE p.scope_key = NEW.scope_key AND p.revision = NEW.revision - 1)) THEN
        RAISE EXCEPTION 'autonomy controls: history row does not match its head or has a revision gap'
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER autonomy_kill_switch_history_consistent BEFORE INSERT ON autonomy_kill_switch_history
    FOR EACH ROW EXECUTE FUNCTION autonomy_kill_switch_history_check();

CREATE FUNCTION autonomy_rollout_history_check() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM autonomy_rollouts h WHERE h.scope_key = NEW.scope_key AND h.revision = NEW.revision
                   AND h.config = NEW.config AND h.audit_event_id = NEW.audit_event_id)
       OR (NEW.revision > 1 AND NOT EXISTS (SELECT 1 FROM autonomy_rollout_history p
                                            WHERE p.scope_key = NEW.scope_key AND p.revision = NEW.revision - 1)) THEN
        RAISE EXCEPTION 'autonomy controls: history row does not match its head or has a revision gap'
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER autonomy_rollout_history_consistent BEFORE INSERT ON autonomy_rollout_history
    FOR EACH ROW EXECUTE FUNCTION autonomy_rollout_history_check();
