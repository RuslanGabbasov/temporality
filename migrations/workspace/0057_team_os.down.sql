-- Team OS (docs/team-os.md): roll back the additive Team OS entities. The
-- columns added to shared tables (work_task, human_request,
-- workspace_artifact_annotation) are dropped only when they exist; the rows
-- of the dedicated tables are lost with the tables.

DROP INDEX IF EXISTS public.idx_human_request_goal;
DROP INDEX IF EXISTS public.idx_human_request_task;
ALTER TABLE public.human_request DROP COLUMN IF EXISTS artifact_id;
ALTER TABLE public.human_request DROP COLUMN IF EXISTS task_id;
ALTER TABLE public.human_request DROP COLUMN IF EXISTS goal_id;

DROP TABLE IF EXISTS public.work_task_artifact;
DROP TABLE IF EXISTS public.work_budget;
DROP TABLE IF EXISTS public.work_activity;
DROP TABLE IF EXISTS public.work_discussion_message;
DROP TABLE IF EXISTS public.work_discussion;
DROP TABLE IF EXISTS public.work_project_member;

DROP INDEX IF EXISTS public.idx_work_task_stage;
DROP INDEX IF EXISTS public.idx_work_task_goal;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS stage_id;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS goal_id;

DROP TABLE IF EXISTS public.work_stage;
DROP TABLE IF EXISTS public.work_goal;

ALTER TABLE public.workspace_artifact_annotation DROP COLUMN IF EXISTS resolved_at;
ALTER TABLE public.workspace_artifact_annotation DROP COLUMN IF EXISTS resolved_by;
ALTER TABLE public.workspace_artifact_annotation DROP COLUMN IF EXISTS resolved;
