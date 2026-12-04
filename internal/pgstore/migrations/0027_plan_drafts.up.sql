-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

CREATE TABLE plan_drafts (
    draft_id text PRIMARY KEY,
    owner_kind text NOT NULL CHECK (owner_kind IN ('organization', 'team')),
    owner_org_id text NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    owner_team_id text REFERENCES teams(id) ON DELETE CASCADE,
    revision bigint NOT NULL CHECK (revision > 0),
    document jsonb NOT NULL,
    updated_at timestamptz NOT NULL,
    CHECK ((owner_kind = 'organization' AND owner_team_id IS NULL) OR
           (owner_kind = 'team' AND owner_team_id IS NOT NULL)),
    CHECK (jsonb_typeof(document) = 'object')
);

CREATE INDEX plan_drafts_owner_updated_idx
    ON plan_drafts (owner_org_id, owner_kind, owner_team_id, updated_at DESC);
