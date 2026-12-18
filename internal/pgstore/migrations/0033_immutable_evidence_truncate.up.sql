-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Gap G-2 (ADR-0074): immutable and durable evidence was protected only by row-level
-- BEFORE UPDATE/DELETE triggers, which TRUNCATE never fires, and several evidence tables had
-- no protection at all. This migration closes it with two mechanisms:
--   1. a statement-level BEFORE TRUNCATE trigger that rejects TRUNCATE (also reached through
--      TRUNCATE ... CASCADE, which fires the trigger of every truncated table);
--   2. row-level guards for the tables that had none: append-only evidence rejects UPDATE and
--      DELETE; the Run engine tables stay updatable by their compare-and-swap writers but their
--      identity columns are frozen and rows can only disappear through a referential CASCADE.
-- Owned objects (and only these): functions kubron_forbid_truncate_evidence(),
-- kubron_forbid_evidence_mutation(), kubron_durable_guard(); every trigger named
-- *_no_truncate, *_evidence_append_only and *_durable_guard below.
-- Not owned: the Revision Fence TRUNCATE triggers of migration 0032.

CREATE FUNCTION kubron_forbid_truncate_evidence() RETURNS trigger LANGUAGE plpgsql AS $evidence_fn$
BEGIN
    RAISE EXCEPTION 'TRUNCATE of immutable evidence table % is forbidden', TG_TABLE_NAME USING ERRCODE = '23514';
END;
$evidence_fn$;

CREATE FUNCTION kubron_forbid_evidence_mutation() RETURNS trigger LANGUAGE plpgsql AS $evidence_fn$
BEGIN
    RAISE EXCEPTION '% is append-only evidence: % is forbidden', TG_TABLE_NAME, TG_OP USING ERRCODE = '23514';
END;
$evidence_fn$;

-- Run engine tables: identity columns never change and a row is only removed by a
-- referential cascade (pg_trigger_depth() > 1: the DELETE is issued by the FK action, not by
-- a client statement). The mutable columns (state, version, lease, snapshot) belong to the
-- compare-and-swap writers; read paths verify the snapshots against the immutable Plan.
CREATE FUNCTION kubron_durable_guard() RETURNS trigger LANGUAGE plpgsql AS $evidence_fn$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF pg_trigger_depth() <= 1 THEN
            RAISE EXCEPTION 'DELETE from durable evidence table % is forbidden', TG_TABLE_NAME USING ERRCODE = '23514';
        END IF;
        RETURN OLD;
    END IF;
    IF TG_TABLE_NAME = 'durable_runs' THEN
        IF (NEW.run_id, NEW.owner_kind, NEW.owner_org_id, NEW.owner_team_id, NEW.owner_scope_key, NEW.plan_id, NEW.idempotency_key, NEW.request_digest, NEW.created_at)
           IS DISTINCT FROM (OLD.run_id, OLD.owner_kind, OLD.owner_org_id, OLD.owner_team_id, OLD.owner_scope_key, OLD.plan_id, OLD.idempotency_key, OLD.request_digest, OLD.created_at) THEN
            RAISE EXCEPTION 'identity of durable_runs row is immutable' USING ERRCODE = '23514';
        END IF;
    ELSIF TG_TABLE_NAME = 'durable_steps' THEN
        IF (NEW.step_id, NEW.run_id, NEW.owner_kind, NEW.owner_org_id, NEW.owner_team_id, NEW.owner_scope_key, NEW.ordinal)
           IS DISTINCT FROM (OLD.step_id, OLD.run_id, OLD.owner_kind, OLD.owner_org_id, OLD.owner_team_id, OLD.owner_scope_key, OLD.ordinal) THEN
            RAISE EXCEPTION 'identity of durable_steps row is immutable' USING ERRCODE = '23514';
        END IF;
    ELSIF TG_TABLE_NAME = 'durable_attempts' THEN
        IF (NEW.attempt_id, NEW.step_id, NEW.attempt_number, NEW.fencing_token, NEW.intent_at)
           IS DISTINCT FROM (OLD.attempt_id, OLD.step_id, OLD.attempt_number, OLD.fencing_token, OLD.intent_at) THEN
            RAISE EXCEPTION 'identity of durable_attempts row is immutable' USING ERRCODE = '23514';
        END IF;
    ELSIF TG_TABLE_NAME = 'durable_attempt_reservations' THEN
        IF (NEW.step_id, NEW.attempt_number, NEW.worker_id, NEW.fencing_token, NEW.lease_revision, NEW.reserved_at)
           IS DISTINCT FROM (OLD.step_id, OLD.attempt_number, OLD.worker_id, OLD.fencing_token, OLD.lease_revision, OLD.reserved_at)
           OR (OLD.status = 'recorded' AND (NEW.status, NEW.attempt_id) IS DISTINCT FROM (OLD.status, OLD.attempt_id)) THEN
            RAISE EXCEPTION 'identity of durable_attempt_reservations row is immutable' USING ERRCODE = '23514';
        END IF;
    END IF;
    RETURN NEW;
