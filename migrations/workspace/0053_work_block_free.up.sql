-- Free time blocks (temporality.desktop/1 §4.4 «выделение времени для
-- сосредоточенной работы»): a block may exist without a task, so task_id
-- becomes nullable and every row gains user_id — the self-scope of free
-- blocks (task blocks keep scoping through the task). work_task gains the
-- optimistic-locking column: every update bumps it, PATCH expected_version
-- compares against it.
-- Idempotent on re-run (MigrateAll).
ALTER TABLE public.work_task_block ALTER COLUMN task_id DROP NOT NULL;
ALTER TABLE public.work_task_block ADD COLUMN IF NOT EXISTS user_id TEXT NOT NULL DEFAULT '';
UPDATE public.work_task_block b
   SET user_id = COALESCE(NULLIF(t.owner_id, ''), t.created_by, '')
  FROM public.work_task t
 WHERE b.task_id = t.id AND b.user_id = '';
ALTER TABLE public.work_task ADD COLUMN IF NOT EXISTS version BIGINT NOT NULL DEFAULT 0;
