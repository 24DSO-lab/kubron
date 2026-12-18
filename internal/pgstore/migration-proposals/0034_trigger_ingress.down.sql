-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- Triggers that this proposal attached to objects owned by earlier migrations (0032 fence
-- function, 0033 evidence function) are dropped explicitly and first, so that rolling back
-- this proposal leaves 0032 and 0033 exactly as they were.
DROP TRIGGER IF EXISTS trigger_inbox_no_truncate ON trigger_inbox;
DROP TRIGGER IF EXISTS trigger_sources_revision_fence_truncate ON trigger_sources;
DROP TABLE IF EXISTS trigger_source_rate_limits;
DROP TABLE IF EXISTS trigger_inbox;
DROP TABLE IF EXISTS trigger_sources;
DROP FUNCTION IF EXISTS kubron_trigger_inbox_insert_guard();
DROP FUNCTION IF EXISTS kubron_trigger_inbox_transition();
DROP FUNCTION IF EXISTS kubron_trigger_source_insert_guard();
DROP FUNCTION IF EXISTS kubron_trigger_source_lifecycle();
ALTER TABLE technical_identities DROP CONSTRAINT IF EXISTS technical_identities_principal_org_unique;
