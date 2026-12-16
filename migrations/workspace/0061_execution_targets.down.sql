-- Откат Unified Execution Environment: снять новые колонки мандатов и
-- удалить реестр сред исполнения.

DROP INDEX IF EXISTS public.desktop_mandate_run_idx;
ALTER TABLE public.desktop_mandate DROP COLUMN IF EXISTS status;
ALTER TABLE public.desktop_mandate DROP COLUMN IF EXISTS subject;
ALTER TABLE public.desktop_mandate DROP COLUMN IF EXISTS workspace_id;
ALTER TABLE public.desktop_mandate DROP COLUMN IF EXISTS target_id;
ALTER TABLE public.desktop_mandate DROP COLUMN IF EXISTS run_id;

DROP TABLE IF EXISTS public.execution_workspace;
DROP TABLE IF EXISTS public.execution_target;
