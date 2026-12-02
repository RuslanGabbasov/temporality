-- Revert Personal Work OS to the plain GTD todo shape. Data loss is expected
-- in the reverse direction (the extended fields have no user_todo home).
DROP TABLE IF EXISTS public.work_inbox_item;
DROP TABLE IF EXISTS public.work_task_event;
DROP TABLE IF EXISTS public.work_task_dependency;
DROP TABLE IF EXISTS public.work_task_participant;

ALTER TABLE public.workspace_project DROP COLUMN IF EXISTS related_projects;
ALTER TABLE public.workspace_project DROP COLUMN IF EXISTS context_refs;
ALTER TABLE public.workspace_project DROP COLUMN IF EXISTS tags;
ALTER TABLE public.workspace_project DROP COLUMN IF EXISTS status;
ALTER TABLE public.workspace_project DROP COLUMN IF EXISTS owner_id;

UPDATE public.work_task SET grp = CASE status
    WHEN 'inbox' THEN 'inbox'
    WHEN 'waiting' THEN 'waiting'
    WHEN 'blocked' THEN 'waiting'
    WHEN 'done' THEN 'done'
    WHEN 'cancelled' THEN 'done'
    WHEN 'archived' THEN 'done'
    ELSE 'next'
END;
UPDATE public.work_task SET user_id = owner_id WHERE owner_id <> '';
UPDATE public.work_task SET due = deadline::date WHERE deadline IS NOT NULL;

ALTER TABLE public.work_task DROP COLUMN IF EXISTS source_refs;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS context_refs;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS tags;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS parent_task_id;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS saga_id;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS project_id;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS actual_minutes;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS estimated_minutes;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS scheduled_end;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS scheduled_start;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS deadline_type;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS deadline;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS priority;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS status;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS intent;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS created_by;
ALTER TABLE public.work_task DROP COLUMN IF EXISTS owner_id;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns
               WHERE table_schema = 'public' AND table_name = 'work_task' AND column_name = 'title') THEN
        ALTER TABLE public.work_task RENAME COLUMN title TO text;
    END IF;
    IF EXISTS (SELECT 1 FROM information_schema.columns
               WHERE table_schema = 'public' AND table_name = 'work_task' AND column_name = 'description') THEN
        ALTER TABLE public.work_task RENAME COLUMN description TO note;
    END IF;
    IF to_regclass('public.work_task') IS NOT NULL AND to_regclass('public.user_todo') IS NULL THEN
        ALTER TABLE public.work_task RENAME TO user_todo;
    END IF;
END $$;
