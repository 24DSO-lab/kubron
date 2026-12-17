-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

DROP TABLE IF EXISTS trigger_source_rate_limits;
DROP TABLE IF EXISTS trigger_inbox;
DROP TABLE IF EXISTS trigger_sources;
DROP FUNCTION IF EXISTS kubron_trigger_inbox_insert_guard();
DROP FUNCTION IF EXISTS kubron_trigger_inbox_transition();
DROP FUNCTION IF EXISTS kubron_trigger_source_insert_guard();
DROP FUNCTION IF EXISTS kubron_trigger_source_lifecycle();
ALTER TABLE technical_identities DROP CONSTRAINT IF EXISTS technical_identities_principal_org_unique;
