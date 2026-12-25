-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM goal_planning_records) THEN
        RAISE EXCEPTION 'goal planning history exists; migration 0039 cannot be rolled back safely';
    END IF;
END $$;
DROP TABLE goal_planning_records;
DROP FUNCTION kubron_goal_planning_guard();
DROP FUNCTION kubron_goal_no_truncate();
