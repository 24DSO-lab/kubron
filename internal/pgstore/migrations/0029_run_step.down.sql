-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

DROP TABLE IF EXISTS durable_run_commands;
DROP TABLE IF EXISTS durable_attempt_reservations;
DROP TABLE IF EXISTS durable_attempts;
DROP TABLE IF EXISTS durable_steps;
DROP TABLE IF EXISTS durable_runs;

DROP INDEX IF EXISTS durable_run_owner_team_fk_idx;
