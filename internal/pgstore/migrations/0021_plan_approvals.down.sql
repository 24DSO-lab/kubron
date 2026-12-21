-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

DROP TRIGGER IF EXISTS plan_approval_events_immutable ON plan_approval_events;
DROP FUNCTION IF EXISTS kubron_immutable_plan_approval_event();
DROP TABLE IF EXISTS plan_approval_idempotency;
DROP TABLE IF EXISTS plan_approval_events;
