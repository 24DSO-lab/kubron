-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0
DROP TABLE IF EXISTS plan_idempotency;
DROP TRIGGER IF EXISTS committed_plans_immutable ON committed_plans;
DROP TABLE IF EXISTS committed_plans;
DROP FUNCTION IF EXISTS kubron_immutable_plan();

DROP TRIGGER IF EXISTS cluster_credentials_revision_fence ON cluster_credentials;
DROP TRIGGER IF EXISTS clusters_revision_fence ON clusters;
DROP TRIGGER IF EXISTS autonomy_heads_revision_fence ON autonomy_heads;
DROP TRIGGER IF EXISTS target_groups_revision_fence ON target_groups;
DROP FUNCTION IF EXISTS kubron_fence_row_change();
DROP FUNCTION IF EXISTS kubron_advance_org_fence(text);
DROP TABLE IF EXISTS organization_revision_fences;
