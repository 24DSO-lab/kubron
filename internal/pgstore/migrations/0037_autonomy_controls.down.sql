-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- PROPOSAL (Phase 6 Lane C): rollback of lane_c_autonomy_controls.proposal.up.sql.
--
-- The tables hold durable audit/recovery evidence (Kill Switch and rollout transition history). The contract
-- (§10.13) forbids a down migration that destroys such evidence without an explicit retention/rollback decision,
-- and that decision has not been made. Therefore this rollback only removes an UNUSED schema and refuses to run
-- once any transition has been recorded.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM autonomy_kill_switches) OR EXISTS (SELECT 1 FROM autonomy_kill_switch_history)
       OR EXISTS (SELECT 1 FROM autonomy_rollouts) OR EXISTS (SELECT 1 FROM autonomy_rollout_history)
       OR EXISTS (SELECT 1 FROM autonomy_rollout_step_outcomes) OR EXISTS (SELECT 1 FROM autonomy_rollout_stop_state) THEN
        RAISE EXCEPTION 'autonomy controls: refusing to drop recorded transition history (retention decision required)'
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
END $$;

DROP TABLE autonomy_rollout_stop_state;
DROP TABLE autonomy_rollout_step_outcomes;
DROP FUNCTION autonomy_rollout_stop_monotonic();
DROP TABLE autonomy_rollout_history;
DROP TABLE autonomy_rollouts;
DROP TABLE autonomy_kill_switch_history;
DROP TABLE autonomy_kill_switches;
DROP FUNCTION autonomy_rollout_history_check();
DROP FUNCTION autonomy_kill_switch_history_check();
DROP FUNCTION autonomy_controls_head_step();
DROP FUNCTION autonomy_controls_forbid();
