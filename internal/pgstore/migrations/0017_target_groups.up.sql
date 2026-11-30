-- Target Groups (ADR-0054, ADR-0055): the aggregate and its immutable snapshots. The owner scope (organization, or
-- organization plus team) is stored in columns; the whole aggregate is one jsonb document that is changed as a whole.
-- Group ids are unique globally, a different owner cannot take a used id. There are no foreign keys to organizations
-- and teams: the Backend does not authorize and does not resolve ownership, that is the job of Access (ADR-0053).
-- A group is never deleted (a deactivated group is a tombstone), so snapshots reference it with RESTRICT.

CREATE TABLE target_groups (
    id            text   NOT NULL COLLATE "C" CHECK (id <> ''),
    owner_kind    text   NOT NULL CHECK (owner_kind IN ('organization', 'team')),
    owner_org_id  text   NOT NULL CHECK (owner_org_id <> ''),
    owner_team_id text   NOT NULL DEFAULT '',
    state         text   NOT NULL CHECK (state IN ('active', 'deactivated')),
    revision      bigint NOT NULL CHECK (revision >= 1),
    -- Scopes that can see the group: the owner and every SharedWith scope, as 'o|org|' and 't|org|team'.
    visible_to    text[] NOT NULL CHECK (cardinality(visible_to) >= 1),
    doc           jsonb  NOT NULL,
    PRIMARY KEY (id),
    CONSTRAINT target_groups_owner_check CHECK ((owner_kind = 'team') = (owner_team_id <> ''))
);
CREATE INDEX target_groups_visible_idx ON target_groups USING gin (visible_to);
CREATE INDEX target_groups_owner_idx ON target_groups (owner_org_id, owner_team_id, id);

CREATE TABLE target_snapshots (
    id             text   NOT NULL COLLATE "C" CHECK (id <> ''),
    group_id       text   NOT NULL REFERENCES target_groups (id) ON DELETE RESTRICT,
    group_revision bigint NOT NULL CHECK (group_revision >= 1),
    owner_kind     text   NOT NULL CHECK (owner_kind IN ('organization', 'team')),
    owner_org_id   text   NOT NULL CHECK (owner_org_id <> ''),
    owner_team_id  text   NOT NULL DEFAULT '',
    doc            jsonb  NOT NULL,
    PRIMARY KEY (id),
    CONSTRAINT target_snapshots_owner_check CHECK ((owner_kind = 'team') = (owner_team_id <> ''))
);
CREATE INDEX target_snapshots_group_idx ON target_snapshots (group_id, group_revision);
