-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

DROP TRIGGER IF EXISTS identity_credential_bindings_revision_fence ON identity_credential_bindings;
DROP TRIGGER IF EXISTS technical_identities_revision_fence ON technical_identities;
DROP TABLE IF EXISTS identity_credential_bindings;
DROP TABLE IF EXISTS technical_identities;
