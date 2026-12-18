-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

DROP TRIGGER IF EXISTS target_groups_revision_fence_truncate ON target_groups;
DROP TRIGGER IF EXISTS autonomy_heads_revision_fence_truncate ON autonomy_heads;
DROP TRIGGER IF EXISTS clusters_revision_fence_truncate ON clusters;
DROP TRIGGER IF EXISTS users_revision_fence_truncate ON users;
DROP TRIGGER IF EXISTS teams_revision_fence_truncate ON teams;
DROP TRIGGER IF EXISTS memberships_revision_fence_truncate ON memberships;
DROP TRIGGER IF EXISTS group_mappings_revision_fence_truncate ON group_mappings;
DROP TRIGGER IF EXISTS helm_repositories_revision_fence_truncate ON helm_repositories;
DROP TRIGGER IF EXISTS cluster_credentials_revision_fence_truncate ON cluster_credentials;
DROP TRIGGER IF EXISTS argo_tokens_revision_fence_truncate ON argo_tokens;
DROP TRIGGER IF EXISTS principal_credentials_revision_fence_truncate ON principal_credentials;
DROP TRIGGER IF EXISTS technical_identities_revision_fence_truncate ON technical_identities;
DROP TRIGGER IF EXISTS identity_credential_bindings_revision_fence_truncate ON identity_credential_bindings;
DROP TRIGGER IF EXISTS authorization_grants_revision_fence_truncate ON authorization_grants;
DROP TRIGGER IF EXISTS authorization_delegations_revision_fence_truncate ON authorization_delegations;
-- Objects of later migrations that depend on kubron_fence_truncate() (the Trigger Ingress
-- trigger_sources trigger) are NOT dropped here: they must be rolled back first, and the
-- DROP FUNCTION below fails loudly if they were not.
DROP TRIGGER IF EXISTS organization_revision_fences_no_truncate ON organization_revision_fences;
DROP FUNCTION IF EXISTS kubron_fence_forbid_truncate();
DROP FUNCTION IF EXISTS kubron_fence_truncate();
