-- Откат рабочих сессий (§12 этап 1): удалить связи и сами сессии.

DROP INDEX IF EXISTS public.workspace_work_session_link_ref_idx;
DROP TABLE IF EXISTS public.workspace_work_session_link;
DROP INDEX IF EXISTS public.workspace_work_session_project_idx;
DROP INDEX IF EXISTS public.workspace_work_session_recent_idx;
DROP TABLE IF EXISTS public.workspace_work_session;
