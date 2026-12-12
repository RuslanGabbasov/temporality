-- Team OS workspaces share the workspace_project table with classic projects
-- since 0048/0057: CreateWorkProject inserts into the same rows the classic
-- project paths use, and both surfaces read the whole table. A workspace is an
-- aggregation surface for people collaborating across projects — not a run
-- target — so listing it as «yet another project» confuses operators: the
-- 2026-12-08 stand incident had a TeamOS workspace named «Omni»
-- (proj-184169cd…) listed right next to the real omni project, looking like a
-- duplicate. The kind column separates the two at the row level:
--   'project'   — classic workspace_project rows (run targets, gate scopes);
--   'workspace' — work OS / Team OS rows (always created with an owner).
-- The backfill keys on owner_id: classic creation (CreateProject,
-- DeleteProject's archived husk) never sets it (0048 default ''), work OS
-- creation always does. New rows are stamped at INSERT time by the store, so
-- the UPDATE is a one-time backfill; the kind='project' guard keeps re-runs
-- (and a hand-run file) from reclassifying a workspace whose owner was later
-- reassigned to ''.
ALTER TABLE public.workspace_project ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'project';

UPDATE public.workspace_project SET kind = 'workspace'
 WHERE owner_id <> '' AND kind = 'project';
