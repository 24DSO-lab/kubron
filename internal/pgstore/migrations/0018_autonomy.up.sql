-- Autonomy Policy, Profile and Binding (ADR-0057, ADR-0058 Lane C). Every aggregate has one row in autonomy_heads
-- (the current revision and lifecycle: the CAS and lock point) and one immutable row per revision in
-- autonomy_revisions (the whole aggregate as a jsonb document). Revisions are only inserted, never updated or
-- deleted; a deactivated aggregate is a tombstone revision, so heads are referenced with RESTRICT. The owner scope is
-- part of the key: the same id under another owner is an independent aggregate. There are no foreign keys to
-- organizations and teams: the repository does not authorize and does not resolve ownership (ADR-0053).

CREATE TABLE autonomy_heads (
    kind          text   NOT NULL CHECK (kind IN ('policy', 'profile', 'binding')),
    owner_kind    text   NOT NULL CHECK (owner_kind IN ('organization', 'team')),
    owner_org_id  text   NOT NULL CHECK (owner_org_id <> ''),
    owner_team_id text   NOT NULL DEFAULT '',
    id            text   NOT NULL COLLATE "C" CHECK (id <> ''),
    revision      bigint NOT NULL CHECK (revision >= 1),
    lifecycle     text   NOT NULL CHECK (lifecycle IN ('active', 'deactivated')),
    -- The referenced profile of a binding; empty for policies and profiles.
    profile_id    text   NOT NULL DEFAULT '',
    PRIMARY KEY (kind, owner_org_id, owner_team_id, id),
    CONSTRAINT autonomy_heads_owner_check CHECK ((owner_kind = 'team') = (owner_team_id <> '')),
    CONSTRAINT autonomy_heads_profile_check CHECK ((kind = 'binding') = (profile_id <> ''))
);

CREATE TABLE autonomy_revisions (
    kind          text   NOT NULL,
    owner_org_id  text   NOT NULL,
    owner_team_id text   NOT NULL DEFAULT '',
    id            text   NOT NULL COLLATE "C",
    revision      bigint NOT NULL CHECK (revision >= 1),
    doc           jsonb  NOT NULL,
    PRIMARY KEY (kind, owner_org_id, owner_team_id, id, revision),
    FOREIGN KEY (kind, owner_org_id, owner_team_id, id) REFERENCES autonomy_heads (kind, owner_org_id, owner_team_id, id) ON DELETE RESTRICT
);
