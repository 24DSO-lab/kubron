-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

DROP TRIGGER IF EXISTS target_snapshots_immutable ON target_snapshots;
DROP FUNCTION IF EXISTS kubron_immutable_target_snapshot();
