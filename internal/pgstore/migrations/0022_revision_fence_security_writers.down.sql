-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

DROP TRIGGER IF EXISTS argo_tokens_revision_fence ON argo_tokens;
DROP FUNCTION IF EXISTS kubron_fence_cluster_owned_row_change();
DROP TRIGGER IF EXISTS helm_repositories_revision_fence ON helm_repositories;
DROP TRIGGER IF EXISTS group_mappings_revision_fence ON group_mappings;
DROP TRIGGER IF EXISTS memberships_revision_fence ON memberships;
DROP FUNCTION IF EXISTS kubron_fence_team_owned_row_change();
DROP TRIGGER IF EXISTS teams_revision_fence_owner_update ON teams;
DROP TRIGGER IF EXISTS teams_revision_fence_insert_delete ON teams;
DROP TRIGGER IF EXISTS users_revision_fence_security_update ON users;
DROP TRIGGER IF EXISTS users_revision_fence_insert_delete ON users;
