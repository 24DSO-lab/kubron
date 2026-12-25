-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Goal input and proposal must survive a lost Plan commit response. The
-- document stores the correlation without creating a second execution record.
CREATE TABLE goal_planning_records (
    organization_id text NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    owner_kind text NOT NULL CHECK (owner_kind IN ('organization','team')),
    team_id text NOT NULL DEFAULT '',
    owner_team_id text,
    goal_id text NOT NULL,
    version bigint NOT NULL CHECK (version > 0),
    state text NOT NULL CHECK (state IN ('validating','planning','unsupported','rejected','proposed','awaiting_approval','ready')),
    input_digest text NOT NULL CHECK (input_digest ~ '^sha256:[0-9a-f]{64}$'),
    plan_id text,
    plan_digest text,
    document bytea NOT NULL,
    PRIMARY KEY (organization_id, owner_kind, team_id, goal_id),
    FOREIGN KEY (organization_id, owner_team_id) REFERENCES teams(org_id, id),
    FOREIGN KEY (organization_id, owner_kind, team_id, plan_id)
        REFERENCES committed_plans(organization_id, owner_kind, team_id, plan_id) ON DELETE RESTRICT,
    CHECK ((owner_kind='organization' AND team_id='' AND owner_team_id IS NULL) OR
           (owner_kind='team' AND team_id<>'' AND owner_team_id IS NOT NULL AND owner_team_id=team_id)),
    CHECK ((state IN ('awaiting_approval','ready') AND plan_id IS NOT NULL AND plan_digest IS NOT NULL AND plan_digest ~ '^sha256:[0-9a-f]{64}$') OR
           (state NOT IN ('awaiting_approval','ready') AND plan_id IS NULL AND plan_digest IS NULL)),
    CHECK (jsonb_typeof(convert_from(document,'UTF8')::jsonb)='object'),
    CHECK (convert_from(document,'UTF8')::jsonb->>'Version' IS NOT DISTINCT FROM version::text),
    CHECK (convert_from(document,'UTF8')::jsonb->>'State' IS NOT DISTINCT FROM state),
    CHECK (convert_from(document,'UTF8')::jsonb->>'InputDigest' IS NOT DISTINCT FROM input_digest),
    CHECK (convert_from(document,'UTF8')::jsonb #>> '{Input,ID}' IS NOT DISTINCT FROM goal_id),
    CHECK (convert_from(document,'UTF8')::jsonb #>> '{Input,Owner,kind}' IS NOT DISTINCT FROM owner_kind),
    CHECK (convert_from(document,'UTF8')::jsonb #>> '{Input,Owner,organization_id}' IS NOT DISTINCT FROM organization_id),
    CHECK (COALESCE(convert_from(document,'UTF8')::jsonb #>> '{Input,Owner,team_id}','')=team_id),
    CHECK (NULLIF(convert_from(document,'UTF8')::jsonb->>'PlanID','') IS NOT DISTINCT FROM plan_id),
    CHECK (NULLIF(convert_from(document,'UTF8')::jsonb->>'PlanDigest','') IS NOT DISTINCT FROM plan_digest)
);

CREATE FUNCTION kubron_goal_planning_guard() RETURNS trigger LANGUAGE plpgsql AS $$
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
CREATE TRIGGER goal_planning_guard BEFORE INSERT OR UPDATE OR DELETE ON goal_planning_records
    FOR EACH ROW EXECUTE FUNCTION kubron_goal_planning_guard();
CREATE FUNCTION kubron_goal_no_truncate() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    -- Tenant TRUNCATE ... CASCADE may reach an empty Goal table. Preserve
    -- existing evidence while allowing the same empty-table behavior as parent runs.
    IF EXISTS (SELECT 1 FROM goal_planning_records) THEN
        RAISE EXCEPTION 'goal planning evidence cannot be truncated' USING ERRCODE='23514';
    END IF;
    RETURN NULL;
END $$;
CREATE TRIGGER goal_planning_records_no_truncate BEFORE TRUNCATE ON goal_planning_records
    FOR EACH STATEMENT EXECUTE FUNCTION kubron_goal_no_truncate();
