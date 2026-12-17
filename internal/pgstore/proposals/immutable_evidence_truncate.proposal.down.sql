-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

DROP TRIGGER IF EXISTS committed_plans_no_truncate ON committed_plans;
DROP TRIGGER IF EXISTS plan_approval_events_no_truncate ON plan_approval_events;
DROP TRIGGER IF EXISTS target_snapshots_no_truncate ON target_snapshots;
DROP TRIGGER IF EXISTS critical_intents_no_truncate ON critical_intents;
DROP TRIGGER IF EXISTS critical_outcomes_no_truncate ON critical_outcomes;
DROP FUNCTION IF EXISTS kubron_forbid_truncate_evidence();
