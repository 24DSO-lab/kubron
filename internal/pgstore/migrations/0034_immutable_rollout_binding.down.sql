-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Keep rollout_binding_required backfill data: it is part of the durable snapshot
-- format and remains useful to application-level fail-closed restoration on rollback.
DROP TRIGGER IF EXISTS durable_steps_rollout_binding_immutable ON durable_steps;
DROP TRIGGER IF EXISTS durable_runs_rollout_binding_immutable ON durable_runs;
DROP FUNCTION IF EXISTS kubron_durable_rollout_binding_guard();
