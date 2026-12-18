-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Rollout provenance is established when durable Run/Step rows are inserted. The
-- mutable state machine continues to update the same JSON snapshots, but the binding
-- subdocuments and independent creation-time marker are immutable at the database boundary.
-- Backfill the marker for all extant bound Runs, including partial records where any Step
-- still carries a binding; this lets restore distinguish damaged provenance from Phase 5.
UPDATE durable_steps
   SET snapshot = jsonb_set(snapshot, '{rollout_binding_required}', 'true'::jsonb, true)
 WHERE snapshot ? 'rollout_binding';
UPDATE durable_runs r
   SET snapshot = jsonb_set(r.snapshot, '{rollout_binding_required}', 'true'::jsonb, true)
 WHERE (r.snapshot ? 'rollout_scope' OR r.snapshot ? 'rollout_revision'
        OR EXISTS (SELECT 1 FROM durable_steps s WHERE s.run_id = r.run_id AND s.snapshot ? 'rollout_binding'));

CREATE FUNCTION kubron_durable_rollout_binding_guard() RETURNS trigger
LANGUAGE plpgsql AS $rollout_binding_guard$
BEGIN
    IF TG_TABLE_NAME = 'durable_runs' THEN
        IF (OLD.snapshot -> 'rollout_binding_required') IS DISTINCT FROM (NEW.snapshot -> 'rollout_binding_required')
           OR (OLD.snapshot -> 'rollout_scope') IS DISTINCT FROM (NEW.snapshot -> 'rollout_scope')
           OR (OLD.snapshot -> 'rollout_revision') IS DISTINCT FROM (NEW.snapshot -> 'rollout_revision') THEN
            RAISE EXCEPTION 'durable Run rollout scope and revision are immutable'
                USING ERRCODE = '23514';
        END IF;
    ELSIF TG_TABLE_NAME = 'durable_steps' THEN
        IF (OLD.snapshot -> 'rollout_binding_required') IS DISTINCT FROM (NEW.snapshot -> 'rollout_binding_required')
           OR (OLD.snapshot -> 'rollout_binding') IS DISTINCT FROM (NEW.snapshot -> 'rollout_binding') THEN
            RAISE EXCEPTION 'durable Step rollout binding is immutable'
                USING ERRCODE = '23514';
        END IF;
    END IF;
    RETURN NEW;
END;
$rollout_binding_guard$;

CREATE TRIGGER durable_runs_rollout_binding_immutable
    BEFORE UPDATE OF snapshot ON durable_runs
    FOR EACH ROW EXECUTE FUNCTION kubron_durable_rollout_binding_guard();
CREATE TRIGGER durable_steps_rollout_binding_immutable
    BEFORE UPDATE OF snapshot ON durable_steps
    FOR EACH ROW EXECUTE FUNCTION kubron_durable_rollout_binding_guard();
