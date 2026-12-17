-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- PROPOSAL (not an active migration; no number is allocated here, Lane E owns ordering).
--
-- Gap G-2 (ADR-0074): committed Plans, TargetSnapshots, Plan approval events and the Critical
-- Audit intent/outcome journal are immutable only through row-level BEFORE UPDATE/DELETE
-- triggers. TRUNCATE fires no row-level trigger, so a TRUNCATE ... CASCADE could still erase
-- this evidence. Every Run/Step read path fails closed when its committed Plan or
-- TargetSnapshot is missing, so the effect on Runs is denial rather than forgery, but the
-- audit trail itself would be destroyed. A statement-level BEFORE TRUNCATE trigger rejects it.

CREATE OR REPLACE FUNCTION kubron_forbid_truncate_evidence() RETURNS trigger LANGUAGE plpgsql AS $evidence_fn$
BEGIN
    RAISE EXCEPTION 'TRUNCATE of immutable evidence table % is forbidden', TG_TABLE_NAME USING ERRCODE = '23514';
END;
$evidence_fn$;

CREATE TRIGGER committed_plans_no_truncate BEFORE TRUNCATE ON committed_plans FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER plan_approval_events_no_truncate BEFORE TRUNCATE ON plan_approval_events FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER target_snapshots_no_truncate BEFORE TRUNCATE ON target_snapshots FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER critical_intents_no_truncate BEFORE TRUNCATE ON critical_intents FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
CREATE TRIGGER critical_outcomes_no_truncate BEFORE TRUNCATE ON critical_outcomes FOR EACH STATEMENT EXECUTE FUNCTION kubron_forbid_truncate_evidence();
