-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM goal_planning_records WHERE state IN ('verifying','succeeded','partially_succeeded','failed')) THEN
        RAISE EXCEPTION 'goal verification history exists; migration 0040 cannot be rolled back safely';
    END IF;
END $$;
DO $$ DECLARE c record; BEGIN
    FOR c IN SELECT conname FROM pg_constraint WHERE conrelid='goal_planning_records'::regclass
        AND contype='c' AND (conname='goal_planning_records_state_check' OR conname='goal_verification_state_check'
        OR conname='goal_verification_plan_check' OR
        (pg_get_constraintdef(oid) LIKE '%state%' AND pg_get_constraintdef(oid) LIKE '%plan_id%'))
    LOOP EXECUTE format('ALTER TABLE goal_planning_records DROP CONSTRAINT %I',c.conname); END LOOP;
END $$;
ALTER TABLE goal_planning_records ADD CONSTRAINT goal_verification_state_check CHECK (state IN ('validating','planning','unsupported','rejected','proposed','awaiting_approval','ready'));
ALTER TABLE goal_planning_records ADD CONSTRAINT goal_verification_plan_check CHECK (
    (state IN ('awaiting_approval','ready') AND plan_id IS NOT NULL AND plan_digest IS NOT NULL AND plan_digest ~ '^sha256:[0-9a-f]{64}$') OR
    (state NOT IN ('awaiting_approval','ready') AND plan_id IS NULL AND plan_digest IS NULL));
CREATE OR REPLACE FUNCTION kubron_goal_planning_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE old_doc jsonb; new_doc jsonb;
BEGIN
    IF TG_OP='INSERT' THEN
        IF NEW.version<>1 OR NEW.state<>'validating' THEN
            RAISE EXCEPTION 'invalid initial goal state' USING ERRCODE='23514';
        END IF;
        RETURN NEW;
    END IF;
    IF TG_OP='DELETE' THEN
        IF pg_trigger_depth() <= 1 THEN
            RAISE EXCEPTION 'goal planning evidence cannot be deleted' USING ERRCODE='23514';
        END IF;
        RETURN OLD;
    END IF;
    old_doc := convert_from(OLD.document,'UTF8')::jsonb;
    new_doc := convert_from(NEW.document,'UTF8')::jsonb;
    IF (NEW.organization_id,NEW.owner_kind,NEW.team_id,NEW.goal_id,NEW.input_digest,
        new_doc->'Input',new_doc->'Actor',new_doc->'PrincipalSelector')
       IS DISTINCT FROM
       (OLD.organization_id,OLD.owner_kind,OLD.team_id,OLD.goal_id,OLD.input_digest,
        old_doc->'Input',old_doc->'Actor',old_doc->'PrincipalSelector') OR
       NEW.version <> OLD.version+1 OR
       NOT ((OLD.state='validating' AND NEW.state='planning') OR
            (OLD.state='planning' AND NEW.state IN ('unsupported','rejected','proposed')) OR
            (OLD.state='proposed' AND NEW.state IN ('awaiting_approval','ready')) OR
            (OLD.state='awaiting_approval' AND NEW.state='ready')) OR
       (old_doc->'Proposal' <> 'null'::jsonb AND
        (new_doc->'Proposal' IS DISTINCT FROM old_doc->'Proposal' OR
         new_doc->'DraftID' IS DISTINCT FROM old_doc->'DraftID')) THEN
        RAISE EXCEPTION 'invalid goal planning transition' USING ERRCODE='23514';
    END IF;
    IF NEW.plan_id IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM committed_plans WHERE organization_id=NEW.organization_id
        AND owner_kind=NEW.owner_kind AND team_id=NEW.team_id AND plan_id=NEW.plan_id
        AND digest=NEW.plan_digest
    ) THEN
        RAISE EXCEPTION 'goal plan digest mismatch' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
END $$;
