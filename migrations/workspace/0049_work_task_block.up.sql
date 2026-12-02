-- Time blocks (docs/personal-work-os.md §3.2 «План дня»): a task's working
-- sessions on the timeline — one task may split into several sessions and
-- sessions may move/resize without touching the task row. The task's
-- scheduled_start/scheduled_end stay the convenience mirror of the FIRST
-- block (list display, filters); the block table is the source of truth for
-- the timeline and the load math.
-- Idempotent on re-run (MigrateAll).
CREATE TABLE IF NOT EXISTS public.work_task_block (
    id         TEXT PRIMARY KEY,
    task_id    TEXT NOT NULL,
    start_at   TIMESTAMPTZ NOT NULL,
    end_at     TIMESTAMPTZ NOT NULL,
    kind       TEXT NOT NULL DEFAULT 'task',   -- task | focus | buffer | meeting
    note       TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_work_task_block_task ON public.work_task_block (task_id, start_at);
CREATE INDEX IF NOT EXISTS idx_work_task_block_window ON public.work_task_block (start_at, end_at);
