-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

DROP TRIGGER IF EXISTS authorization_delegations_revision_fence ON authorization_delegations;
DROP TRIGGER IF EXISTS authorization_grants_revision_fence ON authorization_grants;
DROP TABLE IF EXISTS authorization_delegations;
DROP TABLE IF EXISTS authorization_grants;
