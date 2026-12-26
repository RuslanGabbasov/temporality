-- Откат участников рабочей сессии (§2.2).

DROP INDEX IF EXISTS public.workspace_work_session_member_user_idx;
DROP TABLE IF EXISTS public.workspace_work_session_member;
