-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

DROP TRIGGER IF EXISTS principal_credentials_revision_fence ON principal_credentials;
DROP TABLE IF EXISTS principal_credentials;
ALTER TABLE identity_credential_bindings DROP CONSTRAINT IF EXISTS identity_credential_bindings_exact_key;
