-- Free blocks have no task to restore — the down path drops them and puts
-- back the v1 invariant (work_task_block.task_id NOT NULL).
DELETE FROM public.work_task_block WHERE task_id IS NULL OR task_id = '';
ALTER TABLE public.work_task_block ALTER COLUMN task_id SET NOT NULL;
ALTER TABLE public.work_task_block DROP COLUMN IF EXISTS user_id;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS version;
