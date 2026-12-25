DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM durable_parent_runs) THEN
        RAISE EXCEPTION 'parent orchestration history exists; migration 0038 cannot be rolled back safely';
    END IF;
END $$;
DROP TABLE durable_parent_child_links;
DROP TABLE durable_parent_runs;
DROP FUNCTION kubron_parent_link_guard();
DROP FUNCTION kubron_parent_run_guard();
DROP FUNCTION kubron_parent_no_truncate();