END;
$evidence_fn$;

-- 1. TRUNCATE is rejected on every immutable or durable evidence table.
CREATE TRIGGER committed_plans_no_truncate BEFORE TRUNCATE ON committed_plans FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER plan_approval_events_no_truncate BEFORE TRUNCATE ON plan_approval_events FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER plan_approval_idempotency_no_truncate BEFORE TRUNCATE ON plan_approval_idempotency FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER plan_idempotency_no_truncate BEFORE TRUNCATE ON plan_idempotency FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER target_snapshots_no_truncate BEFORE TRUNCATE ON target_snapshots FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER critical_intents_no_truncate BEFORE TRUNCATE ON critical_intents FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER critical_outcomes_no_truncate BEFORE TRUNCATE ON critical_outcomes FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER autonomy_revisions_no_truncate BEFORE TRUNCATE ON autonomy_revisions FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER audit_events_no_truncate BEFORE TRUNCATE ON audit_events FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER durable_runs_no_truncate BEFORE TRUNCATE ON durable_runs FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER durable_steps_no_truncate BEFORE TRUNCATE ON durable_steps FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER durable_attempts_no_truncate BEFORE TRUNCATE ON durable_attempts FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER durable_attempt_reservations_no_truncate BEFORE TRUNCATE ON durable_attempt_reservations FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER durable_run_commands_no_truncate BEFORE TRUNCATE ON durable_run_commands FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();

-- 2. Row-level guards for the tables that had none.
CREATE TRIGGER autonomy_revisions_evidence_append_only BEFORE UPDATE OR DELETE ON autonomy_revisions FOR EACH ROW EXECUTE FUNCTION kubron_forbid_evidence_mutation();
CREATE TRIGGER plan_idempotency_evidence_append_only BEFORE UPDATE OR DELETE ON plan_idempotency FOR EACH ROW EXECUTE FUNCTION kubron_forbid_evidence_mutation();
CREATE TRIGGER plan_approval_idempotency_evidence_append_only BEFORE UPDATE OR DELETE ON plan_approval_idempotency FOR EACH ROW EXECUTE FUNCTION kubron_forbid_evidence_mutation();
CREATE TRIGGER durable_run_commands_evidence_append_only BEFORE UPDATE OR DELETE ON durable_run_commands FOR EACH ROW EXECUTE FUNCTION kubron_forbid_evidence_mutation();
CREATE TRIGGER durable_runs_durable_guard BEFORE UPDATE OR DELETE ON durable_runs FOR EACH ROW EXECUTE FUNCTION kubron_durable_guard();
CREATE TRIGGER durable_steps_durable_guard BEFORE UPDATE OR DELETE ON durable_steps FOR EACH ROW EXECUTE FUNCTION kubron_durable_guard();
CREATE TRIGGER durable_attempts_durable_guard BEFORE UPDATE OR DELETE ON durable_attempts FOR EACH ROW EXECUTE FUNCTION kubron_durable_guard();
CREATE TRIGGER durable_attempt_reservations_durable_guard BEFORE UPDATE OR DELETE ON durable_attempt_reservations FOR EACH ROW EXECUTE FUNCTION kubron_durable_guard();
