-- Повторяющиеся обязательства (ТЗ temporality-desktop.md §3.5): правило серии
-- привязано к задаче-шаблону (work_task), каждый выпуск — отдельная дочерняя
-- задача (parent_task_id = шаблон), поэтому история предыдущих выполнений
-- неизменяема. Удаление шаблона уносит правило (FK CASCADE); удаление правила
-- (DELETE) останавливает серию, уже созданные экземпляры остаются.
-- Idempotent on re-run (MigrateAll).

CREATE TABLE IF NOT EXISTS public.work_task_recurrence (
    task_id         TEXT PRIMARY KEY REFERENCES public.work_task (id) ON DELETE CASCADE,
    frequency       TEXT NOT NULL CHECK (frequency IN ('daily', 'weekly', 'monthly')),
    "interval"      INT NOT NULL DEFAULT 1 CHECK ("interval" >= 1),
    by_weekday      TEXT[] NOT NULL DEFAULT '{}',
    until_at        TIMESTAMPTZ,
    occurrences     INT CHECK (occurrences IS NULL OR occurrences >= 1),
    next_due_at     TIMESTAMPTZ NOT NULL,
    generated_count INT NOT NULL DEFAULT 0,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_work_task_recurrence_due
    ON public.work_task_recurrence (next_due_at);
