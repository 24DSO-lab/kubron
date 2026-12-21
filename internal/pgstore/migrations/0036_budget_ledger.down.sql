-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Reservation and transition rows are durable recovery evidence. Rollback is allowed
-- only before the ledger has been used; production data requires a forward migration.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM autonomy_budget_reservations) OR
       EXISTS (SELECT 1 FROM autonomy_budget_usage) OR
       EXISTS (SELECT 1 FROM autonomy_budget_targets) OR
       EXISTS (SELECT 1 FROM autonomy_budget_frequency) OR
       EXISTS (SELECT 1 FROM autonomy_budget_transitions) THEN
        RAISE EXCEPTION 'autonomy budget: refusing to drop a populated ledger'
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
END;
$$;

DROP TRIGGER IF EXISTS autonomy_budget_reservations_no_truncate ON autonomy_budget_reservations;
DROP TRIGGER IF EXISTS autonomy_budget_usage_no_truncate ON autonomy_budget_usage;
DROP TRIGGER IF EXISTS autonomy_budget_targets_no_truncate ON autonomy_budget_targets;
DROP TRIGGER IF EXISTS autonomy_budget_frequency_no_truncate ON autonomy_budget_frequency;
DROP TRIGGER IF EXISTS autonomy_budget_transitions_no_truncate ON autonomy_budget_transitions;
DROP TRIGGER IF EXISTS autonomy_budget_transitions_append_only ON autonomy_budget_transitions;
DROP TRIGGER IF EXISTS autonomy_budget_reservations_no_delete ON autonomy_budget_reservations;
DROP TRIGGER IF EXISTS autonomy_budget_usage_no_delete ON autonomy_budget_usage;
DROP TRIGGER IF EXISTS autonomy_budget_targets_no_delete ON autonomy_budget_targets;
DROP TRIGGER IF EXISTS autonomy_budget_frequency_no_delete ON autonomy_budget_frequency;
-- Lane B schema proposal. Destructive rollback is restricted to an unmerged/unapplied proposal.
-- Once applied, budget reservations and transition evidence are durable audit/recovery records;
-- production rollback must be handled by a reviewed forward migration, not this down script.
DROP TABLE autonomy_budget_transitions;
DROP TABLE autonomy_budget_frequency;
DROP TABLE autonomy_budget_targets;
DROP TABLE autonomy_budget_usage;
DROP TABLE autonomy_budget_reservations;
