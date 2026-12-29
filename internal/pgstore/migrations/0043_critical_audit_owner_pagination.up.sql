-- Supports exact Organization/Team scope keyset pagination for Critical Audit history.
-- Keep the Organization-only index from 0019: it also serves unfiltered Organization reads.
CREATE INDEX critical_intents_owner_seq_idx
    ON critical_intents (org_id, team_id, seq DESC);
