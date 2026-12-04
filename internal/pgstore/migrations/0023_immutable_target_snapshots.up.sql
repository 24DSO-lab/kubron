-- Copyright 2026 The Kubron Authors
-- SPDX-License-Identifier: Apache-2.0

-- A published Target Snapshot is a content-addressed historical fact. Revisions are
-- represented by new snapshot IDs; updating or deleting an existing row would invalidate
-- committed Plan references and is therefore forbidden at the database boundary.
CREATE FUNCTION kubron_immutable_target_snapshot() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'target snapshots are immutable';
END;
$$;
CREATE TRIGGER target_snapshots_immutable
    BEFORE UPDATE OR DELETE ON target_snapshots
    FOR EACH ROW EXECUTE FUNCTION kubron_immutable_target_snapshot();
