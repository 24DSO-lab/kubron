-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Removes exactly the objects created by 0033_immutable_evidence_truncate.up.sql. The
-- Revision Fence TRUNCATE protection of 0032 is untouched. A later migration that reuses
-- kubron_forbid_truncate_evidence() (the Trigger Ingress proposal) must be rolled back first:
-- the DROP FUNCTION below fails loudly rather than leaving a dangling trigger.

DROP TRIGGER IF EXISTS committed_plans_no_truncate ON committed_plans;
DROP TRIGGER IF EXISTS plan_approval_events_no_truncate ON plan_approval_events;
DROP TRIGGER IF EXISTS plan_approval_idempotency_no_truncate ON plan_approval_idempotency;
DROP TRIGGER IF EXISTS plan_idempotency_no_truncate ON plan_idempotency;
DROP TRIGGER IF EXISTS target_snapshots_no_truncate ON target_snapshots;
DROP TRIGGER IF EXISTS critical_intents_no_truncate ON critical_intents;
DROP TRIGGER IF EXISTS critical_outcomes_no_truncate ON critical_outcomes;
DROP TRIGGER IF EXISTS autonomy_revisions_no_truncate ON autonomy_revisions;
DROP TRIGGER IF EXISTS audit_events_no_truncate ON audit_events;
DROP TRIGGER IF EXISTS durable_runs_no_truncate ON durable_runs;
DROP TRIGGER IF EXISTS durable_steps_no_truncate ON durable_steps;
DROP TRIGGER IF EXISTS durable_attempts_no_truncate ON durable_attempts;
DROP TRIGGER IF EXISTS durable_attempt_reservations_no_truncate ON durable_attempt_reservations;
DROP TRIGGER IF EXISTS durable_run_commands_no_truncate ON durable_run_commands;
DROP TRIGGER IF EXISTS autonomy_revisions_evidence_append_only ON autonomy_revisions;
DROP TRIGGER IF EXISTS plan_idempotency_evidence_append_only ON plan_idempotency;
DROP TRIGGER IF EXISTS plan_approval_idempotency_evidence_append_only ON plan_approval_idempotency;
DROP TRIGGER IF EXISTS durable_run_commands_evidence_append_only ON durable_run_commands;
DROP TRIGGER IF EXISTS durable_runs_durable_guard ON durable_runs;
DROP TRIGGER IF EXISTS durable_steps_durable_guard ON durable_steps;
DROP TRIGGER IF EXISTS durable_attempts_durable_guard ON durable_attempts;
DROP TRIGGER IF EXISTS durable_attempt_reservations_durable_guard ON durable_attempt_reservations;
DROP FUNCTION IF EXISTS kubron_durable_guard();
DROP FUNCTION IF EXISTS kubron_forbid_evidence_mutation();
DROP FUNCTION IF EXISTS kubron_forbid_truncate_evidence();
