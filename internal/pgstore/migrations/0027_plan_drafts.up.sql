-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

CREATE TABLE plan_drafts (
    draft_id text PRIMARY KEY,
    owner_kind text NOT NULL CHECK (owner_kind IN ('organization', 'team')),
    owner_org_id text NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    owner_team_id text REFERENCES teams(id) ON DELETE CASCADE,
    revision bigint NOT NULL CHECK (revision > 0),
    document bytea NOT NULL,
    updated_at timestamptz NOT NULL,
    CHECK ((owner_kind = 'organization' AND owner_team_id IS NULL) OR
           (owner_kind = 'team' AND owner_team_id IS NOT NULL)),
    CHECK (jsonb_typeof(convert_from(document, 'UTF8')::jsonb) = 'object'),
    CHECK (convert_from(document, 'UTF8')::jsonb->>'ID' IS NOT DISTINCT FROM draft_id),
    CHECK (convert_from(document, 'UTF8')::jsonb->>'Revision' IS NOT DISTINCT FROM revision::text),
    CHECK (convert_from(document, 'UTF8')::jsonb #>> '{Owner,kind}' IS NOT DISTINCT FROM owner_kind),
    CHECK (convert_from(document, 'UTF8')::jsonb #>> '{Owner,organization_id}' IS NOT DISTINCT FROM owner_org_id),
    CHECK (COALESCE(convert_from(document, 'UTF8')::jsonb #>> '{Owner,team_id}', '') IS NOT DISTINCT FROM COALESCE(owner_team_id, '')),
    CHECK ((convert_from(document, 'UTF8')::jsonb->>'UpdatedAt')::timestamptz = updated_at)
);

CREATE INDEX plan_drafts_owner_updated_idx
    ON plan_drafts (owner_org_id, owner_kind, owner_team_id, updated_at DESC);
