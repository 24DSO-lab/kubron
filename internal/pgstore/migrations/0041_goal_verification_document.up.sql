-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- 0040 protects the history prefix. Validate the appended document and its
-- state binding as well, including writes that bypass the Go repository.
CREATE FUNCTION kubron_goal_verification_document_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    doc jsonb;
    history jsonb;
    d jsonb;
    evidence jsonb;
    criterion jsonb;
    proposal jsonb;
    result text;
    decided timestamptz;
    observed timestamptz;
    finished timestamptz;
BEGIN
    IF OLD.state NOT IN ('ready','verifying') OR NEW.state NOT IN ('verifying','succeeded','partially_succeeded','failed') THEN
        RETURN NEW;
    END IF;
    doc := convert_from(NEW.document,'UTF8')::jsonb;
    history := doc->'Verification';
    IF jsonb_typeof(history) IS DISTINCT FROM 'array' OR jsonb_array_length(history)=0 THEN
        RAISE EXCEPTION 'invalid goal verification history' USING ERRCODE='23514';
    END IF;
    d := history->(jsonb_array_length(history)-1);
    criterion := doc#>'{Input,Criteria,0}';
    proposal := doc->'Proposal';
    IF jsonb_typeof(d) IS DISTINCT FROM 'object' OR
       NOT (d ?& ARRAY['RunID','RunVersion','RunState','StepID','StepVersion','AttemptID','StepFinishedAt',
                       'CriterionID','Postcondition','Result','ReasonCode','DecidedAt','Digest']) OR
       (d - ARRAY['RunID','RunVersion','RunState','StepID','StepVersion','AttemptID','StepFinishedAt',
                  'CriterionID','Postcondition','Result','ReasonCode','DecidedAt','Evidence','EvidenceDigest','Digest']) <> '{}'::jsonb OR
       NOT COALESCE(d->>'RunID' ~ '^[A-Za-z0-9][A-Za-z0-9._:@+=/-]{0,127}$',false) OR
       NOT COALESCE(d->>'ReasonCode' ~ '^[A-Za-z0-9][A-Za-z0-9._:@+=/-]{0,127}$',false) OR
       NOT COALESCE(d->>'Digest' ~ '^sha256:[0-9a-f]{64}$',false) OR
       jsonb_typeof(d->'RunID') IS DISTINCT FROM 'string' OR
       jsonb_typeof(d->'RunState') IS DISTINCT FROM 'string' OR
       jsonb_typeof(d->'StepID') IS DISTINCT FROM 'string' OR
       jsonb_typeof(d->'AttemptID') IS DISTINCT FROM 'string' OR
       jsonb_typeof(d->'ReasonCode') IS DISTINCT FROM 'string' OR
       jsonb_typeof(d->'DecidedAt') IS DISTINCT FROM 'string' OR
       jsonb_typeof(d->'StepFinishedAt') IS DISTINCT FROM 'string' OR
       NOT COALESCE(d->>'DecidedAt' ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$',false) OR
       NOT COALESCE(d->>'StepFinishedAt' ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$',false) OR
       jsonb_typeof(d->'RunVersion') IS DISTINCT FROM 'number' OR
       jsonb_typeof(d->'StepVersion') IS DISTINCT FROM 'number' OR
       NOT COALESCE(d->>'RunVersion' ~ '^(0|[1-9][0-9]*)$',false) OR
       NOT COALESCE(d->>'StepVersion' ~ '^(0|[1-9][0-9]*)$',false) OR
       d->'CriterionID' IS DISTINCT FROM criterion->'ID' OR
       d->'Postcondition' IS DISTINCT FROM criterion->'Postcondition' OR
       d->'RunID' IS DISTINCT FROM history->0->'RunID' THEN
        RAISE EXCEPTION 'invalid goal verification document' USING ERRCODE='23514';
    END IF;
    IF (d->>'RunVersion')::numeric > 18446744073709551615 OR
       (d->>'StepVersion')::numeric > 18446744073709551615 THEN
        RAISE EXCEPTION 'invalid goal verification version' USING ERRCODE='23514';
    END IF;
    finished := (d->>'StepFinishedAt')::timestamptz;
    decided := (d->>'DecidedAt')::timestamptz;
    IF decided IS NULL OR decided <= '0001-01-01 00:00:00+00'::timestamptz OR
       (jsonb_array_length(history)>1 AND decided <
         ((history->(jsonb_array_length(history)-2))->>'DecidedAt')::timestamptz) THEN
        RAISE EXCEPTION 'missing verification time' USING ERRCODE='23514';
    END IF;
    result := d->>'Result';
    evidence := d->'Evidence';
    IF result='unknown' THEN
        IF NEW.state <> 'verifying' OR
           (evidence IS NOT NULL AND evidence <> 'null'::jsonb) OR
           COALESCE(d->>'EvidenceDigest','') <> '' THEN
            RAISE EXCEPTION 'invalid unknown verification' USING ERRCODE='23514';
        END IF;
    ELSIF result IN ('met','unmet') THEN
        IF NOT COALESCE(d->>'RunState' IN ('succeeded','partially_succeeded','failed','cancelled','expired'),false) OR
           NOT COALESCE(d->>'RunVersion' ~ '^[1-9][0-9]*$',false) OR
           NOT COALESCE(d->>'StepVersion' ~ '^[1-9][0-9]*$',false) OR
           NOT COALESCE(d->>'StepID' ~ '^[A-Za-z0-9][A-Za-z0-9._:@+=/-]{0,127}$',false) OR
           NOT COALESCE(d->>'EvidenceDigest' ~ '^sha256:[0-9a-f]{64}$',false) OR
           jsonb_typeof(evidence) IS DISTINCT FROM 'object' OR
           (evidence - ARRAY['SnapshotRef','SnapshotDigest','Target','ResourceVersion','Replicas','Deleting',
                             'HPAListComplete','MatchingHPA','ObservedAt','SourceRef','SourceVersion']) <> '{}'::jsonb OR
           evidence->'Target' IS DISTINCT FROM proposal#>'{Observation,Target}' OR
           evidence->'SnapshotRef' IS DISTINCT FROM doc#>'{Input,SnapshotRef}' OR
           evidence->'SnapshotDigest' IS DISTINCT FROM proposal#>'{Candidate,SnapshotDigest}' OR
           evidence->'SourceRef' IS DISTINCT FROM proposal#>'{Observation,SourceRef}' OR
           evidence->'SourceVersion' IS DISTINCT FROM proposal#>'{Observation,SourceVersion}' OR
           NOT COALESCE(length(evidence->>'ResourceVersion')>0,false) OR
           evidence->'Deleting' IS DISTINCT FROM 'false'::jsonb OR
           evidence->'HPAListComplete' IS DISTINCT FROM 'true'::jsonb OR
           evidence->'MatchingHPA' IS DISTINCT FROM 'false'::jsonb OR
           jsonb_typeof(evidence->'Replicas') IS DISTINCT FROM 'number' THEN
            RAISE EXCEPTION 'invalid goal verification evidence' USING ERRCODE='23514';
        END IF;
        observed := (evidence->>'ObservedAt')::timestamptz;
        finished := (d->>'StepFinishedAt')::timestamptz;
        IF observed IS NULL OR finished IS NULL OR observed < finished OR observed > decided OR
           decided-observed > interval '30 seconds' OR
           EXTRACT(EPOCH FROM (decided-observed))*1000 > (criterion->>'MaxAgeMillis')::numeric OR
           (result='met') IS DISTINCT FROM (evidence->'Replicas'=doc#>'{Input,Outcome,Replicas}') OR
           (result='unmet' AND NEW.state <> 'failed') OR
           (result='met' AND d->>'RunState'='succeeded' AND NEW.state <> 'succeeded') OR
           (result='met' AND d->>'RunState'<>'succeeded' AND NEW.state <> 'partially_succeeded') THEN
            RAISE EXCEPTION 'invalid goal verification outcome' USING ERRCODE='23514';
        END IF;
    ELSE
        RAISE EXCEPTION 'invalid goal verification result' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
EXCEPTION WHEN data_exception THEN
    RAISE EXCEPTION 'invalid goal verification encoding' USING ERRCODE='23514';
END $$;

CREATE TRIGGER goal_verification_document_guard BEFORE UPDATE ON goal_planning_records
    FOR EACH ROW EXECUTE FUNCTION kubron_goal_verification_document_guard();
