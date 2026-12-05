-- Best-effort undo: rows that survived the upgrade can be un-archived and
-- re-enabled, but rows the up migration hard-deleted (history-free installs)
-- cannot come back — the classification engine that used to recreate them is
-- retired along with the migration.
UPDATE workspace_agent SET enabled = true, updated_at = now() WHERE id = 'intake';
UPDATE workspace_project SET archived = false, updated_at = now() WHERE id = 'intake';
