-- Lane B schema proposal. Destructive rollback is restricted to an unmerged/unapplied proposal.
-- Once applied, budget reservations and transition evidence are durable audit/recovery records;
-- production rollback must be handled by a reviewed forward migration, not this down script.
DROP TABLE autonomy_budget_transitions;
DROP TABLE autonomy_budget_frequency;
DROP TABLE autonomy_budget_targets;
DROP TABLE autonomy_budget_usage;
DROP TABLE autonomy_budget_reservations;
