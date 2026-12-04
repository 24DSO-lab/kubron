-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

DROP TRIGGER IF EXISTS organizations_revision_fence_delete ON organizations;
DROP TRIGGER IF EXISTS organizations_revision_fence_insert ON organizations;
DROP FUNCTION IF EXISTS kubron_organization_revision_fence();
DROP TRIGGER IF EXISTS identity_credential_bindings_revision_fence ON identity_credential_bindings;
DROP TRIGGER IF EXISTS technical_identities_revision_fence ON technical_identities;
DROP TABLE IF EXISTS identity_credential_bindings;
DROP TABLE IF EXISTS technical_identities;
